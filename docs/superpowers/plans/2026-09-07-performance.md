# V2bX Measured Performance Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task. 本任务按用户授权在当前会话连续执行，以测试和数据作为检查点，不自动提交。

**Goal:** 保留业务行为，减少连接检查分配和混合用户同步复制，给出可重现证据及实机验收边界。

**Architecture:** 保留现有 sync.Map/atomic 发布和 core 接口。仅优化已确认的冗余构造及复制；其他热点列入审计，不重写 relay。

**Tech Stack:** Go 1.25.0 + GOEXPERIMENT=jsonv2；Go benchmark、race、vet、pprof。

---

- [x] 阅读启动、Panel、三 core adapter、统计、limiter、任务及构建路径；记录于 docs/performance/audit.md。
- [x] 在修改生产代码前执行原有 tests 和 benchmark，结果保存 /tmp/v2bx-performance-20260907。
- [x] 在 limiter/performance_test.go 增加重复/首次/拒绝/IP上报/并发首连行为回归，用户增删后索引与旧快照不变回归；覆盖 100/1000/10000/50000 用户基准。
- [x] 对 CheckLimit 用已存在对象 Load 快路径，仅 miss 构造并 LoadOrStore；既有 Loaded 分支保持不变。

```go
v, loaded := l.UserOnlineIP.Load(taguuid)
if !loaded {
    newipMap := new(sync.Map)
    newipMap.Store(ip, uid)
    v, loaded = l.UserOnlineIP.LoadOrStore(taguuid, newipMap)
}
if loaded { /* existing loaded branch, unchanged */ }
```

- [x] UpdateUser 删除内部 removeKeys/upsertAll 单用途 helper；原 map 非 nil 且有改动时 maps.Copy 一次，先按 deleted UUID 删除，再按 added UUID 写入，Store 新 map；保留 alive/user/IP/bucket 操作。
- [x] 用相同 Go/CPU/基准重复测量，命令 `GOTOOLCHAIN=go1.25.0 GOEXPERIMENT=jsonv2 go test ./limiter -run '^$' -bench . -benchmem -cpu=1 -count=5`；无收益的生产修改撤销。
- [x] 运行 `go test ./...`、`go test -race ./...`、`go vet ./...`（相同工具链环境）；外部 ACME/Panel依赖失败明确记录，另运行隔离回归。
- [x] 检查 core build tags，运行 CPU/allocs/mutex/block profile 与逃逸分析，记录测量边界、RAM/user、RAM/connection 可用证据和下一步 Linux A/B/C 矩阵。
- [x] 将原始结果与最终报告保存 docs/performance，检查 git diff 与工作区生成文件。

结果：两项优化保留；全量原有测试受永久Watch/外部ACME用例阻塞，隔离测试与race及vet通过。Linux目标机、sing/hy2协议E2E和staticcheck未运行，见最终报告。未提交代码。
