package solver

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/common"
	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/config"
	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/costfunc"
)

type synctestProbeSolver struct {
	calls       atomic.Int32
	firstCallMs atomic.Int64
	start       time.Time
}

func (ps *synctestProbeSolver) GetType() SolverType { return ST_SoftSolver }
func (ps *synctestProbeSolver) FindProposal(ctx context.Context, snapshot *costfunc.Snapshot) *costfunc.Proposal {
	if ps.calls.Add(1) == 1 {
		ps.firstCallMs.Store(time.Since(ps.start).Milliseconds())
	}
	return &costfunc.Proposal{SolverType: string(ST_SoftSolver), Gain: costfunc.Gain{HardScore: 1, SoftScore: 1.0}}
}

// Same scenario as TestSolverGroup_Basic, driven by testing/synctest instead of FakeTimeProvider.
func TestSynctestProbe_SolverGroupBasic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		snapshot := costfunc.NewSnapshot(ctx, config.CostfuncConfig{ShardCountCostEnable: true, ShardCountCostNorm: 2, WorkerMaxAssignments: 2})

		var received int
		var mu sync.Mutex
		group := NewSolverGroup(ctx, snapshot, func(ctx context.Context, proposal *costfunc.Proposal) common.EnqueueResult {
			mu.Lock()
			received++
			mu.Unlock()
			return common.ER_Enqueued
		})
		ps := &synctestProbeSolver{start: time.Now()}
		ps.firstCallMs.Store(-1)
		group.AddSolver(ctx, ps)

		mockProvider := &mockConfigProvider{}
		cfg := config.NewSolverConfig()
		cfg.SoftSolverConfig.RunPerMinute = 60
		mockProvider.OnSolverConfigChange(cfg)

		RunWithSolverConfigProvider(mockProvider, func() {
			time.Sleep(10 * time.Second)
			synctest.Wait()
			callsAtWait := ps.calls.Load()
			mu.Lock()
			proposalsAtWait := received
			mu.Unlock()

			time.Sleep(50 * time.Millisecond)
			synctest.Wait()
			callsAfter := ps.calls.Load()
			mu.Lock()
			proposalsAfter := received
			mu.Unlock()

			t.Logf("PROBE firstCallMs=%d callsAtWait=%d proposalsAtWait=%d callsAfter=%d proposalsAfter=%d",
				ps.firstCallMs.Load(), callsAtWait, proposalsAtWait, callsAfter, proposalsAfter)
		})
		group.StopAndWaitForExit()
	})
}
