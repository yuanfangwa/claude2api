package service

import (
	"fmt"
	"strconv"

	"claude2api/internal/repository"
)

// SubscriptionSource 是一个订阅在一次同步里并入的节点。
type SubscriptionSource struct {
	Sub   repository.Subscription
	Nodes []ClashNode
}

// nodeIdentity 是托管分组的身份：订阅 + 节点在订阅内的原始名。
// 只用节点名不够——两个机场都有「香港 01」时，后到的节点会顶替先前的分组，
// 组内账号被静默换到另一个出口。
type nodeIdentity struct {
	subscriptionID int64
	node           string
}

func (n MihomoNode) identity() nodeIdentity {
	return nodeIdentity{subscriptionID: n.SubID, node: n.Node}
}

// PlanMergedNodes 把多个订阅的节点合并成一份 mihomo 节点表：按订阅（添加顺序）、
// 节点在订阅内的顺序排列并依次分配端口。配置内的节点名跨订阅去重；节点在订阅内的
// 原始名保留在 Node 上——那才是托管分组的身份，加过后缀的名字只用于 mihomo 配置。
func PlanMergedNodes(sources []SubscriptionSource, portStart int, blockedKeywords []string) []MihomoNode {
	total := 0
	for _, source := range sources {
		total += len(source.Nodes)
	}
	planned := make([]MihomoNode, 0, total)
	taken := map[string]bool{}
	for _, source := range sources {
		for _, node := range source.Nodes {
			name := uniqueName(node.Name, func(candidate string) bool { return taken[candidate] })
			taken[name] = true
			planned = append(planned, MihomoNode{
				SubID:   source.Sub.ID,
				SubName: source.Sub.Name,
				Node:    node.Name,
				Name:    name,
				Port:    portStart + len(planned),
				Blocked: MatchRegionKeyword(node.Name, blockedKeywords),
				Def:     node.Def,
			})
		}
	}
	return planned
}

// SyncMihomoGroups 把节点同步为出口分组（幂等）。节点的端口分配与名称初筛结果
// 由 PlanMihomoNodes / PlanMergedNodes 给出。同步只维护受限状态，不动用户的启用开关
// 与分组名：
//   - 新节点建组；名称命中禁用地区且尚未实测的，建组即标记受限（可见，等实测纠正）；
//   - 节点消失的组标记受限（不删除，账号绑定保留），节点回归时自动解除；
//   - 实测得出的受限只能由实测解除，同步不触碰。
//
// "节点消失"以传入的节点为准：节点不在这份列表里，它就不会出现在刚写入的 mihomo 配置中，
// 端口不通——无论是机场下线了它、被 mihomo 剔除，还是所属订阅这次拉取失败又没有缓存
// 可以沿用。标记后组内账号不参与调度，而不是被派到一个不通的出口。
func SyncMihomoGroups(nodes []MihomoNode) (MihomoSyncStats, error) {
	stats := MihomoSyncStats{}
	adoptLegacyGroups(nodes)
	byIdentity := map[nodeIdentity]repository.ProxyGroup{}
	for _, g := range repository.ListProxyGroups() {
		if IsManagedGroup(g.Note) {
			byIdentity[nodeIdentity{subscriptionID: g.SubscriptionID, node: managedNodeName(g)}] = g
		}
	}
	live := map[nodeIdentity]bool{}
	for _, node := range nodes {
		live[node.identity()] = true
		nodeURL := "socks5://127.0.0.1:" + strconv.Itoa(node.Port)
		existing, ok := byIdentity[node.identity()]
		if !ok {
			created := repository.ProxyGroup{
				Name:           uniqueProxyGroupName(groupBaseName(node.SubName, node.Node)),
				ProxyURL:       nodeURL,
				Enabled:        true,
				Note:           MihomoNotePrefix + node.Node,
				SubscriptionID: node.SubID,
				BlockedReason:  nameBlockReason(node.Blocked, ""),
			}
			if err := repository.UpsertProxyGroup(&created); err != nil {
				return stats, fmt.Errorf("新建分组 %s 失败: %w", node.Node, err)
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
	for id, g := range byIdentity {
		if live[id] || g.BlockedReason == nodeVanishedReason {
			continue
		}
		if !repository.UpdateProxyGroup(g.ID, func(x *repository.ProxyGroup) { x.BlockedReason = nodeVanishedReason }) {
			return stats, fmt.Errorf("标记分组 %s 受限失败", g.Name)
		}
		stats.Disabled++
	}
	return stats, nil
}

// adoptLegacyGroups 认领没有订阅归属的旧托管组：旧版只有一个订阅，同步出来的分组没有归属。
// 只在"这批节点恰好只来自一个订阅"时认领——多个订阅时分不清归属，宁可不动。
func adoptLegacyGroups(nodes []MihomoNode) {
	var only int64
	for _, node := range nodes {
		if only != 0 && only != node.SubID {
			return
		}
		only = node.SubID
	}
	if only == 0 {
		return
	}
	repository.AdoptManagedGroups(only, MihomoNotePrefix)
}
