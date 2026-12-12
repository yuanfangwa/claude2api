package service

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"claude2api/internal/config"
	"claude2api/internal/repository"
)

func TestMatchRegionKeyword(t *testing.T) {
	cases := []struct {
		text     string
		keywords []string
		want     string
	}{
		{"香港 01", []string{"香港", "HK"}, "香港"},
		{"HK-01", []string{"香港", "HK"}, "HK"},
		{"hk-01", []string{"HK"}, "HK"},
		{"🇭🇰 香港 01", []string{"HK"}, "HK"},
		{"🇯🇵 日本 01", []string{"香港", "HK", "TW"}, ""},
		{"Hong Kong 01", []string{"Hong Kong"}, "Hong Kong"},
		{"HongKong-IPLC", []string{"HongKong"}, "HongKong"},
		{"Japan 01", []string{"RU", "Russia", "China"}, ""},
		{"Russia 01", []string{"Russia"}, "Russia"},
		{"IEPL-日本-CN2", []string{"CN"}, ""},
		{"中国香港 01", []string{"香港"}, "香港"},
		{"", []string{"香港"}, ""},
		{"Singapore 02", []string{"IN"}, ""},
		{"DHK-01", []string{"HK"}, ""},
		{"US 日本 03", []string{"hk", "tw"}, ""},
		{"任意节点", []string{"  ", ""}, ""},
	}
	for _, tc := range cases {
		if got := MatchRegionKeyword(tc.text, tc.keywords); got != tc.want {
			t.Errorf("MatchRegionKeyword(%q, %v) = %q, want %q", tc.text, tc.keywords, got, tc.want)
		}
	}
}

func TestSupportedRegions(t *testing.T) {
	if len(supportedRegions) != 175 {
		t.Fatalf("官方支持名单应为 175 项: %d", len(supportedRegions))
	}
	for _, code := range []string{"TW", "JP", "SG", "KR", "US", "GB", "DE", "TH", "VN", "IN"} {
		if !RegionSupported(code) {
			t.Errorf("%s 在 Anthropic 官方支持名单内，不应受限", code)
		}
	}
	for _, code := range []string{"CN", "HK", "MO", "RU", "BY", "IR", "KP", "CU", "SY", "AF", "MM", "VE"} {
		if RegionSupported(code) {
			t.Errorf("%s 不在 Anthropic 官方支持名单内", code)
		}
	}
	if !RegionSupported(" tw ") {
		t.Error("国家码匹配应忽略大小写与空白")
	}
}

func TestRegionRestriction(t *testing.T) {
	cases := []struct {
		code     string
		keywords []string
		want     string
	}{
		// 官方名单外的地区一律受限，与关键词无关。
		{"HK", nil, "出口地区受限：香港（Anthropic 官方支持名单外）"},
		{"RU", nil, "出口地区受限：俄罗斯（Anthropic 官方支持名单外）"},
		{"VE", nil, "出口地区受限：委内瑞拉（Anthropic 官方支持名单外）"},
		{"", nil, "出口地区受限：未知地区（Anthropic 官方支持名单外）"},
		// 官方名单内的地区默认放行：台湾在名单内。
		{"TW", nil, ""},
		{"JP", []string{"香港", "HK"}, ""},
		// 名单内但命中额外禁用地区：按国家码或中文名精确匹配。
		{"JP", []string{"日本"}, "出口地区受限：日本（命中禁用地区：日本）"},
		{"jp", []string{"JP"}, "出口地区受限：日本（命中禁用地区：JP）"},
		// 精确匹配，不做子串：禁用"印度"不应误伤"印度尼西亚"。
		{"ID", []string{"印度"}, ""},
	}
	for _, tc := range cases {
		if got := RegionRestriction(tc.code, tc.keywords); got != tc.want {
			t.Errorf("RegionRestriction(%q, %v) = %q, want %q", tc.code, tc.keywords, got, tc.want)
		}
	}
}

func TestRegionDisplayName(t *testing.T) {
	if got := RegionDisplayName("jp"); got != "日本" {
		t.Fatalf("已知国家码应给出中文名: %q", got)
	}
	if got := RegionDisplayName("ZZ"); got != "ZZ" {
		t.Fatalf("未知国家码应原样大写返回: %q", got)
	}
}

func TestPlanMihomoNodes(t *testing.T) {
	nodes := planNames([]string{"香港 01", "日本 02", "TW-03"}, 40001, []string{"香港", "TW"})
	if len(nodes) != 3 {
		t.Fatalf("节点数异常: %+v", nodes)
	}
	for i, wantPort := range []int{40001, 40002, 40003} {
		if nodes[i].Port != wantPort {
			t.Fatalf("节点 %d 端口应为 %d: %+v", i, wantPort, nodes[i])
		}
	}
	if nodes[0].Blocked != "香港" || nodes[1].Blocked != "" || nodes[2].Blocked != "TW" {
		t.Fatalf("节点名初筛结果异常: %+v", nodes)
	}
}

func TestSyncMihomoGroups(t *testing.T) {
	setupSyncTest(t)
	nodes := planNames([]string{"日本 01", "新加坡 02", "美国 03"}, 40001, []string{"香港"})

	// 首次同步：3 节点建 3 组，端口按下标递增，均不受限。
	stats, err := SyncMihomoGroups(nodes)
	if err != nil {
		t.Fatalf("同步失败: %v", err)
	}
	if stats != (MihomoSyncStats{Created: 3}) {
		t.Fatalf("首次同步统计异常: %+v", stats)
	}
	groups := repository.ListProxyGroups()
	if len(groups) != 3 {
		t.Fatalf("应建 3 组: %d", len(groups))
	}
	for i, g := range groups {
		want := "socks5://127.0.0.1:" + strconv.Itoa(40001+i)
		if g.ProxyURL != want {
			t.Fatalf("组 %d 端口异常: %s want %s", i, g.ProxyURL, want)
		}
		if g.Note != MihomoNotePrefix+g.Name || !g.Enabled || g.BlockedReason != "" {
			t.Fatalf("新建托管组状态异常: %+v", g)
		}
	}

	// 二次同步（相同节点）：幂等，零变更。
	stats, err = SyncMihomoGroups(nodes)
	if err != nil {
		t.Fatalf("同步失败: %v", err)
	}
	if stats != (MihomoSyncStats{}) || len(repository.ListProxyGroups()) != 3 {
		t.Fatalf("重复同步应幂等零变更: %+v", stats)
	}

	// 节点缩减：消失的组标记受限（不删除、不动启用开关），存活组无变更。
	stats, err = SyncMihomoGroups(nodes[:1])
	if err != nil {
		t.Fatalf("同步失败: %v", err)
	}
	if stats != (MihomoSyncStats{Disabled: 2}) {
		t.Fatalf("节点缩减统计异常: %+v", stats)
	}
	for _, g := range repository.ListProxyGroups() {
		if g.Name == "新加坡 02" || g.Name == "美国 03" {
			if g.BlockedReason != nodeVanishedReason || !g.Enabled {
				t.Fatalf("消失节点应标记受限且不动启用开关: %+v", g)
			}
		}
	}

	// 节点回归：受限自动解除。
	stats, err = SyncMihomoGroups(nodes)
	if err != nil {
		t.Fatalf("同步失败: %v", err)
	}
	if stats != (MihomoSyncStats{Updated: 2}) {
		t.Fatalf("节点回归统计异常: %+v", stats)
	}
	for _, g := range repository.ListProxyGroups() {
		if g.BlockedReason != "" {
			t.Fatalf("回归节点的受限应解除: %+v", g)
		}
	}

	// 用户手动停用的组：同步不得重新启用。
	for _, g := range repository.ListProxyGroups() {
		if g.Name == "美国 03" {
			repository.UpdateProxyGroup(g.ID, func(x *repository.ProxyGroup) { x.Enabled = false })
		}
	}
	stats, err = SyncMihomoGroups(nodes)
	if err != nil {
		t.Fatalf("同步失败: %v", err)
	}
	if stats != (MihomoSyncStats{}) {
		t.Fatalf("手动停用不应被同步触碰: %+v", stats)
	}
	for _, g := range repository.ListProxyGroups() {
		if g.Name == "美国 03" && g.Enabled {
			t.Fatal("同步不应重新启用用户停用的组")
		}
	}
}

func TestSyncMihomoGroupsNameBlocked(t *testing.T) {
	setupSyncTest(t)
	nodes := planNames([]string{"香港 01", "日本 02"}, 40001, []string{"香港", "HK"})

	// 名称命中：组照常建立（可见）但标记受限；启用开关不动。
	stats, err := SyncMihomoGroups(nodes)
	if err != nil {
		t.Fatalf("同步失败: %v", err)
	}
	if stats != (MihomoSyncStats{Created: 1, Blocked: 1}) {
		t.Fatalf("名称初筛统计异常: %+v", stats)
	}
	hk := managedGroupByNode(t, "香港 01")
	if hk.BlockedReason != nameBlockedPrefix+"香港" || !hk.Enabled {
		t.Fatalf("名称命中组应受限: %+v", hk)
	}

	// 实测出口在允许地区（名称误伤）：解除名称限制，同步不再干预。
	origFetch := fetchExitRegion
	t.Cleanup(func() { fetchExitRegion = origFetch })
	fetchExitRegion = func(proxyURL string) (string, int64, error) { return "JP", 0, nil }
	if res, ok := CheckGroupRegions(); !ok || res.Blocked != 0 {
		t.Fatalf("实测放行后不应受限: %+v ok=%v", res, ok)
	}
	hk = managedGroupByNode(t, "香港 01")
	if hk.Region != "JP" || hk.BlockedReason != "" {
		t.Fatalf("名称误伤应被实测纠正: %+v", hk)
	}
	if stats, err = SyncMihomoGroups(nodes); err != nil || stats != (MihomoSyncStats{}) {
		t.Fatalf("已实测放行的组同步应零变更: %+v err=%v", stats, err)
	}

	// 实测出口在禁用地区：受限，且后续同步保持（同步不得清除实测结论）。
	fetchExitRegion = func(proxyURL string) (string, int64, error) {
		if strings.HasSuffix(proxyURL, ":40001") {
			return "HK", 0, nil
		}
		return "JP", 0, nil
	}
	if res, ok := CheckGroupRegions(); !ok || res.Blocked != 1 {
		t.Fatalf("实测禁用地区应受限: %+v ok=%v", res, ok)
	}
	if stats, err = SyncMihomoGroups(nodes); err != nil || stats != (MihomoSyncStats{}) {
		t.Fatalf("实测受限不应被同步改写: %+v err=%v", stats, err)
	}
	hk = managedGroupByNode(t, "香港 01")
	if !strings.HasPrefix(hk.BlockedReason, regionBlockedPrefix) {
		t.Fatalf("应保持实测受限: %+v", hk)
	}
}

func TestSyncKeepsRegionBlockForUnflaggedName(t *testing.T) {
	setupSyncTest(t)
	// 节点名不含任何关键词，但实测出口在官方名单外：同步不得清除实测受限。
	nodes := planNames([]string{"mystic-01"}, 40001, []string{"香港"})
	if stats, err := SyncMihomoGroups(nodes); err != nil || stats.Created != 1 {
		t.Fatalf("首次同步异常: %+v err=%v", stats, err)
	}
	origFetch := fetchExitRegion
	t.Cleanup(func() { fetchExitRegion = origFetch })
	fetchExitRegion = func(proxyURL string) (string, int64, error) { return "VE", 0, nil }
	CheckGroupRegions()
	if stats, err := SyncMihomoGroups(nodes); err != nil || stats != (MihomoSyncStats{}) {
		t.Fatalf("同步不应清除实测受限: %+v err=%v", stats, err)
	}
	if got := repository.ListProxyGroups()[0]; !strings.HasPrefix(got.BlockedReason, regionBlockedPrefix) {
		t.Fatalf("应保持实测受限: %+v", got)
	}
}

func TestSyncMihomoGroupsNameConflict(t *testing.T) {
	setupSyncTest(t)

	// 预置一个手动组占用节点名。
	manual := &repository.ProxyGroup{Name: "香港 01", ProxyURL: "socks5://manual:1", Enabled: true, Note: "手动"}
	if err := repository.UpsertProxyGroup(manual); err != nil {
		t.Fatal(err)
	}

	stats, err := SyncMihomoGroups(planNames([]string{"香港 01"}, 40001, nil))
	if err != nil {
		t.Fatalf("同步失败: %v", err)
	}
	if stats.Created != 1 {
		t.Fatalf("应新建一组（重名加后缀）: %+v", stats)
	}
	if g, _ := repository.ProxyGroupByID(manual.ID); g.Note != "手动" || g.ProxyURL != "socks5://manual:1" {
		t.Fatalf("手动组被同步污染: %+v", g)
	}
	created := managedGroupByNode(t, "香港 01")
	if created.Name == "香港 01" {
		t.Fatal("重名节点组未加后缀")
	}
}

func managedGroupByNode(t *testing.T, node string) repository.ProxyGroup {
	t.Helper()
	for _, g := range repository.ListProxyGroups() {
		if g.Note == MihomoNotePrefix+node {
			return g
		}
	}
	t.Fatalf("未找到节点 %q 的托管组", node)
	return repository.ProxyGroup{}
}

func TestCheckGroupRegions(t *testing.T) {
	setupSyncTest(t)
	origFetch := fetchExitRegion
	t.Cleanup(func() { fetchExitRegion = origFetch })
	var calls, flakyCalls int32
	fetchExitRegion = func(proxyURL string) (string, int64, error) {
		atomic.AddInt32(&calls, 1)
		switch proxyURL {
		case "socks5://127.0.0.1:1":
			return "HK", 0, nil
		case "socks5://127.0.0.1:2", "socks5://127.0.0.1:3":
			return "JP", 0, nil
		case "socks5://127.0.0.1:4":
			// 首次超时、重试成功：机场节点冷启动时的典型表现。
			if atomic.AddInt32(&flakyCalls, 1) == 1 {
				return "", 0, errors.New("出口超时")
			}
			return "SG", 0, nil
		case "socks5://127.0.0.1:6":
			return "TW", 0, nil
		}
		return "", 0, errors.New("出口超时")
	}

	make := func(name, url, region, reason string) repository.ProxyGroup {
		g := repository.ProxyGroup{Name: name, ProxyURL: url, Enabled: true}
		if err := repository.UpsertProxyGroup(&g); err != nil {
			t.Fatal(err)
		}
		if region != "" || reason != "" {
			repository.UpdateProxyGroup(g.ID, func(x *repository.ProxyGroup) { x.Region = region; x.BlockedReason = reason })
		}
		return g
	}
	fresh := make("甲", "socks5://127.0.0.1:1", "", "")
	wasRegionBlocked := make("乙", "socks5://127.0.0.1:2", "HK", RegionRestriction("HK", nil))
	wasNameBlocked := make("丙", "socks5://127.0.0.1:3", "", nameBlockedPrefix+"香港")
	flaky := make("丁", "socks5://127.0.0.1:4", "DE", "")
	vanished := make("戊", "socks5://127.0.0.1:5", "US", nodeVanishedReason)
	taiwan := make("己", "socks5://127.0.0.1:6", "", "")
	dead := make("庚", "socks5://127.0.0.1:7", "JP", "")

	res, ok := CheckGroupRegions()
	if !ok {
		t.Fatal("首次检测应执行")
	}
	if res.Detected != 5 || res.Blocked != 1 || res.Failed != 1 || res.Kept != 1 || res.Skipped != 1 {
		t.Fatalf("检测统计异常: %+v", res)
	}
	// 首轮 6 次（跳过已移除节点）+ 首轮失败的丁、庚各重试 1 次。
	if n := atomic.LoadInt32(&calls); n != 8 {
		t.Fatalf("首轮失败的出口应各重试一次: %d", n)
	}
	check := func(id int64, region, reason string) {
		t.Helper()
		g, _ := repository.ProxyGroupByID(id)
		if g.Region != region || g.BlockedReason != reason {
			t.Fatalf("组状态异常: region=%q reason=%q，want region=%q reason=%q", g.Region, g.BlockedReason, region, reason)
		}
	}
	check(fresh.ID, "HK", "出口地区受限：香港（Anthropic 官方支持名单外）")
	check(wasRegionBlocked.ID, "JP", "")
	check(wasNameBlocked.ID, "JP", "")
	check(flaky.ID, "SG", "")
	check(vanished.ID, "US", nodeVanishedReason)
	check(taiwan.ID, "TW", "")
	// 重试仍失败的组：计入失败、保持原状态，并在结果与日志里点名（不回显代理地址）。
	check(dead.ID, "JP", "")
	if res.Groups[3].Error != "" || res.Groups[6].Error == "" {
		t.Fatalf("重试成功的组不应再报错、仍失败的组应报错: %+v", res.Groups)
	}
	if got := failedGroupNames(res.Groups); got != "庚" {
		t.Fatalf("失败组名单异常: %q", got)
	}
}

// TestRegionCheckCatchUp 覆盖后台检测的补测：一轮之内两次都失败的出口，隔一会儿再测能补上；
// 一直失败时补测轮数用完即止。
func TestRegionCheckCatchUp(t *testing.T) {
	setupSyncTest(t)
	origFetch := fetchExitRegion
	t.Cleanup(func() { fetchExitRegion = origFetch })
	var calls int32
	fetchExitRegion = func(string) (string, int64, error) {
		if atomic.AddInt32(&calls, 1) <= regionProbeAttempts {
			return "", 0, errors.New("出口超时")
		}
		return "JP", 0, nil
	}
	g := &repository.ProxyGroup{Name: "甲", ProxyURL: "socks5://127.0.0.1:1", Enabled: true}
	if err := repository.UpsertProxyGroup(g); err != nil {
		t.Fatal(err)
	}

	// 首轮两次都失败 → 补测一轮首次即成功。
	if res := runRegionChecks(2, 0); res.Detected != 1 || res.Failed != 0 {
		t.Fatalf("补测应补上首轮失败的出口: %+v", res)
	}
	if n := atomic.LoadInt32(&calls); n != regionProbeAttempts+1 {
		t.Fatalf("应为首轮 %d 次加补测 1 次: %d", regionProbeAttempts, n)
	}
	if got, _ := repository.ProxyGroupByID(g.ID); got.Region != "JP" {
		t.Fatalf("补测结果应写入分组: %+v", got)
	}

	// 一直失败：每轮 regionProbeAttempts 次 × (1 + 2 轮补测)，之后停止，不会无限重试。
	atomic.StoreInt32(&calls, 0)
	fetchExitRegion = func(string) (string, int64, error) {
		atomic.AddInt32(&calls, 1)
		return "", 0, errors.New("出口超时")
	}
	if res := runRegionChecks(2, 0); res.Failed != 1 {
		t.Fatalf("一直失败应计为失败: %+v", res)
	}
	if n := atomic.LoadInt32(&calls); n != regionProbeAttempts*3 {
		t.Fatalf("补测轮数用完即止: %d", n)
	}
}

func TestCheckGroupRegionsNoGroups(t *testing.T) {
	setupSyncTest(t)
	res, ok := CheckGroupRegions()
	if !ok || len(res.Groups) != 0 {
		t.Fatalf("无分组时应直接返回空结果: %+v ok=%v", res, ok)
	}
}

func TestCheckGroupRegionsSingleFlight(t *testing.T) {
	setupSyncTest(t)
	// 已有一轮检测在跑时，新的调用直接放弃而不是排队。
	regionCheckMu.Lock()
	t.Cleanup(regionCheckMu.Unlock)
	if _, ok := CheckGroupRegions(); ok {
		t.Fatal("检测进行中时不应重复执行")
	}
}

func TestProbeExitRegion(t *testing.T) {
	// 本地正向代理：对任意请求直接回一帧 trace 响应，不产生外网访问。
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "fl=abc\nip=1.2.3.4\nloc=JP\n")
	}))
	defer proxy.Close()
	origURL := regionTraceURL
	regionTraceURL = "http://region.test/trace"
	t.Cleanup(func() { regionTraceURL = origURL })

	code, latencyMs, err := fetchExitRegion(proxy.URL)
	if err != nil || code != "JP" {
		t.Fatalf("经代理实测应得到国家码: code=%q err=%v", code, err)
	}
	// 本地代理即时响应：耗时应被测量且是个不大的非负数。
	if latencyMs < 0 || latencyMs > 5000 {
		t.Fatalf("应返回整次请求的耗时（毫秒）: %d", latencyMs)
	}
	// 账号级占位符用固定值占位后照常探测。
	withSid := strings.Replace(proxy.URL, "http://", "http://user-{sid}:pw@", 1)
	if code, _, err = fetchExitRegion(withSid); err != nil || code != "JP" {
		t.Fatalf("含占位符的地址应照常探测: code=%q err=%v", code, err)
	}
	if _, _, err = fetchExitRegion("socks4://127.0.0.1:1"); err == nil {
		t.Fatal("不支持的协议应报错")
	}
	if _, _, err = fetchExitRegion("http://127.0.0.1:1"); err == nil {
		t.Fatal("不可达的出口应报错")
	}
	_, _, err = fetchExitRegion("http://secret-user:secret-pw@127.0.0.1:1")
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("错误信息不应回显代理凭证: %v", err)
	}
	if _, _, err = fetchExitRegion("not a url"); err == nil || strings.Contains(err.Error(), "not a url") {
		t.Fatalf("无效地址应报错且不回显: %v", err)
	}
}

// TestProbeExitRegionLive 经真实出口实测探测链路。默认跳过，需要显式指定代理才运行：
//
//	REGION_PROBE_PROXY=socks5://host:port go test ./internal/service/ -run TestProbeExitRegionLive -v
func TestProbeExitRegionLive(t *testing.T) {
	proxyURL := os.Getenv("REGION_PROBE_PROXY")
	if proxyURL == "" {
		t.Skip("未设置 REGION_PROBE_PROXY，跳过真实出口实测")
	}
	code, latencyMs, err := probeExitRegion(proxyURL)
	if err != nil {
		t.Fatalf("真实出口探测失败: %v", err)
	}
	// 只打印协议与主机，不回显可能的凭证。
	u, _ := url.Parse(proxyURL)
	t.Logf("经 %s://%s 的出口国家码：%s（%s），耗时 %dms，官方支持名单内：%v，受限原因：%q",
		u.Scheme, u.Host, code, RegionDisplayName(code), latencyMs, RegionSupported(code), RegionRestriction(code, config.BlockedRegionList()))
}
