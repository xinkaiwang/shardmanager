# exp04-synctest-core-worker-crash

写于运行之前（2026-11-26）。

## 目的

exp03 证明 synctest 在 solver 包里可行。core 包才是迁移的大头：三个 runloop、三个 watcher、
ActionMinion、fake etcd、fake store。问：一个走 `AssembleSsAll` 的 core 测试搬到 synctest 之后，
(1) 能不能跑通并干净退出；(2) 结果是否确定；(3) 与同包里仍用 `FakeTimeProvider` 的旧测试能否共存。

## 方法

新增（都在 shardmgr 内，xklib 不动）：

- `internal/synctime`：`IsInBubble()`（用"bubble 时钟从 2000-01-01 起"这个事实判断）、
  `SyncTestProvider`（实现 `kcommon.TimeProvider`，只能在 bubble 内构造和使用，否则 panic）、
  `RunWithSyncTestProvider(t, fn)`（= `synctest.Test` + 构造 provider + `kcommon.RunWithTimeProvider`）。
- core 测试 helper `RunSyncTest(t, fn)`：在 bubble 内建 fake etcd / fake store，结束时停 `ServiceState`。
- `TestAssembleWorkerCrashDuringAddShard_SyncTest`：与 11-22 写的
  `TestAssembleWorkerCrashDuringAddShard` 同一场景（AddShard 下发后 worker 崩溃，观察 5s/30s/60s/120s），
  时间推进改为 `time.Sleep`。每个观察点前调 `synctest.Wait()`。

`services/shardmgr/go.mod`：`toolchain go1.25.0`，`go 1.23.0` 不变。

运行两种方式，各 100 次独立进程：

- **solo**：只跑新测试。
- **pkg**：跑整个 core 包（新测试与 47 个旧 FakeTime 测试同进程）。

每次记录新测试在四个观察点的 `{moveCount, workerState, workerExist, assignCount}`、是否通过、包是否通过。

## 预期

- solo：我预期**第一次跑不通**，要修一到两处才能过。最可能的两个原因：
  - bubble 内有 goroutine 在测试函数返回后没退出，synctest 报 deadlock。嫌疑按可能性排：
    fake etcd 的 watch 回放 goroutine、kmetrics 懒启动的东西、`SolverDriver.threadCountWatcher`
    （它不是 goroutine 而是自我重排的定时器，按文档不该阻止退出，但我没验证过）。
  - `SyncTestProvider` 的"必须在 bubble 内调用"检查被某个 bubble 外的 goroutine 触发。
- 跑通之后，solo 的四个观察点 100 次应当**逐字段相同**：
  5s → `{0, offline_draining_candidate, true, 1}`；30s 同；60s → `{0, "", false, 0}`；120s 同。
  （与 FakeTime 版本在 11-26 的输出一致。若 60s 这一点有出入，可能是 dirty purge 30s + dead 20s +
  housekeeping 5s 的边界落点不同，届时如实记录。）
- pkg：我预期会出问题。旧测试不停 FakeWorker、不保证 minion 退出，这些 bubble 外的泄漏 goroutine 之后
  调 `kcommon.ScheduleRun` 时，全局 provider 可能正好是新测试的 `SyncTestProvider`，触发"bubble 外调用"
  的 panic。若发生，这就是迁移成本的一个实测项，不在本实验内修。

## 对比基准

11-26 `TestAssembleWorkerCrashDuringAddShard`（FakeTimeProvider）的观察输出；exp03。

## 运行

`./run.sh`，输出在 `result.log`。为跑通所做的每一处修改记在 `result.log` 之外的 `fixes.md`
（按发生顺序，含修改前的报错）。
