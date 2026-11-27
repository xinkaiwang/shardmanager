package core

import (
	"context"
	"log/slog"

	"github.com/xinkaiwang/shardmanager/libs/cougar/cougarjson"
	"github.com/xinkaiwang/shardmanager/libs/xklib/kcommon"
	"github.com/xinkaiwang/shardmanager/libs/xklib/kerror"
	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/common"
	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/costfunc"
	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/data"
	"github.com/xinkaiwang/shardmanager/services/shardmgr/smgjson"
)

type ActionMinion struct {
	ss        *ServiceState
	moveState *MoveState
}

func NewActionMinion(ctx context.Context, ss *ServiceState, moveState *MoveState) *ActionMinion {
	minion := &ActionMinion{
		ss:        ss,
		moveState: moveState,
	}
	go minion.Run(ctx, ss)
	return minion
}

func (am *ActionMinion) Run(ctx context.Context, ss *ServiceState) {
	startMs := kcommon.GetWallTimeMs()
	ke := kcommon.TryCatchRun(ctx, func() {
		am.run(ctx)
	})
	elapseMs := kcommon.GetWallTimeMs() - startMs
	if ke != nil {
		costfunc.ProposalFailMetrics.GetTimeSequence(ctx, am.moveState.SolverType).Add(1)
		slog.ErrorContext(ctx, "Error",
			slog.String("event", "ActionMinion.Run"),
			slog.Any("error", ke),
			slog.Any("signature", am.moveState.Signature),
			slog.Any("proposalId", am.moveState.ProposalId),
			slog.Any("elapsedMs", elapseMs))
	} else {
		costfunc.ProposalSuccMetrics.GetTimeSequence(ctx, am.moveState.SolverType).Add(1)
		slog.InfoContext(ctx, "done",
			slog.String("event", "ActionMinion.Run"),
			slog.Any("signature", am.moveState.Signature),
			slog.Any("proposalId", am.moveState.ProposalId),
			slog.Any("elapsedMs", elapseMs))
	}
	ss.actionProvider.StoreActionNode(ctx, am.moveState.ProposalId, nil)
	failed := ke != nil
	ss.VisitServiceState(ctx, func(ss *ServiceState) {
		delete(ss.AllMoves, am.moveState.ProposalId)
		if failed {
			// 失败的 move 不回滚：已执行的动作留在 ss 里，由 solver 基于现状另找出路。
			// 但两份快照必须回到"现状"——future 在 accept 时已应用了整个 move，current 也
			// 不含这个 move 半途留下的 assignment。不重建的话 solver 看到的是"move 已成功"
			// 的世界，且下一次 annualCheck 在没有其它在途 move 时会因差异 os.Exit(1)。
			ss.reCreateSnapshotBatchManager.TryScheduleInternal(ctx, "moveFailed:"+string(am.moveState.ProposalId))
		}
	})
}

func (am *ActionMinion) run(ctx context.Context) {
	slog.InfoContext(ctx, "Started",
		slog.String("event", "ActionMinion"),
		slog.Any("signature", am.moveState.Signature),
		slog.Any("proposalId", am.moveState.ProposalId),
		slog.Any("actionCount", len(am.moveState.Actions)))
	for am.moveState.CurrentAction < len(am.moveState.Actions) {
		action := am.moveState.Actions[am.moveState.CurrentAction]
		slog.InfoContext(ctx, "RunAction",
			slog.String("event", "ActionMinion"),
			slog.Any("action", action),
			slog.Any("proposalId", am.moveState.ProposalId))
		switch action.ActionType {
		case smgjson.AT_RemoveFromRoutingAndSleep:
			am.actionRemoveFromRouting(ctx, am.moveState.CurrentAction)
		case smgjson.AT_AddToRouting:
			am.actionAddToRouting(ctx, am.moveState.CurrentAction)
		case smgjson.AT_AddShard:
			am.actionAddShard(ctx, am.moveState.CurrentAction)
		case smgjson.AT_DropShard:
			am.actionDropShard(ctx, am.moveState.CurrentAction)
		default:
			panic(kerror.Create("UnknownActionType", "unknown action type").With("proposalId", am.moveState.ProposalId).With("actionType", action.ActionType))
		}
		am.moveState.CurrentAction++
	}
}

// in case anything goes wrong, we will panic
func (am *ActionMinion) actionRemoveFromRouting(ctx context.Context, stepIdx int) {
	action := am.moveState.Actions[stepIdx]
	if action.ActionStage == smgjson.AS_NotStarted {
		workerFullId := action.From
		// step 1: remove from routing table
		succ := true
		var ke *kerror.Kerror
		am.ss.PostActionAndWait(func(ss *ServiceState) {
			ws := am.ss.FindWorkerStateByWorkerFullId(workerFullId)
			if ws == nil {
				succ = false
				ke = kerror.Create("SrcWorkerNotFound", "worker not found").With("workerFullId", workerFullId).With("proposalId", am.moveState.ProposalId)
				return
			}
			assign, ok := ss.AllAssignments[action.SrcAssignmentId]
			if !ok {
				succ = false
				ke = kerror.Create("AssignmentNotFound", "assignment not found").With("assignmentId", action.SrcAssignmentId).With("proposalId", am.moveState.ProposalId)
				return
			}
			// update routing table
			assign.ShouldInRoutingTable = false
			ss.FlushWorkerState(ctx, workerFullId, ws, FS_WorkerState|FS_Routing, "removeFromRouting")
		}, "actionRemoveFromRouting")
		if !succ {
			panic(ke)
		}
		action.ActionStage = smgjson.AS_Conducted
		am.ss.actionProvider.StoreActionNode(ctx, am.moveState.ProposalId, am.moveState.ToMoveStateJson("removeFromRouting"))
	}

	// step 2: sleep
	if action.SleepMs > 0 {
		kcommon.SleepMs(ctx, action.SleepMs)
	}
	action.ActionStage = smgjson.AS_Completed
}

func (am *ActionMinion) actionAddToRouting(ctx context.Context, stepIdx int) {
	status := AS_Unknown
	var ke *kerror.Kerror
	action := am.moveState.Actions[stepIdx]
	if action.ActionStage == smgjson.AS_NotStarted {
		workerFullId := action.To
		// step 1: add to routing table
		am.ss.PostActionAndWait(func(ss *ServiceState) {
			ws := am.ss.FindWorkerStateByWorkerFullId(workerFullId)
			if ws == nil {
				ke = kerror.Create("DestWorkerNotFound", "worker not found").With("workerFullId", workerFullId).With("proposalId", am.moveState.ProposalId)
				status = AS_Failed
				return
			}
			assign, ok := ss.AllAssignments[action.DestAssignmentId]
			if !ok {
				ke = kerror.Create("AssignmentNotFound", "assignment not found").With("assignmentId", action.DestAssignmentId).With("proposalId", am.moveState.ProposalId)
				status = AS_Failed
				return
			}
			// update routing table
			assign.ShouldInRoutingTable = true
			ss.FlushWorkerState(ctx, workerFullId, ws, FS_WorkerState|FS_Routing, "addToRouting")
			status = AS_Completed
		}, "actionAddToRouting")
		action.ActionStage = smgjson.AS_Completed
		am.ss.actionProvider.StoreActionNode(ctx, am.moveState.ProposalId, am.moveState.ToMoveStateJson("addToRouting"))
	}
	slog.InfoContext(ctx, "add to routing table",
		slog.String("event", "actionAddToRouting"),
		slog.Any("proposalId", am.moveState.ProposalId),
		slog.Any("worker", action.To),
		slog.Any("wallTime", kcommon.GetWallTimeMs()),
		slog.Any("status", status),
		slog.Any("stage", action.ActionStage))
	if status == AS_Failed {
		panic(ke)
	}
}

type ActionStatus string

const (
	AS_Unknown   ActionStatus = "Unknown"
	AS_Wait      ActionStatus = "Wait"
	AS_Completed ActionStatus = "Completed"
	AS_Failed    ActionStatus = "Failed"
)

func (am *ActionMinion) actionAddShard(ctx context.Context, stepIdx int) {
	status := AS_Unknown
	var signalBox *SignalBox
	action := am.moveState.Actions[stepIdx]
	// step 1: create shard
	if action.ActionStage == smgjson.AS_NotStarted {
		var ke *kerror.Kerror
		workerFullId := action.To
		am.ss.PostActionAndWait(func(ss *ServiceState) {
			// // snapshot (add replica)
			// snapshot := ss.GetSnapshotCurrentForClone().Clone()
			// {
			// 	shardSnap := snapshot.AllShards.GetOrPanic(action.ShardId)
			// 	replicaSnap := shardSnap.Replicas[action.DestReplicaIdx]
			// 	if replicaSnap == nil {
			// 		replicaSnap = costfunc.NewReplicaSnap(action.ShardId, action.DestReplicaIdx)
			// 		shardSnap.Replicas[action.DestReplicaIdx] = replicaSnap
			// 		newShardSnap := shardSnap.Clone()
			// 		newShardSnap.Replicas[action.DestReplicaIdx] = replicaSnap
			// 		snapshot.AllShards.Set(action.ShardId, newShardSnap)
			// 	}
			// }

			// ss
			shardId := data.ShardId(action.ShardId)
			shardState, ok := ss.AllShards[shardId]
			if !ok {
				ke = kerror.Create("ShardNotFound", "shard not found").With("shardId", shardId).With("proposalId", am.moveState.ProposalId)
				status = AS_Failed
				return
			}
			_, ok = ss.AllAssignments[action.DestAssignmentId]
			if ok {
				ke = kerror.Create("AssignmentAlreadyExist", "assignment already exist").With("assignmentId", action.DestAssignmentId).With("proposalId", am.moveState.ProposalId)
				status = AS_Failed
				return
			}
			workerState := ss.FindWorkerStateByWorkerFullId(workerFullId)
			if workerState == nil {
				ke = kerror.Create("DestWorkerNotFound", "worker not found").With("workerFullId", workerFullId).With("proposalId", am.moveState.ProposalId)
				status = AS_Failed
				return
			}
			replicaState, ok := shardState.Replicas[action.DestReplicaIdx]
			if !ok {
				// replica not exist yet, create it
				replicaState = NewReplicaState(action.ShardId, action.DestReplicaIdx)
				shardState.Replicas[action.DestReplicaIdx] = replicaState
			}
			// commit to snapshot+ss
			// ss.SetSnapshotCurrent(ctx, snapshot.Freeze(), "minion add shard")
			assign := NewAssignmentState(action.DestAssignmentId, shardId, action.DestReplicaIdx, workerFullId)
			assign.TargetState = cougarjson.CAS_Ready
			assign.ShouldInPilot = true
			ss.AllAssignments[action.DestAssignmentId] = assign
			replicaState.Assignments[action.DestAssignmentId] = common.Unit{}
			workerState.Assignments[action.ShardId] = action.DestAssignmentId
			ss.storeProvider.StoreShardState(shardId, shardState.ToJson())
			ss.FlushWorkerState(ctx, workerFullId, workerState, FS_WorkerState|FS_Pilot, "addShard")
			// wait on signal box
			signalBox = workerState.SignalBox
			status = AS_Wait
			slog.InfoContext(ctx, "add shard to worker",
				slog.String("event", "actionAddShard"),
				slog.Any("proposalId", am.moveState.ProposalId),
				slog.Any("worker", action.To),
				slog.Any("wallTime", kcommon.GetWallTimeMs()),
				slog.Any("status", status),
				slog.Any("assignmentId", action.DestAssignmentId))
		}, "actionAddShard")
		if status == AS_Failed {
			panic(ke)
		}
		action.ActionStage = smgjson.AS_Conducted
		am.ss.actionProvider.StoreActionNode(ctx, am.moveState.ProposalId, am.moveState.ToMoveStateJson("addShard"))
	}
	// step 2: wail until this assignment is ready (based on feedback from ephemeral node)
	slog.InfoContext(ctx, "wait for assignment to be ready",
		slog.String("event", "actionAddShard"),
		slog.Any("proposalId", am.moveState.ProposalId),
		slog.Any("worker", action.To),
		slog.Any("wallTime", kcommon.GetWallTimeMs()),
		slog.Any("status", status))
	var ke *kerror.Kerror
	for status == AS_Wait {
		loopId := kcommon.RandomString(ctx, 8)
		if signalBox != nil {
			select {
			case <-ctx.Done():
				status = AS_Failed
				panic(kerror.Create("ContextCanceled", "context canceled"))
			case <-signalBox.NotifyCh:
				slog.InfoContext(ctx, "wake up",
					slog.String("event", "actionAddShard"),
					slog.Any("proposalId", am.moveState.ProposalId),
					slog.Any("worker", action.To),
					slog.Any("wallTime", kcommon.GetWallTimeMs()),
					slog.Any("notifyReason", signalBox.NotifyReason),
					slog.Any("notifyId", signalBox.NofityId),
					slog.Any("loopId", loopId))
			}
		}
		var reason string
		am.ss.PostActionAndWait(func(ss *ServiceState) {
			// ss
			workerState, ok := ss.AllWorkers[action.To]
			if !ok {
				ke = kerror.Create("DestWorkerNotFound", "worker not found").With("workerFullId", action.To)
				status = AS_Failed
				return
			}
			if !workerState.IsGoodMoveTarget() {
				ke = kerror.Create("DestWorkerNotGood", "worker not suitable as target").With("workerFullId", action.To).With("state", workerState.State)
				status = AS_Failed
				return
			}
			signalBox = workerState.SignalBox
			assign, ok := ss.AllAssignments[action.DestAssignmentId]
			if !ok {
				reason = "assignment not found"
				return
			}
			if assign.CurrentConfirmedState == cougarjson.CAS_Ready {
				status = AS_Completed
				// apply to current snapshot
				ke = kcommon.TryCatchRun(ctx, func() {
					ss.ModifySnapshotCurrent(ctx, func(snap *costfunc.Snapshot) {
						action.ApplyToSnapshot(snap, costfunc.AM_Strict)
					}, action.String())
				})
				if ke != nil {
					reason = "apply to snapshot failed:" + ke.FullString()
					status = AS_Failed
					return
				}
				return
			}
			reason = "assignment not in ready state"
		}, "actionAddShardWait")

		slog.InfoContext(ctx, "loop end",
			slog.String("event", "actionAddShard"),
			slog.Any("error", ke),
			slog.Any("proposalId", am.moveState.ProposalId),
			slog.Any("worker", action.To),
			slog.Any("wallTime", kcommon.GetWallTimeMs()),
			slog.Any("loopId", loopId),
			slog.Any("reason", reason),
			slog.Any("status", status))
	}
	if status == AS_Failed {
		panic(ke)
	}
	action.ActionStage = smgjson.AS_Completed
	am.ss.actionProvider.StoreActionNode(ctx, am.moveState.ProposalId, am.moveState.ToMoveStateJson("addShardDone"))
}

func (workerState *WorkerState) IsGoodMoveTarget() bool {
	switch workerState.State {
	case data.WS_Online_healthy, data.WS_Online_shutdown_req:
		return true
	case data.WS_Offline_graceful_period:
		// 宽限期内 worker 可能回来（GracePeriodSecBeforeDrain），在途 move 继续等。
		// 宽限期一过进入 draining_candidate，即认定它不会回来，move 失效。
		return true
	default:
		return false
	}
}

func (am *ActionMinion) actionDropShard(ctx context.Context, stepIdx int) {
	status := AS_Unknown
	var signalBox *SignalBox
	var ke *kerror.Kerror
	action := am.moveState.Actions[stepIdx]
	// step 1: drop shard
	if action.ActionStage == smgjson.AS_NotStarted {
		workerFullId := action.From
		am.ss.PostActionAndWait(func(ss *ServiceState) {
			shardId := data.ShardId(action.ShardId)
			shardState, ok := ss.AllShards[shardId]
			if !ok {
				ke = kerror.Create("ShardNotFound", "shard not found").With("shardId", shardId)
				status = AS_Failed
				return
			}
			replicaState, ok := shardState.Replicas[action.SrcReplicaIdx]
			if !ok {
				ke = kerror.Create("ReplicaNotFound", "replica not found").With("shardId", shardId).With("replicaIdx", action.SrcReplicaIdx)
				status = AS_Failed
				return
			}
			if _, ok := replicaState.Assignments[action.SrcAssignmentId]; !ok {
				ke = kerror.Create("AssignmentNotFound", "assignment not found in replica").With("assignmentId", action.SrcAssignmentId)
				status = AS_Failed
				return
			}
			assign, ok := ss.AllAssignments[action.SrcAssignmentId]
			if !ok {
				ke = kerror.Create("AssignmentNotFound", "assignment not found").With("assignmentId", action.SrcAssignmentId)
				status = AS_Failed
				return
			}
			workerState := ss.FindWorkerStateByWorkerFullId(workerFullId)
			if workerState == nil {
				ke = kerror.Create("SrcWorkerNotFound", "worker not found").With("workerFullId", workerFullId)
				status = AS_Failed
				return
			}
			assign.ShouldInPilot = false
			assign.TargetState = cougarjson.CAS_Dropped
			if action.DeleteReplica {
				replicaState.LameDuck = true
			}
			ss.storeProvider.StoreShardState(shardId, shardState.ToJson())
			ss.FlushWorkerState(ctx, workerFullId, workerState, FS_Most, "dropShard")
			if workerState.IsOnline() { // in case worker is not online or already dropped, we don't need to wait for signal box
				if assign.CurrentConfirmedState != cougarjson.CAS_Dropped && assign.CurrentConfirmedState != cougarjson.CAS_Unknown {
					signalBox = workerState.SignalBox
				}
			}
			status = AS_Wait
		}, "actionDropShard")
		if status == AS_Failed {
			panic(ke)
		}
		action.ActionStage = smgjson.AS_Conducted
		am.ss.actionProvider.StoreActionNode(ctx, am.moveState.ProposalId, am.moveState.ToMoveStateJson("dropShard"))
	}
	// step 2: wail until drop assignment is completed (based on feedback from ephemeral node)
	for status == AS_Wait {
		if signalBox != nil {
			select {
			case <-ctx.Done():
				panic(kerror.Create("ContextCanceled", "context canceled"))
			case <-signalBox.NotifyCh:
				slog.InfoContext(ctx, "wake up",
					slog.String("event", "actionDropShard"),
					slog.Any("proposalId", am.moveState.ProposalId),
					slog.Any("worker", action.From),
					slog.Any("wallTime", kcommon.GetWallTimeMs()),
					slog.Any("notifyReason", signalBox.NotifyReason),
					slog.Any("notifyId", signalBox.NofityId))
			}
		}
		am.ss.PostActionAndWait(func(ss *ServiceState) {
			applyToSnapshot := func() {
				// remove from current snapshot
				ke = kcommon.TryCatchRun(ctx, func() {
					ss.ModifySnapshotCurrent(ctx, func(snap *costfunc.Snapshot) {
						action.ApplyToSnapshot(snap, costfunc.AM_Relaxed)
					}, action.String())
					// action.ApplyToSnapshot(ss.GetSnapshotCurrentForModify(ctx, action.String()), costfunc.AM_Relaxed)
				})
				if ke != nil {
					status = AS_Failed
				}
			}
			workerState, ok := ss.AllWorkers[action.From]
			if !ok {
				status = AS_Completed
				applyToSnapshot()
				return
			}
			assign, ok := ss.AllAssignments[action.SrcAssignmentId]
			if !ok {
				status = AS_Completed
				applyToSnapshot()
				return
			}
			if !workerState.IsOnline() {
				assign.CurrentConfirmedState = cougarjson.CAS_Dropped
				status = AS_Completed
				applyToSnapshot()
				return
			}
			if assign.CurrentConfirmedState == cougarjson.CAS_Dropped || assign.CurrentConfirmedState == cougarjson.CAS_Unknown {
				status = AS_Completed
				applyToSnapshot()
				return
			}
			signalBox = workerState.SignalBox
		}, "actionDropShardWait")
	}
	if status == AS_Failed {
		panic(ke)
	}
	action.ActionStage = smgjson.AS_Completed
	am.ss.actionProvider.StoreActionNode(ctx, am.moveState.ProposalId, am.moveState.ToMoveStateJson("dropShardDone"))
}

// ActionEvent implements IEvent
type ActionEvent struct {
	createTimeMs int64 // time when the event was created
	name         string
	fn           func(ss *ServiceState)
}

func NewActionEvent(fn func(ss *ServiceState), name string) *ActionEvent {
	return &ActionEvent{
		createTimeMs: kcommon.GetWallTimeMs(),
		fn:           fn,
		name:         name,
	}
}

func (ae *ActionEvent) GetCreateTimeMs() int64 {
	return ae.createTimeMs
}
func (ae *ActionEvent) GetName() string {
	return ae.name
}

func (ae *ActionEvent) Process(ctx context.Context, ss *ServiceState) {
	ae.fn(ss)
}
