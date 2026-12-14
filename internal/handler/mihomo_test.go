package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"claude2api/internal/repository"
	"claude2api/internal/service"
)

// mixedSubscription 含一个内置 mihomo 加载不了的节点。
const mixedSubscription = `proxies:
  - {name: 日本 01, type: ss, server: a, port: 1}
  - {name: 坏节点, type: unknownproto, server: b, port: 1}
  - {name: 美国 02, type: ss, server: c, port: 1}
`

// stubRegionSchedule 把"同步后安排后台地区检测"换成空实现：那个 goroutine 会活过当前
// 测试，落进后面的测试里与重建数据库的句柄相撞。
func stubRegionSchedule(t *testing.T) {
	t.Helper()
	orig := scheduleRegionCheckAfterSync
	scheduleRegionCheckAfterSync = func() {}
	t.Cleanup(func() { scheduleRegionCheckAfterSync = orig })
}

// installFakeMihomo 在 PATH 最前面放一个假 mihomo：校验模式（-t）下配置含
// "unknownproto" 即判为不可加载；正常启动时挂起直到被结束。
func installFakeMihomo(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nmode=\"\"\nwhile [ $# -gt 0 ]; do\n  case \"$1\" in\n" +
		"    -t) mode=t ;;\n    -f) shift; conf=\"$1\" ;;\n  esac\n  shift\ndone\n" +
		"if [ \"$mode\" = t ]; then\n  if grep -q unknownproto \"$conf\"; then exit 1; fi\n  exit 0\nfi\n" +
		"exec sleep 60\n"
	if err := os.WriteFile(filepath.Join(dir, "mihomo"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestMihomoSyncSkipsUnloadableNodes(t *testing.T) {
	r := setupGroupTest(t)
	r.POST("/api/mihomo/sync", AdminMihomoSync)
	service.StopMihomo()
	t.Cleanup(service.StopMihomo)
	installFakeMihomo(t)
	stubRegionSchedule(t)
	sub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(mixedSubscription))
	}))
	defer sub.Close()
	// 订阅地址的路径与 token 是敏感部分：假订阅服务不看路径，地址里直接带上 token。
	const token = "TOKENSECRET"
	if _, err := service.CreateSubscription("", sub.URL+"/link?token="+token); err != nil {
		t.Fatal(err)
	}

	// 一个节点加载不了不应拖垮整次同步：剔除它，其余节点照常建组、拉起 mihomo。
	code, body := postJSON(t, r, "/api/mihomo/sync", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("同步应 200: %d %s", code, body)
	}
	var resp struct {
		Nodes   int      `json:"nodes"`
		Skipped []string `json:"skipped"`
		Started bool     `json:"started"`
		Warning string   `json:"warning"`
		Stats   struct {
			Created int `json:"created"`
		} `json:"stats"`
		Subscriptions []service.SubscriptionSync `json:"subscriptions"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Nodes != 2 || !slices.Equal(resp.Skipped, []string{"坏节点"}) || !resp.Started || resp.Warning != "" {
		t.Fatalf("同步响应异常: %+v", resp)
	}
	// 剔除数记在坏节点所属的订阅上；订阅地址只有脱敏形式（界面靠它指代未命名的订阅）。
	if len(resp.Subscriptions) != 1 || resp.Subscriptions[0].Nodes != 2 || resp.Subscriptions[0].Skipped != 1 ||
		resp.Subscriptions[0].URLMasked != sub.URL+"/…" {
		t.Fatalf("逐订阅结果异常: %+v", resp.Subscriptions)
	}
	if strings.Contains(string(body), token) || strings.Contains(string(body), "/link") {
		t.Fatalf("同步响应不得回显订阅地址的路径与 token: %s", body)
	}
	if groups := repository.ListProxyGroups(); len(groups) != 2 {
		t.Fatalf("只为可加载的节点建组: %+v", groups)
	}
	conf, err := os.ReadFile(service.MihomoConfigPath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(conf), "坏节点") || strings.Contains(string(conf), "unknownproto") {
		t.Fatalf("落盘配置不应包含加载不了的节点:\n%s", conf)
	}
}

// 全部订阅都拉取失败：整次同步不改动任何东西，按失败返回；错误文案是笼统的一句，
// 每个订阅各自的原因放进 subscriptions——只报第一个订阅的原因会掩盖其余订阅的问题。
func TestMihomoSyncAllFailedListsEverySubscription(t *testing.T) {
	r := setupGroupTest(t)
	r.POST("/api/mihomo/sync", AdminMihomoSync)
	service.StopMihomo()
	t.Cleanup(service.StopMihomo)
	stubRegionSchedule(t)
	statuses := []int{http.StatusInternalServerError, http.StatusNotFound}
	for i, status := range statuses {
		sub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		}))
		t.Cleanup(sub.Close)
		if _, err := service.CreateSubscription(fmt.Sprintf("机场%d", i), sub.URL); err != nil {
			t.Fatal(err)
		}
	}

	code, body := postJSON(t, r, "/api/mihomo/sync", map[string]any{})
	if code != http.StatusBadRequest {
		t.Fatalf("全部失败应 400: %d %s", code, body)
	}
	var resp struct {
		Error         string                     `json:"error"`
		Nodes         int                        `json:"nodes"`
		Subscriptions []service.SubscriptionSync `json:"subscriptions"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Error != service.ErrAllSubscriptionsFailed.Error() || resp.Nodes != 0 || len(resp.Subscriptions) != len(statuses) {
		t.Fatalf("全部失败的响应异常: %s", body)
	}
	for i, outcome := range resp.Subscriptions {
		if want := fmt.Sprintf("订阅返回状态 %d", statuses[i]); outcome.Error != want || outcome.Name != fmt.Sprintf("机场%d", i) {
			t.Fatalf("订阅 %d 的结局应为 %q: %+v", i, want, outcome)
		}
	}
}

func TestMihomoSyncRefusesWithoutSubscriptions(t *testing.T) {
	r := setupGroupTest(t)
	r.POST("/api/mihomo/sync", AdminMihomoSync)
	code, body := postJSON(t, r, "/api/mihomo/sync", map[string]any{})
	if code != http.StatusBadRequest || !strings.Contains(string(body), "请先添加机场订阅") {
		t.Fatalf("没有订阅时应 400 并提示先添加: %d %s", code, body)
	}
}

func TestMihomoSyncBusy(t *testing.T) {
	r := setupGroupTest(t)
	r.POST("/api/mihomo/sync", AdminMihomoSync)
	service.StopMihomo()
	t.Cleanup(service.StopMihomo)
	installFakeMihomo(t)
	stubRegionSchedule(t)
	// 订阅服务挂住直到测试放行：期间再同步应 409，而不是排两次队。
	release := make(chan struct{})
	requested := make(chan struct{}, 1)
	hanging := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requested <- struct{}{}
		<-release
		_, _ = w.Write([]byte(mixedSubscription))
	}))
	defer hanging.Close()
	if _, err := service.CreateSubscription("", hanging.URL); err != nil {
		t.Fatal(err)
	}

	done := make(chan int, 1)
	go func() {
		code, _ := postJSONNoFatal(t, r, "/api/mihomo/sync", map[string]any{})
		done <- code
	}()
	<-requested
	if code, body := postJSON(t, r, "/api/mihomo/sync", map[string]any{}); code != http.StatusConflict {
		t.Fatalf("同步进行中应 409: %d %s", code, body)
	}
	close(release)
	if code := <-done; code != http.StatusOK {
		t.Fatalf("第一次同步应 200: %d", code)
	}
}

func TestMihomoSyncErrorStatus(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{service.ErrMihomoSyncBusy, http.StatusConflict},
		{fmt.Errorf("%w：磁盘只读", service.ErrMihomoApplyFailed), http.StatusInternalServerError},
		{service.ErrNoSubscriptions, http.StatusBadRequest},
	} {
		if got := mihomoSyncErrorStatus(tc.err); got != tc.want {
			t.Fatalf("%v 应映射为 %d: %d", tc.err, tc.want, got)
		}
	}
}
