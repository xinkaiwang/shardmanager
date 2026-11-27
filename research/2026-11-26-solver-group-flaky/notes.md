# TestSolverGroup_Basic 偶发失败的根因

2026-11-26。问题编号前缀 SGF。基线 commit `27cdd6c`。

## 现象

`services/shardmgr/internal/solver` 的 `TestSolverGroup_Basic` 偶发失败：

```
solver_group_test.go:191: "0" is not greater than "0"   应该生成了至少一个提案
```

未改动的代码上整包跑 40 次失败 1 次，另一轮 15 次失败 1 次。单独跑这个测试 24 次没复现。
失败输出里只有 191 行（提案数）那条断言，紧跟的 192 行（solver 被调用次数 > 0）没有报错。

## SGF-001 · 虚拟钟看不见 solver 线程池里的工作 【根因 · 已修】

`FakeTimeProvider.VirtualTimeForward` 只在 `kcommon.InFlightWorkCount() > 0` 时冻结时钟，
而这个计数此前只有 krunloop 记账（[inflight.go](../../libs/xklib/kcommon/inflight.go)）。solver 的执行链路不经过 krunloop：

```
ScheduleRun 回调 close(ch) → DriverThread 醒来 → ThreadPool.ch → AgentThread
  → solver.FindProposal → debug 日志 → enqueueProposals 回调
```

测试的 10 个虚拟秒里，任务堆上只有每秒一次的 `threadCountWatcher`。每次跳钟只付 10µs 的 grace，
所以 `VirtualTimeForward(10s)` 的真实耗时只有几百微秒（exp01 实测中位 580µs，最小 293µs）。
测试在它返回后立刻读计数，那条链路跑没跑完全凭调度运气。

**证据（exp01，300 次）**：

- `VirtualTimeForward` 返回瞬间提案数为 0 的有 38 次；真实 sleep 50ms 后，38 次全部变成 ≥1。
- 这 38 次里 solver 调用次数都已经 ≥1，卡在 `FindProposal` 与回调之间。这解释了为什么失败输出只有
  191 行没有 192 行。
- 10 个虚拟秒内 solver 只被调用 1~5 次（中位 2），名义值是每秒 1 次。有 19 次首次调用发生在虚拟
  6000ms 之后，超过了初始抖动的上界：solver 开始执行时，时钟已经往前跑了好几秒。

**后果链**：谁——所有用虚拟时间驱动 `SolverGroup` 的测试（solver 包的三个测试，以及 core 包里用
`AssembleSsAll` 的全部测试）。什么场景——机器忙、goroutine 调度延迟变长时。什么损害——"在 N 个
虚拟秒内 solver 应该产出提案"这类断言偶发失败；更隐蔽的是 solver 的实际节拍远低于配置值，测试以为
跑了 10 秒的调度，实际只跑了一两轮。

**修复**（[thread_pool.go](../../services/shardmgr/internal/solver/thread_pool.go)）：ThreadPool 的任务计入 in-flight 计数。
`EnqueueTask` 里 +1，`AgentThread.run` 在 `Execute` 返回后 -1，线程退出时清点未执行的任务。
减数放在 `Execute` 之后，理由与 FTQ-002 相同：`Execute` 内投递的后续工作（`EnqueueProposal` 进
runloop）先各自记账，计数不会中途掉到零。

**验证**：

| | exp01（修复前） | exp02（修复后） |
|---|---|---|
| 返回瞬间提案数为 0 | 38 / 300 | 0 / 300 |
| 10 虚拟秒内 solver 调用次数 | 1~5，中位 2 | 3~9（一次为 1），中位 5~6 |
| `VirtualTimeForward(10s)` 真实耗时中位 | 580µs | 809µs |

原测试所在的包连跑 40 次，0 失败（基线 1/40）。`go test ./...` 全过，core 包连跑 3 次全过。

40 次 0 失败对 1/40 的基线不构成统计证明（基线下 40 次全过的概率约 36%）。结论主要靠 exp01/exp02
的 38/300 对 0/300，以及机制本身。

## SGF-002 · 还剩一个没计数的窗口 【观察，未修】

exp02 里有 92/300 次在 `VirtualTimeForward` 返回后的 50ms 内，调用数或提案数还在变化。我在
exp02 的预期里写的是"接近 100% 已稳定"，这条预期错了。

原因：定时回调 `close(ch)` 之后、DriverThread 被调度到并调用 `EnqueueTask` 之前，这段没有计数。
时钟可以在 DriverThread 醒来之前继续跳。另一半是任务执行完之后、DriverThread 调下一次
`ScheduleRun` 之前，下一个定时器还没进堆，时钟同样可能先跳走。

这与 FTQ-004 记录的 watcher 窗口是同一类问题，靠 grace 概率性兜底。

为什么只记观察：它让 solver 在虚拟时间里的调用次数不确定（exp02 是 3~9 次），但我没找到因此失败的
测试。现有三个 solver 测试断言的都是下界或比例。写不出"谁、什么场景、什么损害"，按 CLAUDE.md 第 3 条
不定级。

## SGF-003 · exp01 的失败率高于原测试 【未解释】

探针里"返回瞬间提案数为 0"是 38/300（12.7%），原测试的失败率约 1/40（2.5%）。两者断言的是同一个
条件，探针主体是原测试的复制。我没查出差异来源，可能的因素有探针只跑两个测试（原测试整包跑）、
`-v` 输出、计数方式不同（atomic 对 mutex+slice）。方向一致，量级差 5 倍，记在这里。

## SGF-004 · `testing/synctest` 不靠记账就让同一场景完全确定 【实测，未迁移】

SGF-001/002 和 FTQ-004 是同一类问题：静默信号靠各个交接点自己记账，漏一处就是一个洞。
`testing/synctest`（Go 1.25 起正式可用）由 runtime 判断"bubble 内所有 goroutine 都阻塞住"才跳钟，
不需要记账。

**exp03**：把 `TestSolverGroup_Basic` 的主体放进 `synctest.Test`，`GOTOOLCHAIN=go1.25.0`，300 次。

| | exp02（FakeTimeProvider + 记账） | exp03（synctest） |
|---|---|---|
| 失败 / 提案数为 0 | 0 / 300 | 0 / 300 |
| 提案数 == 调用数 | 未统计 | 300 / 300 |
| 10 秒内调用次数 | 3~9，同样的初始抖动下也浮动 | 300 / 300 与按初始抖动算出的公式逐一相等 |

公式（j 为初始抖动 ms）：j ≥ 1000 时 `floor((10000-j)/1000)+1`；j < 1000 时为 5。300 次里 j < 1000 的有 50 次。

对预期的核对：

- "只换工具链、不改 `go` 指令就能用"：成立。`services/shardmgr/go.mod` 保持 `go 1.23.0`，1.25.0 工具链
  下编译通过。
- "`StopAndWaitForExit` 后可能有 goroutine 没退出导致 deadlock"：没有发生。solver 包里 kmetrics /
  klogging 没有在 bubble 内留下后台 goroutine。
- "50ms 之后调用数不变"：11/300 次变了。这条预期写错了，不是竞态：这 11 次是下一轮唤醒恰好落在
  (10000, 10050] ms 内，按时间本来就该发生。
- `SystemTimeProvider.startTime` 在 bubble 外取值、`GetMonoTimeMs` 绝对值为负：没有测量，这个实验
  不依赖它。差值仍然正确（两次调用用同一个基准）。

**exp03 没有回答的**：core 包的测试能否迁移。那里有 exp03 没碰到的东西——ActionMinion 只有 ctx 取消
这一条退出路径、`BufferedEtcdStore` 是懒创建的全局单例、fake etcd 的 watch channel、三个 runloop。
synctest 要求测试返回前 bubble 内 goroutine 全部退出，这些是主要的未知成本。

**对外部使用者的影响**：

- 被 import 的是 xklib / cougar / unicorn，不是 shardmgr。依赖方不编译我们的测试文件。
- exp03 证实使用 synctest 不需要抬高 `go` 指令，所以 xklib 的 `go 1.21` 可以不动。
- `kcommon.TimeProvider` 接口和 `FakeTimeProvider` 都不需要删：exp03 用的就是现有的默认
  `SystemTimeProvider`，一行没改。它调的是真的 `time` 包，在 bubble 里自然变成假时钟。

## SGF-005 · core 测试迁到 synctest：代价是一处测试 helper 的修改 【实测】

按用户的设计落地了 `services/shardmgr/internal/synctime`（xklib 未改）：

- `IsInBubble()`：标准库没有公开的检测 API，用"bubble 时钟从 2000-01-01T00:00:00Z 起步"判断。实测
  （Go 1.25.0）bubble 外是 2026 年，bubble 内是 2000-01-01T00:00:00Z，`Sleep(3h)` 后是 03:00:00Z。
  注释里写明了这是 workaround 以及两种会判错的情况。
- `SyncTestProvider`：实现 `kcommon.TimeProvider`，只允许在 bubble 内构造和调用，否则 panic。
- `RunWithSyncTestProvider(t, fn)`：`synctest.Test` + 构造 provider + `kcommon.RunWithTimeProvider`。

**exp04**：`TestAssembleWorkerCrashDuringAddShard`（走 `AssembleSsAll`，含三个 runloop、三个 watcher、
solver、minion）搬到 synctest。

| | 结果 |
|---|---|
| 为跑通所需的修改 | 1 处，只在测试 helper（[fixes.md](exp04-synctest-core-worker-crash/fixes.md)） |
| solo ×100 | 100 通过，五个观察点 100 次逐字段相同 |
| 整个 core 包 ×100（与 47 个 FakeTime 旧测试同进程） | 100 通过，新测试的观察点同样 100 次相同，无 panic |

对预期的核对：

- "第一次跑不通，要修一到两处"：成立，一处。原因在预期的嫌疑名单首位（fake etcd 的 watch goroutine），
  具体是等 `ctx.Done()` 的清理 goroutine 而不是回放 goroutine。synctest 直接给出了泄漏 goroutine 的栈。
- "跑通后观察点逐字段相同，且与 FakeTime 版本一致"：成立。
- "整包运行会出问题（旧测试泄漏的 goroutine 撞上 bubble 检查）"：**没有发生，这条预期错了。**
  100 次里没有一次触发 `SyncTestProviderOutsideBubble`。这不等于旧测试没有泄漏——只说明在新测试运行的
  约 20ms 真实时间里，没有泄漏的 goroutine 恰好调用 kcommon 的时间函数。新测试越多、越慢，撞上的机会越大；
  撞上时会是响亮的 panic 而不是静默错误。

**没有覆盖的**：带 `FakeWorker` 的测试（它是一个循环 goroutine，需要显式停）、minion 在测试结束时仍在等待
的场景（它只有 ctx 取消一条退出路径，退出时会向已停的 runloop 投事件）。这两类迁移时预计还要各修一处。

**工具链**：exp04 是在 `go 1.23.0` + `toolchain go1.25.0` 下跑的。之后 `services/shardmgr/go.mod` 改成了
`go 1.25.0`（理由见 D8），`go test ./...` 连跑 3 次全过。

## 决策日志

| # | 决定 | 理由 |
|---|---|---|
| D1 | 修在 ThreadPool（生产代码），不改测试 | 根因是静默信号不完整，不是这一个测试写错。只改测试（比如加真实 sleep 或轮询）的话，core 包里所有带 solver 的测试仍然暴露在同一问题下 |
| D2 | 用已有的 `kcommon.InFlightWork*`，不新建机制 | 这正是该计数器的设计用途；FTQ 的 D3 已经为"生产路径无条件记账"定过价：每单元两次原子加 |
| D3 | 不重构 DriverThread 来封死 SGF-002 的窗口 | 封死需要把"定时器回调里直接入队 + 任务结束时排下一个定时器"做成一条链，去掉 DriverThread goroutine，连带改 Stop/WaitForExit 的语义。没有失败场景支撑这笔改动。**否决理由是没有定价，不是做不到**；出现因调用次数不确定而失败的测试时重开 |
| D4 | 线程退出时清点未执行任务 | 漏还一个计数，虚拟钟永久冻结，后续测试 5s 后以 `FakeTimeInFlightStuck` panic。已知缺口：所有 AgentThread 退出之后才入队的任务无人清点；`StopAndWaitForExit` 先停 driver 再停线程池，正常路径不会发生 |

| D5 | xklib 保留 `TimeProvider` 接口与 `FakeTimeProvider`，不新增 provider | 用户提出"保留接口、加一个新的默认 provider"。exp03 表明现有默认 provider 在 synctest 下已经可用，不需要新的。保留 `FakeTimeProvider` 的理由：外部使用者可能在用，也可能停在 1.25 以下的工具链（CLAUDE.md 第 5 条，不以本仓库用量判断） |
| D6 | SGF-001 的记账修复保留 | 只要还有测试走 `FakeTimeProvider`，它就在承重；迁到 synctest 的测试里它不起作用也无害 |

| D7 | `SyncTestProvider` 放在 shardmgr 的 `internal/synctime`，不进 xklib；用"入口函数 + bubble 内才能构造"保证显式 | 用户要求测试里的 `ScheduleRun` 必须是与生产不同的实现，并指出"既然是 provider 就不必放 xklib"。我最初反对新增 provider（方法体与 `SystemTimeProvider` 相同，名字兑现不了承诺）；加上"bubble 外调用即 panic"之后它有了实际行为差异，反对理由不再成立。放进 `kcommon` 的方案被否决：实测最小程序从 1.85MB 涨到 2.56MB，且 <1.25 工具链编译失败 |
| D8 | 依赖 `IsInBubble()` 的时钟判据 | 用户决定：可以接受 workaround，写清注释即可。我原先的保留意见是"判据是推测不是保证"；两种判错情况都需要刻意构造，且判错的后果是 panic，不是静默 |
| D9 | `services/shardmgr/go.mod` 升到 `go 1.25.0`，Dockerfile 基础镜像同步到 1.25 | 用户同意升级。`go 1.23.0` + `toolchain` 行也能跑，但在 `GOTOOLCHAIN=local` 的旧工具链上会得到"找不到 testing/synctest"的编译错误而不是一句"需要 go 1.25"。shardmgr 不被外部 import，升它不影响任何使用者。**Docker 构建未验证** |
| D10 | 记录但不处理的约束：使用 synctest 的主模块 `go` 指令须 ≥ 1.23 | 实测 `go 1.21` 下 panic `synctest.Run not supported with asynctimerchan!=0`。对 shardmgr 无影响；xklib（`go 1.21`）自己的测试若要用 synctest 需先处理这一点 |

## 顺带看到的（不在本次范围）

- `TestSolverGroup_Basic` 等三个测试结束时不停 `SolverGroup`，DriverThread、AgentThread 和
  `threadCountWatcher` 都泄漏到后续测试。泄漏的 watcher 在测试结束后调 `kcommon.ScheduleRun`，
  落到当时的全局 time provider 上，可能是下一个测试的 fake provider。没有观察到它造成失败。
- `AddSolver` 发生在测试装上 mock config provider 之前，第一次 `threadCountWatcher` 读的是全局默认
  配置（sleep 6000ms，初始抖动 0~6s），不是测试想要的 60 次/分钟。测试注释写"运行 3 秒"，代码推进的
  是 10 秒，10 秒能过正是因为它大于 6 秒的抖动上界。

## 实验

- [exp01-probe-state-at-return](exp01-probe-state-at-return/)：修复前，探针观察返回瞬间与 50ms 后的状态。
- [exp02-threadpool-inflight-accounting](exp02-threadpool-inflight-accounting/)：修复后，同一探针。
- [exp03-synctest-basic](exp03-synctest-basic/)：同一场景改用 `testing/synctest`，Go 1.25.0 工具链。
  正式运行前用 `N=3` 冒烟过一次，那次的 3 行输出被正式的 300 次覆盖了，没有留存。
- [exp04-synctest-core-worker-crash](exp04-synctest-core-worker-crash/)：core 测试迁到 synctest，solo 与整包各 100 次。

两个 `result.log` 的首行写的是 "working tree has uncommitted changes"。exp01 运行时未提交的只有本
research 目录；exp02 运行时多了 `thread_pool.go` 的修复。
