package service

import (
	"log/slog"
	"sort"

	"claude2api/internal/repository"
)

// 一键均分：先算预案（纯函数，界面先看后做），确认后按同一算法执行。
//
// 分配算法是"最少的组优先"：每次把账号放进当前总数最小（平局取 ID 小）的参与组，
// 直到上限。旧实现按组 ID 轮询，已有账号的组会先被填满，出现 4/1/1 这类悬殊分布，
// 与"均分"之名不符。
//
// 两种模式：
//   - fill（只填未分组）：只分配 ProxyGroupID 为 0 的账号，已绑定账号一律不动；
//   - rebalance（全部重新均衡）：所有账号按最少优先重排——非参与组（停用/受限/被排除）
//     会被清空，容量不足的账号回到全局代理。移动已绑定账号会触发客户端重建。
//
// 参与组 = 启用且未受限且未被排除；账号按 email 排序处理，同一状态重复计算得到同一预案。

// DistributeGroupPlan 是单个分组在预案中的变化。
type DistributeGroupPlan struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Region      string `json:"region"`
	RegionLabel string `json:"region_label"`
	// Existing 是当前组内账号数（rebalance 模式下参与组的现有账号也会参与重排）。
	Existing int `json:"existing"`
	// Incoming 是本次将分入该组的账号 email（按分配顺序）。
	Incoming []string `json:"incoming,omitempty"`
	// After 是执行后的组内账号数。
	After int `json:"after"`
}

// DistributePlan 是一轮均分的完整预案。
type DistributePlan struct {
	Mode string `json:"mode"` // fill | rebalance
	// Groups 是参与分组的预案（含无变动的组）。
	Groups []DistributeGroupPlan `json:"groups"`
	// Cleared 是 rebalance 模式下将被清空的非参与组（停用/受限/被排除且仍有账号）。
	Cleared []DistributeGroupPlan `json:"cleared,omitempty"`
	// Leftover 是执行后将处于全局代理的账号（容量不足，或 fill 模式下本就未分组且放不下）。
	Leftover []string `json:"leftover"`
}

type distributeParams struct {
	maxPerGroup int
	rebalance   bool
	exclude     map[int64]bool
}

func parseDistributeParams(maxPerGroup int, rebalance bool, exclude []int64) distributeParams {
	ex := make(map[int64]bool, len(exclude))
	for _, id := range exclude {
		ex[id] = true
	}
	return distributeParams{maxPerGroup: maxPerGroup, rebalance: rebalance, exclude: ex}
}

// PreviewDistribute 计算均分预案，无任何副作用。
func PreviewDistribute(maxPerGroup int, rebalance bool, exclude []int64) DistributePlan {
	p := parseDistributeParams(maxPerGroup, rebalance, exclude)
	counts := repository.CountAccountsByGroup()

	participating := make([]repository.ProxyGroup, 0, 8)
	for _, g := range repository.ListProxyGroups() {
		if g.Enabled && g.BlockedReason == "" && !p.exclude[g.ID] {
			participating = append(participating, g)
		}
	}

	plan := DistributePlan{Mode: "fill", Leftover: []string{}}
	if p.rebalance {
		plan.Mode = "rebalance"
	}
	plan.Groups = make([]DistributeGroupPlan, 0, len(participating))
	// totals 是分配过程中的组内账号数：fill 从现有数起算，rebalance 先全部掏空再分。
	totals := make(map[int64]int, len(participating))
	for _, g := range participating {
		existing := counts[g.ID]
		start := existing
		if p.rebalance {
			start = 0
		}
		totals[g.ID] = start
		plan.Groups = append(plan.Groups, DistributeGroupPlan{
			ID: g.ID, Name: g.Name,
			Region: g.Region, RegionLabel: RegionDisplayName(g.Region),
			Existing: existing, After: start,
		})
	}

	accounts := repository.LoadAccounts()
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].Email < accounts[j].Email })
	for i := range accounts {
		acct := &accounts[i]
		if !p.rebalance && acct.ProxyGroupID != 0 {
			continue
		}
		target := -1
		for j, g := range participating {
			if totals[g.ID] >= p.maxPerGroup {
				continue
			}
			if target < 0 || totals[g.ID] < totals[participating[target].ID] {
				target = j
			}
		}
		if target < 0 {
			plan.Leftover = append(plan.Leftover, acct.Email)
			continue
		}
		id := participating[target].ID
		totals[id]++
		plan.Groups[target].Incoming = append(plan.Groups[target].Incoming, acct.Email)
		plan.Groups[target].After = totals[id]
	}

	if p.rebalance {
		for _, g := range repository.ListProxyGroups() {
			if (g.Enabled && g.BlockedReason == "" && !p.exclude[g.ID]) || counts[g.ID] == 0 {
				continue
			}
			plan.Cleared = append(plan.Cleared, DistributeGroupPlan{
				ID: g.ID, Name: g.Name,
				Region: g.Region, RegionLabel: RegionDisplayName(g.Region),
				Existing: counts[g.ID], After: 0,
			})
		}
	}
	return plan
}

// ApplyDistribute 按当前状态计算预案并执行：改写账号绑定、失效被移动账号的客户端，
// 返回实际执行的预案（与 PreviewDistribute 在同一状态下结果一致）。
func ApplyDistribute(maxPerGroup int, rebalance bool, exclude []int64) DistributePlan {
	plan := PreviewDistribute(maxPerGroup, rebalance, exclude)
	changed := make([]string, 0, 16)
	for _, gp := range plan.Groups {
		for _, email := range gp.Incoming {
			if repository.UpdateAccount(email, func(a *repository.Account) { a.ProxyGroupID = gp.ID }) {
				changed = append(changed, email)
			}
		}
	}
	for _, email := range plan.Leftover {
		moved := false
		if repository.UpdateAccount(email, func(a *repository.Account) {
			moved = a.ProxyGroupID != 0
			a.ProxyGroupID = 0
		}) {
			if moved {
				changed = append(changed, email)
			}
		}
	}
	InvalidateAccountClients(changed)
	slog.Info("[代理分组] 均分已执行", "mode", plan.Mode, "groups", len(plan.Groups),
		"moved", len(changed), "leftover", len(plan.Leftover))
	return plan
}
