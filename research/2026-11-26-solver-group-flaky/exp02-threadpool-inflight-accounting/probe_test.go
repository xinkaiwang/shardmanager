package solver

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xinkaiwang/shardmanager/libs/xklib/kcommon"
	"github.com/xinkaiwang/shardmanager/libs/xklib/klogging"
	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/common"
	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/config"
	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/costfunc"
)

type probeSolver struct {
	calls       atomic.Int32
	firstCallVt atomic.Int64 // virtual ms since start; -1 = never
	startVt     int64
}

func (ps *probeSolver) GetType() SolverType { return ST_SoftSolver }
func (ps *probeSolver) FindProposal(ctx context.Context, snapshot *costfunc.Snapshot) *costfunc.Proposal {
	if ps.calls.Add(1) == 1 {
		ps.firstCallVt.Store(kcommon.GetMonoTimeMs() - ps.startVt)
	}
	return &costfunc.Proposal{SolverType: string(ST_SoftSolver), Gain: costfunc.Gain{HardScore: 1, SoftScore: 1.0}}
}

// Same body as TestSolverGroup_Basic, plus observation. No production code is changed.
func TestProbe_SolverGroupBasic(t *testing.T) {
	ctx := context.Background()
	klogging.InitDefaultPropagator()
	slog.SetDefault(slog.New(klogging.NewHandler(&klogging.HandlerOptions{Level: klogging.ParseLevel("debug"), Format: "text"})))

	const startVt = int64(1234500000000)
	fakeTime := kcommon.NewFakeTimeProvider(startVt)
	kcommon.RunWithTimeProvider(fakeTime, func() {
		snapshot := costfunc.NewSnapshot(ctx, config.CostfuncConfig{ShardCountCostEnable: true, ShardCountCostNorm: 2, WorkerMaxAssignments: 2})

		var received int
		var mu sync.Mutex
		group := NewSolverGroup(ctx, snapshot, func(ctx context.Context, proposal *costfunc.Proposal) common.EnqueueResult {
			mu.Lock()
			received++
			mu.Unlock()
			return common.ER_Enqueued
		})
		ps := &probeSolver{startVt: startVt}
		ps.firstCallVt.Store(-1)
		group.AddSolver(ctx, ps)

		mockProvider := &mockConfigProvider{}
		cfg := config.NewSolverConfig()
		cfg.SoftSolverConfig.RunPerMinute = 60
		mockProvider.OnSolverConfigChange(cfg)

		RunWithSolverConfigProvider(mockProvider, func() {
			realStart := time.Now()
			fakeTime.VirtualTimeForward(ctx, 10*1000)
			vtfRealUs := time.Since(realStart).Microseconds()

			callsAtReturn := ps.calls.Load()
			mu.Lock()
			proposalsAtReturn := received
			mu.Unlock()

			time.Sleep(50 * time.Millisecond)

			callsAfter := ps.calls.Load()
			mu.Lock()
			proposalsAfter := received
			mu.Unlock()

			t.Logf("PROBE vtfRealUs=%d firstCallVt=%d callsAtReturn=%d proposalsAtReturn=%d callsAfter=%d proposalsAfter=%d",
				vtfRealUs, ps.firstCallVt.Load(), callsAtReturn, proposalsAtReturn, callsAfter, proposalsAfter)
		})
	})
}
