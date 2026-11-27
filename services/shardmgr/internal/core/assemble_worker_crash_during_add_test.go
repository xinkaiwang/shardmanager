package core

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/xinkaiwang/shardmanager/libs/cougar/cougarjson"
	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/config"
	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/data"
)

// 场景：AddShard 已下发给 worker-1，minion 在等它确认 ready，此时 worker-1 崩溃（eph 消失），
// 且再也不回来。期望：这个 move 应当失效并结束，释放 AllMoves 里的名额。
func TestAssembleWorkerCrashDuringAddShard(t *testing.T) {
	ctx := context.Background()

	setup := NewFakeTimeTestSetup(t)
	setup.SetupBasicConfig(ctx,
		config.WithSolverConfig(func(sc *config.SolverConfig) {
			sc.SoftSolverConfig.SolverEnabled = false
			sc.AssignSolverConfig.SolverEnabled = true
			sc.UnassignSolverConfig.SolverEnabled = false
		}),
		config.WithFaultToleranceConfig(func(ft *config.FaultToleranceConfig) {
			ft.GracePeriodSecBeforeDrain = 0
			ft.GracePeriodSecBeforeDirtyPurge = 30 // 默认 24h；缩短以便观察 dirty purge 之后的情况
		}),
	)

	type observation struct {
		moveCount   int
		workerState data.WorkerStateEnum
		workerExist bool
		assignCount int
	}
	observe := func() observation {
		var ob observation
		setup.safeAccessServiceState(func(ss *ServiceState) {
			ob.moveCount = len(ss.AllMoves)
			ob.assignCount = len(ss.AllAssignments)
			for _, ws := range ss.AllWorkers {
				ob.workerExist = true
				ob.workerState = ws.State
			}
		})
		return ob
	}

	setup.RunWith(func() {
		setup.SetShardPlan(ctx, []string{"shard_1"})
		ss := AssembleSsAll(ctx, "TestAssembleWorkerCrashDuringAddShard")
		setup.ServiceState = ss

		// worker-1 上线，但从不确认任何 assignment（eph 里始终没有 asgs）
		workerFullId, _ := setup.CreateAndSetWorkerEph(t, "worker-1", "session-1", "localhost:8080")

		// 等 AddShard 下发：pilot 里出现 shard_1
		waitSucc, _ := setup.WaitUntilPilotNode(t, workerFullId, func(pnj *cougarjson.PilotNodeJson) (bool, string) {
			if pnj == nil || len(pnj.Assignments) == 0 {
				return false, "pilot 里还没有 assignment"
			}
			return true, ""
		}, 30*1000, 500)
		assert.True(t, waitSucc, "AddShard 应该已下发")
		before := observe()
		t.Logf("崩溃前: %+v", before)
		assert.Equal(t, 1, before.moveCount, "应有 1 个在途 move 在等 worker 确认")

		// worker-1 崩溃
		setup.UpdateEphNode(workerFullId, func(*cougarjson.WorkerEphJson) *cougarjson.WorkerEphJson { return nil })

		for _, sec := range []int{5, 25, 30, 60} { // 累计 5s / 30s / 60s / 120s
			setup.FakeTime.VirtualTimeForward(ctx, sec*1000)
			t.Logf("崩溃后再过 %ds: %+v", sec, observe())
		}

		// 走到这里本身也是断言：120s 内经过了数次 annualCheck，且没有其它在途 move。
		// move 失败后若快照没有重建，annualCheck 会因差异 os.Exit(1)，整个测试进程直接退出。
		after := observe()
		assert.Equal(t, 0, after.moveCount, "宽限期过后，等崩溃 worker 确认的 move 应该已经失效并结束")
	})
}
