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

// MihomoNotePrefix 标记自动创建的出口分组来源；note = 前缀 + 节点名，是托管组的身份标识。
const MihomoNotePrefix = "mihomo:"

// IsManagedGroup 判断分组是否由机场托管同步创建。
func IsManagedGroup(note string) bool {
	return strings.HasPrefix(note, MihomoNotePrefix)
}

// subscriptionMaxBytes 限制订阅响应大小，防止异常源撑爆内存。
const subscriptionMaxBytes = 5 << 20

// ClashNode 是 clash 订阅中的一个节点：名称加原始定义。
// Def 原样保留节点的 server/port/密码等字段，直接写入 mihomo 配置；含敏感信息，
// 不得出现在日志或接口响应里。
type ClashNode struct {
	Name string
	Def  map[string]any
}

// ParseClashSubscription 解析 clash 格式订阅，提取节点列表（保序）。
func ParseClashSubscription(data []byte) ([]ClashNode, error) {
	var sub struct {
		Proxies []map[string]any `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(data, &sub); err != nil {
		return nil, fmt.Errorf("订阅不是有效的 clash 格式: %w", err)
	}
	nodes := make([]ClashNode, 0, len(sub.Proxies))
	for _, def := range sub.Proxies {
		name, _ := def["name"].(string)
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		// listener 以名称引用节点，配置内的名称统一用去空白后的值。
		def["name"] = name
		nodes = append(nodes, ClashNode{Name: name, Def: def})
	}
	if len(nodes) == 0 {
		return nil, errors.New("订阅中没有可用节点（proxies 为空或节点缺名称），请使用机场的 clash 订阅链接")
	}
	return nodes, nil
}

type mihomoListener struct {
	Name string `yaml:"name"`
	Type string `yaml:"type"`
	Port int    `yaml:"port"`
	// Listen 是 mihomo listener 的监听地址字段（实测 bind-address 不生效）。
	Listen string `yaml:"listen"`
	Proxy  string `yaml:"proxy"`
}

type mihomoConfig struct {
	Mode      string           `yaml:"mode"`
	LogLevel  string           `yaml:"log-level"`
	IPv6      bool             `yaml:"ipv6"`
	Proxies   []map[string]any `yaml:"proxies"`
	Listeners []mihomoListener `yaml:"listeners"`
}

// GenerateMihomoConfig 生成内置 mihomo 的配置：节点定义内联，每节点一个 127.0.0.1 socks 端口。
//
// 节点内联而不用 proxy-provider，原因有二：listener 的 proxy 只能引用配置内的代理/策略组，
// 引用不到 provider 里的节点（实测报 "proxy xxx not found"）；更关键的是内联能做到
// "失败即断"——若改用 provider 加策略组，节点被机场改名或下线后策略组为空，mihomo 会
// 回落到 DIRECT，把服务器的真实出口暴露给上游。代价是节点定义只在"同步订阅"时更新。
func GenerateMihomoConfig(nodes []MihomoNode) []byte {
	conf := mihomoConfig{Mode: "rule", LogLevel: "info", IPv6: false}
	for _, node := range nodes {
		conf.Proxies = append(conf.Proxies, node.Def)
		conf.Listeners = append(conf.Listeners, mihomoListener{
			Name:   "in-" + strconv.Itoa(node.Port),
			Type:   "socks",
			Port:   node.Port,
			Listen: "127.0.0.1",
			Proxy:  node.Name,
		})
	}
	out, err := yaml.Marshal(&conf)
	if err != nil {
		// 节点定义来自 yaml 解析，marshal 失败属异常；不输出节点内容以免泄漏凭证。
		slog.Error("[mihomo] 配置序列化失败")
		return []byte("mode: rule\nlog-level: info\n")
	}
	return out
}

// MihomoSyncStats 记录一次组同步的统计。
type MihomoSyncStats struct {
	Created  int `json:"created"`
	Updated  int `json:"updated"`
	Disabled int `json:"disabled"`
	Blocked  int `json:"blocked"`
}

// SyncMihomoGroups 把订阅节点同步为出口分组（幂等）。节点的端口分配与名称初筛结果
// 由 PlanMihomoNodes 给出。同步只维护受限状态，不动用户的启用开关：
//   - 新节点建组；名称命中禁用地区且尚未实测的，建组即标记受限（可见，等实测纠正）；
//   - 节点消失的组标记受限（不删除，账号绑定保留），节点回归时自动解除；
//   - 实测得出的受限只能由实测解除，同步不触碰。
func SyncMihomoGroups(nodes []MihomoNode) (MihomoSyncStats, error) {
	stats := MihomoSyncStats{}
	byNode := map[string]repository.ProxyGroup{}
	for _, g := range repository.ListProxyGroups() {
		if IsManagedGroup(g.Note) {
			byNode[strings.TrimPrefix(g.Note, MihomoNotePrefix)] = g
		}
	}
	live := map[string]bool{}
	for _, node := range nodes {
		live[node.Name] = true
		nodeURL := "socks5://127.0.0.1:" + strconv.Itoa(node.Port)
		existing, ok := byNode[node.Name]
		if !ok {
			created := repository.ProxyGroup{
				Name:          uniqueProxyGroupName(node.Name),
				ProxyURL:      nodeURL,
				Enabled:       true,
				Note:          MihomoNotePrefix + node.Name,
				BlockedReason: nameBlockReason(node.Blocked, ""),
			}
			if err := repository.UpsertProxyGroup(&created); err != nil {
				return stats, fmt.Errorf("新建分组 %s 失败: %w", node.Name, err)
			}
			if created.BlockedReason != "" {
				stats.Blocked++
			} else {
				stats.Created++
			}
			continue
		}
		reason := syncReason(existing, node.Blocked)
		if existing.ProxyURL == nodeURL && existing.BlockedReason == reason {
			continue
		}
		if !repository.UpdateProxyGroup(existing.ID, func(x *repository.ProxyGroup) {
			x.ProxyURL = nodeURL
			x.BlockedReason = reason
		}) {
			return stats, fmt.Errorf("更新分组 %s 失败", existing.Name)
		}
		if existing.BlockedReason == "" && reason != "" {
			stats.Blocked++
		} else {
			stats.Updated++
		}
	}
	// 节点消失：标记受限而非删除，账号绑定保留；节点回归时上面的分支会自动解除。
	for nodeName, g := range byNode {
		if live[nodeName] || g.BlockedReason == nodeVanishedReason {
			continue
		}
		if !repository.UpdateProxyGroup(g.ID, func(x *repository.ProxyGroup) { x.BlockedReason = nodeVanishedReason }) {
			return stats, fmt.Errorf("标记分组 %s 受限失败", g.Name)
		}
		stats.Disabled++
	}
	return stats, nil
}

// syncReason 计算节点仍在订阅中时托管组应处的受限状态。
// 实测受限只能由实测解除，同步原样保留；其余情况按节点名初筛（已实测的以实测为准）。
func syncReason(g repository.ProxyGroup, nameHit string) string {
	if strings.HasPrefix(g.BlockedReason, regionBlockedPrefix) {
		return g.BlockedReason
	}
	return nameBlockReason(nameHit, g.Region)
}

// nameBlockReason 是节点名初筛：仅在尚未实测出口时生效，已实测的以实测结论为准。
func nameBlockReason(nameHit, verifiedRegion string) string {
	if nameHit == "" || verifiedRegion != "" {
		return ""
	}
	return nameBlockedPrefix + nameHit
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

// MihomoConfigExists 判断此前是否同步过订阅（已生成 mihomo 配置）。
func MihomoConfigExists() bool {
	_, err := os.Stat(MihomoConfigPath())
	return err == nil
}

// WriteMihomoConfig 生成并落盘 mihomo 配置文件（含节点凭证，仅属主可读）。
func WriteMihomoConfig(nodes []MihomoNode) error {
	dir := filepath.Dir(MihomoConfigPath())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建 mihomo 目录失败: %w", err)
	}
	return os.WriteFile(MihomoConfigPath(), GenerateMihomoConfig(nodes), 0o600)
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
