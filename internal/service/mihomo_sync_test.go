package service

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"claude2api/internal/config"
	"claude2api/internal/repository"
)

// fakeResponse 是假订阅服务的一次响应。
type fakeResponse struct {
	status int
	body   string
}

// fakeSubscription 是可切换响应的假订阅服务。每次 set 换上一份新的响应，处理函数
// 通过原子指针读取，拉取在并发 goroutine 里进行也不会有数据竞争。
type fakeSubscription struct {
	server *httptest.Server
	next   atomic.Pointer[fakeResponse]
}

func serveSubscription(t *testing.T, body string) *fakeSubscription {
	t.Helper()
	f := &fakeSubscription{}
	f.next.Store(&fakeResponse{status: http.StatusOK, body: body})
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		resp := f.next.Load()
		w.WriteHeader(resp.status)
		_, _ = w.Write([]byte(resp.body))
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeSubscription) set(status int, body string) {
	f.next.Store(&fakeResponse{status: status, body: body})
}

func (f *fakeSubscription) URL() string {
	return f.server.URL
}

// clashNodes 生成一份含指定节点名的最小 clash 订阅。
func clashNodes(names ...string) string {
	var b strings.Builder
	b.WriteString("proxies:\n")
	for _, name := range names {
		fmt.Fprintf(&b, "  - {name: %s, type: ss, server: a, port: 1}\n", name)
	}
	return b.String()
}

// badNodeLine 是内置 mihomo 加载不了的节点（假 mihomo 见 unknownproto 即判不可加载）。
const badNodeLine = "  - {name: 坏节点, type: unknownproto, server: b, port: 1}\n"

// setupMihomoSyncTest 在同步测试环境上再装一个假 mihomo。
func setupMihomoSyncTest(t *testing.T) {
	t.Helper()
	setupSyncTest(t)
	StopMihomo()
	t.Cleanup(StopMihomo)
	installFakeMihomo(t, fakeMihomoTestBody, "exec sleep 60")
	// 这里只验证合并流程：清掉默认的禁用地区，节点名初筛另有测试覆盖。
	config.Update(map[string]any{"blocked_regions": ""})
}

func mustSync(t *testing.T) *MihomoSyncResult {
	t.Helper()
	result, err := SyncSubscriptions()
	if err != nil {
		t.Fatalf("同步失败: %v", err)
	}
	return result
}

func TestSyncSubscriptionsMergesNodes(t *testing.T) {
	setupMihomoSyncTest(t)
	// 订阅地址带 token：逐订阅结果里只允许出现脱敏地址（界面靠它指代未命名的订阅）。
	a, err := CreateSubscription("", serveSubscription(t, clashNodes("香港 01", "日本 02")).URL()+"/link?token=SECRETA")
	if err != nil {
		t.Fatal(err)
	}
	b, err := CreateSubscription("机场B", serveSubscription(t, clashNodes("香港 01", "美国 03")).URL())
	if err != nil {
		t.Fatal(err)
	}

	result := mustSync(t)
	if result.Nodes != 4 || !result.Started || result.Warning != "" || len(result.Skipped) != 0 {
		t.Fatalf("同步结果异常: %+v", result)
	}
	if result.Stats != (MihomoSyncStats{Created: 4}) {
		t.Fatalf("首次同步应新建 4 组: %+v", result.Stats)
	}
	want := []SubscriptionSync{
		{ID: a.ID, URLMasked: a.URLMasked, Nodes: 2, Skipped: 0, Error: ""},
		{ID: b.ID, Name: "机场B", URLMasked: b.URLMasked, Nodes: 2, Skipped: 0, Error: ""},
	}
	if !reflect.DeepEqual(result.Subscriptions, want) {
		t.Fatalf("逐订阅结果异常:\n got %+v\nwant %+v", result.Subscriptions, want)
	}
	if masked := result.Subscriptions[0].URLMasked; strings.Contains(masked, "SECRETA") || !strings.HasPrefix(masked, "http://127.0.0.1:") {
		t.Fatalf("逐订阅结果只应含脱敏地址: %q", masked)
	}
	if got := managedNames(t, a.ID); got["香港 01"] != "香港 01" || got["日本 02"] != "日本 02" {
		t.Fatalf("未命名订阅的分组应是纯节点名: %+v", got)
	}
	if got := managedNames(t, b.ID); got["香港 01"] != "机场B · 香港 01" || got["美国 03"] != "机场B · 美国 03" {
		t.Fatalf("命名订阅的分组应带前缀: %+v", got)
	}
	if len(repository.ListProxyGroups()) != 4 || !MihomoRunning() {
		t.Fatalf("应建 4 组且 mihomo 在运行: %d running=%v", len(repository.ListProxyGroups()), MihomoRunning())
	}

	// 配置里 4 个 listener；跨订阅重名的节点在配置内加了后缀，listener 引用一致。
	conf, err := os.ReadFile(MihomoConfigPath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(conf), "type: socks") != 4 || !strings.Contains(string(conf), "proxy: 香港 01 (2)") || !strings.Contains(string(conf), "name: 香港 01 (2)") {
		t.Fatalf("mihomo 配置异常:\n%s", conf)
	}

	// 每个订阅记下本次拉取结果，并留有缓存。
	for _, s := range repository.ListSubscriptions() {
		if s.Nodes != 2 || s.SyncedAt == "" {
			t.Fatalf("订阅应记录拉取结果: %+v", s)
		}
		if _, ok := readSubscriptionCache(s.ID); !ok {
			t.Fatalf("订阅 %d 应留有缓存", s.ID)
		}
	}

	// 再同步一次：幂等。
	if again := mustSync(t); again.Stats != (MihomoSyncStats{}) || again.Nodes != 4 {
		t.Fatalf("重复同步应零变更: %+v", again)
	}
}

func TestSyncSubscriptionsUsesCacheWhenFetchFails(t *testing.T) {
	setupMihomoSyncTest(t)
	sourceA := serveSubscription(t, clashNodes("香港 01", "日本 02"))
	sourceB := serveSubscription(t, clashNodes("香港 01", "美国 03"))
	if _, err := CreateSubscription("", sourceA.URL()); err != nil {
		t.Fatal(err)
	}
	// 订阅地址带 token：错误信息与日志都不得回显。
	b, err := CreateSubscription("机场B", sourceB.URL()+"/link?token=SECRET-TOKEN-B")
	if err != nil {
		t.Fatal(err)
	}
	mustSync(t)
	firstSyncedAt := repository.ListSubscriptions()[1].SyncedAt

	// 第二次同步：机场 B 故障（500），机场 A 新增了一个节点。
	sourceB.set(http.StatusInternalServerError, "")
	sourceA.set(http.StatusOK, clashNodes("香港 01", "日本 02", "新加坡 05"))
	result := mustSync(t)
	// 端口按合并后的顺序分配：A 多了一个节点，B 的两个节点顺移端口，各记一次"更新"。
	if result.Nodes != 5 || result.Stats != (MihomoSyncStats{Created: 1, Updated: 2}) {
		t.Fatalf("A 应更新到 3 个节点、B 沿用 2 个: %+v", result)
	}
	outcomeB := result.Subscriptions[1]
	if outcomeB.ID != b.ID || !outcomeB.Cached || outcomeB.Nodes != 2 || !strings.Contains(outcomeB.Error, "500") {
		t.Fatalf("B 应标记为沿用缓存并带失败原因: %+v", outcomeB)
	}
	if strings.Contains(outcomeB.Error, "SECRET-TOKEN-B") || strings.Contains(outcomeB.Error, "token=") {
		t.Fatalf("失败原因不得回显订阅地址: %q", outcomeB.Error)
	}
	if outcomeA := result.Subscriptions[0]; outcomeA.Cached || outcomeA.Nodes != 3 || outcomeA.Error != "" {
		t.Fatalf("A 应正常更新: %+v", outcomeA)
	}
	// B 的分组原样可用；A 的新节点建了组。
	if got := managedNames(t, b.ID); len(got) != 2 || got["香港 01"] != "机场B · 香港 01" {
		t.Fatalf("B 的分组应保持: %+v", got)
	}
	for _, g := range repository.ListProxyGroups() {
		if g.BlockedReason != "" {
			t.Fatalf("沿用缓存的订阅，其分组不应被标记受限: %+v", g)
		}
	}
	// "上次成功拉取"仍是第一次的时间，节点数不变。
	if got := repository.ListSubscriptions()[1]; got.SyncedAt != firstSyncedAt || got.Nodes != 2 {
		t.Fatalf("拉取失败不应更新成功时间: %+v", got)
	}
}

func TestSyncSubscriptionsWithoutCacheSkipsSubscription(t *testing.T) {
	setupMihomoSyncTest(t)
	if _, err := CreateSubscription("", serveSubscription(t, clashNodes("香港 01", "日本 02")).URL()); err != nil {
		t.Fatal(err)
	}
	sourceB := serveSubscription(t, clashNodes("美国 03", "新加坡 04"))
	b, err := CreateSubscription("机场B", sourceB.URL())
	if err != nil {
		t.Fatal(err)
	}

	// B 从未成功过：本次不并入，A 照常同步。
	sourceB.set(http.StatusNotFound, "")
	result := mustSync(t)
	if result.Nodes != 2 || result.Subscriptions[1].Nodes != 0 || result.Subscriptions[1].Cached || !strings.Contains(result.Subscriptions[1].Error, "404") {
		t.Fatalf("B 没有缓存时不应并入: %+v", result)
	}
	if got := managedNames(t, b.ID); len(got) != 0 {
		t.Fatalf("B 不应有分组: %+v", got)
	}

	// B 成功一次后再失败、且缓存被清掉：它的端口不在重写后的配置里，分组标记受限；
	// 等 B 恢复、再次同步时自动解除。
	sourceB.set(http.StatusOK, clashNodes("美国 03", "新加坡 04"))
	if result := mustSync(t); result.Nodes != 4 {
		t.Fatalf("B 恢复后应并入: %+v", result)
	}
	removeSubscriptionCache(b.ID)
	sourceB.set(http.StatusInternalServerError, "")
	result = mustSync(t)
	if result.Nodes != 2 || result.Stats != (MihomoSyncStats{Disabled: 2}) {
		t.Fatalf("B 失败且无缓存时只并入 A 的节点，并标记 B 的分组: %+v", result)
	}
	if outcome := result.Subscriptions[1]; outcome.Cached || outcome.Nodes != 0 || !strings.Contains(outcome.Error, "500") {
		t.Fatalf("B 没有可沿用的节点时应如实报告: %+v", outcome)
	}
	if got := managedNames(t, b.ID); len(got) != 2 {
		t.Fatalf("B 的分组应保留（不删除，账号绑定不丢）: %+v", got)
	}
	for _, g := range repository.ListProxyGroups() {
		if g.SubscriptionID == b.ID && g.BlockedReason != nodeVanishedReason {
			t.Fatalf("端口已不在配置里的分组应被标记: %+v", g)
		}
	}
	sourceB.set(http.StatusOK, clashNodes("美国 03", "新加坡 04"))
	if result := mustSync(t); result.Stats != (MihomoSyncStats{Updated: 2}) {
		t.Fatalf("B 恢复后应解除受限: %+v", result)
	}
}

// 订阅拉取成功但一个节点都解析不出（内容为空、或不是带 proxies 的配置）：解析器报错，
// 同样算失败并沿用上次的节点，结局里说明原因——它名下的分组不会无声地失效。
func TestSyncSubscriptionsUsesCacheWhenSubscriptionHasNoNodes(t *testing.T) {
	setupMihomoSyncTest(t)
	source := serveSubscription(t, clashNodes("香港 01", "日本 02"))
	sub, err := CreateSubscription("机场A", source.URL())
	if err != nil {
		t.Fatal(err)
	}
	mustSync(t)

	source.set(http.StatusOK, "")
	result := mustSync(t)
	if result.Nodes != 2 || result.Stats != (MihomoSyncStats{}) {
		t.Fatalf("应沿用上次的 2 个节点、零变更: %+v", result)
	}
	outcome := result.Subscriptions[0]
	if outcome.ID != sub.ID || !outcome.Cached || outcome.Nodes != 2 || !strings.HasPrefix(outcome.Error, "订阅中没有可用节点") {
		t.Fatalf("结局应说明订阅里没有可用节点、沿用缓存: %+v", outcome)
	}
	// 空内容不覆盖缓存，也不把拉取统计清零。
	if s := repository.ListSubscriptions()[0]; s.Nodes != 2 || s.SyncedAt == "" {
		t.Fatalf("空内容不应覆盖拉取统计: %+v", s)
	}
	cached, ok := readSubscriptionCache(sub.ID)
	if !ok || len(cached) == 0 {
		t.Fatal("空内容不应覆盖缓存")
	}
}

func TestSyncSubscriptionsAllFailedChangesNothing(t *testing.T) {
	setupMihomoSyncTest(t)
	if _, err := CreateSubscription("", serveSubscription(t, "").URL()+"/link?token=SECRET-A"); err != nil {
		t.Fatal(err)
	}
	sourceB := serveSubscription(t, "")
	sourceB.set(http.StatusNotFound, "")
	if _, err := CreateSubscription("", sourceB.URL()+"/link?token=SECRET-B"); err != nil {
		t.Fatal(err)
	}

	_, err := SyncSubscriptions()
	var allFailed *AllSubscriptionsFailedError
	if !errors.As(err, &allFailed) || !errors.Is(err, ErrAllSubscriptionsFailed) {
		t.Fatalf("全部失败应报错: %v", err)
	}
	if strings.Contains(err.Error(), "SECRET-") {
		t.Fatalf("错误信息不得回显订阅地址: %v", err)
	}
	// 只报第一个订阅的原因会掩盖其余订阅的问题：每个订阅各自的失败原因都要带回界面逐条点名。
	// A 返回的是空内容（拉取成功但没有节点），B 返回 404。
	wantReasons := []string{"订阅中没有可用节点", "订阅返回状态 404"}
	if len(allFailed.Outcomes) != len(wantReasons) {
		t.Fatalf("应带回每个订阅的结局: %+v", allFailed.Outcomes)
	}
	for i, want := range wantReasons {
		outcome := allFailed.Outcomes[i]
		if !strings.HasPrefix(outcome.Error, want) || strings.Contains(outcome.Error, "SECRET-") || outcome.Cached || outcome.Nodes != 0 {
			t.Fatalf("订阅 %d 的结局异常，失败原因应以 %q 开头且不含地址: %+v", i, want, outcome)
		}
	}
	if MihomoConfigExists() || len(repository.ListProxyGroups()) != 0 || MihomoRunning() {
		t.Fatal("全部失败时不得改动配置、分组与进程")
	}
}

func TestSyncSubscriptionsDropsBadNodeFromOneSubscription(t *testing.T) {
	setupMihomoSyncTest(t)
	a, err := CreateSubscription("", serveSubscription(t, clashNodes("香港 01")+badNodeLine).URL())
	if err != nil {
		t.Fatal(err)
	}
	b, err := CreateSubscription("机场B", serveSubscription(t, clashNodes("美国 03")).URL())
	if err != nil {
		t.Fatal(err)
	}

	result := mustSync(t)
	if result.Nodes != 2 || !reflect.DeepEqual(result.Skipped, []string{"坏节点"}) {
		t.Fatalf("只应剔除坏节点: %+v", result)
	}
	want := []SubscriptionSync{
		{ID: a.ID, URLMasked: a.URLMasked, Nodes: 1, Skipped: 1},
		{ID: b.ID, Name: "机场B", URLMasked: b.URLMasked, Nodes: 1, Skipped: 0},
	}
	if !reflect.DeepEqual(result.Subscriptions, want) {
		t.Fatalf("剔除数应记在所属订阅上:\n got %+v\nwant %+v", result.Subscriptions, want)
	}
	if got := managedNames(t, a.ID); len(got) != 1 || got["香港 01"] != "香港 01" {
		t.Fatalf("A 只应有可加载的节点: %+v", got)
	}
	if got := managedNames(t, b.ID); len(got) != 1 {
		t.Fatalf("B 不受 A 的坏节点影响: %+v", got)
	}
}

func TestSyncSubscriptionsRefusesWhenIdle(t *testing.T) {
	setupMihomoSyncTest(t)
	if _, err := SyncSubscriptions(); !errors.Is(err, ErrNoSubscriptions) {
		t.Fatalf("没有订阅时应拒绝同步: %v", err)
	}
}

func TestSyncSubscriptionsBusy(t *testing.T) {
	setupMihomoSyncTest(t)
	// 订阅服务挂住，直到测试放行：期间再点同步应被拒绝，而不是排两次队。
	release := make(chan struct{})
	requested := make(chan struct{}, 1)
	hanging := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requested <- struct{}{}
		<-release
		_, _ = w.Write([]byte(clashNodes("香港 01")))
	}))
	defer hanging.Close()
	if _, err := CreateSubscription("", hanging.URL); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := SyncSubscriptions()
		done <- err
	}()
	<-requested
	if _, err := SyncSubscriptions(); !errors.Is(err, ErrMihomoSyncBusy) {
		t.Fatalf("同步进行中应报忙: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("第一次同步应正常完成: %v", err)
	}
	// 结束后可以再次同步。
	if result := mustSync(t); result.Nodes != 1 {
		t.Fatalf("同步结束后应可再次同步: %+v", result)
	}
}
