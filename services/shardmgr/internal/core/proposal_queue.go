package core

import (
	"context"

	"github.com/xinkaiwang/shardmanager/libs/xklib/kerror"
	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/common"
	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/costfunc"
)

type ProposalQueue struct {
	parent       *ServiceState
	maxQueueSize int
	list         []*costfunc.Proposal
}

func NewProposalQueue(ss *ServiceState, maxQueueSize int) *ProposalQueue {
	return &ProposalQueue{
		parent:       ss,
		maxQueueSize: maxQueueSize,
		list:         nil,
	}
}

// EnqueueProposal 是 runloop 之外（solver 线程、测试）提交提案的唯一入口。
// ProposalQueue 及队列中的 Proposal 没有锁，只允许 runloop 触碰；这里把 Push
// 投进 runloop 并等结果，调用方阻塞到 runloop 处理完为止。
// 不得在 runloop 内调用（会自己等自己）——runloop 内直接用 ss.ProposalQueue.Push。
func (ss *ServiceState) EnqueueProposal(ctx context.Context, p *costfunc.Proposal) common.EnqueueResult {
	var result common.EnqueueResult
	ss.PostActionAndWait(func(ss *ServiceState) {
		result = ss.ProposalQueue.Push(ctx, p)
	}, "EnqueueProposal")
	return result
}

// Push: must be called in runloop. 从其它 goroutine 提交请用 ss.EnqueueProposal。
func (pq *ProposalQueue) Push(ctx context.Context, p *costfunc.Proposal) common.EnqueueResult {
	// drop if proposal gain is not enough
	if !p.GetEfficiency().IsGreaterThan(costfunc.NewGain(0, 0)) {
		return common.ER_LowGain
	}
	// insert
	isLast := pq.insertProposalWithOrder(p)
	if len(pq.list) <= pq.maxQueueSize {
		return common.ER_Enqueued
	}
	if isLast {
		pq.list = pq.list[:len(pq.list)-1]
		return common.ER_LowGain
	}
	// new proposal enqueue succ, but need to drop the last proposal
	result := common.ER_Enqueued
	lastItem := pq.list[len(pq.list)-1]
	lastItem.OnClose(ctx, common.ER_LowGain)
	pq.list = pq.list[:len(pq.list)-1]
	return result
}

// return true when the new proposal is added on the last position
func (pq *ProposalQueue) insertProposalWithOrder(p *costfunc.Proposal) bool {
	// insert proposal to the queue, ordering based on the gain, highest gain first
	for i := 0; i < len(pq.list); i++ {
		if p.GetEfficiency().IsGreaterThan(pq.list[i].GetEfficiency()) {
			pq.list = append(pq.list[:i], append([]*costfunc.Proposal{p}, pq.list[i:]...)...)
			return false
		}
	}
	pq.list = append(pq.list, p)
	return true
}

func (pq *ProposalQueue) IsEmpty() bool {
	return len(pq.list) == 0
}

func (pq *ProposalQueue) Size() int {
	return len(pq.list)
}

func (pq *ProposalQueue) Pop() *costfunc.Proposal {
	if len(pq.list) == 0 {
		ke := kerror.Create("ProposalQueue", "Pop empty queue")
		panic(ke)
	}
	p := pq.list[0]
	pq.list = pq.list[1:]
	return p
}

func (pq *ProposalQueue) Peak() *costfunc.Proposal {
	if len(pq.list) == 0 {
		ke := kerror.Create("ProposalQueue", "Peak empty queue")
		panic(ke)
	}
	return pq.list[0]
}
