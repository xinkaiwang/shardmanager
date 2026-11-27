package core

import (
	"context"
	"testing"

	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/config"
	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/data"
	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/etcdprov"
	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/shadow"
	"github.com/xinkaiwang/shardmanager/services/shardmgr/internal/synctime"
)

// RunSyncTest 是 synctest 风格测试的入口，与 FakeTime 风格的 NewFakeTimeTestSetup + setup.RunWith 并列。
//
// 区别：
//   - 时钟是 synctest 的假时钟。推进时间用 time.Sleep / kcommon.SleepMs，没有 VirtualTimeForward；
//     setup.FakeTime 为 nil。
//   - fake etcd / fake store 在 bubble 内创建（它们的 channel 必须属于 bubble）。
//   - 传给 fn 的 ctx 在测试结束时被取消。启动 ServiceState 必须用它而不是 context.Background()：
//     FakeEtcdProvider.WatchByPrefix 为每个 watch 起一个等 ctx.Done() 的清理 goroutine，ctx 永不取消
//     它就永不退出，synctest 报 deadlock（exp04 fixes.md #1）。
//   - fn 返回后这里负责停掉 ServiceState；fn 自己启动的其它 goroutine（如 FakeWorker）要自己停，
//     否则 synctest 以 deadlock 让测试失败。
func RunSyncTest(t *testing.T, fn func(t *testing.T, ctx context.Context, setup *FakeTimeTestSetup)) {
	synctime.RunWithSyncTestProvider(t, func(t *testing.T) {
		shadow.ResetEtcdStore()
		etcdprov.ResetEtcdProvider()
		ctx, cancel := context.WithCancel(context.Background())
		setup := &FakeTimeTestSetup{
			ctx:                  ctx,
			FakeEtcd:             etcdprov.NewFakeEtcdProvider(),
			FakeStore:            shadow.NewFakeEtcdStore(),
			FakeSnapshotListener: NewFakeSnapshotListener(),
			PathManager:          config.NewPathManager(),
			StatefulType:         data.ST_MEMORY,
		}
		etcdprov.RunWithEtcdProvider(setup.FakeEtcd, func() {
			shadow.RunWithEtcdStore(setup.FakeStore, func() {
				defer func() {
					// 先停 ServiceState（按数据流方向拆除），再取消 ctx 收掉 fake etcd 的 watch 清理 goroutine
					if setup.ServiceState != nil {
						setup.ServiceState.StopAndWaitForExit(context.Background())
					}
					cancel()
				}()
				fn(t, ctx, setup)
			})
		})
	})
}
