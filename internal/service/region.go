package service

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"claude2api/internal/config"
	"claude2api/internal/repository"
)

// 受限原因。BlockedReason 非空即表示组被系统限制（组内账号不参与调度、刷新与均分），
// 前缀用于区分限制由谁负责解除：名称初筛可被同步或实测解除，实测受限只能由实测解除。
const (
	nameBlockedPrefix   = "名称命中禁用地区："
	regionBlockedPrefix = "出口地区受限："
	nodeVanishedReason  = "节点已从订阅移除"
)

const (
	// regionProbeTimeout 单个出口的实测超时。
	regionProbeTimeout = 8 * time.Second
	// regionProbeWorkers 并发实测的出口数上限。
	regionProbeWorkers = 5
	// regionCheckSettleDelay 同步订阅后等 mihomo 加载节点再实测。
	regionCheckSettleDelay = 5 * time.Second
	// regionRecheckInitialDelay 启动后首次实测的等待（给 mihomo 拉起留时间）。
	regionRecheckInitialDelay = time.Minute
	// regionRecheckPeriod 定时复测周期：机场出口会变，受限状态需要跟随。
	regionRecheckPeriod = 6 * time.Hour
	// regionTraceBodyLimit 探测响应的读取上限。
	regionTraceBodyLimit = 64 << 10
	// shortCodeMaxLen 是按"整词"匹配的关键词最大长度。
	shortCodeMaxLen = 3
)

// regionTraceURL 是经出口访问并返回 loc=<国家码> 的探测端点；测试可替换。
var regionTraceURL = "https://www.cloudflare.com/cdn-cgi/trace"

// fetchExitRegion 经指定代理探测出口国家码；测试可替换。
var fetchExitRegion = probeExitRegion

var regionCheckMu sync.Mutex

// MatchRegionKeyword 返回 text 命中的第一个禁用地区关键词，未命中返回空串。
// 3 位以内的纯字母代码（HK/TW/CN）只在独立成词时命中——含国旗 emoji 解析出的代码，
// 避免 "Singapore" 被 "IN" 这类子串误伤；其余关键词按子串匹配。均忽略大小写。
func MatchRegionKeyword(text string, keywords []string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	tokens := nameTokens(text)
	lower := strings.ToLower(text)
	for _, keyword := range keywords {
		keyword = strings.TrimSpace(keyword)
		if keyword == "" {
			continue
		}
		if isShortCode(keyword) {
			if slices.Contains(tokens, strings.ToLower(keyword)) {
				return keyword
			}
			continue
		}
		if strings.Contains(lower, strings.ToLower(keyword)) {
			return keyword
		}
	}
	return ""
}

// RegionRestriction 判断实测出口是否受限，返回受限原因（空串表示放行）：
// 不在 Anthropic 官方支持名单内一律受限；在名单内但命中额外禁用地区也受限。
// 额外禁用地区按国家码或中文名精确匹配（不做子串），避免"印度"误伤"印度尼西亚"。
func RegionRestriction(code string, keywords []string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	display := RegionDisplayName(code)
	if code == "" {
		display = "未知地区"
	}
	if !supportedRegions[code] {
		return regionBlockedPrefix + display + "（Anthropic 官方支持名单外）"
	}
	for _, keyword := range keywords {
		keyword = strings.TrimSpace(keyword)
		if keyword != "" && (strings.EqualFold(keyword, code) || keyword == display) {
			return regionBlockedPrefix + display + "（命中禁用地区：" + keyword + "）"
		}
	}
	return ""
}

// RegionDisplayName 返回国家码的中文显示名，未知代码原样大写返回。
func RegionDisplayName(code string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	if name, ok := regionNames[code]; ok {
		return name
	}
	return code
}

// isShortCode 判断关键词是否为 3 位以内的纯字母代码。
func isShortCode(keyword string) bool {
	if len(keyword) == 0 || len(keyword) > shortCodeMaxLen {
		return false
	}
	for i := 0; i < len(keyword); i++ {
		if !isASCIILetter(keyword[i]) {
			return false
		}
	}
	return true
}

func isASCIILetter(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// regionalIndicatorA 是国旗 emoji 首个区域指示符（U+1F1E6，对应字母 A）。
const regionalIndicatorA = 0x1F1E6

// flagLetter 把区域指示符转成对应的小写字母。
func flagLetter(r rune) byte {
	return byte('a' + r - regionalIndicatorA)
}

// nameTokens 把名称切成小写整词：连续的 ASCII 字母数字为一词，其余字符（含中文、标点）
// 都是边界；国旗 emoji（两个区域指示符）解析成两位国家码也算一词。
func nameTokens(s string) []string {
	tokens := make([]string, 0, 8)
	var current strings.Builder
	pendingFlag := rune(0)
	flushWord := func() {
		if current.Len() > 0 {
			tokens = append(tokens, current.String())
			current.Reset()
		}
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9':
			if r >= 'A' && r <= 'Z' {
				r += 'a' - 'A'
			}
			current.WriteRune(r)
			pendingFlag = 0
		case r >= regionalIndicatorA && r <= regionalIndicatorA+25:
			flushWord()
			if pendingFlag != 0 {
				// 国旗由两个区域指示符组成，每个相对 U+1F1E6 的偏移即字母序号。
				tokens = append(tokens, string([]byte{flagLetter(pendingFlag), flagLetter(r)}))
				pendingFlag = 0
			} else {
				pendingFlag = r
			}
		default:
			flushWord()
			pendingFlag = 0
		}
	}
	flushWord()
	return tokens
}

// MihomoNode 是订阅节点及其端口分配。Blocked 非空表示节点名命中禁用地区（值为命中关键词）；
// Def 是节点的原始定义，仅用于生成 mihomo 配置，不经接口输出（含节点凭证）。
type MihomoNode struct {
	Name    string         `json:"name"`
	Port    int            `json:"port"`
	Blocked string         `json:"blocked,omitempty"`
	Def     map[string]any `json:"-"`
}

// PlanMihomoNodes 按订阅顺序分配端口（第 i 个节点用 portStart+i），并做节点名初筛。
// 端口按原始下标分配：受限节点不会让其后节点的端口位移。
func PlanMihomoNodes(nodes []ClashNode, portStart int, blockedKeywords []string) []MihomoNode {
	planned := make([]MihomoNode, 0, len(nodes))
	for i, node := range nodes {
		planned = append(planned, MihomoNode{
			Name:    node.Name,
			Port:    portStart + i,
			Blocked: MatchRegionKeyword(node.Name, blockedKeywords),
			Def:     node.Def,
		})
	}
	return planned
}

// RegionInfo 是单个分组的地区检测结果。
type RegionInfo struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Region string `json:"region"`
	Reason string `json:"reason,omitempty"`
	Error  string `json:"error,omitempty"`
}

// RegionCheckResult 是一轮地区检测的汇总。
type RegionCheckResult struct {
	Detected int          `json:"detected"`
	Blocked  int          `json:"blocked"`
	Failed   int          `json:"failed"`
	Skipped  int          `json:"skipped"`
	Groups   []RegionInfo `json:"groups"`
}

// CheckGroupRegions 经每个分组的代理实测出口国家码并套用限制规则。同一时刻只跑一轮，
// 已有检测在进行时返回 ok=false。探测失败的组保持原有地区与受限状态不变。
func CheckGroupRegions() (result RegionCheckResult, ok bool) {
	if !regionCheckMu.TryLock() {
		return RegionCheckResult{}, false
	}
	defer regionCheckMu.Unlock()

	groups := repository.ListProxyGroups()
	keywords := config.BlockedRegionList()
	result = RegionCheckResult{Groups: make([]RegionInfo, len(groups))}
	var wg sync.WaitGroup
	sem := make(chan struct{}, regionProbeWorkers)
	for i, g := range groups {
		wg.Add(1)
		go func(i int, g repository.ProxyGroup) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			result.Groups[i] = checkGroupRegion(g, keywords)
		}(i, g)
	}
	wg.Wait()

	for _, info := range result.Groups {
		switch {
		case info.Reason == nodeVanishedReason:
			// 节点已移除的组无需探测，单列为跳过，不计入受限。
			result.Skipped++
		case info.Error != "":
			result.Failed++
		default:
			result.Detected++
			if info.Reason != "" {
				result.Blocked++
			}
		}
	}
	slog.Info("[代理分组] 出口地区检测完成", "detected", result.Detected, "blocked", result.Blocked, "failed", result.Failed, "skipped", result.Skipped)
	return result, true
}

func checkGroupRegion(g repository.ProxyGroup, keywords []string) RegionInfo {
	info := RegionInfo{ID: g.ID, Name: g.Name, Region: g.Region, Reason: g.BlockedReason}
	if g.BlockedReason == nodeVanishedReason {
		info.Error = "节点已从订阅移除，已跳过"
		return info
	}
	code, err := fetchExitRegion(g.ProxyURL)
	if err != nil {
		info.Error = err.Error()
		return info
	}
	info.Region = code
	info.Reason = RegionRestriction(code, keywords)
	if g.Region == code && g.BlockedReason == info.Reason {
		return info
	}
	if !repository.UpdateProxyGroup(g.ID, func(x *repository.ProxyGroup) {
		x.Region = code
		x.BlockedReason = info.Reason
	}) {
		info.Error = "地区结果写入失败"
		return info
	}
	if g.BlockedReason == "" && info.Reason != "" {
		slog.Warn("[代理分组] 出口地区受限，组内账号不再参与调度", "group", g.Name, "region", code, "reason", info.Reason)
	}
	return info
}

// ScheduleRegionCheck 在延迟后后台跑一轮地区检测（已有检测在进行则跳过）。
func ScheduleRegionCheck(delay time.Duration) {
	go func() {
		time.Sleep(delay)
		if len(repository.ListProxyGroups()) > 0 {
			CheckGroupRegions()
		}
	}()
}

// ScheduleRegionCheckAfterSync 在同步订阅、mihomo 拉起后延迟实测一轮。
func ScheduleRegionCheckAfterSync() {
	ScheduleRegionCheck(regionCheckSettleDelay)
}

// StartRegionCheckLoop 启动定时地区复测；没有分组时不产生任何探测。
func StartRegionCheckLoop() {
	go func() {
		time.Sleep(regionRecheckInitialDelay)
		for {
			if len(repository.ListProxyGroups()) > 0 {
				CheckGroupRegions()
			}
			time.Sleep(regionRecheckPeriod)
		}
	}()
}

// probeExitRegion 经指定代理访问探测端点，解析 loc=<国家码>。
// 错误信息不回显底层错误：其中可能带出代理地址与凭证。
func probeExitRegion(proxyURL string) (string, error) {
	// {sid} 占位符在没有账号上下文时用固定值占位，仅用于探测。
	u, err := url.Parse(strings.ReplaceAll(strings.TrimSpace(proxyURL), "{sid}", "region-check"))
	if err != nil || u.Host == "" {
		return "", errors.New("代理地址无效")
	}
	switch u.Scheme {
	case "http", "https", "socks5":
	case "socks5h":
		u.Scheme = "socks5"
	default:
		return "", errors.New("该代理协议暂不支持地区检测")
	}
	transport := &http.Transport{Proxy: http.ProxyURL(u)}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: regionProbeTimeout}
	resp, err := client.Get(regionTraceURL)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return "", errors.New("出口超时")
		}
		return "", errors.New("出口不可达")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", errors.New("探测端点返回异常")
	}
	scanner := bufio.NewScanner(io.LimitReader(resp.Body, regionTraceBodyLimit))
	for scanner.Scan() {
		code, found := strings.CutPrefix(scanner.Text(), "loc=")
		if !found {
			continue
		}
		code = strings.ToUpper(strings.TrimSpace(code))
		if len(code) == 2 && isASCIILetter(code[0]) && isASCIILetter(code[1]) {
			return code, nil
		}
		break
	}
	return "", errors.New("未能识别出口地区")
}
