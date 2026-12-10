package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"claude2api/internal/config"
	"claude2api/internal/repository"

	"gopkg.in/yaml.v3"
)

// mihomoNotePrefix 标记自动创建的出口分组来源；note = 前缀 + 节点名。
const mihomoNotePrefix = "mihomo:"

// subscriptionMaxBytes 限制订阅响应大小，防止异常源撑爆内存。
const subscriptionMaxBytes = 5 << 20

// ParseClashSubscription 解析 clash 格式订阅，提取节点名列表（保序）。
func ParseClashSubscription(data []byte) ([]string, error) {
	var sub struct {
		Proxies []struct {
			Name string `yaml:"name"`
		} `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(data, &sub); err != nil {
		return nil, fmt.Errorf("订阅不是有效的 clash 格式: %w", err)
	}
	if len(sub.Proxies) == 0 {
		return nil, errors.New("订阅中没有节点（proxies 为空），请使用机场的 clash 订阅链接")
	}
	names := make([]string, 0, len(sub.Proxies))
	for _, p := range sub.Proxies {
		if strings.TrimSpace(p.Name) != "" {
			names = append(names, strings.TrimSpace(p.Name))
		}
	}
	if len(names) == 0 {
		return nil, errors.New("订阅节点名全部为空")
	}
	return names, nil
}

type mihomoHealthCheck struct {
	Enable   bool   `yaml:"enable"`
	URL      string `yaml:"url"`
	Interval int    `yaml:"interval"`
}

type mihomoProvider struct {
	Type        string            `yaml:"type"`
	URL         string            `yaml:"url"`
	Interval    int               `yaml:"interval"`
	Path        string            `yaml:"path"`
	HealthCheck mihomoHealthCheck `yaml:"health-check"`
}

type mihomoListener struct {
	Name  string `yaml:"name"`
	Type  string `yaml:"type"`
	Port  int    `yaml:"port"`
	// Listen 是 mihomo listener 的监听地址字段（实测 bind-address 不生效）。
	Listen string `yaml:"listen"`
	Proxy  string `yaml:"proxy"`
}

type mihomoConfig struct {
	Mode           string                    `yaml:"mode"`
	LogLevel       string                    `yaml:"log-level"`
	IPv6           bool                      `yaml:"ipv6"`
	ProxyProviders map[string]mihomoProvider `yaml:"proxy-providers"`
	Listeners      []mihomoListener          `yaml:"listeners"`
}

// GenerateMihomoConfig 生成内置 mihomo 的配置：每节点一个 127.0.0.1 socks 端口。
func GenerateMihomoConfig(nodeNames []string, portStart int, subscriptionURL string) []byte {
	conf := mihomoConfig{
		Mode:     "rule",
		LogLevel: "info",
		IPv6:     false,
		ProxyProviders: map[string]mihomoProvider{
			"airport": {
				Type:     "http",
				URL:      subscriptionURL,
				Interval: 86400,
				Path:     "./providers/airport.yaml",
				HealthCheck: mihomoHealthCheck{
					Enable:   true,
					URL:      "https://www.gstatic.com/generate_204",
					Interval: 600,
				},
			},
		},
	}
	for i, name := range nodeNames {
		conf.Listeners = append(conf.Listeners, mihomoListener{
			Name:   fmt.Sprintf("in-%d", i+1),
			Type:   "socks",
			Port:   portStart + i,
			Listen: "127.0.0.1",
			Proxy:  name,
		})
	}
	out, err := yaml.Marshal(&conf)
	if err != nil {
		// 结构体 marshal 理论上不会失败；兜底返回最小可用配置。
		slog.Error("[mihomo] 配置序列化失败", "err", err)
		return []byte("mode: rule\nlog-level: info\n")
	}
	return out
}

// MihomoSyncStats 记录一次组同步的统计。
type MihomoSyncStats struct {
	Created  int `json:"created"`
	Updated  int `json:"updated"`
	Disabled int `json:"disabled"`
}

// SyncMihomoGroups 把节点列表同步为出口分组（幂等）：
// 节点新建组、已有组更新地址、消失节点的组禁用（保留账号绑定待人工处理）。
func SyncMihomoGroups(nodeNames []string, portStart int) (MihomoSyncStats, error) {
	stats := MihomoSyncStats{}
	// 以 note 精确匹配自动组的节点身份。
	byNode := map[string]repository.ProxyGroup{}
	for _, g := range repository.ListProxyGroups() {
		if strings.HasPrefix(g.Note, mihomoNotePrefix) {
			byNode[strings.TrimPrefix(g.Note, mihomoNotePrefix)] = g
		}
	}
	live := map[string]bool{}
	for i, nodeName := range nodeNames {
		nodeURL := "socks5://127.0.0.1:" + strconv.Itoa(portStart+i)
		live[nodeName] = true
		if g, ok := byNode[nodeName]; ok {
			if g.ProxyURL != nodeURL || !g.Enabled {
				if !repository.UpdateProxyGroup(g.ID, func(x *repository.ProxyGroup) {
					x.ProxyURL = nodeURL
					x.Enabled = true
				}) {
					return stats, fmt.Errorf("更新分组 %s 失败", g.Name)
				}
				stats.Updated++
			}
			continue
		}
		g := repository.ProxyGroup{
			Name:     uniqueProxyGroupName(nodeName),
			ProxyURL: nodeURL,
			Enabled:  true,
			Note:     mihomoNotePrefix + nodeName,
		}
		if err := repository.UpsertProxyGroup(&g); err != nil {
			return stats, fmt.Errorf("新建分组 %s 失败: %w", nodeName, err)
		}
		stats.Created++
	}
	// 节点消失：禁用而非删除，账号绑定保留待人工处理。
	for nodeName, g := range byNode {
		if live[nodeName] || !g.Enabled {
			continue
		}
		if !repository.UpdateProxyGroup(g.ID, func(x *repository.ProxyGroup) { x.Enabled = false }) {
			return stats, fmt.Errorf("禁用分组 %s 失败", g.Name)
		}
		stats.Disabled++
	}
	return stats, nil
}

// uniqueProxyGroupName 为组名补后缀避免与现有组冲突。
func uniqueProxyGroupName(base string) string {
	taken := map[string]bool{}
	for _, g := range repository.ListProxyGroups() {
		taken[g.Name] = true
	}
	if !taken[base] {
		return base
	}
	for n := 2; ; n++ {
		candidate := base + " (" + strconv.Itoa(n) + ")"
		if !taken[candidate] {
			return candidate
		}
	}
}

// subscriptionUserAgent 与内置 mihomo 的默认 UA 一致——多数机场按 UA 下发
// clash 格式配置，Go 默认 UA 会被直接 403。
const subscriptionUserAgent = "clash.meta/v1.19.2"

// FetchSubscription 直连拉取订阅内容（不走业务代理，10s 超时）。
func FetchSubscription(subscriptionURL string) ([]byte, error) {
	client := &http.Client{Timeout: 10 * time.Second}
	req, err := http.NewRequest(http.MethodGet, subscriptionURL, nil)
	if err != nil {
		return nil, fmt.Errorf("订阅地址无效: %w", err)
	}
	req.Header.Set("User-Agent", subscriptionUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("拉取订阅失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		hint := ""
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
			hint = "（机场可能要求 clash UA、校验订阅 token 或限制来源地址）"
		}
		return nil, fmt.Errorf("订阅返回状态 %d%s", resp.StatusCode, hint)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, subscriptionMaxBytes))
	if err != nil {
		return nil, fmt.Errorf("读取订阅失败: %w", err)
	}
	return data, nil
}

// MihomoConfigPath 返回生成的 mihomo 配置文件路径。
func MihomoConfigPath() string {
	return filepath.Join(config.DataDir(), "mihomo", "config.yaml")
}

// WriteMihomoConfig 生成并落盘 mihomo 配置文件。
func WriteMihomoConfig(nodeNames []string, portStart int, subscriptionURL string) error {
	dir := filepath.Dir(MihomoConfigPath())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建 mihomo 目录失败: %w", err)
	}
	return os.WriteFile(MihomoConfigPath(), GenerateMihomoConfig(nodeNames, portStart, subscriptionURL), 0o600)
}

// RestartMihomo 重启内置 mihomo（配置变更后必须重启才能生效）。
func RestartMihomo() error {
	StopMihomo()
	time.Sleep(200 * time.Millisecond) // 等端口释放
	return EnsureMihomoRunning()
}

// MaskSubscriptionURL 隐藏订阅链接中的鉴权参数（query/fragment），保留主体用于展示。
func MaskSubscriptionURL(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "（无效地址）"
	}
	return u.Scheme + "://" + u.Host + "/…"
}

// ProxyHostPort 从代理地址解析 host:port（解析失败返回空串）。
func ProxyHostPort(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Host
}

// ProbePort 对 host:port 做 1.5s 超时 TCP 拨号，用于端口存活展示。
func ProbePort(addr string) bool {
	conn, err := net.DialTimeout("tcp", addr, 1500*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

var (
	mihomoMu     sync.Mutex
	mihomoCmd    *exec.Cmd
	mihomoCancel context.CancelFunc
)

// MihomoRunning 报告内置 mihomo 子进程是否存活。
func MihomoRunning() bool {
	mihomoMu.Lock()
	defer mihomoMu.Unlock()
	return mihomoCmd != nil && mihomoCmd.ProcessState == nil
}

// EnsureMihomoRunning 启动内置 mihomo（已运行则跳过）。
func EnsureMihomoRunning() error {
	mihomoMu.Lock()
	defer mihomoMu.Unlock()
	if mihomoCmd != nil && mihomoCmd.ProcessState == nil {
		return nil
	}
	if _, err := os.Stat(MihomoConfigPath()); err != nil {
		return errors.New("mihomo 配置不存在，请先同步订阅")
	}
	bin, err := exec.LookPath("mihomo")
	if err != nil {
		return errors.New("容器内未找到 mihomo 二进制")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, "-f", MihomoConfigPath(), "-d", filepath.Join(config.DataDir(), "mihomo"))
	logFile, err := os.OpenFile(filepath.Join(config.DataDir(), "mihomo", "mihomo.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err == nil {
		cmd.Stdout = logFile
		cmd.Stderr = logFile
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return fmt.Errorf("启动 mihomo 失败: %w", err)
	}
	mihomoCmd = cmd
	mihomoCancel = cancel
	slog.Info("[mihomo] 已启动", "pid", cmd.Process.Pid)
	// 回收子进程退出状态，避免僵尸。
	go func() {
		_ = cmd.Wait()
		logFile.Close()
		slog.Info("[mihomo] 进程退出")
	}()
	return nil
}

// StopMihomo 停止内置 mihomo 子进程。
func StopMihomo() {
	mihomoMu.Lock()
	defer mihomoMu.Unlock()
	if mihomoCancel != nil {
		mihomoCancel()
		mihomoCmd = nil
		mihomoCancel = nil
	}
}
