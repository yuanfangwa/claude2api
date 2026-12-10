package service

import (
	"log/slog"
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
	// regionProbeTimeout 单次出口实测的超时。机场节点首连偏慢（实测 1.5–4.8 秒），
	// 拥塞时更久；失败的出口当轮还会再试。
	regionProbeTimeout = 10 * time.Second
	// regionProbeWorkers 并发实测的出口数上限。
	regionProbeWorkers = 5
	// regionProbeAttempts 是同一轮检测里每个出口的最多次数。机场出口的失败有两种（8789 实测）：
	// 节点本身不可用（任何客户端都连不上），以及持续几十秒的成片抖动——抖动里连着重试
	// 也照样失败，靠的是隔几分钟的补测轮次。这里只多给一次机会，接住偶发的瞬断。
	regionProbeAttempts = 2
	// regionCheckSettleDelay 同步订阅后等 mihomo 加载节点再实测。
	regionCheckSettleDelay = 5 * time.Second
	// regionCatchUpRounds / regionCatchUpDelay 是后台检测仍有失败出口时的补测轮数与间隔：
	// 启动期账号逐个预热会挤占带宽，首轮大量超时属常态，隔几分钟再测即可补上。
	regionCatchUpRounds = 2
	regionCatchUpDelay  = 3 * time.Minute
	// regionRecheckInitialDelay 启动后首次实测的等待（给 mihomo 拉起留时间）。
	regionRecheckInitialDelay = time.Minute
	// regionRecheckPeriod 定时复测周期：机场出口会变，受限状态需要跟随。
	regionRecheckPeriod = 6 * time.Hour
	// regionFailedNameLimit 是检测日志里点名的失败组上限。
	regionFailedNameLimit = 20
	// shortCodeMaxLen 是按"整词"匹配的关键词最大长度。
	shortCodeMaxLen = 3
)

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

// RegionCheckResult 是一轮地区检测的汇总。Kept 是本轮探测失败、但此前识别过而沿用
// 上次结果的组数：机场成片抖动时失败数会偏大，界面据此说明这些组并没有丢掉结论。
type RegionCheckResult struct {
	Detected int          `json:"detected"`
	Blocked  int          `json:"blocked"`
	Failed   int          `json:"failed"`
	Kept     int          `json:"kept"`
	Skipped  int          `json:"skipped"`
	Groups   []RegionInfo `json:"groups"`
}

// CheckGroupRegions 经每个分组的代理实测出口国家码并套用限制规则。同一时刻只跑一轮，
// 已有检测在进行时返回 ok=false。首轮探测失败的出口当轮再试一次；仍失败的组保持
// 原有地区与受限状态不变，等下一轮检测（后台检测隔几分钟会自动补测）。
func CheckGroupRegions() (result RegionCheckResult, ok bool) {
	if !regionCheckMu.TryLock() {
		return RegionCheckResult{}, false
	}
	defer regionCheckMu.Unlock()

	groups := repository.ListProxyGroups()
	keywords := config.BlockedRegionList()
	result.Groups = retryFailedProbes(groups, probeGroups(groups, keywords), keywords)

	for _, info := range result.Groups {
		switch {
		case info.Reason == nodeVanishedReason:
			// 节点已移除的组无需探测，单列为跳过，不计入受限。
			result.Skipped++
		case info.Error != "":
			result.Failed++
			if info.Region != "" {
				result.Kept++
			}
		default:
			result.Detected++
			if info.Reason != "" {
				result.Blocked++
			}
		}
	}
	slog.Info("[代理分组] 出口地区检测完成", "detected", result.Detected, "blocked", result.Blocked,
		"failed", result.Failed, "kept", result.Kept, "skipped", result.Skipped, "failed_groups", failedGroupNames(result.Groups))
	return result, true
}

// retryFailedProbes 对探测失败的出口逐遍重试并写回结果，直到全部成功或达到
// regionProbeAttempts 次。它只接得住偶发的瞬断；成片抖动要靠隔几分钟的补测轮次。
func retryFailedProbes(groups []repository.ProxyGroup, infos []RegionInfo, keywords []string) []RegionInfo {
	for range regionProbeAttempts - 1 {
		failed := failedProbeIndexes(infos)
		if len(failed) == 0 {
			return infos
		}
		retry := make([]repository.ProxyGroup, len(failed))
		for i, idx := range failed {
			retry[i] = groups[idx]
		}
		for i, info := range probeGroups(retry, keywords) {
			infos[failed[i]] = info
		}
	}
	return infos
}

// probeFailed 判断一组的探测是否失败；节点已移除而跳过的不算失败。
func probeFailed(info RegionInfo) bool {
	return info.Error != "" && info.Reason != nodeVanishedReason
}

func failedProbeIndexes(infos []RegionInfo) []int {
	var failed []int
	for i, info := range infos {
		if probeFailed(info) {
			failed = append(failed, i)
		}
	}
	return failed
}

// failedGroupNames 返回探测失败组的名单（最多点名 regionFailedNameLimit 个），
// 供日志定位问题出口。只含组名，不含代理地址。
func failedGroupNames(infos []RegionInfo) string {
	var names []string
	for _, info := range infos {
		if probeFailed(info) {
			names = append(names, info.Name)
		}
	}
	if len(names) > regionFailedNameLimit {
		names = append(names[:regionFailedNameLimit], "…")
	}
	return strings.Join(names, ",")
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
