# exp01-probe-state-at-return

写于运行之前（2026-11-26）。

## 目的

`solver.TestSolverGroup_Basic` 偶发失败（"应该生成了至少一个提案"，`0 > 0`）。基线上整包跑 40 次失败 1 次。
问：失败的那一刻，是 solver 根本没被调度到，还是调度了但结果还没传到断言处？

## 两个假设

- **H1 虚拟钟跑赢了没被计数的 goroutine。** `VirtualTimeForward` 只在 `InFlightWorkCount()>0`
  时冻结时钟，而这个计数只有 krunloop 记账。solver 的链路
  `定时回调 close(ch)` → DriverThread 醒来 → `ThreadPool.ch` → AgentThread → `FindProposal` → 回调
  全程不经过 krunloop。虚拟 10s 里堆上只有每秒一次的 `threadCountWatcher`，每跳一次只付 10µs
  grace，所以 `VirtualTimeForward(10s)` 的真实耗时是百微秒量级。断言在它返回后立刻读计数。
- **H2 调度参数导致 10s 内本就不该有任务。** `AddSolver` 发生在 mock provider 装上之前，第一次
  `threadCountWatcher` 读的是全局默认配置（RunPerMinute=10 → sleepPerLoopMs=6000），初始抖动
  在 `[0,6000)`。

## 方法

`probe_test.go` 复制 `TestSolverGroup_Basic` 的主体，不改任何生产代码，只加观测：

- mock solver 记录第一次 `FindProposal` 被调用时的虚拟时间 `firstCallVt`（相对起点的 ms）。
- `VirtualTimeForward(10s)` 返回的瞬间读 `callsAtReturn`、`proposalsAtReturn`。
- 然后真实 `time.Sleep(50ms)`，再读 `callsAfter`、`proposalsAfter`。
- 同时记录 `VirtualTimeForward` 的真实耗时 `vtfRealUs`。

文件名 `solver_group_aprobe_test.go` 排在 `solver_group_test.go` 之前，并且先跑
`TestSoftSolver_FindProposal`，使探针处在与原测试相同的包内上下文。每次一个独立进程，共 300 次，顺序执行。

## 预期

- H1 成立时：存在 `proposalsAtReturn == 0` 的运行，且这些运行 `proposalsAfter > 0`；`vtfRealUs` 的
  量级在 1ms 以下。失败时可能出现 `callsAtReturn > 0` 而 `proposalsAtReturn == 0`（`FindProposal`
  与回调之间隔着一次 debug 日志写）——原测试的失败输出只有 191 行那一条断言失败、192 行没报，
  与此一致。
- H2 成立时：`proposalsAtReturn == 0` 的运行里 `proposalsAfter` 仍为 0，`firstCallVt` 缺失。
- 我预期是 H1。300 次里 `proposalsAtReturn == 0` 的次数预计个位数（基线 1/40 ≈ 7~8 次）。
- `firstCallVt` 预期均匀分布在 `[0,6000)`；若失败集中在 `firstCallVt` 偏大的运行，说明剩余的
  真实时间窗口（剩余虚拟秒数 × 每跳成本）是决定因素。

## 对比基准

无（首个实验）。基线失败率来自主会话的手工观察：未改动代码整包 40 次失败 1 次，15 次失败 1 次。

## 运行

`./run.sh`，输出在 `result.log`。
