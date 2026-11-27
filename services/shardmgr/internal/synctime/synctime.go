// Package synctime 让测试用 testing/synctest 的假时钟驱动 kcommon 的时间接口。
//
// 只给测试用：它 import 了 testing 和 testing/synctest，生产代码不得 import 本包。
//
// 用法：
//
//	synctime.RunWithSyncTestProvider(t, func(t *testing.T) {
//	    // 这里 kcommon.GetWallTimeMs / ScheduleRun / SleepMs 走的是 SyncTestProvider，
//	    // 推进时间直接用 time.Sleep 或 kcommon.SleepMs。
//	})
//
// 与 kcommon.FakeTimeProvider 的区别：FakeTimeProvider 靠"在途工作计数"猜系统何时安静，漏记一种
// 交接方式就会提前跳钟（research/2026-08-10-fake-time-quiescence、2026-11-26-solver-group-flaky）。
// synctest 由 runtime 判断 bubble 内所有 goroutine 都阻塞住了才跳钟，不需要任何人记账。
// 两者不能叠用。
package synctime

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xinkaiwang/shardmanager/libs/xklib/kcommon"
	"github.com/xinkaiwang/shardmanager/libs/xklib/kerror"
)

// bubbleEpochCeiling：早于它的 time.Now() 被认为是 synctest 的假时钟。
var bubbleEpochCeiling = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

// IsInBubble 报告当前 goroutine 是否运行在 synctest bubble 里。
//
// 这是一个 workaround。标准库没有公开的检测 API（runtime 内部的 internal/synctest.IsInBubble 外部
// 用不了）。这里依赖一个有文档、且实测过的事实（Go 1.25.0）：bubble 的时钟从 2000-01-01T00:00:00Z
// 起步，bubble 外是真实时间。
//
// 会判错的两种情况，都需要刻意为之：
//   - bubble 内累计 sleep 超过 20 个虚拟年 → 误判为 bubble 外；
//   - 机器的系统时钟早于 2020 年 → 误判为 bubble 内。
//
// 若将来标准库提供了公开 API，换掉这里的实现即可，调用方不变。
func IsInBubble() bool {
	return time.Now().Before(bubbleEpochCeiling)
}

// SyncTestProvider implements kcommon.TimeProvider on top of the bubble's fake clock.
//
// 它的每个方法底层都是真的 time 包——在 bubble 里那就是假时钟。与 SystemTimeProvider 的区别是它
// 只允许在 bubble 内构造和调用：从 bubble 外调用（泄漏自别的测试的 goroutine、或忘了包
// synctest.Test）会 panic，而不是悄悄退化成真实时间。
type SyncTestProvider struct {
	startTime time.Time // bubble 内的起点，GetMonoTimeMs 以它为零点
}

// NewSyncTestProvider 必须在 bubble 内调用。通常不直接用它，用 RunWithSyncTestProvider。
func NewSyncTestProvider() *SyncTestProvider {
	mustBeInBubble("NewSyncTestProvider")
	return &SyncTestProvider{startTime: time.Now()}
}

// RunWithSyncTestProvider 在一个 synctest bubble 里执行 fn，期间 kcommon 的当前 TimeProvider 是 SyncTestProvider。
// fn 返回前必须让它启动的 goroutine 全部退出，否则 synctest 以 deadlock 让测试失败。
func RunWithSyncTestProvider(t *testing.T, fn func(t *testing.T)) {
	synctest.Test(t, func(t *testing.T) {
		kcommon.RunWithTimeProvider(NewSyncTestProvider(), func() {
			fn(t)
		})
	})
}

func (provider *SyncTestProvider) GetWallTimeMs() int64 {
	mustBeInBubble("GetWallTimeMs")
	return time.Now().UnixMilli()
}

func (provider *SyncTestProvider) GetMonoTimeMs() int64 {
	mustBeInBubble("GetMonoTimeMs")
	return time.Since(provider.startTime).Milliseconds()
}

func (provider *SyncTestProvider) ScheduleRun(delayMs int, fn func()) {
	mustBeInBubble("ScheduleRun")
	time.AfterFunc(time.Duration(delayMs)*time.Millisecond, fn)
}

func (provider *SyncTestProvider) SleepMs(ctx context.Context, ms int) {
	mustBeInBubble("SleepMs")
	time.Sleep(time.Duration(ms) * time.Millisecond)
}

func mustBeInBubble(method string) {
	if !IsInBubble() {
		panic(kerror.Create("SyncTestProviderOutsideBubble",
			"SyncTestProvider used from a goroutine that is not in a synctest bubble: either synctime.RunWithSyncTestProvider is missing, or a goroutine leaked from another test is still calling kcommon time functions").
			With("method", method))
	}
}
