# V2bX 性能审计（2026-09-07）

基线：6edcd91；范围：本项目控制面、数据面 wrapper 及三种 core 接口。上游协议实现不重写。

## 调用链与数据流

```text
main → cmd.Run → serverHandle
  config JSON5 reader → JSON v2 → logrus 配置 → limiter.Init
  build tags 注册 core → NewCore / Selector → core.Start
  Node.Start（逐节点）→ panel.New（每节点 Resty client）
    Controller.Start → config + user + alivelist HTTP 请求
    → AddLimiter → 编译规则 → TLS 证书 → AddNode → AddUsers → startTasks

Panel config/user（ETag/304）+ alivelist
  → nodeInfoMonitor → 节点变化：DelNode → limiter/rules → cert → AddNode → AddUsers
                    → 用户变化：compareUserList → DelUsers → AddUsers → UpdateUser

客户端 → 上游认证/协议/TLS/QUIC
  Xray getLink → GetLimiter → CheckLimit → LinkManager → rate writer → atomic counter
       → Dispatch goroutine → sniff/routing → 上游 relay
  sing RoutedConnection → GetLimiter → CheckLimit → rules → rate.Conn → ConnCounter
       → 上游 relay / ExtendedConn 与 CountFunc 解包
  sing UDP → CheckLimit(noSSUDP=false) → rules → PacketConnCounter
  hy2 Authenticate（auth RWMutex）→ 上游 QUIC relay → LogTraffic
       → 全局 limiter RWMutex + UserLimitInfo lookup + Tag 拼接 + counter lookup + atomic

reportUserTrafficTask → core.GetUserTrafficSlice（Range + UID 表读锁）
  → 阈值过滤 → 读取/清零计数 → 批量 Panel push
  → GetOnlineDevice → 重建上周期 IP 表 → 在线流量阈值过滤 → UID/IP 分组 → Panel alive
```

## goroutine、定时器与退出

| 来源 | 数量/触发 | 退出与风险 |
|---|---|---|
| common/task.Start | 每节点 pull、push 各一；ACME 可加一 | 一个复用 timer，执行完成后等待 interval；Close 只发停止信号，不等待回调 |
| dynamicSpeedLimitPeriodic | 构造但未 Start | 不能计为常驻 goroutine；traffic 未见累计入口 |
| conf.Watch | 一监听循环 + 每次通过 10 秒门限事件一延时回调 | Sleep 5 秒；回调耗时超过门限可能并发 reload；无外部 Close |
| Xray Dispatch | 每连接一路 routedDispatch 或 sniff goroutine | 依赖 upstream pipe/context/连接关闭 |
| hy2 AddNode | 每节点 Serve goroutine | DelNode 关闭 server；masquerade 另有 HTTP/HTTPS 服务 |
| pprof | 设置 V2BX_PPROF_ADDR 时一 HTTP 服务 | 另启 mutex/block 采样；性能测试应区分启用和关闭 |
| 上游 | net/http transport、DNS、TLS/QUIC、ACME、core 后台服务 | 实际数量需运行时 goroutine profile；不能用源码 go 数量替代 |

没有发现本项目每用户一个 ticker。生产源码显式 timer/sleep：common/task/task.go（NewTimer）、conf/watch.go（5s）、cmd/action_linux.go（安装/管理命令 3s/2s）。hy2/config.go 另启动 masquerade 服务。e2e 内计时不属于服务开销。

Task goroutine 反复读取 t.stop/t.Interval；Close 后立即 Start 可以使旧 goroutine 使用新通道继续运行；回调错误与 Close 可重复 close。节点监控修改 push interval 与 push goroutine 并发。此处为既有生命周期风险，不能通过共享 scheduler 草率覆盖。

## 状态与锁

| 状态 | 规模 | 同步与持有范围 |
|---|---|---|
| 全局 tag → Limiter | 节点数 | limitLock RWMutex；GetLimiter 查询后立即释放；hy2 在流量回调内调用 |
| UserLimitInfo / SpeedLimiter | 用户数 / 用过限速的用户数 | sync.Map；动态字段 atomic；删除用户清理 |
| UserOnlineIP → IP map | 活跃用户 × 周期内不同 IP | 两层 sync.Map；上报 Range 后 Delete；同周期重复连接创建临时 map 是候选热点 |
| OldUserOnline / AliveList / UUIDtoUID | IP 数 / 用户数 | atomic.Pointer 发布；UUID 更新混合增删复制两次；不是数据面原子计数 |
| core UID map | 已配置用户 | Xray/sing/hy2 RWMutex；上报整个 Range 持读锁，增删含 upstream 调用持写锁 |
| TrafficStorage | 历史活跃用户 | 两个 atomic.Int64（16 字节本体，不含 map/key/allocator）；TCP wrapper 持指针，无每次读写 map |
| LinkManager | Xray 用户及连接 | 每用户 mutex 保护 Add/Remove；CloseAll 无锁遍历且调用 Close；并发关闭有风险 |
| Controller / node 阈值 map / rules | 每节点 | 未统一同步；pull、push、reload 并发有数据竞态风险 |

不存在已实现的独立 ConnLimit 计数检查（配置字段仅声明）。sing UDP 的 rate wrapper 目前注释掉；hy2 Authenticate 只读用户表，不能推断其具备完整在线/IP限制。保留当前行为，并将缺口与性能工作区分。

## 热点优先级与正确性边界

1. P1：CheckLimit 即使在线表命中仍构造新 sync.Map；先测 allocation/profile，再增加 Load 快路径，保留 LoadOrStore 处理首次并发。
2. P3：UpdateUser 混合增删复制 UUID 索引两次；同一批合并为一次复制，不改用户状态和 alive 清理规则。
3. P1 候选：hy2 LogTraffic 的 tag 字符串、全局锁和多层查询；需要真实 QUIC CPU/profile 决定，不能将 TCP microbenchmark 外推。
4. P3 候选：compareUserList O(old+new) 但拼接 UUID+SpeedLimit 两遍，未预分配；更改 key 结构会改变字符串碰撞的既有语义，因此不作为无条件优化。
5. P2 候选：上报整体持 core UID 读锁，节点/用户变更可被大批统计阻塞；需并发 profile，不能假设 RWMutex 是最大锁热点。

三 core 的批量统计均 Load 后 Store(0)，并发 Add 可能丢失；Panel push 失败也未回补已清零数据。首次创建节点 counter 多处 Load+Store 可能覆盖并发计数。不能用吞吐提升掩盖这些既有正确性问题。本轮不改变统计口径/失败重试协议。

DelUsers 清理 limiter 用户/IP/bucket 和 core counter，但 Xray/sing DelNode 未清理所有 UID/counter/LinkManager/阈值状态；热更新后的历史状态保留需要单独生命周期回归。正则缓存长期存在且无容量限制，节点规则本身更新时编译；没有每 packet 编译规则。

Panel HTTP 在定时任务而非 TCP 数据面；用户请求优先 MessagePack，JSON fallback 每用户 ReadValue+Unmarshal 有短期对象；流量上报 map[int][]int64 每条另分配。日志在拒绝/连接/统计路径，sing 拒绝日志 fmt.Sprintf 会先格式化；logrus Debugf 不等同于预先 fmt.Sprintf，但 WithField 仍有构造开销。

## 网络、构建与 runtime

数据转发和 TLS/QUIC/buffer 主要属于固定 go.mod replacement 中的 upstream。sing counter 支持 ExtendedConn/CountFunc，rate.Conn 只暴露普通 net.Conn，可能限制解包优化；需限速开启/关闭分别测量。Xray 设置 CanSpliceCopy 与 pipe/buffer 行为属于真实转发链，不能盲目改 io.CopyBuffer 或增大缓冲。

release 使用 Go 1.25.0、GOEXPERIMENT=jsonv2、全部 core/功能 tags、trimpath、-s -w；core 注册独立受 xray/sing/hysteria2 tag 控制。默认无 tag 构建没有可运行 core。单 core 可减少链接依赖，但协议集合随所选 core 改变；不修改现有条件编译能力。DNS 的 any/map 主要在配置路径，优先级低于连接分配。

启动和文件 reload 调用 runtime.GC；没有硬编码 GOGC/GOMEMLIMIT/GOMAXPROCS。512MB/1GB 主机应先量 RSS、Go runtime 内存及内核 socket/QUIC 占用，再留出系统预算试验 GOMEMLIMIT；不提供未经目标负载验证的固定值。1 核 benchmark 使用 -cpu=1，不代表容器限核或 CPU/Gbps。
