# exp04：为跑通所做的修改（按发生顺序）

## #1 fake etcd 的 watch 清理 goroutine 永不退出

第一次 solo 运行：四个观察点的值全部符合预期，但测试以

```
panic: deadlock: main bubble goroutine has exited but blocked goroutines remain
goroutine 66 [chan receive (nil chan) (durable), synctest bubble 1]:
  etcdprov.(*FakeEtcdProvider).WatchByPrefix.func1()  fake_etcd_provider.go:202
goroutine 41 [chan receive (nil chan) (durable), synctest bubble 1]:
  etcdprov.(*FakeEtcdProvider).WatchByPrefix.func1()  fake_etcd_provider.go:202
```

失败。`FakeEtcdProvider.WatchByPrefix` 为每个 watch 起一个 `<-ctx.Done()` 的清理 goroutine。测试传的是
`context.Background()`，它的 Done channel 是 nil，goroutine 永远不退出。三个 watcher 里泄漏两个
（WorkerEphWatcher、ServiceConfigWatcher）；ShardPlanWatcher 自己包了一层可取消的 ctx，所以没泄漏。

这在预期里列为头号嫌疑（"fake etcd 的 watch 回放 goroutine"），具体是清理 goroutine 而不是回放 goroutine。

修改：只动测试 helper。`RunSyncTest` 创建可取消的 ctx 传给 fn，测试用它调 `AssembleSsAll`；结束时先
`StopAndWaitForExit` 再 `cancel()`。生产代码和 FakeEtcdProvider 未改。

旧的 FakeTime 测试同样泄漏这两个 goroutine（每个测试两个），只是没人检查。

## 之后没有再需要修改

#1 之后 solo 与整包运行均一次通过。
