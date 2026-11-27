# exp03-synctest-basic

写于运行之前（2026-11-26）。

## 目的

exp02 用"线程池记账"修掉了 SGF-001，但 SGF-002 的窗口还在，同类问题这不是第一次（FTQ-004）。
问：`testing/synctest`（Go 1.25）能否不靠任何记账就让这个测试确定，以及迁移的实际代价长什么样。
顺带回答：在 `go 1.23` 指令的模块里，只换工具链能否使用 `testing/synctest`。

## 方法

`synctest_probe_test.go`：把 `TestSolverGroup_Basic` 的主体放进 `synctest.Test`。

- 不用 `FakeTimeProvider`。`kcommon` 保持默认的 `SystemTimeProvider`，它调的 `time.AfterFunc` /
  `time.Now` 在 bubble 里就是假时钟。因此 exp02 加的 in-flight 记账在这个实验里不起作用（没有人读它），
  不需要撤掉修复。
- `time.Sleep(10 * time.Second)` 后 `synctest.Wait()`，读调用数和提案数；再 `time.Sleep(50ms)` 读一次。
- 结束前 `group.StopAndWaitForExit()`（synctest 要求 bubble 内 goroutine 全部退出）。
- mock solver 记录第一次被调用的时刻 `firstCallMs`（bubble 内时间，相对起点）。

工具链：`GOTOOLCHAIN=go1.25.0`，`services/shardmgr/go.mod` 的 `go 1.23` 不改。300 次，顺序，独立进程。

## 预期

- 能编译：标准库包的可用性取决于工具链而非 `go` 指令。**这条我没有把握**，文档未说明。
- 300/300 次 `callsAtWait > 0` 且 `proposalsAtWait == callsAtWait`；50ms 之后两者都不变
  （exp02 里只有 208/300 不变）。
- 调用次数是 `firstCallMs`（记为 j，初始抖动，`[0,6000)`）的确定函数：
  - j ≥ 1000：之后每 1000ms 一次，次数 = `floor((10000 - j) / 1000) + 1`，即 5~10。
  - j < 1000：第一轮 sleep 读到的还是 6000ms（watcher 第一次重算在 1000ms），之后每 1000ms，
    次数 = `1 + floor((10000 - j - 6000) / 1000) + 1`，即 5。
  - 恰好落在 10000ms 边界的那一次是否计入，我不确定，允许 ±1。
  - 对比：exp02 同样的 j 下次数在 3~9 之间浮动。
- 可能直接失败的地方（这正是要看的迁移代价）：
  - `StopAndWaitForExit` 之后仍有 bubble 内 goroutine 没退出 → synctest 报 deadlock。嫌疑：
    kmetrics / klogging 在 bubble 内懒启动的后台 goroutine。
  - `SystemTimeProvider.startTime` 是包初始化时（bubble 外，真实时间）取的，bubble 内 `time.Since`
    得到的是 2000 年减去现在，`GetMonoTimeMs` 为负。不影响这个测试的断言，记下来。

## 对比基准

exp02-threadpool-inflight-accounting（同一测试主体，FakeTimeProvider + 记账）。

## 运行

`./run.sh`，输出在 `result.log`。首次会下载 Go 1.25.0 工具链。
