package config

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// defaultBlockedRegions 是节点名初筛与"额外禁用地区"的默认关键词。实测出口是否受限
// 以 Anthropic 官方支持名单为准（见 service.supportedRegionCodes），此列表只用于：
// 1) 尚未实测的节点按名称临时限制；2) 在官方名单内再额外排除某些地区。
// 预填的是常见的不在官方名单内的地区（台湾在官方名单内，故不在此列）。
const defaultBlockedRegions = "中国大陆,中国,CN,China,香港,HK,Hong Kong,HongKong,澳门,MO,Macao,Macau,俄罗斯,RU,Russia,白俄罗斯,BY,Belarus,伊朗,IR,Iran,朝鲜,KP,North Korea,古巴,CU,Cuba,叙利亚,SY,Syria"

// Settings 是运行时配置。
type Settings struct {
	Proxy                      string `json:"proxy" yaml:"proxy"`
	WebHost                    string `json:"web_host" yaml:"web_host"`
	WebPort                    int    `json:"web_port" yaml:"-"`
	WebUCHost                  string `json:"-" yaml:"web_uc_host"`
	AdminPassword              string `json:"-" yaml:"admin_password"`
	StatusCheckIntervalSeconds int    `json:"status_check_interval_seconds" yaml:"status_check_seconds"`
	RetryCount                 int    `json:"retry_count" yaml:"retry_count"`
	ChatDelete                 bool   `json:"chat_delete" yaml:"delete_chat"`
	MaxChatHistoryLength       int    `json:"max_chat_history_length" yaml:"max_history_length"`
	RemoveInvalidAccount       bool   `json:"remove_invalid_account" yaml:"remove_invalid_account"`
	DetailedAPILog             bool   `json:"detailed_api_log" yaml:"detailed_api_log"`
	// SubscriptionURL 是机场 clash 格式订阅链接（含 token，敏感：脱敏展示）。
	SubscriptionURL string `json:"subscription_url" yaml:"subscription_url"`
	// MihomoPortStart 是内置 mihomo 为每个订阅节点开的本地 socks 端口起点。
	MihomoPortStart int `json:"mihomo_port_start" yaml:"mihomo_port_start"`
	// MihomoEnabled 控制内置 mihomo 是否随同步/启动拉起。默认开启：没有它节点端口不会监听，
	// 只应在确有需要时（例如外部另跑 mihomo）于 config.yaml 显式关闭。
	MihomoEnabled bool `json:"mihomo_enabled" yaml:"mihomo_enabled"`
	// BlockedRegions 是禁用出口地区列表（逗号分隔）：同时匹配节点名关键词与
	// 实测国家码（大小写不敏感）。命中的组在同步/检测时被过滤或禁用。
	BlockedRegions string `json:"blocked_regions" yaml:"blocked_regions"`
}

var (
	baseDir    string
	configPath string

	current   Settings
	currentMu sync.RWMutex
)

// Load 加载配置。
func Load() {
	exe, err := os.Executable()
	if err == nil {
		baseDir = filepath.Dir(exe)
	} else {
		baseDir, _ = os.Getwd()
	}
	// 开发运行时优先使用当前目录的配置。
	if wd, err := os.Getwd(); err == nil {
		_, e1 := os.Stat(filepath.Join(wd, "config.yaml"))
		_, e2 := os.Stat(filepath.Join(wd, "config.example.yaml"))
		if e1 == nil || e2 == nil {
			baseDir = wd
		}
	}
	configPath = filepath.Join(baseDir, "config.yaml")
	ensureConfig(configPath)
	current = Settings{WebHost: "127.0.0.1", WebPort: 8787, WebUCHost: "localhost", StatusCheckIntervalSeconds: 21600, ChatDelete: true, MaxChatHistoryLength: 12000, MihomoPortStart: 40001, MihomoEnabled: true, BlockedRegions: defaultBlockedRegions}
	data, _ := os.ReadFile(configPath)
	_ = yaml.Unmarshal(data, &current)
	current.Proxy = strings.TrimSpace(current.Proxy)
	current.SubscriptionURL = strings.TrimSpace(current.SubscriptionURL)
	if current.MihomoPortStart <= 0 {
		current.MihomoPortStart = 40001
	}
	current.BlockedRegions = strings.TrimSpace(current.BlockedRegions)
	current.AdminPassword = strings.TrimSpace(current.AdminPassword)
	current.WebHost = strings.TrimSpace(current.WebHost)
	if current.WebHost == "" {
		current.WebHost = "127.0.0.1"
	}
	current.WebUCHost = strings.TrimSpace(current.WebUCHost)
	if current.WebUCHost == "" {
		current.WebUCHost = "localhost"
	}
	if current.StatusCheckIntervalSeconds < 21600 {
		current.StatusCheckIntervalSeconds = 21600
	}
	if current.MaxChatHistoryLength <= 0 {
		current.MaxChatHistoryLength = 12000
	}
}

func Get() Settings {
	currentMu.RLock()
	defer currentMu.RUnlock()
	return current
}

// BlockedRegionList 返回禁用地区关键词列表（去重保序）。空列表表示不过滤。
func BlockedRegionList() []string {
	currentMu.RLock()
	raw := current.BlockedRegions
	currentMu.RUnlock()
	return parseBlockedRegions(raw)
}

// parseBlockedRegions 按中英文逗号/分号/换行拆分关键词，去空白去重保序。
func parseBlockedRegions(raw string) []string {
	out := make([]string, 0)
	seen := map[string]bool{}
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '，' || r == ';' || r == '；' || r == '\n' || r == '\r'
	}) {
		part = strings.TrimSpace(part)
		if part == "" || seen[strings.ToLower(part)] {
			continue
		}
		seen[strings.ToLower(part)] = true
		out = append(out, part)
	}
	return out
}

// ensureConfig 缺配置时复制示例文件。
func ensureConfig(path string) {
	if _, err := os.Stat(path); err == nil {
		return
	}
	example := filepath.Join(filepath.Dir(path), "config.example.yaml")
	data, err := os.ReadFile(example)
	if err != nil {
		slog.Warn("[配置] 未找到 config.yaml，也无 config.example.yaml 可复制，使用内置默认值", "err", err)
		return
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		slog.Warn("[配置] 复制 config.example.yaml 失败，使用内置默认值", "err", err)
		return
	}
	slog.Info("[配置] 未找到 config.yaml，已从 config.example.yaml 复制生成", "path", path)
}

// DataDir 返回数据目录。
func DataDir() string {
	return filepath.Join(baseDir, "data")
}

// DBPath 返回数据库路径。
func DBPath() string {
	return filepath.Join(DataDir(), "app.db")
}

func writeConfig() {
	data, _ := yaml.Marshal(&current)
	_ = os.WriteFile(configPath, data, 0o644)
}

func Update(patch map[string]any) Settings {
	currentMu.Lock()
	defer currentMu.Unlock()
	for k, v := range patch {
		switch k {
		case "proxy":
			current.Proxy = strings.TrimSpace(fmt.Sprint(v))
		case "admin_password":
			current.AdminPassword = strings.TrimSpace(fmt.Sprint(v))
		case "status_check_interval_seconds":
			current.StatusCheckIntervalSeconds = mustAtoi(v)
		case "retry_count":
			current.RetryCount = mustAtoi(v)
		case "chat_delete":
			current.ChatDelete = mustBool(v)
		case "max_chat_history_length":
			current.MaxChatHistoryLength = mustAtoi(v)
		case "remove_invalid_account":
			current.RemoveInvalidAccount = mustBool(v)
		case "detailed_api_log":
			current.DetailedAPILog = mustBool(v)
		case "subscription_url":
			current.SubscriptionURL = strings.TrimSpace(fmt.Sprint(v))
		case "mihomo_port_start":
			current.MihomoPortStart = mustAtoi(v)
		case "mihomo_enabled":
			current.MihomoEnabled = mustBool(v)
		case "blocked_regions":
			current.BlockedRegions = strings.TrimSpace(fmt.Sprint(v))
		}
	}
	writeConfig()
	return current
}

func mustAtoi(v any) int {
	n, _ := strconv.Atoi(strings.TrimSpace(fmt.Sprint(v)))
	return n
}

func mustBool(v any) bool {
	b, _ := strconv.ParseBool(strings.TrimSpace(fmt.Sprint(v)))
	return b
}
