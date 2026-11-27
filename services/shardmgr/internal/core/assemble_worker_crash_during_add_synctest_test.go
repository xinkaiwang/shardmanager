package core

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/xinkaiwang/shardmanager/libs/cougar/cougarjson"
	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/config"
	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/data"
)

// 与 TestAssembleWorkerCrashDuringAddShard 同一场景，时钟改由 testing/synctest 驱动。
func TestAssembleWorkerCrashDuringAddShard_SyncTest(t *testing.T) {
	RunSyncTest(t, func(t *testing.T, ctx context.Context, setup *FakeTimeTestSetup) {
		setup.SetupBasicConfig(ctx,
			config.WithSolverConfig(func(sc *config.SolverConfig) {
				sc.SoftSolverConfig.SolverEnabled = false
				sc.AssignSolverConfig.SolverEnabled = true
				sc.UnassignSolverConfig.SolverEnabled = false
			}),
			config.WithFaultToleranceConfig(func(ft *config.FaultToleranceConfig) {
				ft.GracePeriodSecBeforeDrain = 0
				ft.GracePeriodSecBeforeDirtyPurge = 30
			}),
		)

		type observation struct {
			moveCount   int
			workerState data.WorkerStateEnum
			workerExist bool
			assignCount int
		}
		observe := func() observation {
			synctest.Wait() // 所有 goroutine 都停稳了再读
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

		setup.SetShardPlan(ctx, []string{"shard_1"})
		ss := AssembleSsAll(ctx, "TestAssembleWorkerCrashDuringAddShard_SyncTest")
		setup.ServiceState = ss

		// worker-1 上线，但从不确认任何 assignment
		workerFullId, _ := setup.CreateAndSetWorkerEph(t, "worker-1", "session-1", "localhost:8080")

		waitSucc, _ := setup.WaitUntilPilotNode(t, workerFullId, func(pnj *cougarjson.PilotNodeJson) (bool, string) {
			if pnj == nil || len(pnj.Assignments) == 0 {
				return false, "pilot 里还没有 assignment"
			}
			return true, ""
		}, 30*1000, 500)
		assert.True(t, waitSucc, "AddShard 应该已下发")
		before := observe()
		t.Logf("OBS before: %+v", before)
		assert.Equal(t, 1, before.moveCount, "应有 1 个在途 move 在等 worker 确认")

		// worker-1 崩溃
		setup.UpdateEphNode(workerFullId, func(*cougarjson.WorkerEphJson) *cougarjson.WorkerEphJson { return nil })

		total := 0
		for _, sec := range []int{5, 25, 30, 60} { // 累计 5s / 30s / 60s / 120s
			time.Sleep(time.Duration(sec) * time.Second)
			total += sec
			t.Logf("OBS +%ds: %+v", total, observe())
		}

		after := observe()
		assert.Equal(t, 0, after.moveCount, "宽限期过后，等崩溃 worker 确认的 move 应该已经失效并结束")
	})
}
