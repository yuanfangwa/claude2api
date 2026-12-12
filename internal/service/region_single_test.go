package service

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"claude2api/internal/repository"
)

// TestCheckSingleGroupRegion 覆盖分组单独检测：只探测目标组、结果写回该组，
// 返回里带连通性与耗时供界面即时反馈。
func TestCheckSingleGroupRegion(t *testing.T) {
	setupSyncTest(t)
	origFetch := fetchExitRegion
	t.Cleanup(func() { fetchExitRegion = origFetch })

	make := func(name, url string) repository.ProxyGroup {
		g := repository.ProxyGroup{Name: name, ProxyURL: url, Enabled: true}
		if err := repository.UpsertProxyGroup(&g); err != nil {
			t.Fatal(err)
		}
		return g
	}
	target := make("甲", "socks5://127.0.0.1:1")
	other := make("乙", "socks5://127.0.0.1:2")

	var calls int32
	fetchExitRegion = func(proxyURL string) (string, int64, error) {
		atomic.AddInt32(&calls, 1)
		if proxyURL == "socks5://127.0.0.1:1" {
			return "JP", 850, nil
		}
		return "", 0, errors.New("出口超时")
	}

	info, err := CheckSingleGroupRegion(target.ID)
	if err != nil {
		t.Fatalf("单组检测应执行: %v", err)
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("单组检测只应探测目标组一次，实际 %d 次", n)
	}
	if info.ID != target.ID || info.Region != "JP" || info.Error != "" {
		t.Fatalf("检测结果异常: %+v", info)
	}
	if !info.OK || info.LatencyMs != 850 || info.ProbeAt == "" {
		t.Fatalf("连通性结果应随成功探测返回: %+v", info)
	}
	if info.RegionLabel != "日本" {
		t.Fatalf("应带出出口地区显示名供提示文案使用: %+v", info)
	}

	// 结果写回分组：地区、连通性、最后连通时间。
	got, _ := repository.ProxyGroupByID(target.ID)
	if got.Region != "JP" || !got.ProbeOK || got.ProbeLatencyMs != 850 || got.ProbeAt == "" {
		t.Fatalf("连通性应写入分组: %+v", got)
	}
	// 其他组不受影响。
	untouched, _ := repository.ProxyGroupByID(other.ID)
	if untouched.Region != "" || untouched.ProbeOK {
		t.Fatalf("单组检测不应改动其他分组: %+v", untouched)
	}
}

// TestCheckSingleGroupRegionFailure 覆盖探测失败：报告不通与原因，
// 连通性回到未知，但保留上次的地区结论（一次失败不抹掉已有判断）。
func TestCheckSingleGroupRegionFailure(t *testing.T) {
	setupSyncTest(t)
	origFetch := fetchExitRegion
	t.Cleanup(func() { fetchExitRegion = origFetch })

	g := repository.ProxyGroup{Name: "甲", ProxyURL: "socks5://127.0.0.1:1", Enabled: true}
	if err := repository.UpsertProxyGroup(&g); err != nil {
		t.Fatal(err)
	}
	repository.UpdateProxyGroup(g.ID, func(x *repository.ProxyGroup) {
		x.Region, x.ProbeOK, x.ProbeLatencyMs, x.ProbeAt = "JP", true, 700, "2026-12-12T00:00:00Z"
	})
	fetchExitRegion = func(string) (string, int64, error) { return "", 0, errors.New("出口超时") }

	info, err := CheckSingleGroupRegion(g.ID)
	if err != nil {
		t.Fatalf("单组检测应执行: %v", err)
	}
	if info.OK || info.Error == "" {
		t.Fatalf("探测失败应报告不通与原因: %+v", info)
	}
	// 失败后：连通性置为未知（不再声称通），耗时与最后连通时间清零，地区保留。
	got, _ := repository.ProxyGroupByID(g.ID)
	if got.ProbeOK || got.ProbeLatencyMs != 0 || got.ProbeAt != "" {
		t.Fatalf("失败后连通性应回到未知: %+v", got)
	}
	if got.Region != "JP" {
		t.Fatalf("一次失败不应抹掉已有地区结论: %+v", got)
	}
}

// TestCheckSingleGroupRegionBusy 覆盖与全量检测互斥：已有检测在跑时让位。
func TestCheckSingleGroupRegionBusy(t *testing.T) {
	setupSyncTest(t)
	g := repository.ProxyGroup{Name: "甲", ProxyURL: "socks5://127.0.0.1:1", Enabled: true}
	if err := repository.UpsertProxyGroup(&g); err != nil {
		t.Fatal(err)
	}
	regionCheckMu.Lock()
	defer regionCheckMu.Unlock()
	if _, err := CheckSingleGroupRegion(g.ID); !errors.Is(err, ErrRegionCheckBusy) {
		t.Fatalf("已有检测在跑时单组检测应让位，实际 err=%v", err)
	}
}

// TestCheckSingleGroupRegionUnknownGroup 覆盖分组不存在。
func TestCheckSingleGroupRegionUnknownGroup(t *testing.T) {
	setupSyncTest(t)
	if _, err := CheckSingleGroupRegion(99999); !errors.Is(err, ErrGroupNotFound) {
		t.Fatalf("分组不存在应返回 ErrGroupNotFound，实际 err=%v", err)
	}
}

// TestCheckSingleGroupRegionVanishedNode 覆盖节点已移除的组：不探测，如实报告跳过。
func TestCheckSingleGroupRegionVanishedNode(t *testing.T) {
	setupSyncTest(t)
	origFetch := fetchExitRegion
	t.Cleanup(func() { fetchExitRegion = origFetch })
	called := int32(0)
	fetchExitRegion = func(string) (string, int64, error) {
		atomic.AddInt32(&called, 1)
		return "JP", 100, nil
	}
	g := repository.ProxyGroup{Name: "甲", ProxyURL: "socks5://127.0.0.1:1", Enabled: true}
	if err := repository.UpsertProxyGroup(&g); err != nil {
		t.Fatal(err)
	}
	repository.UpdateProxyGroup(g.ID, func(x *repository.ProxyGroup) { x.BlockedReason = nodeVanishedReason })

	info, err := CheckSingleGroupRegion(g.ID)
	if err != nil {
		t.Fatalf("应执行并返回跳过结果: %v", err)
	}
	if atomic.LoadInt32(&called) != 0 {
		t.Fatal("节点已移除的组不应发起探测")
	}
	if info.OK || !strings.Contains(info.Error, "移除") {
		t.Fatalf("应报告节点已移除: %+v", info)
	}
}

// TestCheckGroupRegionsRecordsProbe 覆盖全量检测同样记录连通性，且失败保留上次地区。
func TestCheckGroupRegionsRecordsProbe(t *testing.T) {
	setupSyncTest(t)
	origFetch := fetchExitRegion
	t.Cleanup(func() { fetchExitRegion = origFetch })
	fetchExitRegion = func(proxyURL string) (string, int64, error) {
		if strings.HasSuffix(proxyURL, ":1") {
			return "JP", 420, nil
		}
		return "", 0, errors.New("出口超时")
	}
	okGroup := repository.ProxyGroup{Name: "甲", ProxyURL: "socks5://127.0.0.1:1", Enabled: true}
	dead := repository.ProxyGroup{Name: "乙", ProxyURL: "socks5://127.0.0.1:2", Enabled: true}
	for _, g := range []*repository.ProxyGroup{&okGroup, &dead} {
		if err := repository.UpsertProxyGroup(g); err != nil {
			t.Fatal(err)
		}
	}

	CheckGroupRegions()
	got, _ := repository.ProxyGroupByID(okGroup.ID)
	if !got.ProbeOK || got.ProbeLatencyMs != 420 || got.ProbeAt == "" {
		t.Fatalf("全量检测应记录连通性: %+v", got)
	}
	deadGot, _ := repository.ProxyGroupByID(dead.ID)
	if deadGot.ProbeOK || deadGot.ProbeAt != "" {
		t.Fatalf("探测失败的组不应标记为通: %+v", deadGot)
	}
}
