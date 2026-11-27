# exp02-threadpool-inflight-accounting

写于运行之前（2026-11-26）。

## 目的

exp01 证实了 H1：`VirtualTimeForward(10s)` 返回时 300 次里有 38 次还没收到任何提案，50ms 后全部收到。
问：把 ThreadPool 的任务计入 in-flight 计数（入队 +1，`Execute` 返回后 -1），能消除多少？

## 方法

生产代码改动只有 `services/shardmgr/internal/solver/thread_pool.go`：`EnqueueTask` 里
`InFlightWorkAdd()`，`AgentThread.run` 在 `Execute` 之后 `InFlightWorkDone()`，线程退出时清点
未执行的任务。探针与 exp01 逐字节相同（`probe_test.go` 是副本），同样 300 次、顺序、独立进程。

## 预期

- `proposalsAtReturn == 0`：从 38/300 降到 **≤ 3/300**。不预期到 0，因为还剩一个没被计数的窗口：
  定时回调 `close(ch)` 之后、DriverThread 被调度到并调用 `EnqueueTask` 之前。只有第一次唤醒
  落在这个窗口且之后所有跳钟都抢在它前面才会得到 0，概率应当远小于之前。
- `callsAfter`（10 个虚拟秒内 solver 被调用的次数）：exp01 是 1~5 次，中位 2。预期升到 **4~10 次**。
  算法：初始抖动 `j ∈ [0,6000)`；之后每轮 sleep 1000ms（`j < 1000` 时第一轮是 6000ms）。
- `callsAtReturn == callsAfter` 且 `proposalsAtReturn == proposalsAfter` 的比例应接近 100%
  （返回时已经没有在途的 solver 工作）。exp01 里这个比例明显低于 100%。
- `vtfRealUs` 变大：时钟现在要等 solver 任务（含一次 debug 日志写）。预期中位数从 580µs 升到 1ms 以上。

## 对比基准

exp01-probe-state-at-return。

## 运行

`./run.sh`，输出在 `result.log`。
