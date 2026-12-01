# Performance Report

2026-09-07，基线 `6edcd91`。本章是该轮审计的快照：控制面/三 core wrapper 审计，保留两项经 benchmark 验证的生产优化，该轮生产修改仅在 `limiter/limiter.go`，当时未提交。后续 R1/R2/C1/C2/C3/C5 的实现已随 v0.4.2 发布，当前实施状态以 [optimization-plan.md](optimization-plan.md) 为准；调用链、任务、状态、锁及既有正确性风险见 [audit.md](audit.md)。原始基准、进程样本和 profile 在 [evidence](evidence)。

## 测量条件与结论边界

- Apple M3 Max，darwin/arm64，Go 1.25.0，`GOEXPERIMENT=jsonv2`。默认 Go 1.27.1 的 vet 会因 module go1.25 与 JSON v2 API 版本不符失败，未升级项目来规避。
- microbenchmark：`-cpu=1 -benchtime=300ms -count=5`，下表为中位数；新基准在相同测试代码下用 Go overlay 替换成基线生产文件，避免比较不同测试实现。早期并行编译期间结果波动较大，不用于最终 ns/op 表。
- 进程测试：同机真实 Xray 客户端 → VLESS TCP 明文 → V2bX → 本地 source/sink，1,000 配置用户，4 个实际认证用户。服务 `GOMAXPROCS=1`，pprof 开启，watch 关闭。不是 Linux 限核/限内存 VPS，也不是 TLS/QUIC 或广域网测试。
- 现有 harness 的 `XrayOptions.DisableSniffing` 是错误嵌套；Options.UnmarshalJSON 将 Xray 选项从顶层解析，profile 确认实际嗅探仍开启。前后配置一致，未修改 harness 来美化结果。
- harness 只计收到的字节，没有逐字节完整性验证或 Panel 账单对账；`runDownload` 结束只等 200ms、不完整 join；`alloc_rate_mb_s` 实际是 HeapAlloc 快照，不能视为分配速率。以下不使用这两个误命名的派生字段。

## 修改前后：局部 benchmark

| 路径 | 前 ns/op | 后 ns/op | 前→后 B/op | 前→后 allocs/op | 耗时降低 |
|---|---:|---:|---:|---:|---:|
| 1万用户，重复检查同一用户/IP | 317.00 | 79.76 | 304→0 | 6→0 | 74.8%（3.97×） |
| 同上，节点限速开启 | 313.50 | 79.90 | 304→0 | 6→0 | 74.5% |
| 首次 IP（含删除上一条记录成本） | 334.40 | 333.50 | 336→336 | 6→6 | 0.3%，视为无明显变化 |
| 1万用户，混合增删100用户 | 802,030 | 420,385 | 902,888→464,176 | 573→537 | 47.6% |

| 用户规模 | 遍历已在线用户检查：前→后 ns/op | 混合更新100用户：前→后 ns/op | 更新前→后 B/op |
|---:|---:|---:|---:|
| 100 | 333.4→96.47 | 38,497→36,627 | 40,952→38,840 |
| 1,000 | 384.1→108.0 | 103,953→68,241 | 138,696→82,400 |
| 10,000 | 468.1→139.1 | 852,414→420,747 | 902,888→464,176 |
| 50,000 | 699.7→269.6 | 4,686,896→2,236,032 | 3,524,781→1,774,770 |

规模基准预先生成 key、建立每用户在线状态；检查优化后全部为 0 B/op、0 allocs/op。更新仍是 O(N+delta)，没有宣称变成 O(delta)。50,000 用户更新耗时降低 52.3%，分配字节约减半。100 用户更新收益小，这是同一项复制消除在小规模上的表现，没有为微小收益另加复杂逻辑。

4 P 的单次 RunParallel 辅助样本为 101.2→18.71 ns/op（304→0 B/op）；不是单连接延迟，也不能与 1 P 表直接相除推算扩展性。

| 优化 | 原因 | 修改 | 性能收益 | 风险与覆盖 |
|---|---|---|---|---|
| 在线表与 IP 命中快路径 | 每连接创建最终丢弃的 sync.Map；已知 IP 的 LoadOrStore 参数逃逸 | 两层先 Load；miss 才构造或 LoadOrStore | 重复连接分配消除，约4×局部提速 | 保留并发首次插入；覆盖首次/重复/拒绝/旧周期IP/并发32个IP |
| UUID 索引单次复制 | 同一更新同时删除和添加导致两次全表复制 | 一次 maps.Copy，先删后加，发布新快照；去掉单用途 helper 和 delKeys slice | 1万用户 B/op -48.6%，时间 -47.6% | 保持旧快照不可变；覆盖纯增、纯删、替换、无变化及 alive 清理 |

没有引入 pool、共享调度器、大 buffer、新常驻 goroutine，也未修改计数精度/限速口径/协议实现。

## 修改前后：100条持有连接的进程样本

| 指标 | 修改前 | 修改后 |
|---|---:|---:|
| 成功持有连接 | 100/100 | 100/100 |
| 空闲 RSS | 30,640 KiB | 27,712 KiB |
| 持有连接 RSS | 46,096 KiB | 44,384 KiB |
| 空闲 HeapAlloc | 3,760,392 B | 3,755,864 B |
| 持有连接 HeapAlloc | 11,883,416 B | 11,770,304 B |
| 持有连接 HeapObjects | 58,868 | 58,039 |
| 累计 CPU 时间（采样时） | 0.07 s | 0.07 s |
| NumGC（空闲→持有连接） | 2→3 | 2→3 |
| goroutine（空闲→持有连接） | 13→414 | 13→414 |
| 关闭连接后3s goroutine | 214 | 214 |

RSS 快照相差 -3.7%、HeapAlloc -1.0%，但进程基线/物理页驻留有明显波动，**不认定为可重复的 RAM 收益**。本轮没有证据证明持续转发 CPU、整体 GC 次数或 goroutine 总量下降。关闭后3s仍有残留，两版本相同；短观察窗口不能判定永久泄漏。

## 持续吞吐的三组交替样本

16连接，1,000配置用户，每组请求5秒，wall包含harness结束宽限；同机回环结果远高于VPS网卡目标，不能解读为低配VPS吞吐能力。

| 中位数指标 | 修改前 | 修改后 | 解读 |
|---|---:|---:|---|
| 吞吐 | 15.180 Gbps | 15.128 Gbps | -0.34%，无明确变化 |
| 服务进程CPU / wall | 57.11% | 57.68% | 无明确CPU降低 |
| CPU秒 / GB收到数据 | 0.3023 | 0.2999 | -0.8%，视为噪声 |
| 传输窗口NumGC增量 | 20 | 20 | 0%，无整体GC次数收益 |
| 结束RSS | 47,120 KiB | 48,336 KiB | +2.6%，无稳定RAM收益 |
| 结束HeapAlloc | 7,179,680 B | 8,385,520 B | 不同GC相位快照，不比较分配速率 |

CPU按 `cpu_sec / wall_s` 计算，CPU/GB按 `cpu_sec / (bytes / 1e9)` 计算。服务CPU不含压测客户端。局部优化值得保留，因为目标是降低连接/用户同步额外成本；它没有改变upstream大流量relay，不将局部74.8%耗时降低宣传成整机CPU降低74.8%。

## profile 解释

- 连接 microbenchmark 的原始 alloc_space 中约99%累计分配来自 CheckLimit 及其 map 节点；第一步仅避免创建外层 map 后仍16 B/op；补上已知 IP Load 后 0 B/op。最终 profile 不再采样到重复连接路径的累计分配，剩余主要是 fixture/AddLimiter/pprof 初始化。profile 总分配含 benchmark 校准与初始化，不能用其绝对总量计算 B/op。
- 持续转发 CPU profile（各5秒）中，syscall.syscallX + syscall.Syscall 占前95.37%、后96.44%。这是 Darwin read/write 路径的样本，不能说明 Linux splice 的占比，也不是 syscall 次数统计。
- 转发 alloc_space：主要为 upstream `buf.New`、`Buffer.Release`、`allocStrategy.Alloc`；修改后前三者 flat 合计约82.7%。本地 heap 采样的最大单项为 upstream bytespool（约1MiB），而非新的 V2bX 临时 map。
- 两次转发 mutex profile 均未采到锁等待；意味着该样本不能识别最大 mutex 瓶颈，不意味着生产无锁竞争。block profile 主要是嗅探等待上游数据的 select（累计约16秒，来自多连接重叠等待），不是消耗16秒CPU。
- 逃逸分析确认 CheckLimit/UpdateUser 因函数复杂度不可 inline；保留可读代码。新对象仍在冷分支逃逸，但已命中的快路径没有运行时分配。未通过人工拆分函数迎合 inline 阈值。

## 八个关键问题

1. **最大 CPU 瓶颈**：已测 VLESS 持续转发为 read/write 系统调用；连接建立的 V2bX overhead 中本次确认的冗余分配已消除。不能宣称所有 core 的最大瓶颈相同。
2. **最大 RAM 消耗**：当前转发 heap 采样最大单项为 Xray bytespool；连接还包含 upstream buffer、状态、栈。全功能 core、TLS、QUIC 和 Linux socket 内存需另外测量。
3. **最大 GC 来源**：持续转发样本为 upstream buf/MultiBuffer 对象；用户变化时还有整表 diff/JSON/索引复制。原重复连接 map 短命对象已消除。
4. **最大锁竞争**：本次真实流量 mutex 样本无命中，无法量化排序。静态候选为 hy2 的全局 limiter 读锁、core 用户更新与统计共用的 UID RWMutex、Xray 每用户 LinkManager。必须用混合变更负载验证。
5. **RAM/user**：优化后空闲100与5000用户 HeapAlloc 分别2,818,760与7,816,648 B，差分约 **1,020 B/配置用户**。这是单 Xray 配置的堆估计，不含固定开销，也不是RSS承诺。两次RSS驻留波动过大，不作稳定每用户RSS估计。
6. **RAM/active connection**：100条持有连接相对空闲的 HeapAlloc 增量约 **79.3→78.3 KiB/连接**；RSS差分约154.6→166.7 KiB/连接，反而波动上升，不能宣称优化了驻留连接内存。含上游、采样和后台状态，不等于 wrapper 大小；goroutine增量约4/连接。
7. **扩展性瓶颈**：高用户数时全量同步/diff/索引复制仍O(N)，统计全表持UID读锁；高连接数时upstream状态/栈/buffer线性增长，长连接大流量受网络系统调用与协议成本限制。热更新生命周期和统计正确性是安全扩展前置条件。
8. **下一阶段三个方向**：①先用故障/并发回归修复统计清零、首次counter发布与任务/节点退出；②真实Linux上分core、限速开关、TLS/QUIC和连接churn采profile并测每连接内存；③在1万/5万用户混合同步下量化diff/Panel解码/UID锁后，再决定索引或批量方案。

## 验证状态

- 新增的零分配回归：overlay原代码失败（6 allocs），修改后通过。
- `go test ./...` 已实际执行：既有 TestConf_Watch 永久select阻塞，TestLego_CreateCertByDns 使用占位token调用真实Cloudflare/ACME失败。保留原用例，未声称全量通过。
- 基线 `go test -race ./... -timeout=90s` 同样受上述现有用例影响；最终代码再次执行 `go test -race ./... -timeout=15s`，仍因Watch超时和占位ACME认证失败退出1，摘要在 evidence/full-test-limitations.txt。
- `go test ./... -skip '^(TestLego_.*|TestConf_Watch)$' -timeout=60s`：通过。
- 同上加 `-race`：通过。该结果是已覆盖路径的race检查，不证明未覆盖的生产热更新链没有竞态。
- `go vet ./...`：通过；`git diff --check`：通过。
- 单 `xray` 构建、发布所用全部 tags 构建：通过。未剥离调试信息的单 Xray binary 约97.7MiB、全部tags约120MiB；这是磁盘文件大小，不是RAM节省。条件编译能力未改变。
- staticcheck：当前未安装，未运行。sing/hy2只编译，未运行协议E2E；Linux A/B/C目标机未测；TLS、证书签发成功、故障回补、完整计费正确性未由本轮验证。

## 复现

从项目根目录执行。输出放独立临时目录，测试可能创建 node/1.pem、node/1.key、node/cert，不要使用生产密钥作为测试路径。

```sh
export GOTOOLCHAIN=go1.25.0
export GOEXPERIMENT=jsonv2
go test ./limiter -run '^$' -bench 'BenchmarkCheckLimit|BenchmarkUpdateUser' -benchmem -benchtime=300ms -count=5 -cpu=1
go test ./... -skip '^(TestLego_.*|TestConf_Watch)$' -timeout=60s
go test -race ./... -skip '^(TestLego_.*|TestConf_Watch)$' -timeout=60s
go vet ./...
go test ./limiter -run '^$' -bench BenchmarkCheckLimitParallel -cpu=4 -mutexprofile=/tmp/v2bx-mutex.pprof -blockprofile=/tmp/v2bx-block.pprof -o /tmp/v2bx-limiter.test
go build -gcflags='github.com/InazumaV/V2bX/limiter=-m=2' ./limiter
go tool pprof -top docs/performance/evidence/e2e-after-profile/profile_5.pprof
```

基线测试使用 `git show 6edcd91:limiter/limiter.go` 保存到临时文件，通过 `-overlay` 的 Replace 将绝对路径 limiter/limiter.go 指向该文件。保留本轮 performance_test.go，使用相同命令测量；不需切换或覆盖工作树。

Xray进程复现：`go build -tags xray -o /tmp/v2bx .`；在e2e子模块 `go build -o /tmp/v2bx-harness ./harness`，然后运行 `/tmp/v2bx-harness -bin /tmp/v2bx -scenario conn -users 1000 -conns 100 -out /tmp/v2bx-result -env GOMAXPROCS=1`。profile场景使用 `-scenario profile -secs 5`；吞吐使用 `-scenario tput -conns 16 -secs 5`。固定端口要求串行运行。

## Linux低配VPS验收与runtime建议

| 环境 | 用户/流量目标 | 必须补测 |
|---|---|---|
| A：1 vCPU/512MB | 100用户，100–500Mbps | idle/连接阶梯/突发同步；OOM与p99延迟 |
| B：1 vCPU/1GB | 1000用户，500Mbps–1Gbps | 固定字节传输CPU/GB、持续与连接churn对照 |
| C：2 vCPU/1GB | 5000+用户，1Gbps+ | 混合更新、mutex/block、QUIC/TLS、用户增删后状态释放 |

每组分别测试Xray/sing/hy2、TCP/UDP、限速开启/关闭，固定相同版本/协议/字节数/连接数；先预热再前后交替至少5次，记录RSS峰值、runtime/metrics、cgroup memory、socket内存、上下文切换/syscall、流量内容校验与Panel账单总量。Linux用pidstat/perf/pprof，不能用本机Darwin CPU结果代替。

先保持GOGC默认策略观察GC CPU与延迟，再调GOMEMLIMIT。它是Go runtime软内存限制，不是RSS/容器硬上限；应扣除系统、其他进程、内核socket及非Go开销并留余量，过低会导致GC抖动。见[Go GC Guide](https://go.dev/doc/gc-guide)与[runtime文档](https://pkg.go.dev/runtime)。本轮不硬编码参数，也没有给出未经目标机实测的固定MB值。

## 后续优化

- [optimization-plan.md](optimization-plan.md):容量与速度优化方案及实施状态。
- [vps-tuning.md](vps-tuning.md):VPS 内核/运行时调优基线(R1),hy2 节点必读。
