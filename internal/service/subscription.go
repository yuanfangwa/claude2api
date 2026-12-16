package service

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"claude2api/internal/repository"
)

// subscriptionNameMaxRunes 限制订阅名称长度：它是托管分组名的前缀，太长会让分组名难读。
const subscriptionNameMaxRunes = 40

// subscriptionNameSep 是托管分组名里订阅名与节点名之间的分隔符。
const subscriptionNameSep = " · "

var (
	ErrSubscriptionNotFound    = errors.New("订阅不存在")
	ErrSubscriptionNameTaken   = errors.New("已有同名订阅，请换一个名称")
	ErrSubscriptionNameTooLong = fmt.Errorf("订阅名称最多 %d 个字符", subscriptionNameMaxRunes)
	// ErrSubscriptionURLInvalid 不带原始地址：订阅链接里有机场的鉴权 token。
	ErrSubscriptionURLInvalid = errors.New("订阅地址无效：需为 http:// 或 https:// 开头的完整链接")
)

// SubscriptionView 是订阅的对外视图：地址脱敏，不含 token。
type SubscriptionView struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	URLMasked string `json:"url_masked"`
	Nodes     int    `json:"nodes"`
	SyncedAt  string `json:"synced_at"`
	CreatedAt string `json:"created_at"`
}

func subscriptionView(s repository.Subscription) SubscriptionView {
	return SubscriptionView{
		ID:        s.ID,
		Name:      s.Name,
		URLMasked: MaskSubscriptionURL(s.URL),
		Nodes:     s.Nodes,
		SyncedAt:  s.SyncedAt,
		CreatedAt: s.CreatedAt,
	}
}

// ListSubscriptionViews 返回全部订阅的脱敏视图（按添加顺序）。
func ListSubscriptionViews() []SubscriptionView {
	subs := repository.ListSubscriptions()
	out := make([]SubscriptionView, 0, len(subs))
	for _, s := range subs {
		out = append(out, subscriptionView(s))
	}
	return out
}

// CreateSubscription 新增一个订阅。名称可为空；非空时必须唯一（它是分组名的前缀）。
func CreateSubscription(name, rawURL string) (SubscriptionView, error) {
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > subscriptionNameMaxRunes {
		return SubscriptionView{}, ErrSubscriptionNameTooLong
	}
	rawURL = strings.TrimSpace(rawURL)
	if err := validateSubscriptionURL(rawURL); err != nil {
		return SubscriptionView{}, err
	}
	if err := checkSubscriptionNameFree(name); err != nil {
		return SubscriptionView{}, err
	}
	sub := repository.Subscription{Name: name, URL: rawURL}
	if err := repository.InsertSubscription(&sub); err != nil {
		return SubscriptionView{}, fmt.Errorf("保存订阅失败: %w", err)
	}
	slog.Info("[订阅] 已添加订阅", "id", sub.ID, "named", name != "")
	return subscriptionView(sub), nil
}

// UpdateSubscription 修改订阅的名称与地址，并让它名下自动命名的托管分组跟着改名。
// 地址沿用配置接口的脱敏语义：回传空串或脱敏串 = 不修改，只有明文新地址才生效。
// 换了地址就从头开始——旧地址的缓存与拉取统计一并清掉，不把上一个机场的节点带过来。
func UpdateSubscription(id int64, name, rawURL string) (SubscriptionView, error) {
	old, ok := repository.SubscriptionByID(id)
	if !ok {
		return SubscriptionView{}, ErrSubscriptionNotFound
	}
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > subscriptionNameMaxRunes {
		return SubscriptionView{}, ErrSubscriptionNameTooLong
	}
	rawURL = strings.TrimSpace(rawURL)
	// 地址没变有三种回传：空串、脱敏串、原地址原样重填。只有明文的新地址才算改动——
	// 误判成改动会白白清掉缓存，下一次拉取失败就没有可沿用的节点了。
	addressChanged := rawURL != "" && rawURL != MaskSubscriptionURL(old.URL) && rawURL != old.URL
	if !addressChanged {
		rawURL = old.URL
	} else if err := validateSubscriptionURL(rawURL); err != nil {
		return SubscriptionView{}, err
	}
	if name != old.Name {
		if err := checkSubscriptionNameFree(name); err != nil {
			return SubscriptionView{}, err
		}
	}
	if !repository.UpdateSubscription(id, func(x *repository.Subscription) {
		x.Name, x.URL = name, rawURL
		if addressChanged {
			x.Nodes, x.SyncedAt = 0, ""
		}
	}) {
		return SubscriptionView{}, ErrSubscriptionNotFound
	}
	if addressChanged {
		removeSubscriptionCache(id)
	}
	if name != old.Name {
		if renamed := renameManagedGroups(id, old.Name, name); renamed > 0 {
			slog.Info("[订阅] 托管分组随订阅改名", "id", id, "groups", renamed)
		}
	}
	updated, _ := repository.SubscriptionByID(id)
	return subscriptionView(updated), nil
}

// DeleteSubscription 删除订阅。默认（deleteGroups=false）名下托管分组保留并标记
// 「节点已从订阅移除」（账号绑定不丢），返回被标记的分组数；deleteGroups=true 时
// 连带删除名下托管分组——组内账号解绑回全局代理，返回删除的分组数与受影响账号数。
func DeleteSubscription(id int64, deleteGroups bool) (marked, deletedGroups, accountsReset int, err error) {
	if _, ok := repository.SubscriptionByID(id); !ok {
		return 0, 0, 0, ErrSubscriptionNotFound
	}
	var affected []string
	if deleteGroups {
		for _, g := range repository.ListProxyGroups() {
			if !IsManagedGroup(g.Note) || g.SubscriptionID != id {
				continue
			}
			affected = append(affected, repository.AccountsInGroup(g.ID)...)
			if err := repository.DeleteProxyGroup(g.ID); err != nil {
				return 0, 0, 0, fmt.Errorf("删除托管分组失败: %w", err)
			}
			deletedGroups++
		}
	}
	if err := repository.DeleteSubscription(id); err != nil {
		return 0, 0, 0, fmt.Errorf("删除订阅失败: %w", err)
	}
	removeSubscriptionCache(id)
	if !deleteGroups {
		marked = markManagedGroupsVanished(id)
	}
	InvalidateAccountClients(affected)
	accountsReset = len(affected)
	slog.Info("[订阅] 已删除订阅", "id", id, "groups_marked", marked, "groups_deleted", deletedGroups, "accounts_reset", accountsReset)
	return marked, deletedGroups, accountsReset, nil
}

func validateSubscriptionURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || strings.ContainsAny(raw, " \t\r\n") {
		return ErrSubscriptionURLInvalid
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return ErrSubscriptionURLInvalid
	}
	return nil
}

func checkSubscriptionNameFree(name string) error {
	if name == "" {
		return nil
	}
	if _, taken := repository.SubscriptionByName(name); taken {
		return ErrSubscriptionNameTaken
	}
	return nil
}

// groupBaseName 是托管分组的自动命名：订阅有名字 → 「订阅名 · 节点名」；
// 没有名字 → 纯节点名（与其他分组重名的后缀由调用方补）。
func groupBaseName(subscriptionName, node string) string {
	if subscriptionName == "" {
		return node
	}
	return subscriptionName + subscriptionNameSep + node
}

// managedNodeName 取托管分组备注里的节点名。
func managedNodeName(g repository.ProxyGroup) string {
	return strings.TrimPrefix(g.Note, MihomoNotePrefix)
}

// renameManagedGroups 在订阅改名后更新它名下托管分组的名字。只动"名字仍是自动名"的
// 分组（被用户手改过的保持不动），返回改名的分组数。
func renameManagedGroups(subscriptionID int64, oldName, newName string) int {
	var targets []repository.ProxyGroup
	taken := map[string]bool{}
	for _, g := range repository.ListProxyGroups() {
		if IsManagedGroup(g.Note) && g.SubscriptionID == subscriptionID {
			targets = append(targets, g)
		} else {
			taken[g.Name] = true
		}
	}
	// 不跟着改名的托管组——改名后名字正好不变的、被用户手改过的——现在的名字都算已占用，
	// 免得被同批改名的分组抢走。
	for _, g := range targets {
		keepsName := g.Name == groupBaseName(newName, managedNodeName(g)) ||
			!isAutoName(g.Name, groupBaseName(oldName, managedNodeName(g)))
		if keepsName {
			taken[g.Name] = true
		}
	}
	renamed := 0
	for _, g := range targets {
		if !isAutoName(g.Name, groupBaseName(oldName, managedNodeName(g))) {
			continue
		}
		want := uniqueName(groupBaseName(newName, managedNodeName(g)), func(candidate string) bool { return taken[candidate] })
		taken[want] = true
		if want == g.Name {
			continue
		}
		if !repository.UpdateProxyGroup(g.ID, func(x *repository.ProxyGroup) { x.Name = want }) {
			slog.Warn("[订阅] 托管分组改名失败", "group_id", g.ID)
			continue
		}
		renamed++
	}
	return renamed
}

// isAutoName 判断分组名是否是同步按 base 自动生成的：base 本身，或重名时加了「 (n)」后缀。
func isAutoName(name, base string) bool {
	if name == base {
		return true
	}
	rest, ok := strings.CutPrefix(name, base+" (")
	if !ok {
		return false
	}
	n, err := strconv.Atoi(strings.TrimSuffix(rest, ")"))
	return err == nil && n >= 2
}

// markManagedGroupsVanished 把订阅名下的托管分组标记为「节点已从订阅移除」，返回标记的分组数。
func markManagedGroupsVanished(subscriptionID int64) int {
	marked := 0
	for _, g := range repository.ListProxyGroups() {
		if !IsManagedGroup(g.Note) || g.SubscriptionID != subscriptionID || g.BlockedReason == nodeVanishedReason {
			continue
		}
		if !repository.UpdateProxyGroup(g.ID, func(x *repository.ProxyGroup) { x.BlockedReason = nodeVanishedReason }) {
			slog.Warn("[订阅] 标记分组受限失败", "group_id", g.ID)
			continue
		}
		marked++
	}
	return marked
}
