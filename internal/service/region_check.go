package service

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"claude2api/internal/repository"
)

// regionTraceURL 是经出口访问并返回 loc=<国家码> 的探测端点；测试可替换。
var regionTraceURL = "https://www.cloudflare.com/cdn-cgi/trace"

// fetchExitRegion 经指定代理探测出口国家码与耗时（毫秒）；测试可替换。
var fetchExitRegion = probeExitRegion

// regionTraceBodyLimit 探测响应的读取上限。
const regionTraceBodyLimit = 64 << 10

// probeGroups 并发实测各组出口（最多 regionProbeWorkers 路同时进行），结果与 groups 按下标对应。
func probeGroups(groups []repository.ProxyGroup, keywords []string) []RegionInfo {
	infos := make([]RegionInfo, len(groups))
	var wg sync.WaitGroup
	sem := make(chan struct{}, regionProbeWorkers)
	for i := range groups {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			infos[i] = checkGroupRegion(groups[i], keywords)
		}(i)
	}
	wg.Wait()
	return infos
}

// runRegionChecks 执行地区检测；仍有出口探测失败时隔 delay 再补测，最多补测 rounds 轮。
// 轮到补测时若已有别的检测在跑（如手动触发）则让位。
func runRegionChecks(rounds int, delay time.Duration) RegionCheckResult {
	result, ok := CheckGroupRegions()
	for ; ok && result.Failed > 0 && rounds > 0; rounds-- {
		time.Sleep(delay)
		result, ok = CheckGroupRegions()
	}
	return result
}

// ScheduleRegionCheck 在延迟后后台执行地区检测（含补测）；已有检测在进行则让位。
func ScheduleRegionCheck(delay time.Duration) {
	go func() {
		time.Sleep(delay)
		if len(repository.ListProxyGroups()) > 0 {
			runRegionChecks(regionCatchUpRounds, regionCatchUpDelay)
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
				runRegionChecks(regionCatchUpRounds, regionCatchUpDelay)
			}
			time.Sleep(regionRecheckPeriod)
		}
	}()
}

// probeExitRegion 经指定代理访问探测端点，解析 loc=<国家码>，返回国家码与整次请求耗时（毫秒）。
// 能拿到出口地区即视为该出口"通"——这与实际调度走的是同一条链路（经代理访问 HTTPS 站点）。
// 错误信息不回显底层错误：其中可能带出代理地址与凭证。
func probeExitRegion(proxyURL string) (string, int64, error) {
	// {sid} 占位符在没有账号上下文时用固定值占位，仅用于探测。
	u, err := url.Parse(strings.ReplaceAll(strings.TrimSpace(proxyURL), "{sid}", "region-check"))
	if err != nil || u.Host == "" {
		return "", 0, errors.New("代理地址无效")
	}
	switch u.Scheme {
	case "http", "https", "socks5":
	case "socks5h":
		u.Scheme = "socks5"
	default:
		return "", 0, errors.New("该代理协议暂不支持地区检测")
	}
	transport := &http.Transport{Proxy: http.ProxyURL(u)}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: regionProbeTimeout}
	started := time.Now()
	resp, err := client.Get(regionTraceURL)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return "", 0, errors.New("出口超时")
		}
		return "", 0, errors.New("出口不可达")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, errors.New("探测端点返回异常")
	}
	scanner := bufio.NewScanner(io.LimitReader(resp.Body, regionTraceBodyLimit))
	for scanner.Scan() {
		code, found := strings.CutPrefix(scanner.Text(), "loc=")
		if !found {
			continue
		}
		code = strings.ToUpper(strings.TrimSpace(code))
		if len(code) == 2 && isASCIILetter(code[0]) && isASCIILetter(code[1]) {
			return code, time.Since(started).Milliseconds(), nil
		}
		break
	}
	return "", 0, errors.New("未能识别出口地区")
}
