package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"claude2api/internal/config"
)

const (
	// mihomoTestTimeout 单次配置校验的超时。
	mihomoTestTimeout = 10 * time.Second
	// mihomoStartSettle 是启动后确认进程存活的观察窗口：配置加载失败时 mihomo 会在
	// 启动后立刻退出。
	mihomoStartSettle = 1500 * time.Millisecond
	// mihomoTestErrorMax 是校验失败原因的保留长度上限。
	mihomoTestErrorMax = 300
)

func mihomoDir() string {
	return filepath.Join(config.DataDir(), "mihomo")
}

// MihomoConfigPath 返回生成的 mihomo 配置文件路径。
func MihomoConfigPath() string {
	return filepath.Join(mihomoDir(), "config.yaml")
}

// MihomoConfigExists 判断此前是否同步过订阅（已生成 mihomo 配置）。
func MihomoConfigExists() bool {
	_, err := os.Stat(MihomoConfigPath())
	return err == nil
}

// WriteMihomoConfig 生成并落盘 mihomo 配置文件（含节点凭证，仅属主可读）。
func WriteMihomoConfig(nodes []MihomoNode) error {
	if err := os.MkdirAll(mihomoDir(), 0o755); err != nil {
		return fmt.Errorf("创建 mihomo 目录失败: %w", err)
	}
	return os.WriteFile(MihomoConfigPath(), GenerateMihomoConfig(nodes), 0o600)
}

// ValidateMihomoNodes 在应用配置前让内置 mihomo 做配置校验（-t 模式，不联网、不监听端口），
// 返回可加载的节点与被剔除的节点名。
//
// mihomo 加载配置是"全有或全无"：一个节点的类型不受支持，整个进程都起不来，所有出口
// 一起失效。所以整份配置校验不过时逐节点定位，把加载不了的剔除，其余照常可用；
// 剔除后仍不过（单个都正常、合在一起冲突）则报错，调用方不得应用。
func ValidateMihomoNodes(nodes []MihomoNode) (kept []MihomoNode, dropped []string, err error) {
	bin, err := exec.LookPath("mihomo")
	if err != nil {
		return nil, nil, errors.New("容器内未找到 mihomo 二进制")
	}
	if wholeErr := mihomoTestConfig(bin, GenerateMihomoConfig(nodes)); wholeErr != nil {
		slog.Warn("[mihomo] 整份配置未通过校验，逐节点定位", "err", wholeErr)
	} else {
		return nodes, nil, nil
	}
	kept = make([]MihomoNode, 0, len(nodes))
	for _, node := range nodes {
		if err := mihomoTestConfig(bin, GenerateMihomoConfig([]MihomoNode{node})); err != nil {
			slog.Warn("[mihomo] 节点无法加载，已剔除", "node", node.Name, "err", err)
			dropped = append(dropped, node.Name)
			continue
		}
		kept = append(kept, node)
	}
	if len(kept) == 0 {
		return nil, dropped, errors.New("订阅中的节点都无法被内置 mihomo 加载，未应用")
	}
	if err := mihomoTestConfig(bin, GenerateMihomoConfig(kept)); err != nil {
		return nil, dropped, errors.New("生成的 mihomo 配置未通过校验，已取消同步（现有配置与进程未改动）")
	}
	return kept, dropped, nil
}

// mihomoTestConfig 让内置 mihomo 以校验模式检查一份配置。校验在独立的临时目录里进行，
// 不碰运行中实例的数据；临时配置含节点凭证，仅属主可读，用完即删。
func mihomoTestConfig(bin string, conf []byte) error {
	dir, err := os.MkdirTemp(config.DataDir(), "mihomo-check-")
	if err != nil {
		return fmt.Errorf("创建校验目录失败: %w", err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, conf, 0o600); err != nil {
		return fmt.Errorf("写入校验配置失败: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), mihomoTestTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "-t", "-f", path, "-d", dir).CombinedOutput()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return errors.New("mihomo 配置校验超时")
	}
	return fmt.Errorf("mihomo 配置校验未通过：%s", mihomoErrorLines(out))
}

// mihomoErrorLines 提取 mihomo 日志里的错误原因（节点名、不支持的类型等加载失败的原因）。
func mihomoErrorLines(out []byte) string {
	var reasons []string
	for _, line := range strings.Split(string(out), "\n") {
		if !strings.Contains(line, "level=error") && !strings.Contains(line, "level=fatal") {
			continue
		}
		if _, msg, found := strings.Cut(line, "msg="); found {
			reasons = append(reasons, strings.Trim(strings.TrimSpace(msg), `"`))
		}
	}
	if len(reasons) == 0 {
		return "（mihomo 未给出原因）"
	}
	joined := strings.Join(reasons, "；")
	if len(joined) > mihomoTestErrorMax {
		joined = joined[:mihomoTestErrorMax] + "…"
	}
	return joined
}

var (
	mihomoMu     sync.Mutex
	mihomoCancel context.CancelFunc
	// mihomoExited 在进程退出时关闭；为 nil 表示当前没有由我们拉起的进程。
	mihomoExited chan struct{}
)

// MihomoRunning 报告内置 mihomo 子进程是否存活。
func MihomoRunning() bool {
	mihomoMu.Lock()
	defer mihomoMu.Unlock()
	return mihomoRunningLocked()
}

// mihomoRunningLocked 依据"退出信号是否已发出"判断存活。不读 cmd.ProcessState：
// 那个字段由回收 goroutine 无锁写入，读它属于数据竞争。
func mihomoRunningLocked() bool {
	if mihomoCancel == nil {
		return false
	}
	select {
	case <-mihomoExited:
		return false
	default:
		return true
	}
}

// EnsureMihomoRunning 启动内置 mihomo（已运行则跳过），并确认进程没有启动即退出。
func EnsureMihomoRunning() error {
	mihomoMu.Lock()
	defer mihomoMu.Unlock()
	if mihomoRunningLocked() {
		return nil
	}
	if _, err := os.Stat(MihomoConfigPath()); err != nil {
		return errors.New("mihomo 配置不存在，请先同步订阅")
	}
	bin, err := exec.LookPath("mihomo")
	if err != nil {
		return errors.New("容器内未找到 mihomo 二进制")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, "-f", MihomoConfigPath(), "-d", mihomoDir())
	logFile, err := os.OpenFile(filepath.Join(mihomoDir(), "mihomo.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err == nil {
		cmd.Stdout = logFile
		cmd.Stderr = logFile
	}
	if err := cmd.Start(); err != nil {
		cancel()
		if logFile != nil {
			_ = logFile.Close()
		}
		return fmt.Errorf("启动 mihomo 失败: %w", err)
	}
	exited := make(chan struct{})
	go func() {
		// 回收子进程退出状态，避免僵尸。
		waitErr := cmd.Wait()
		close(exited)
		if logFile != nil {
			_ = logFile.Close()
		}
		if waitErr != nil && ctx.Err() == nil {
			slog.Warn("[mihomo] 进程异常退出", "err", waitErr)
		} else {
			slog.Info("[mihomo] 进程退出")
		}
	}()
	// 配置加载失败时 mihomo 启动后立刻退出：此时不能报告启动成功，否则界面显示
	// "同步完成"，实际所有出口都不可达。
	select {
	case <-exited:
		cancel()
		return errors.New("mihomo 启动后立即退出，详见 data/mihomo/mihomo.log")
	case <-time.After(mihomoStartSettle):
	}
	mihomoCancel, mihomoExited = cancel, exited
	slog.Info("[mihomo] 已启动", "pid", cmd.Process.Pid)
	return nil
}

// RestartMihomo 重启内置 mihomo（配置变更后必须重启才能生效）。
func RestartMihomo() error {
	StopMihomo()
	time.Sleep(200 * time.Millisecond) // 等端口释放
	return EnsureMihomoRunning()
}

// StopMihomo 停止内置 mihomo 子进程。
func StopMihomo() {
	mihomoMu.Lock()
	defer mihomoMu.Unlock()
	if mihomoCancel != nil {
		mihomoCancel()
		mihomoCancel, mihomoExited = nil, nil
	}
}
