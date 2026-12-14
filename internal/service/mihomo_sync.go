package service

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"claude2api/internal/config"
	"claude2api/internal/repository"
)

var (
	ErrNoSubscriptions = errors.New("请先添加机场订阅（clash 格式）")
	ErrMihomoSyncBusy  = errors.New("同步正在进行，请稍后再试")
	// ErrMihomoApplyFailed 表示节点都拿到了、但写配置或同步分组失败——属于服务端故障。
	ErrMihomoApplyFailed = errors.New("应用同步结果失败")
	// ErrAllSubscriptionsFailed 表示没有任何订阅拿到节点，整次同步没有改动任何东西。
	ErrAllSubscriptionsFailed = errors.New("全部订阅都拉取失败，未做改动")
)

// AllSubscriptionsFailedError 是"没有任何订阅拿到节点"的失败。Outcomes 带着每个订阅各自的
// 失败原因，由界面逐条点名——只报第一个订阅的原因会掩盖其余订阅的问题。
type AllSubscriptionsFailedError struct {
	Outcomes []SubscriptionSync
}

func (e *AllSubscriptionsFailedError) Error() string {
	if len(e.Outcomes) == 0 || e.Outcomes[0].Error == "" {
		return ErrAllSubscriptionsFailed.Error()
	}
	return ErrAllSubscriptionsFailed.Error() + "：" + e.Outcomes[0].Error
}

func (e *AllSubscriptionsFailedError) Unwrap() error { return ErrAllSubscriptionsFailed }

// subscriptionFetchWorkers 限制同时拉取的订阅数。
const subscriptionFetchWorkers = 4

// utcStampLayout 是库里时间戳的统一格式（与 repository.nowUTC 一致）。
const utcStampLayout = "2006-01-02T15:04:05Z"

// SubscriptionSync 是单个订阅在一次同步里的结局。
type SubscriptionSync struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	// URLMasked 是脱敏后的订阅地址：界面不展示订阅 ID，未命名的订阅靠它在列表里对上是哪一行。
	URLMasked string `json:"url_masked,omitempty"`
	// Nodes 是并入 mihomo 配置的节点数（沿用缓存的节点也计入）。
	Nodes int `json:"nodes"`
	// Cached 为真表示本次拉取失败，用的是上次成功拉取的节点。
	Cached bool `json:"cached"`
	// Skipped 是其中因 mihomo 无法加载而被剔除的节点数。
	Skipped int `json:"skipped"`
	// Error 是本次拉取或解析失败的原因（不含订阅地址）。
	Error string `json:"error,omitempty"`
}

// MihomoSyncResult 是一次同步的结果。
type MihomoSyncResult struct {
	// Nodes 是写入 mihomo 配置的节点数。
	Nodes int `json:"nodes"`
	// Skipped 是因 mihomo 无法加载而被剔除的节点名。
	Skipped       []string           `json:"skipped"`
	Stats         MihomoSyncStats    `json:"stats"`
	Started       bool               `json:"started"`
	Warning       string             `json:"warning,omitempty"`
	Subscriptions []SubscriptionSync `json:"subscriptions"`
}

var mihomoSyncMu sync.Mutex

// SyncSubscriptions 拉取全部订阅 → 合并节点 → mihomo 校验 → 重写 mihomo 配置 → 同步分组 →
// 拉起进程。单个订阅拉取失败不拖累其他订阅：它沿用自己上次成功拉取的节点；连缓存都没有
// 的订阅本次不并入，它名下已有的分组随同步标记受限（端口已不在配置里），恢复后自动解除。
// 全部订阅都拿不到节点则整次同步不改动任何东西。
// 同一时刻只跑一次同步。
//
// 进程拉起后的出口地区检测由调用方安排（ScheduleRegionCheckAfterSync）：那是一个不受
// 调用方控制的后台 goroutine，放在这里会让测试互相串扰。
func SyncSubscriptions() (*MihomoSyncResult, error) {
	if !mihomoSyncMu.TryLock() {
		return nil, ErrMihomoSyncBusy
	}
	defer mihomoSyncMu.Unlock()

	subs := repository.ListSubscriptions()
	if len(subs) == 0 {
		return nil, ErrNoSubscriptions
	}
	fetched := fetchSubscriptions(subs)
	if !slices.ContainsFunc(fetched, func(f fetchedSubscription) bool { return len(f.nodes) > 0 }) {
		// 一个节点都没拿到：不改动配置、分组与进程，把每个订阅各自的失败原因带回界面。
		return nil, &AllSubscriptionsFailedError{Outcomes: subscriptionOutcomes(fetched, nil, nil, nil)}
	}
	recordFetchOutcomes(fetched)

	sources := make([]SubscriptionSource, 0, len(fetched))
	for _, f := range fetched {
		if len(f.nodes) > 0 {
			sources = append(sources, SubscriptionSource{Sub: f.sub, Nodes: f.nodes})
		}
	}
	// 节点名初筛 + 分组同步；真实出口地区在 mihomo 拉起后由地区检测确定。
	planned := PlanMergedNodes(sources, config.Get().MihomoPortStart, config.BlockedRegionList())
	// 应用前先让 mihomo 校验配置：加载不了的节点剔除，整份都不过则不改动现有配置与进程——
	// 一个坏节点就会让 mihomo 整个起不来，所有出口一起失效。
	kept, dropped, err := ValidateMihomoNodes(planned)
	if err != nil {
		return nil, err
	}
	if err := WriteMihomoConfig(kept); err != nil {
		return nil, fmt.Errorf("%w：%v", ErrMihomoApplyFailed, err)
	}
	stats, err := SyncMihomoGroups(kept)
	if err != nil {
		return nil, fmt.Errorf("%w：%v", ErrMihomoApplyFailed, err)
	}
	// 同步即拉起 mihomo：配置已变更，重启子进程加载新 listeners。
	// 这里不设开关——端口不监听时托管组全部不可用，开关只会留下"同步成功但不通"的陷阱。
	started, warning := false, ""
	if err := RestartMihomo(); err != nil {
		// 分组已同步，进程启动失败仅提示（账号请求会走容错语义）。
		warning = err.Error()
	} else {
		started = true
	}
	slog.Info("[mihomo] 同步完成", "subscriptions", len(fetched), "nodes", len(kept), "skipped", len(dropped),
		"created", stats.Created, "updated", stats.Updated, "disabled", stats.Disabled, "blocked", stats.Blocked,
		"started", started, "warning", warning)
	if dropped == nil {
		dropped = []string{}
	}
	return &MihomoSyncResult{
		Nodes:         len(kept),
		Skipped:       dropped,
		Stats:         stats,
		Started:       started,
		Warning:       warning,
		Subscriptions: subscriptionOutcomes(fetched, planned, kept, dropped),
	}, nil
}

// fetchedSubscription 是一个订阅的拉取结果。只做网络与缓存文件的读写，不碰数据库：
// 拉取是并发进行的，库的操作统一回到调用方所在的 goroutine。
type fetchedSubscription struct {
	sub repository.Subscription
	// nodes 是本次并入的节点：拉取成功时是刚拉到的，失败时是缓存里的；都没有时为 nil。
	nodes []ClashNode
	// raw 是本次成功拉取的原文，用来更新缓存。
	raw []byte
	// fresh 表示本次拉取并解析成功；cached 表示本次失败、沿用了缓存。
	fresh, cached bool
	// err 是本次拉取或解析失败的原因，成功时为 nil。
	err error
}

func fetchSubscriptions(subs []repository.Subscription) []fetchedSubscription {
	out := make([]fetchedSubscription, len(subs))
	sem := make(chan struct{}, subscriptionFetchWorkers)
	var wg sync.WaitGroup
	for i := range subs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			out[i] = fetchSubscription(subs[i])
		}()
	}
	wg.Wait()
	return out
}

// fetchSubscription 拉取并解析一个订阅；失败时回落到它上次成功拉取的缓存。
// "失败"包括解析不出任何节点（内容为空、或不是带 proxies 的配置）——ParseClashSubscription
// 对此报错，于是这里同样沿用缓存，并把原因带进结局，而不是让它名下的分组无声地失效。
// 订阅链接带 token：这里的错误全部来自 FetchSubscription / ParseClashSubscription，不回显地址。
func fetchSubscription(sub repository.Subscription) fetchedSubscription {
	data, err := FetchSubscription(sub.URL)
	if err == nil {
		var nodes []ClashNode
		if nodes, err = ParseClashSubscription(data); err == nil {
			return fetchedSubscription{sub: sub, nodes: nodes, raw: data, fresh: true}
		}
	}
	failed := fetchedSubscription{sub: sub, err: err}
	cached, ok := readSubscriptionCache(sub.ID)
	if !ok {
		return failed
	}
	nodes, cacheErr := ParseClashSubscription(cached)
	if cacheErr != nil {
		slog.Warn("[订阅] 缓存无法解析，本次不并入", "id", sub.ID, "err", cacheErr)
		return failed
	}
	failed.nodes, failed.cached = nodes, true
	return failed
}

// recordFetchOutcomes 把拉取结果落库：成功的更新缓存与统计，失败的记日志。
// 缓存写失败不影响本次同步，只是下次失败时没有可沿用的节点。
func recordFetchOutcomes(fetched []fetchedSubscription) {
	for _, f := range fetched {
		if !f.fresh {
			slog.Warn("[订阅] 拉取失败", "id", f.sub.ID, "cached", f.cached, "err", f.err)
			continue
		}
		if err := writeSubscriptionCache(f.sub.ID, f.raw); err != nil {
			slog.Warn("[订阅] 缓存写入失败", "id", f.sub.ID, "err", err)
		}
		syncedAt := time.Now().UTC().Format(utcStampLayout)
		if !repository.UpdateSubscription(f.sub.ID, func(x *repository.Subscription) {
			x.Nodes, x.SyncedAt = len(f.nodes), syncedAt
		}) {
			slog.Warn("[订阅] 更新拉取统计失败", "id", f.sub.ID)
		}
	}
}

// subscriptionOutcomes 汇总每个订阅的结局：剔除数记在坏节点所属的订阅上。
func subscriptionOutcomes(fetched []fetchedSubscription, planned, kept []MihomoNode, dropped []string) []SubscriptionSync {
	owner := map[string]int64{}
	for _, node := range planned {
		owner[node.Name] = node.SubID
	}
	counts := map[int64][2]int{}
	for _, node := range kept {
		c := counts[node.SubID]
		c[0]++
		counts[node.SubID] = c
	}
	for _, name := range dropped {
		c := counts[owner[name]]
		c[1]++
		counts[owner[name]] = c
	}
	out := make([]SubscriptionSync, 0, len(fetched))
	for _, f := range fetched {
		outcome := SubscriptionSync{
			ID:        f.sub.ID,
			Name:      f.sub.Name,
			URLMasked: MaskSubscriptionURL(f.sub.URL),
			Cached:    f.cached,
		}
		outcome.Nodes, outcome.Skipped = counts[f.sub.ID][0], counts[f.sub.ID][1]
		if f.err != nil {
			outcome.Error = f.err.Error()
		}
		out = append(out, outcome)
	}
	return out
}
