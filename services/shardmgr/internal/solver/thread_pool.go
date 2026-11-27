package solver

import (
	"context"

	"log/slog"
	"os"

	"github.com/xinkaiwang/shardmanager/libs/xklib/kcommon"
	"github.com/xinkaiwang/shardmanager/libs/xklib/kmetrics"
)

var (
	ThreadPoolElapsedMsMetrics = kmetrics.CreateKmetric(context.Background(), "thread_pool_elapsed_ms", "desc", []string{"name", "event"})
)

type Task interface {
	GetName() string
	Execute()
}

type ThreadPool struct {
	name         string
	agentThreads []*AgentThread
	ch           chan Task
}

// NewThreadPool: name is used for logging/metrics purposes only
func NewThreadPool(ctx context.Context, threadNum int, name string) *ThreadPool {
	tp := &ThreadPool{
		name: name,
		ch:   make(chan Task, 1000),
	}
	tp.agentThreads = make([]*AgentThread, threadNum)
	for i := 0; i < threadNum; i++ {
		tp.agentThreads[i] = NewAgentThread(ctx, tp)
	}
	return tp
}

// EnqueueTask 把任务交给 AgentThread。任务从入队到 Execute 返回期间计入
// kcommon 的 in-flight 计数：虚拟时间测试据此冻结时钟，等 solver 算完再往前走。
// 不记账的话，FakeTimeProvider 看不见线程池里的工作，10s 虚拟时间只花几百微秒
// 真实时间就跑完，solver 来不及被调度（research/2026-11-26-solver-group-flaky）。
// 生产开销：每个任务两次原子加。
func (tp *ThreadPool) EnqueueTask(task Task) {
	kcommon.InFlightWorkAdd() // 与 AgentThread.run 的 InFlightWorkDone 配平
	tp.ch <- task
}

func (tp *ThreadPool) Stop() {
	for _, td := range tp.agentThreads {
		td.Stop()
	}
}
func (tp *ThreadPool) WaitForExit() {
	for _, td := range tp.agentThreads {
		td.WaitForExit()
	}
}

func (tp *ThreadPool) StopAndWaitForExit() {
	for _, td := range tp.agentThreads {
		td.Stop()
	}
	for _, td := range tp.agentThreads {
		td.WaitForExit()
	}
}

type AgentThread struct {
	parent  *ThreadPool
	cancel  context.CancelFunc
	stopped chan struct{}
}

func NewAgentThread(ctx context.Context, parent *ThreadPool) *AgentThread {
	td := &AgentThread{
		parent:  parent,
		stopped: make(chan struct{}),
	}
	go td.Run(ctx)
	return td
}

func (td *AgentThread) Run(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	td.cancel = cancel
	err := kcommon.TryCatchRun(ctx, func() {
		td.run(ctx)
	})
	if err != nil {
		slog.ErrorContext(ctx, "exit with panic", slog.String("event", "AgentThreadRun"), slog.Any("err", err))
		os.Exit(1)
	}
	close(td.stopped)
}

func (td *AgentThread) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			td.discardPendingTasks()
			return
		case task := <-td.parent.ch:
			taskName := task.GetName()
			startTime := kcommon.GetMonoTimeMs()
			task.Execute()
			elapsedMs := kcommon.GetMonoTimeMs() - startTime
			ThreadPoolElapsedMsMetrics.GetTimeSequence(ctx, td.parent.name, taskName).Add(elapsedMs)
			// 减数必须在 Execute 之后：Execute 内投递的后续工作（如 EnqueueProposal 进
			// runloop）先各自记上账，这里才归还，计数不会中途掉到零。
			kcommon.InFlightWorkDone()
		}
	}
}

// discardPendingTasks 在线程退出时清点已入队但不会再被执行的任务，归还它们的 in-flight
// 计数。漏还一个，虚拟时钟就永久冻结（FakeTimeInFlightStuck）。
// 已知缺口：所有 AgentThread 退出之后才入队的任务无人清点；SolverGroup.StopAndWaitForExit
// 先停 driver 再停线程池，正常停机路径上不会发生。
func (td *AgentThread) discardPendingTasks() {
	for {
		select {
		case <-td.parent.ch:
			kcommon.InFlightWorkDone()
		default:
			return
		}
	}
}

func (td *AgentThread) Stop() {
	if td.cancel != nil {
		td.cancel()
		td.cancel = nil
	}
}

func (td *AgentThread) WaitForExit() {
	// 等待线程停止
	<-td.stopped
}
