# V2bX 容量与速度优化方案(2026-10-25)

> **实施状态(2026-10-25)**:R1、R2、C1、C2、C3、C5 已完成并通过
> `go test -race` 与基准验证;C4(在线 IP 集合瘦身)、C6(sing UDP 限速)
> 待下一轮,按计划单独提交与评审。

目标:在内存与 CPU 都较弱的 VPS 上服务更多用户、压榨满带宽,并尽可能提高单用户速度。

## 现状结论:瓶颈在哪、不在哪

基于 `docs/performance/evidence/` 的实测与本方案核查:

- **应用层已不是 CPU 瓶颈**。`after-cpu-top.txt` 显示 96%+ CPU 耗在 `readv/writev`
  系统调用(xray-core 数据面),V2bX 自身逻辑占比 <4%;mutex/block profile 干净。
- **内存大头是连接,不是用户**。5000 用户 idle 仅 ~7.8MB 堆(约 1.5KB/用户,
  `e2e-after5000-idle`);每条 TCP 连接约 2 个 goroutine + 收发缓冲。
- **已确认的有利结构**:未限速的 xray 用户走内核零拷贝 splice(fork 的
  `proxy.CopyRawConnIfExist` 在 splice 模式下仍有 readCounter/writeCounter/
  statWriter 补偿累加,计费不丢);限速用户被正确禁用 splice(`CanSpliceCopy=3`)。
- **速度敌人**:① hy2(QUIC)内核收发缓冲默认 208KB,高带宽线路吞吐坍塌的第一原因;
  ② TCP 拥塞算法默认非 BBR;③ 被限速用户的 1 秒突发式限速锯齿(juju 令牌桶
  `NewBucketWithQuantum(1s, limit, limit)`,突发一秒→卡一秒)。
- `juju/ratelimit.Bucket` 每次 `Wait` 持 mutex:单用户多连接共享一桶,高并发限速
  用户存在集中锁竞争。

## 第一档:运维基线(零/低代码,收益最大)

### R1. 内核参数基线(文档 + systemd 模板)

hy2 官方要求大 UDP 缓冲。V2bX 自己 `net.ListenUDP` 持有 hy2 socket
(`core/hy2/config.go getConn`),quic-go 会尝试调大缓冲但被 `rmem_max` 钳制。

```conf
# /etc/sysctl.d/99-v2bx.conf
net.core.rmem_max=16777216
net.core.wmem_max=16777216
net.ipv4.tcp_congestion_control=bbr
net.core.default_qdisc=fq
net.core.somaxconn=4096
net.ipv4.tcp_notsent_lowat=131072
```

配套 systemd `LimitNOFILE=1048576`。模板交付于 `docs/performance/`。

### R2. GC / 内存上限自动化

Go 默认 GOGC=100(堆翻倍才 GC),小内存 VPS 等价于少服务一半用户或 OOM。

- 启动早期:若用户未设 `GOMEMLIMIT` 环境变量且配置未覆盖,按优先级
  `Performance.MemoryLimitMB` > cgroup 内存上限 ×0.9 > 宿主总内存 ×0.85,
  调 `debug.SetMemoryLimit`。
- `Performance.GCPercent` 可选覆盖 `debug.SetGCPercent`。
- 位置:`conf` 新增 `Performance` 段;`cmd/server.go` 在加载配置后、启动 core 前应用。

收益:同内存用户容量 +30~80%(视工作集),消除 OOM。风险:软限制,配置过低
会 CPU 抖动,默认值保守。

## 第二档:代码优化(按性价比排序)

### C1. SpeedBucket v2:无锁平滑限速器(替换 juju/ratelimit)

`limiter/speed.go` 内部实现改为"截止时间步调器"(clock pro-rata):

- 单个 `atomic.Int64 nextSend` 记录下一个可发送时刻;`Wait(n)` 一次 CAS 预约
  `n×nsPerByte`,无 mutex。
- 速率以 `nsPerUnit`(每 4096 字节纳秒数)原子存储;限速变更按新旧速率等比
  缩放未清偿的"时间债",只缩不放。
- 突发额度:允许追赶最多 100ms 的令牌(替换 1 秒整桶突发),消除锯齿,
  对 TCP/QUIC 拥塞控制友好,限速值不变时 goodput 显著提升。
- 对外接口 `Wait/SetStatic/SetDynamic/currentLimit` 不变,`speed_test.go`
  生命周期测试全保留。彻底移除 juju/ratelimit 依赖。

### C2. hy2 UDP socket 应用内兜底调缓冲

`getConn` 拿到 `*net.UDPConn` 后 `SetReadBuffer/SetWriteBuffer(16MB)`,
被 sysctl 钳制时静默降级并提示。R1 未做的机器也能吃到部分收益。

### C3. GetSpeedBucket 热路径重排

hy2 `LogTraffic` 每读块调用一次。改为先查 `SpeedLimiter`(桶指针在限速
变更/动态更新时原地变,指针稳定,命中即返回),未命中再查 `UserLimitInfo`;
动态过期记录清理移到 miss 路径与 SpeedChecker 周期。省 1 次 sync.Map
查找 + 2 次 `time.Now()`。

### C4. 每用户在线 IP 集合瘦身(独立提交)

`UserOnlineIP` 每用户一个 `sync.Map`(空表 ~350B)→ 换小结构
`map[string]struct{}` + `sync.Mutex`(首连写、其余读)。10 万用户规模
limiter 层内存约省一半,`GetOnlineDevice` 遍历更快。
约束:`TestConcurrentFirstOnlineIP` 等并发语义测试必须保持绿;
用 5 万用户 idle 内存做 before/after。

### C5. xray 缓冲权衡文档化

`conf/xray.go BufferSize`(默认 64KB/连接)的权衡表:

| 场景 | 建议 | 原因 |
|---|---|---|
| 弱 CPU 小内存、多用户多连接 | 16~32KB | 省内存,syscall 略增 |
| 大带宽压吞吐、连接少 | 256~512KB | writev 密度下降(profile 中占 57%) |

### C6. sing UDP 限速一致性(最后做,单独评审)

sing 的 `RoutedPacketConnection` 目前只计数不限速(xray UDP、hy2 全程均有限速)。
注意:UDP 场景不能用阻塞 pacing(会拖整个包处理循环),需"记账+超限断开"实现。

## 明确不做的事

- 不重写/替换上游协议栈拷贝循环:96% CPU 在 syscall,应用层无空间。
- 不给 `LogTraffic` 加 per-connection 桶缓存:桶与用户生命周期绑定,失效逻辑
  复杂而收益 ~100ns/块。
- 不从应用内自动改 sysctl:需特权且污染宿主配置,文档+模板交付。

## 实施顺序与验证

1. R1+R2 → 基准留档;
2. C1(独立文件,e2e 框架 before/after 对比);
3. C2+C3+C5 打包;
4. C4(单独提交,内存 before/after);
5. C6 最后,单独评审。

每步:`go test -race` + `limiter/performance_test.go` 基准 + e2e JSON 留档
`docs/performance/evidence/`;上线前后用 `V2BX_PPROF_ADDR` 抓 CPU/heap 对比。
