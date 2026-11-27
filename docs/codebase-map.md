# shardmanager 代码地图

> 基线：commit `3d44a81`，2026-11-22 通读源码后写成。
> 用途：下次进仓库先读这份，不用从源码重建全貌。它是索引和机制摘要，不是规范；与源码冲突时以源码为准，并顺手改这份文件。
> xklib 不在这里展开，它有自己的 [README](../libs/xklib/README.md) 和 [AGENTS.md](../libs/xklib/AGENTS.md)。

**可信度标记**（按 CLAUDE.md 第 6 条，区分验过货和没验过的）：

- 【读】主会话直接读过源码。
- 【抽】子代理报告，主会话抽查过对应源码行。
- 【代】子代理报告，未复核。动手改相关代码前先自己读一遍。
- 【推】推断，没有跑实验证实。

---

## 1. 一句话

以 etcd 为唯一通信中枢的分片管理系统。shardmgr（控制面）决定哪个 shard 副本放在哪个 worker；worker 通过 cougar SDK 领指令、报状态；客户端通过 unicorn SDK 看路由表。三方互不直连。

## 2. 仓库布局

| 路径 | 是什么 |
|---|---|
| `services/shardmgr/` | 控制面，本仓库的主体（core 4.2k 行 + costfunc 2.4k + solver 0.9k） |
| `libs/cougar/` | worker 侧 SDK |
| `libs/unicorn/` | 客户端路由 SDK |
| `libs/xklib/` | 基础库（klogging / kerror / kmetrics / krunloop / kcommon / ksysmetrics），对外发布，使用者在仓库之外 |
| `services/smgapp/` | cougar 的示例 worker |
| `services/helloblitz/` | 压测器，两个二进制：`helloblitz`（纯 HTTP）、`unicornblitz`（走 unicorn 路由） |
| `services/hellosvc/` | xklib 的样板/冒烟服务 |
| `services/etcdmgr/` | etcd 键值浏览编辑工具，Go 后端直接托管 React SPA |
| `skills/` | honest-go、using-xklib、research-discipline |
| `research/` | 按日期归档的讨论与实验 |

**模块**【代】：8 个 go.mod，无 go.work，全靠相对路径 `replace`，所以 go 命令必须在各模块目录里跑。依赖方向：xklib ← unicorn ← cougar ← {shardmgr, smgapp}。cougar 依赖 unicorn 只为 `data` 包的类型。

## 3. etcd 协议

路径定义在 [path_manager.go](../services/shardmgr/internal/config/path_manager.go)【读】。

| Key | 写方 | 读方 | 内容 |
|---|---|---|---|
| `/smg/config/shard_plan.txt` | 人 / `POST /api/set_shard_plan` | shardmgr | 纯文本，每行一个 shard，可带 hints |
| `/smg/config/service_config.json` | 人 / API；不存在时 shardmgr 写入默认值 | shardmgr | 全部可调参数 |
| `/smg/eph/{workerId}:{sessionId}` | cougar，绑定 lease | shardmgr | worker 自报：地址、容量、`req_shutdown`、每个 assignment 的状态 |
| `/smg/pilot/{WorkerFullId}` | shardmgr | cougar | 给 worker 的指令：应持有的 assignment 列表、`shutdown_permited` |
| `/smg/routing/{workerId}` | shardmgr | unicorn | worker 地址 + 应路由到它的 assignment |
| `/smg/worker_state/{WorkerFullId}` | shardmgr | shardmgr（重启恢复） | worker 状态机状态 + assignment 的目标/确认状态 |
| `/smg/shard_state/{shardId}` | shardmgr | shardmgr（重启恢复） | 副本列表、目标副本数、LameDuck |
| `/smg/move/{proposalId}` | shardmgr | shardmgr（重启恢复） | 在途 move 的动作序列和进度 |
| `/smg/global_lock` | shardmgr | shardmgr | 单实例锁 |

**WorkerFullId**【读】（[data](../services/shardmgr/internal/data/)）：`state_in_mem` 的 worker 是 `workerId:sessionId`，`state_in_hd` 的只有 `workerId`。含义是内存态 worker 重启后就是一个新 worker，硬盘态的重启后还是同一个。

**Assignment 状态**（`cougarjson.CAS_*`）：`adding | ready | dropping | dropped | unknown`。shardmgr 对每个 assignment 维护 `TargetState`（想要的）和 `CurrentConfirmedState`（从 eph 确认的），外加两个布尔 `ShouldInPilot`、`ShouldInRoutingTable`【读】（[assign_state.go](../services/shardmgr/internal/core/assign_state.go)）。

JSON 字段名都是缩写（`asgs`、`shd`、`idx`、`asg`、`sts`），schema 在 `libs/cougar/cougarjson/` 和 `libs/unicorn/unicornjson/`【代】。

## 4. shardmgr 核心

### 4.1 并发模型【读】

`ServiceState`（[service_state.go](../services/shardmgr/internal/core/service_state.go)）是一个 actor：所有可变状态只在它的 `krunloop` goroutine 里访问。外部进入的三种方式：

- `ss.PostEvent(event)`：异步。
- `ss.PostActionAndWait(fn, name)` / `VisitServiceStateAndWait`：投一个闭包并阻塞等它跑完。
- `BatchManager.TrySchedule`：合并触发，见下。

进程里一共有这些 goroutine：

| goroutine | 职责 |
|---|---|
| ss runloop | 一切状态变更 |
| 3 个 watcher | shard plan、worker eph、service config，把 etcd 事件转成 runloop 事件 |
| shadow runloop | 持久化 worker/shard/move 状态的中间层 |
| etcdstore runloop | `BufferedEtcdStore`，所有 etcd 写串行经过这里 |
| 每个在途 move 一个 `ActionMinion` | 顺序执行动作，每步通过 `PostActionAndWait` 进 runloop |
| solver：每个 solver N 个 `DriverThread` + 共享的 2 个 `AgentThread` | Driver 只管节拍，Agent 真正算 |

写出路径有两条，注意区别：

- worker_state / shard_state / move 的"accepted"写：ss runloop → shadow runloop → etcdstore runloop。
- pilot / routing / move 的进度写：直接进 etcdstore runloop（`pilotProvider`、`routingProvider`、`actionProvider`）。

读和 watch 走 `etcdprov.EtcdProvider`，写走 `shadow.EtcdStore`，两套抽象。空 value 表示删除。

### 4.2 启动顺序【读】

`AssembleSsAll`（[assemble.go](../services/shardmgr/internal/core/assemble.go)）→ `ss.Init`（[init.go](../services/shardmgr/internal/core/init.go)）：

1. 读 service_config（没有就写默认值）。
2. 读全部 worker_state，重建 `AllWorkers` 和 `AllAssignments`；读全部 pilot。
3. 读全部 shard_state，把 assignment 挂回 replica；空且非 LameDuck 的 replica 直接删。读全部 move，每个立刻起一个 minion goroutine 续跑。
4. 清掉没有对应 worker 的 pilot 节点，其余全部重写一遍。
5. 读 shard plan 并 digest 成 `AllShards`。
6. 从当前状态建 `SnapshotCurrent`，叠加在途 move 得到 `SnapshotFuture`。
7. 读全部 eph，与已有 worker 对比：有则更新，无则判为丢失，多出来的是新 worker。
8. 从各自 revision+1 起 watch 三类输入。
9. 投出 1s / 5s / 30s 三个 housekeeping 事件和 500ms 周期的 `AcceptEvent`。

回到 `AssembleSsAll`：建 `SolverGroup`，加 Soft / Assign / Unassign 三个 solver，然后才 `go runloop.Run`。

`service/shardmgr/shardmgr.go` 的 main 在这之后才去拿 `/smg/global_lock`（第 97 行建 App，第 125 行拿锁）【读】。

### 4.3 输入如何进来【读】

- **eph**（[worker_eph.go](../services/shardmgr/internal/core/worker_eph.go)）：watcher → `WorkerEphEvent` → 写进 `EphWorkerStaging` 并标 `EphDirty` → `syncWorkerBatchManager`（10ms 合并）→ `digestStagingWorkerEph` 只处理脏的。
- **shard plan**（[shard_plan.go](../services/shardmgr/internal/core/shard_plan.go)）：整份替换 `stagingShardPlan` → 10ms 合并 → `digestStagingShardPlan`：新增、更新、不在 plan 里的标 LameDuck（软删）；有变化则重建快照。
- **service config**（[service_config.go](../services/shardmgr/internal/core/service_config.go)）：按配置组比较，变了的组触发对应 listener。CostFunc 变了会重建快照；Solver 配置热更新到全局 provider。

`BatchManager`（[batch_manager.go](../services/shardmgr/internal/core/batch_manager.go)）：第一次触发时 `ScheduleRun(maxDelayMs)`，窗口内的触发只合并 reason。`TrySchedule` 给 runloop 外用，`TryScheduleInternal` 给 runloop 内用。

### 4.4 决策：快照 → solver → 提案队列 → 接受

**两份快照**【读】：

- `SnapshotCurrent`：已被 eph 确认的事实。只含确认状态为 ready / dropping / unknown 的 assignment。
- `SnapshotFuture`：current 叠加所有在途 move 的剩余动作。solver 只看这份。
- 更新是写时复制：冻结的快照先 `Clone` 再改。`ModifySnapshot(fn)` 同时改两份并触发 3ms 合并的广播。
- 时序（见 [snapshot.md](../services/shardmgr/docs/snapshot.md)）：accept 时先改 future；minion 等到 eph 确认 add 成功才改 current；drop 确认后才从 current 移除。
- 每 30s `annualCheck` 从状态重建两份快照并与增量维护的比较。有差异时：没有在途 move 就 `os.Exit(1)`，有在途 move 只打 Warn。之后无条件用重建的替换（[housekeep_30s_event.go](../services/shardmgr/internal/core/housekeep_30s_event.go)）。

**快照数据结构**【代，部分抽】（[snapshot.go](../services/shardmgr/internal/costfunc/snapshot.go)、[fast_map.go](../services/shardmgr/internal/costfunc/fast_map.go)）：三张 `FastMap`（base + diff 两层写时复制）。实体级也是写时复制，实体 `Clone()` 不带 `Snip`，这就是成本缓存的失效机制。`ApplyMode`：`AM_Strict` 不合法就 panic，`AM_Relaxed` 静默跳过。

**成本函数**【代】（[costfunc.go](../services/shardmgr/internal/costfunc/costfunc.go)）：`Cost{HardScore int32, SoftScore float64}`，越小越好，字典序比较。

| 规则 | Hard 分 |
|---|---|
| H6 | 有效副本数少于目标，每少一个 +2 |
| H7 | 多于目标，每多一个 +1 |
| H3 | 同一 shard 的多个副本落在同一 worker，每次 +10 |
| H5 | LameDuck 副本上每个残留 assignment +1 |
| H2 | 某副本的 assignment 全在 Draining worker 上 +1 |
| H4 | worker 的 assignment 数超过 `WorkerMaxAssignments`（默认 20）+10 |

Soft 分 = `5000 × Σ_worker (assignment 数 / ShardCountCostNorm)²`，`ShardCountCostNorm` 默认 10。平方项的效果就是均衡负载。

每次 `CalCost` 开头做两遍全量校验（非 LameDuck 副本必须有 assignment；assignment 与 worker 双向引用一致），不过就 `os.Exit(1)`【抽】。所以每次评估是 O(shards + workers + assignments)，只有改过的实体重算公式。

**Move 与动作序列**【代】（[simple_move.go](../services/shardmgr/internal/costfunc/simple_move.go)）：

| Move | 动作序列 |
|---|---|
| `AssignMove` | AddShard → AddToRouting |
| `UnassignMove` | RemoveFromRoutingAndSleep(1000ms) → DropShard |
| `SimpleMove`，策略 StartBeforeKill（默认） | AddShard → AddToRouting → RemoveFromRoutingAndSleep(1000ms) → DropShard |
| `SimpleMove`，策略 KillBeforeStart | RemoveFromRoutingAndSleep → DropShard → AddShard → AddToRouting |

一次迁移不是"原副本换 worker"，而是新建一个副本、把旧副本标 LameDuck。

**Solver**【代】（[solver/](../services/shardmgr/internal/solver/)）：三个都是无状态随机采样。每次 Run 探索 `ExplorePerRun` 个候选，每个候选克隆快照、Strict apply、算成本，取最优的那个产出至多一个提案。

- Soft：随机 worker → 随机一个它的 assignment → 随机一个能接收的目标 worker。
- Assign：副本数不足的 shard × 随机非 NotTarget 的 worker。
- Unassign：从全部 assignment 里随机挑一个去掉。
- 节拍：`RunPerMinute`（默认 10）、`ExplorePerRun`（默认 10）。`RunPerMinute >= 60` 时线程数 = qpm/60，每线程 sleep 1s；否则 1 线程 sleep 60000/qpm ms。sleep 在任务完成后才开始，实际速率低于名义值。
- 快照通过 `OnSnapshot` 存进 `atomic.Value`；提案通过回调 `ss.ProposalQueue.Push` 送出。

**提案队列与接受**【读】（[proposal_queue.go](../services/shardmgr/internal/core/proposal_queue.go)、[accept_event.go](../services/shardmgr/internal/core/accept_event.go)）：

- 队列按收益降序，上限 20，收益不为正的直接拒。
- `TryAccept` 每 500ms 跑一次，循环弹队首：
  1. 在途 move 数达到 `MaxConcurrentMoveCountLimit`（默认 30）就停。
  2. 提案基于的快照不是当前 future：在当前 future 上重算收益再塞回队列；重算时 panic 就丢弃。
  3. Hard 收益 > 0：直接接受。
  4. 否则 Soft 收益要超过动态阈值；不够就整轮停止（队首都不够，后面的更不够）。
- 接受 = 建 `MoveState`、起 minion、持久化、抬高阈值、把 move 应用到 future。

**动态阈值**【读】（[dynamic_threshold.go](../services/shardmgr/internal/core/dynamic_threshold.go)）：每接受一个 move 加 `IncreasePerMove`（10），封顶 `DynamicThresholdMax`（100）；随时间向 `DynamicThresholdMin`（10）指数衰减，半衰期 `HalfDecayTimeSec`（300s）。作用是给 soft move 限流：刚搬过就要求更高的收益才再搬。

### 4.5 执行：ActionMinion【读】

[action_minion.go](../services/shardmgr/internal/core/action_minion.go)。每个 move 一个 goroutine，顺序执行动作，每个动作分"下指令"和"等确认"两段：

| 动作 | 下指令 | 等什么 |
|---|---|---|
| AddShard | 建 `AssignmentState`（目标 ready，进 pilot），写 shard_state、worker_state、pilot | eph 里该 assignment 变成 ready；然后应用到 current 快照 |
| AddToRouting | `ShouldInRoutingTable=true`，写 worker_state、routing | 不等 |
| RemoveFromRoutingAndSleep | `ShouldInRoutingTable=false`，写 worker_state、routing | `SleepMs(1000)`，给客户端收敛时间 |
| DropShard | 目标 dropped，出 pilot，副本标 LameDuck，写三样 | eph 里该 assignment 消失或 worker 下线；然后从 current 快照移除 |

**等待机制**：每个 `WorkerState` 有一个 `SignalBox`（一个 channel）。worker 状态一变就 `signalAll`：换一个新 box、close 旧的。minion 阻塞在 box 上，被唤醒后进 runloop 重新检查条件，不满足就拿新 box 继续等。没有超时。

**失败**：任何一步 panic 都被 `Run` 接住，记失败指标，删 etcd 里的 move 节点，从 `AllMoves` 移除。没有回滚逻辑，已执行的动作留在原地。

### 4.6 Worker 生命周期【读】

[worker_state.go](../services/shardmgr/internal/core/worker_state.go)、[worker_state.md](../services/shardmgr/internal/core/worker_state.md)（后者列了 8 个状态，其中两个 `*_hat` 状态在代码里已注释掉，"戴帽子"变成了独立的集合）。

```
                     eph 出现
                        │
                        ▼
                 online_healthy ──eph 丢失──┐
                        │                   │
                  req_shutdown=1            │
                        ▼                   ▼
              online_shutdown_req ──eph 丢失─▶ offline_graceful_period
                        │                          │ GracePeriodSecBeforeDrain（默认 0）
                assignment 清空                    ▼
                        ▼                offline_draining_candidate
             online_shutdown_permit                │ assignment 清空，
                        │                          │ 或 GracePeriodSecBeforeDirtyPurge
                    eph 丢失                       │ （默认 24h）到期后强制清
                        └──────────▶ offline_draining_complete
                                                   │ 20s（写死）
                                                   ▼
                                             offline_dead ──5s housekeeping──▶ 硬删
```

- **Shutdown hat**（[shutdown_hat.go](../services/shardmgr/internal/core/shutdown_hat.go)）：同时处于排空状态的 worker 数上限，`MaxHatCountLimit` 默认 10。拿到帽子的 worker 在快照里是 `Draining`，H2 规则会驱动 solver 把它的副本搬走。拿不到帽子的每秒重试。排空完成时归还。
- **优雅下线握手**：worker 在 eph 写 `req_shutdown=1` → shardmgr 标 `NotTarget`，拿帽子后标 `Draining` → solver 搬空 → 状态变 `online_shutdown_permit`，pilot 里 `shutdown_permited=1` → worker 退出，eph 消失。
- eph 更新的处理（`applyNewEph`）：eph 里有而 shardmgr 不知道的 assignment 被忽略；确认状态变了就更新；shardmgr 认为 ready / dropping 而 eph 里没有的，标成 dropped 并发一个 `RemoveAssignment` 被动 move。
- **被动 move**（`PassiveMove`）：描述"已经发生的事实"对快照的修改，同时应用到 current 和 future。区别于 solver 提出的主动 move。

**Housekeeping**【读】：

- 1s：检查每个 worker 的超时和帽子。
- 5s：硬删 target 与确认状态都是 dropped 的 assignment；硬删 `offline_dead` 的 worker；LameDuck 且空了 30s 的副本硬删；LameDuck 且没有副本的 shard 硬删；采集指标。
- 30s：`annualCheck`（名字叫 annual，实际 30s 一次）、每小时 dump 快照、回收孤儿帽子。

### 4.7 可调参数默认值【读】

[service_config.go](../services/shardmgr/internal/config/service_config.go)。

| 组 | 参数 | 默认 |
|---|---|---|
| ShardConfig | MovePolicy / Min / Max ReplicaCount | StartBeforeKill / 1 / 10 |
| SystemLimit | MaxHatCountLimit / MaxConcurrentMoveCountLimit | 10 / 30 |
| SystemLimit | MaxShards / MaxReplica / MaxAssignment CountLimit | 各 1000 |
| DynamicThreshold | Max / Min / HalfDecayTimeSec / IncreasePerMove | 100 / 10 / 300 / 10 |
| FaultTolerance | GracePeriodSecBeforeDrain / BeforeDirtyPurge | 0 / 86400 |
| CostFunc | ShardCountCostNorm / WorkerMaxAssignments | 10 / 20 |
| Solver（三个各一份） | RunPerMinute / ExplorePerRun | 10 / 10 |

每个 shard 可以在 plan 行里用 hints 覆盖 Min/Max 副本数和 MovePolicy。

### 4.8 HTTP 接口【代】

[handler.go](../services/shardmgr/internal/handler/handler.go)。默认端口 `API_PORT=8081`、`METRICS_PORT=9091`。

`GET /api/ping`、`GET /api/get_state`、`GET|POST /api/{get,set}_shard_plan`、`GET|POST /api/{get,set}_service_config`（set 是部分更新）、`GET /api/snapshot_current`、`GET /api/snapshot_future`、`GET :9091/metrics`。

前端（[web/](../services/shardmgr/web/)）是 React + MUI + Vite，独立 nginx 镜像反代 `/api/`，Go 二进制不托管它。

## 5. cougar（worker SDK）【代，部分抽】

[cougar_imp.go](../libs/cougar/cougar/cougar_imp.go)。同样是单 runloop actor。

**app 要实现的接口**（[cougar_app.go](../libs/cougar/cougar/cougar_app.go)）：

- `CougarApp.AddShard(ctx, *ShardInfo, chDone) AppShard`：pilot 里出现本地没有的 shard 时调用。app close `chDone` 后 cougar 把状态置 ready 并重写 eph。
- `CougarApp.DropShard(ctx, shardId, chDone)`：本地有而 pilot 里消失时调用。close `chDone` 后从本地删除并重写 eph。
- `AppShard.UpdateShard`、`AppShard.GetShardStats`（默认每 30s 采一次写进 eph）。

四个回调都在 runloop goroutine 上同步调用，阻塞它就阻塞整个 cougar。

**启动**：申请 lease（默认 TTL 15s）并 keepalive → 写 eph（事务：不存在则建，属于自己的 lease 则覆盖，否则 panic）→ 前缀 watch pilot → 起 stats 定时器。

**下线**：`RequestShutdown()` 写 `req_shutdown=1` 并返回一个 channel，pilot 出现 `shutdown_permited=1` 时该 channel 被 close。库内没有超时。之后 app 调 `StopLease`。

**lease 丢失**：`WaitOnExit()` 返回 `"sessionClosed:LeaseLost"`。cougar 不重连、不主动 drop shard，全交给 app 处理。

环境变量：`COUGAR_ETCD_ENDPOINTS`、`COUGAR_ETCD_TIMEOUT_MS`、`COUGAR_ETCD_LEASE_TIMEOUT_MS`、`COUGAR_STATS_REPORT_INTERVAL_S`。Builder 上的 `WithEtcdEndpoint` 只存不用，实际只读环境变量。

## 6. unicorn（路由 SDK）【代】

[unicorn.go](../libs/unicorn/unicorn/unicorn.go)。启动时分页加载 `/smg/routing/` 全量，再从同一 revision 开始 watch。事件进 runloop，100ms 合并后用 `RoutingTreeBuilder` 整表重建，`atomic.Value` 原子替换。查询 `GetCurrentTree().FindShardByShardingKey(key)` 无锁。

自带的 `RangeBasedShardIdTreeBuilder`：shardId 形如 `前缀_start_end`（十六进制，表示 uint32 区间），查找是线性扫描，多副本时返回任意一个，找不到 panic。`JavaStringHashCode` 把对象 key 变成 sharding key。`cmd/shardplangen` 生成 256 个均分 2³² 的 shard 名。

环境变量：`UNICORN_ETCD_ENDPOINTS`。

## 7. 构建、运行、测试

```bash
# shardmgr（需要本机 etcd 在 localhost:2379）
cd services/shardmgr && make build && ./bin/shardmgr
cd services/shardmgr && go test ./...          # 实测全过，约 17s；core 约 3s，47 个测试

# 其它
cd services/etcdmgr && make run                # 必须在该目录下启动，静态文件按相对路径找
cd services/hellosvc && make run
cd services/shardmgr/web && npm install && npm run dev
```

shardmgr 环境变量：`API_PORT`(8081)、`METRICS_PORT`(9091)、`LOG_LEVEL`、`LOG_FORMAT`、`TRACE_SAMPLE_RATIO`、`POD_NAME`、`SMG_ETCD_ENDPOINTS`(localhost:2379)、`SMG_ETCD_TIMEOUT_MS`；全局锁另外读 `COUGAR_ETCD_ENDPOINTS` 等（见第 8 节 B4）。

`make run` 在 shardmgr 下跑不起来（子代理实测）：它用 `go run` 单文件，缺同包的 `metrics_reporter.go`。用 `make build` 后直接跑二进制。

### 7.0 两种时间风格（2026-11-26 起）

shardmgr 需要 Go 1.25（`go.mod` 的 `go 1.25.0`）。测试有两种驱动时间的方式，不能叠用：

- **synctest 风格（新测试用这个）**：`RunSyncTest(t, func(t, ctx, setup) {...})`（[sync_test_helper_test.go](../services/shardmgr/internal/core/sync_test_helper_test.go)），底层是 [internal/synctime](../services/shardmgr/internal/synctime/synctime.go) 的 `synctime.RunWithSyncTestProvider`。推进时间用 `time.Sleep`，读状态前调 `synctest.Wait()`。必须用传入的 `ctx` 启动 `ServiceState`，测试结束前所有 goroutine 要退出，否则 synctest 报 deadlock 并打印泄漏的栈。范例：[assemble_worker_crash_during_add_synctest_test.go](../services/shardmgr/internal/core/assemble_worker_crash_during_add_synctest_test.go)。
- **FakeTime 风格（47 个旧测试）**：见 7.1。靠在途工作计数判断静默，有已知的漏记窗口。

为什么有两种、实测对比：[research/2026-11-26-solver-group-flaky](../research/2026-11-26-solver-group-flaky/notes.md)。

### 7.1 core 的测试设施【代】

全在 [fake_time_helper_test.go](../services/shardmgr/internal/core/fake_time_helper_test.go)（`assemble_helper_test.go` 是空壳）。

三层注入，都是"全局单例 + `RunWithXxx(fake, fn)` 临时替换"的同一个模式：

- `etcdprov.RunWithEtcdProvider` → `FakeEtcdProvider`：测试的输入口（plan、config、eph 往这里写）。
- `shadow.RunWithEtcdStore` → `FakeEtcdStore`：测试的输出口（pilot、routing、worker_state、shard_state 从这里查）。
- `kcommon.RunWithTimeProvider` → `FakeTimeProvider`：虚拟时钟。

标准写法：

```go
setup := NewFakeTimeTestSetup(t)
setup.SetupBasicConfig(ctx, config.WithSolverConfig(...))
setup.RunWith(func() {
    setup.SetShardPlan(ctx, ...)
    ss := AssembleSsAll(ctx, "test")
    setup.ServiceState = ss                 // 必须手动赋值
    w := NewFakeWorker(...)
    setup.WaitUntilSs(...)                  // 轮询消耗的是虚拟时间
    setup.FakeTime.VirtualTimeForward(ctx, 500)
})
```

- 读 ss 内部状态只能经 `safeAccessServiceState`（投闭包进 runloop）。
- `FakeWorker`（[fake_worker_test.go](../services/shardmgr/internal/core/fake_worker_test.go)）：每 1000ms 虚拟时间读一次自己的 pilot，把里面的 assignment 全部以 ready 回写 eph；看到 shutdown permit 就删 eph 退出。
- `AssembleSsWithShadowState` 是不带 solver 的装配，用于手工驱动的测试。
- 文件前缀（归纳所得，不是成文约定）：`assemble_*` 整体装配的集成测试；`fake_time_*` 以定时行为为主角；`sim_worker_*` 带 FakeWorker 的闭环仿真；`service_state_*` 早期风格，不经 `setup.RunWith`。

**虚拟时钟的静默判定**（详见 [research/2026-08-10-fake-time-quiescence](../research/2026-08-10-fake-time-quiescence/notes.md)）：跳钟前等 runloop 的 in-flight 计数归零，再加一轮 10µs 的 grace sleep 兜底。计数覆盖不到"watcher 已从 fake etcd channel 收到事件、还没 PostEvent"的窗口，这是已记录在案的遗留风险。卡死时 panic 而不是静默返回。这也是 CLAUDE.md"永不直接调 time.*"那条规则的来由。

## 8. 疑点清单

读代码时碰到的，按 CLAUDE.md 第 3 条分成两类：写得出后果链的，和只是观察的。**没有一条跑过实验**，动手前先复现。

### A. 有后果链，优先级较高

> **状态更新（2026-11-22，工作区未提交的改动）**
> - A1 已修并实测：`go test -race ./internal/core/` 原先在 proposal_queue.go 报竞争，改为 `ss.EnqueueProposal`（经 `PostActionAndWait` 进 runloop）后该文件 0 条。`-race` 仍报 25 条，全在别处：xklib `fake_time_provider.go:128/134` 的 `vtDeadline`、`kcommon/time.go:16`、`solver/thread_pool.go:82/109`。
> - A3 已修（未实测）：cougar 的 `pilotPath()` 改为与 shardmgr 相同的完整 key，`watchPilotNode` 丢弃 key 不相等的事件。cougar 包没有测试。
> - A5 已修：`BaseSolverConfigFromJson` 的初值改用 `NewBaseSolverConfig()`，未写即启用。
> - A9、A10 已修并实测（2026-11-26）：
>   - `checkWorkerOnTimeout` 状态有变化时补 `signalAll`；`IsGoodMoveTarget` 去掉 `draining_candidate`。语义：宽限期（`GracePeriodSecBeforeDrain`）内在途 move 继续等，过了就失效。
>   - minion 失败时触发 `reCreateSnapshotBatchManager`，两份快照回到现状。失败的 move 不回滚，已执行的动作留在 ss 里交给 solver。
>   - A9 的 a 分支在只修前一半时复现了：move 失败后下一次 `annualCheck` 报 `found diffs` 并 `os.Exit(1)`。差异在 current 快照（重建的含 `CAS_Unknown` 的半成品 assignment，增量维护的不含）。
> - `solver.TestSolverGroup_Basic` 的偶发失败已查明并修复（2026-11-26）：虚拟钟的静默计数原先只覆盖 krunloop，看不见 solver 线程池里的任务，10 个虚拟秒几百微秒真实时间就跑完。`ThreadPool` 现已计入 in-flight 计数。详见 [research/2026-11-26-solver-group-flaky](../research/2026-11-26-solver-group-flaky/notes.md)。

**A10. worker 在 AddShard 等待期间崩溃，minion 永不结束**【实测，已修】
复现测试：[assemble_worker_crash_during_add_test.go](../services/shardmgr/internal/core/assemble_worker_crash_during_add_test.go)。以下是修复前的观察。worker 崩溃后 5s / 30s / 60s / 120s 观察，`len(ss.AllMoves)` 始终为 1；60s 时 worker 和 assignment 都已被硬删，move 仍在。
原因：minion 阻塞在 `SignalBox` 上，`signalAll` 只在 `onEphNodeLost` / `onEphNodeUpdate` 里调用；eph 丢失时唤醒一次，那时 worker 是 `offline_graceful_period`，`IsGoodMoveTarget` 仍为 true，于是换新 box 继续等。此后状态由定时器推进直到硬删，都不再 signal。
后果：每次这样的崩溃永久占一个 `MaxConcurrentMoveCountLimit`（默认 30）名额和一个 goroutine，占满后不再接受任何提案；期间 `annualCheck` 因"有在途 move"只打 Warn。

**A1. `ProposalQueue` 被多个 goroutine 无锁访问**【读】
[proposal_queue.go](../services/shardmgr/internal/core/proposal_queue.go) 没有锁。[assemble.go:22](../services/shardmgr/internal/core/assemble.go#L22) 把 `ss.ProposalQueue.Push` 直接交给 SolverGroup，而 `DriverThreadTask.Execute` 在 2 个 AgentThread 上调用它（[solver_group.go:291-308](../services/shardmgr/internal/solver/solver_group.go#L291-L308)）；`Pop` 在 ss runloop 上（[accept_event.go:75](../services/shardmgr/internal/core/accept_event.go#L75)）。
后果：两个 solver 同时产出提案，或一个 Push 撞上 TryAccept 的 Pop，对同一个 slice 并发 append/切片，可能丢提案、重复提案或越界 panic。默认配置下每个 solver 每分钟 10 次，碰撞概率低但不为零；调高 `RunPerMinute` 后会变显著。`make test-verbose` 带 `-race`，可以先看它是否已经报过。

**A2. `WorkerSnap.Clone` 丢 `NotTarget`**【抽】
[snapshot.go:394-405](../services/shardmgr/internal/costfunc/snapshot.go#L394-L405) 的 Clone 复制了 Draining 和 Offline，没复制 NotTarget。
后果：一个 `req_shutdown` 但还没拿到帽子的 worker（NotTarget=true、Draining=false），只要在 future 快照里被任何 Assign/Unassign 碰过一次，NotTarget 就变回 false，solver 又会往它上面放副本，与排空方向相反。最长持续到下一次 30s 的 `annualCheck` 重建。并且那次 annualCheck 的比较函数不比较这三个标志位【代】，所以不会报差异。

**A3. cougar 的 pilot watch 是前缀匹配，且不校验身份**【抽】
[cougar_imp.go:136-138](../libs/cougar/cougar/cougar_imp.go#L136-L138) watch 的前缀是 `/smg/pilot/{workerId}`，而 shardmgr 写的 key 是 `/smg/pilot/{workerId}:{sessionId}`。处理 pilot 时不检查里面的 worker_id / session_id。
后果一：`worker-1` 会收到 `worker-10`、`worker-11` 的 pilot，把别人的 assignment 当成自己的去 add，把自己有而别人没有的 drop 掉。只要 workerId 存在前缀关系就会触发（用 pod 序号命名时 1 和 10 就是）。
后果二：同一 workerId 的旧 session 的 pilot 节点被 shardmgr 清理或改写时，新 session 也会收到。

**A4. cougar 在 drop 未完成时收到第二个 pilot 更新**【代，推】
`DropShard` 调用后，shard 要等 app close `chDone` 的异步事件才从本地表移除（[cougar_imp.go:292-302](../libs/cougar/cougar/cougar_imp.go#L292-L302)）。这期间来的任何 pilot 更新都会对同一个 shard 再调一次 `DropShard`，传同一个 channel。smgapp 的实现是同步 close，第二次 close 会 panic，runloop 没有 recover，进程崩。同步 close 的实现窗口极小；drop 耗时长的真实 app 窗口就大。

**A5. solver 子配置的默认值分叉**【抽】
[solver_config.go:68-97](../services/shardmgr/internal/config/solver_config.go#L68-L97)：整个 `solver_config` 缺失时三个 solver 全启用；`solver_config` 存在但某个子段缺失或没写 `solver_enabled` 时，那个 solver 被禁用。
后果：运维只写了 `soft_solver_config` 来调参，assign 和 unassign 静默停摆，新 shard 永远不会被分配，没有任何报错。

**A6. 全局锁和数据读的不是同一组 etcd 环境变量**【代】
数据走 `SMG_ETCD_ENDPOINTS`，全局锁走 cougar 的 etcd provider，读 `COUGAR_ETCD_ENDPOINTS`。
后果：非 localhost 部署只配了 README 提到的 SMG 那个，锁会去连 localhost:2379。连不上的话启动失败还算好；如果碰巧连上另一个 etcd，两个 shardmgr 实例各自拿到锁，双主。

**A7. 单实例锁在调度已开始之后才获取**【读，后果为推】
main 里 `biz.NewApp`（内部 `AssembleSsAll`，runloop、solver、minion 全部启动）在第 97 行，`NewSoloManagerRobust` 在第 125 行。
后果：第二个实例启动时，在拿锁失败退出之前，已经完成了 Init（重写全部 pilot 节点、digest shard plan、续跑 etcd 里的 move），可能还接受了新提案。没验证 `NewSoloManagerRobust` 拿不到锁时是阻塞还是退出，也没量过这个窗口多长。

**A8. unicorn 在 100ms 窗口内先更新后删除同一 worker**【代，推】
删除只删主表不清 staging（[unicorn_watcher.go](../libs/unicorn/unicorn/unicorn_watcher.go)），digest 时该 worker 从 staging 复活，之后不会再有事件纠正它。
后果：客户端持续把请求路由到已下线的 worker。shardmgr 硬删 worker 时会先后写 routing，是否落在同一个 100ms 窗口取决于时序，没验证。

**A9. move 失败后没有回滚，future 快照与事实分叉**【读，后果为推】
minion 失败只是把 move 从 `AllMoves` 移除。但 accept 时已经把整个 move 应用到 future 快照。
推断的后果：30s 内 solver 基于一个错误的 future 做决策；下一次 `annualCheck` 发现 future 有差异，而此时如果没有其它在途 move，走的是 `os.Exit(1)` 分支。即"一次 move 失败 + 之后 30s 内系统空闲 = 进程退出"。这条链我没走完：不确定导致失败的那个事件（比如目标 worker 消失）产生的被动 move 是否恰好把 future 修正回来。值得写一个测试确认。

### B. 观察，没有写出损害的

- **B1** `Snapshot.Unassign` 的 `removeReplica` 参数无效，无条件置 LameDuck【抽】（[snapshot.go:665-669](../services/shardmgr/internal/costfunc/snapshot.go#L665-L669)）。目前与所有调用方一致，没有损害；想做"原副本换 worker"的人会被它误导。
- **B2** 两处 `panic(kerror.Create(...).With(...).With)` 末尾少了调用，panic 的是 method value【抽】（snapshot.go:556、615）。`TryCatchRun` 对非 kerror 的 panic 走 `os.Exit(1)`【代】，所以 Strict 模式下"worker 不存在"不是可恢复错误而是进程退出。是否有路径能走到，没追。
- **B3** move 节点有两个写入方：accept 走 shadow（多一跳），进度和删除走 actionProvider（直达）。理论上"accepted"写可能晚于后续写，实际需要整个 move 在 shadow runloop 处理一个事件之前跑完，不太可能。
- **B4** `WorkerSnapAddRemove` 的删除分支原地改共享的 replica map，不克隆【抽】（[passive_move.go:64-66](../services/shardmgr/internal/costfunc/passive_move.go#L64-L66)）。这些对象与已发布给 solver 的冻结快照共享。调用方通常已先清空 assignment 使循环空转，没逐条验证。
- **B5** cougar 的 `ShardInfo.TargetState` 从未赋值【抽】，导致每次 pilot 更新都对所有已有 shard 调 `UpdateShard`。损害取决于 app 的 UpdateShard 有多贵。
- **B6** cougar 的 pilot watch 出错后 goroutine 直接退出，不重建也不通知【代，推】。worker 续着租约却再也收不到指令。
- **B7** cougar 启动时不读已存在的 pilot，只 watch 之后的变化【代，推】。`state_in_hd` 的 worker 重启后要等 shardmgr 下次改它的 pilot 才知道自己该持有什么。
- **B8** `ShardQpm.GetQpm` 注释说最近 60s，实际窗口最长 100s，稳态高估约 1.67 倍【代】。
- **B9** smgapp 的 `shuttingDown` 从未置 true，正常关停也走 `os.Exit(1)` 分支【代】。
- **B10** `SMG_ETCD_TIMEOUT_MS`、`UNICORN_ETCD_TIMEOUT_MS` 各有一处用 `time.ParseDuration` 解析纯数字，必然失败后回落到 5s【代】。
- **B11** shardmgr 代码默认端口 8081，README、Dockerfile 健康检查、Vite 代理、nginx 默认都是 8080【代】。
- **B12** shardmgr Makefile 注入 `main.GitCommit` / `main.BuildTime`，main 包里没有这两个变量，静默无效【代】。
- **B13** eph 的互斥设计没落地：`FmtWorkerEphPath` 的注释说 key 只用 workerId、"旧 worker 活着时新 worker 应启动失败"，但该函数无调用方，cougar 实际写的 key 带 sessionId【抽】。
- **B14** 直接调 `time.*` 的地方（违反 CLAUDE.md 编码约定第 3 条）【代】：`libs/unicorn/etcdprov/def_etcd_provider.go:296`、`services/smgapp/internal/biz/app.go:38`、`services/smgapp/internal/handler/handler.go:72`、`services/helloblitz/internal/biz/app.go:42-58`、两个 blitz 的 main。

### C. 陈旧与死代码【代】

- 根 `go.mod` 的两条 `replace services/{cougar,unicorn}/...json` 指向不存在的模块路径，是 cougar/unicorn 从 `services/` 搬到 `libs/` 的残留。`libs/cougar/Makefile` 和 `Dockerfile` 里同样的旧路径会让 docker build 失败。
- `services/hellosvc/bin/hellosvc`（14MB 二进制）和 hellosvc、smgapp 的 `server.log` / `service.log` 被提交进了 git。
- 两个包的 README（[costfunc](../services/shardmgr/internal/costfunc/README.md)、[solver](../services/shardmgr/internal/solver/README.md)）里的函数签名和配置类型名都已过时，别照着写。
- [core/notes.md](../services/shardmgr/internal/core/notes.md) 是一段没写完的提示词，不是文档。
- `services/shardmgr/examples/config/service_info.json` 对应的路径已被注释掉。
- 未使用：`ShardCountCostEnable` 配置项、`SwapMove` / `ReplaceMove`、`solo` 的 Strict 版和 `SMG_SOLO_MODE`、`libs/cougar/cougar/{worker_eph,pilot_node}.go`、`libs/unicorn/unicorn/snapshot.go`、`web/src/components/ConfigPage.tsx`、`WorkerConfig.MaxAssignmentCountPerWorker`（costfunc 读的是另一个 `WorkerMaxAssignments`）。
- `web/Makefile` 的 `test`、`type-check` 目标对应的 npm 脚本不存在。
- 拼写（grep 时注意）：`ShutdownPermited`、`Resplicas`、`NofityId`、`currentRputingTable`、`digist`、`"unkonwn"`（线上协议值）。
