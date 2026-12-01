# 动态限速与 Hysteria2 用户限速实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 让 `EnableDynamicSpeedLimit` 真正可用，并让 Hysteria2 的用户级 `speed_limit` 应用到 TCP/UDP 流量。

**Architecture:** 用可原地刷新速率的 `limiter.SpeedBucket` 替换连接直接持有的 `ratelimit.Bucket`；节点侧用按周期交换的 `trafficWindow` 统计每个用户窗口流量；Hy2 在 `LogTraffic` 中等待用户限速桶。

**Tech Stack:** Go、`github.com/juju/ratelimit`、现有 xray / sing-box / Hysteria2 核心适配层。

> **工作区说明：** 当前仓库已有未提交的改动。执行本计划时只修改和验证，不自动 `git commit` 已有文件，避免把用户已有改动混入提交；最后统一 review diff。

---

## 文件结构

### 新增

- `limiter/speed.go`：`SpeedBucket`，可动态刷新速率和过期时间的限速桶。
- `limiter/speed_test.go`：`SpeedBucket` 单元测试。
- `limiter/limiter_test.go`：动态限速与用户信息生命周期测试。
- `node/traffic.go`：动态限速窗口 `trafficWindow`。
- `node/traffic_test.go`：窗口与 `SpeedChecker` 测试。
- `common/rate/rate.go`：`Waiter` 接口。

### 修改

- `common/rate/conn.go`、`common/rate/writer.go`：从 `*ratelimit.Bucket` 改为 `Waiter`。
- `limiter/limiter.go`：接入 `SpeedBucket`、动态开关、过期修复、`GetSpeedBucket`。
- `api/panel/user.go`：`UserTraffic` 增加内部 `UUID` 字段。
- `core/xray/user.go`、`core/sing/user.go`、`core/hy2/user.go`：填充 UUID。
- `node/controller.go`：limiter 原子指针、trafficWindow 字段。
- `node/task.go`：启动动态任务、累计流量、`SpeedChecker` 真正执行。
- `node/user.go`：上报流量时累计动态窗口。
- `core/hy2/hook.go`：`LogTraffic` 应用用户限速桶。
- `conf/limit.go`：配置注释和 `Valid()`。
- `README.md`：更新动态限速状态。

---

## Task 1：可动态刷新的限速桶和 Waiter 接口

**Files:**
- Create: `common/rate/rate.go`
- Modify: `common/rate/conn.go`
- Modify: `common/rate/writer.go`
- Create: `limiter/speed.go`
- Test: `limiter/speed_test.go`

- [ ] **Step 1: 新增 Waiter 接口**

`common/rate/rate.go`：

```go
package rate

// Waiter is the minimal rate-limiting interface used by connection wrappers.
type Waiter interface {
	Wait(count int64)
}
```

- [ ] **Step 2: 修改 rate.Conn 使用 Waiter**

`common/rate/conn.go`：

```go
package rate

import "net"

func NewConnRateLimiter(c net.Conn, l Waiter) *Conn {
	return &Conn{
		Conn:    c,
		limiter: l,
	}
}

type Conn struct {
	net.Conn
	limiter Waiter
}

func (c *Conn) Read(b []byte) (n int, err error) {
	n, err = c.Conn.Read(b)
	if n > 0 && c.limiter != nil {
		c.limiter.Wait(int64(n))
	}
	return n, err
}

func (c *Conn) Write(b []byte) (n int, err error) {
	n, err = c.Conn.Write(b)
	if n > 0 && c.limiter != nil {
		c.limiter.Wait(int64(n))
	}
	return n, err
}
```

- [ ] **Step 3: 修改 rate.Writer 使用 Waiter**

`common/rate/writer.go`：

```go
package rate

import (
	"github.com/xtls/xray-core/common"
	"github.com/xtls/xray-core/common/buf"
)

type Writer struct {
	writer  buf.Writer
	limiter Waiter
}

func NewRateLimitWriter(writer buf.Writer, limiter Waiter) buf.Writer {
	return &Writer{
		writer:  writer,
		limiter: limiter,
	}
}

func (w *Writer) Close() error {
	return common.Close(w.writer)
}

func (w *Writer) WriteMultiBuffer(mb buf.MultiBuffer) error {
	if w.limiter != nil {
		w.limiter.Wait(int64(mb.Len()))
	}
	return w.writer.WriteMultiBuffer(mb)
}
```

- [ ] **Step 4: 新增 SpeedBucket**

`limiter/speed.go`：

```go
package limiter

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/juju/ratelimit"
)

// SpeedBucket is a rate limiter whose rate can be changed while connections
// keep a stable pointer to it. It supports a temporary dynamic rate that
// automatically falls back to the static rate after expireAt.
type SpeedBucket struct {
	mu           sync.Mutex
	staticLimit  int64
	dynamicLimit int64
	expireAt     atomic.Int64
	bucket       atomic.Pointer[ratelimit.Bucket]
	limit        atomic.Int64
}

func newSpeedBucket(staticLimit int64) *SpeedBucket {
	b := &SpeedBucket{staticLimit: staticLimit}
	b.rebuildLocked(staticLimit)
	return b
}

// Wait blocks until count bytes are allowed by the current rate.
func (b *SpeedBucket) Wait(count int64) {
	if expire := b.expireAt.Load(); expire != 0 && time.Now().UnixNano() >= expire {
		b.expireDynamic()
	}
	if bucket := b.bucket.Load(); bucket != nil {
		bucket.Wait(count)
	}
}

// Configure replaces all rate state. It is safe to call on every connection.
func (b *SpeedBucket) Configure(staticLimit, dynamicLimit int64, expire time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.staticLimit = staticLimit
	b.dynamicLimit = dynamicLimit
	if dynamicLimit > 0 && !expire.IsZero() {
		b.expireAt.Store(expire.UnixNano())
	} else {
		b.expireAt.Store(0)
	}
	b.rebuildLocked(b.effectiveLimitLocked())
}

// SetDynamic changes only the temporary rate and its expiry.
func (b *SpeedBucket) SetDynamic(dynamicLimit int64, expire time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dynamicLimit = dynamicLimit
	if dynamicLimit > 0 && !expire.IsZero() {
		b.expireAt.Store(expire.UnixNano())
	} else {
		b.expireAt.Store(0)
	}
	b.rebuildLocked(b.effectiveLimitLocked())
}

func (b *SpeedBucket) expireDynamic() {
	b.mu.Lock()
	defer b.mu.Unlock()
	expire := b.expireAt.Load()
	if expire == 0 || time.Now().UnixNano() < expire {
		return
	}
	b.dynamicLimit = 0
	b.expireAt.Store(0)
	b.rebuildLocked(b.effectiveLimitLocked())
}

func (b *SpeedBucket) effectiveLimitLocked() int64 {
	if b.dynamicLimit > 0 && b.expireAt.Load() > time.Now().UnixNano() {
		if b.staticLimit > 0 && b.staticLimit < b.dynamicLimit {
			return b.staticLimit
		}
		return b.dynamicLimit
	}
	return b.staticLimit
}

func (b *SpeedBucket) rebuildLocked(limit int64) {
	if b.limit.Load() == limit {
		return
	}
	b.limit.Store(limit)
	if limit <= 0 {
		b.bucket.Store(nil)
		return
	}
	b.bucket.Store(ratelimit.NewBucketWithQuantum(time.Second, limit, limit))
}

// currentLimit is used by tests to inspect the effective bytes/second rate.
func (b *SpeedBucket) currentLimit() int64 {
	return b.limit.Load()
}
```

- [ ] **Step 5: 写失败测试**

`limiter/speed_test.go`：

```go
package limiter

import (
	"testing"
	"time"
)

func TestSpeedBucketDynamicLifecycle(t *testing.T) {
	static := mbpsToBytes(100)
	b := newSpeedBucket(static)
	if got := b.currentLimit(); got != static {
		t.Fatalf("static limit = %d, want %d", got, static)
	}

	dynamic := mbpsToBytes(20)
	b.SetDynamic(dynamic, time.Now().Add(time.Hour))
	if got := b.currentLimit(); got != dynamic {
		t.Fatalf("dynamic limit = %d, want %d", got, dynamic)
	}

	b.SetDynamic(dynamic, time.Now().Add(-time.Second))
	b.expireDynamic()
	if got := b.currentLimit(); got != static {
		t.Fatalf("after expiry limit = %d, want %d", got, static)
	}
}

func TestSpeedBucketDynamicFallsBackToUnlimited(t *testing.T) {
	b := newSpeedBucket(0)
	b.SetDynamic(mbpsToBytes(10), time.Now().Add(time.Hour))
	if got := b.currentLimit(); got != mbpsToBytes(10) {
		t.Fatalf("dynamic limit = %d, want %d", got, mbpsToBytes(10))
	}

	b.SetDynamic(mbpsToBytes(10), time.Now().Add(-time.Second))
	b.expireDynamic()
	if got := b.currentLimit(); got != 0 {
		t.Fatalf("after expiry limit = %d, want 0", got)
	}
}
```

- [ ] **Step 6: 运行测试，确认失败**

Run:

```bash
go test ./limiter -run 'TestSpeedBucket' -count=1
```

Expected: 编译失败，`mbpsToBytes` 未定义；这是下一步要补的。

- [ ] **Step 7: 补 mbps 转换并跑测试**

在 `limiter/limiter.go` 增加：

```go
func mbpsToBytes(limit int) int64 {
	if limit <= 0 {
		return 0
	}
	return int64(limit) * 1000000 / 8
}
```

Run:

```bash
gofmt -w common/rate/rate.go common/rate/conn.go common/rate/writer.go limiter/speed.go limiter/speed_test.go limiter/limiter.go
go test ./limiter -run 'TestSpeedBucket' -count=1
```

Expected: PASS。

---

## Task 2：Limiter 接入 SpeedBucket 和动态开关

**Files:**
- Modify: `limiter/limiter.go`
- Test: `limiter/limiter_test.go`

- [ ] **Step 1: 修改 Limiter 字段和 AddLimiter**

`limiter/limiter.go` 顶部结构体改为：

```go
type Limiter struct {
	Tag            string
	Rules          atomic.Pointer[RuleSnapshot]
	SpeedLimit     int
	dynamicEnabled bool
	UserOnlineIP   *sync.Map
	OldUserOnline  atomic.Pointer[sync.Map]
	UUIDtoUID      atomic.Pointer[map[string]int]
	UserLimitInfo  *sync.Map
	SpeedLimiter   *sync.Map // key: UUID, value: *SpeedBucket
	AliveList      atomic.Pointer[map[int]int]
}
```

`AddLimiter` 初始化：

```go
info := &Limiter{
	Tag:            tag,
	SpeedLimit:     l.SpeedLimit,
	dynamicEnabled: l.EnableDynamicSpeedLimit && l.DynamicSpeedLimitConfig.Valid(),
	UserOnlineIP:   new(sync.Map),
	UserLimitInfo:  new(sync.Map),
	SpeedLimiter:   new(sync.Map),
}
```

- [ ] **Step 2: 修改 CheckLimit**

把 `CheckLimit` 中旧的 `nodeLimit/userLimit` 和过期处理删掉，保留设备数逻辑。关键改动：

```go
func (l *Limiter) CheckLimit(taguuid string, ip string, isTcp bool, noSSUDP bool) (Bucket *SpeedBucket, Reject bool) {
	ip = strings.TrimPrefix(ip, "::ffff:")
	userKey := cleanUserKey(taguuid)
	oldOnline := l.OldUserOnline.Load()

	deviceLimit := 0
	var uid int
	if v, ok := l.UserLimitInfo.Load(userKey); ok {
		u := v.(*UserLimitInfo)
		deviceLimit = u.DeviceLimit
		uid = u.UID
	} else {
		return nil, true
	}
	if noSSUDP {
		// ... 保持现有设备数逻辑不变 ...
	}

	return l.GetSpeedBucket(userKey), false
}
```

> 设备数分支的代码保持原样，只把末尾的限速桶创建替换为 `GetSpeedBucket`。

- [ ] **Step 3: 新增 GetSpeedBucket**

```go
// GetSpeedBucket returns the refreshable bucket for a user. It returns nil
// when the user has no active limit and dynamic speed limit is disabled.
func (l *Limiter) GetSpeedBucket(uuid string) *SpeedBucket {
	key := cleanUserKey(uuid)
	v, ok := l.UserLimitInfo.Load(key)
	if !ok {
		return nil
	}
	u := v.(*UserLimitInfo)
	staticLimit, dynamicLimit, expire := l.userSpeedLimits(u)

	if v, ok := l.SpeedLimiter.Load(key); ok {
		bucket := v.(*SpeedBucket)
		bucket.Configure(staticLimit, dynamicLimit, expire)
		return bucket
	}
	if staticLimit == 0 && dynamicLimit == 0 && !l.dynamicEnabled {
		return nil
	}

	bucket := newSpeedBucket(staticLimit)
	bucket.Configure(staticLimit, dynamicLimit, expire)
	actual, loaded := l.SpeedLimiter.LoadOrStore(key, bucket)
	if loaded {
		bucket = actual.(*SpeedBucket)
		bucket.Configure(staticLimit, dynamicLimit, expire)
	}
	return bucket
}

// userSpeedLimits resolves the effective static and dynamic limits in bytes/s.
func (l *Limiter) userSpeedLimits(u *UserLimitInfo) (staticLimit, dynamicLimit int64, expire time.Time) {
	static := determineSpeedLimit(l.SpeedLimit, u.SpeedLimit)
	expireUnix := u.ExpireTime.Load()
	if expireUnix != 0 {
		if expireUnix <= time.Now().Unix() {
			u.DynamicSpeedLimit.Store(0)
			u.ExpireTime.Store(0)
		} else if d := int(u.DynamicSpeedLimit.Load()); d > 0 {
			dynamicLimit = mbpsToBytes(determineSpeedLimit(static, d))
			expire = time.Unix(expireUnix, 0)
		} else {
			u.ExpireTime.Store(0)
		}
	}
	return mbpsToBytes(static), dynamicLimit, expire
}
```

- [ ] **Step 4: 修改 UpdateDynamicSpeedLimit**

```go
func (l *Limiter) UpdateDynamicSpeedLimit(tag, uuid string, limit int, expire time.Time) error {
	key := cleanUserKey(uuid)
	v, ok := l.UserLimitInfo.Load(key)
	if !ok {
		return errors.New("not found")
	}
	u := v.(*UserLimitInfo)
	u.DynamicSpeedLimit.Store(int64(limit))
	if limit > 0 && !expire.IsZero() {
		u.ExpireTime.Store(expire.Unix())
	} else {
		u.ExpireTime.Store(0)
	}
	l.GetSpeedBucket(key)
	return nil
}
```

- [ ] **Step 5: 修改 UpdateUser，让静态限速变化也刷新已有连接**

在 `UpdateUser` 开头记录被重新添加的 UUID：

```go
addedUUIDs := make(map[string]struct{}, len(added))
for i := range added {
	addedUUIDs[added[i].Uuid] = struct{}{}
}
```

删除用户时，只有不在 `added` 里的才删除限速桶：

```go
for i := range deleted {
	uuid := deleted[i].Uuid
	l.UserLimitInfo.Delete(uuid)
	l.UserOnlineIP.Delete(uuid)
	if _, reAdded := addedUUIDs[uuid]; !reAdded {
		l.SpeedLimiter.Delete(uuid)
	}
}
```

新增用户时，如果已有桶就更新静态速率并清掉动态速率：

```go
if v, ok := l.SpeedLimiter.Load(added[i].Uuid); ok {
	bucket := v.(*SpeedBucket)
	bucket.Configure(mbpsToBytes(determineSpeedLimit(l.SpeedLimit, userLimit.SpeedLimit)), 0, time.Time{})
}
```

- [ ] **Step 6: 写失败测试**

`limiter/limiter_test.go`：

```go
package limiter

import (
	"testing"
	"time"

	"github.com/InazumaV/V2bX/api/panel"
	"github.com/InazumaV/V2bX/conf"
)

func dynamicConfig(speed int) *conf.LimitConfig {
	return &conf.LimitConfig{
		EnableDynamicSpeedLimit: true,
		DynamicSpeedLimitConfig: &conf.DynamicSpeedLimitConfig{
			Periodic:   1,
			Traffic:    1,
			SpeedLimit: speed,
			ExpireTime: 1,
		},
	}
}

func TestDynamicExpiryKeepsUser(t *testing.T) {
	tag := t.Name()
	l := AddLimiter(tag, dynamicConfig(10), []panel.UserInfo{{Id: 1, Uuid: "u1"}}, nil)
	t.Cleanup(func() { DeleteLimiter(tag) })

	if err := l.UpdateDynamicSpeedLimit(tag, "u1", 10, time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	b, reject := l.CheckLimit("u1", "1.2.3.4", true, false)
	if reject {
		t.Fatal("user rejected after dynamic expiry")
	}
	if b == nil {
		t.Fatal("dynamic-enabled user must keep a refreshable bucket")
	}
	if got := b.currentLimit(); got != 0 {
		t.Fatalf("limit = %d, want 0", got)
	}
	if _, ok := l.UserLimitInfo.Load("u1"); !ok {
		t.Fatal("user info must not be deleted on dynamic expiry")
	}
}

func TestDynamicUpdateAffectsExistingBucket(t *testing.T) {
	tag := t.Name()
	l := AddLimiter(tag, dynamicConfig(10), []panel.UserInfo{{Id: 1, Uuid: "u1", SpeedLimit: 100}}, nil)
	t.Cleanup(func() { DeleteLimiter(tag) })

	b1, reject := l.CheckLimit("u1", "1.2.3.4", true, false)
	if reject || b1 == nil {
		t.Fatal("expected bucket")
	}
	if err := l.UpdateDynamicSpeedLimit(tag, "u1", 10, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	b2, reject := l.CheckLimit("u1", "1.2.3.4", true, false)
	if reject || b2 == nil {
		t.Fatal("expected bucket")
	}
	if b1 != b2 {
		t.Fatal("existing connections must keep the same bucket pointer")
	}
	if got := b1.currentLimit(); got != mbpsToBytes(10) {
		t.Fatalf("limit = %d, want %d", got, mbpsToBytes(10))
	}
}

func TestNoLimitWithoutDynamic(t *testing.T) {
	tag := t.Name()
	l := AddLimiter(tag, &conf.LimitConfig{}, []panel.UserInfo{{Id: 1, Uuid: "u1"}}, nil)
	t.Cleanup(func() { DeleteLimiter(tag) })

	b, reject := l.CheckLimit("u1", "1.2.3.4", true, false)
	if reject {
		t.Fatal("unexpected reject")
	}
	if b != nil {
		t.Fatal("bucket must be nil without any limit")
	}
}
```

- [ ] **Step 7: 运行测试，确认失败**

```bash
go test ./limiter -run 'TestDynamic|TestNoLimit' -count=1
```

Expected: 失败，`CheckLimit` 仍返回 `*ratelimit.Bucket` / `UpdateDynamicSpeedLimit` 不刷新桶。

- [ ] **Step 8: 完成实现并跑测试**

```bash
gofmt -w limiter/limiter.go limiter/limiter_test.go limiter/speed.go
go test ./limiter -count=1
```

Expected: PASS，包括现有 limiter 测试。

---

## Task 3：UserTraffic 增加 UUID 并填充

**Files:**
- Modify: `api/panel/user.go`
- Modify: `core/xray/user.go`
- Modify: `core/sing/user.go`
- Modify: `core/hy2/user.go`

- [ ] **Step 1: 增加内部 UUID 字段**

`api/panel/user.go`：

```go
type UserTraffic struct {
	UID      int
	UUID     string `json:"-" msgpack:"-"`
	Upload   int64
	Download int64
}
```

- [ ] **Step 2: 三个核心填充 UUID**

`core/xray/user.go`：

```go
trafficSlice = append(trafficSlice, panel.UserTraffic{
	UID:      x.users.uidMap[email],
	UUID:     email,
	Upload:   up,
	Download: down,
})
```

`core/sing/user.go`：

```go
trafficSlice = append(trafficSlice, panel.UserTraffic{
	UID:      b.users.uidMap[uuid],
	UUID:     uuid,
	Upload:   up,
	Download: down,
})
```

`core/hy2/user.go`：

```go
trafficSlice = append(trafficSlice, panel.UserTraffic{
	UID:      h.Auth.usersMap[uuid],
	UUID:     uuid,
	Upload:   up,
	Download: down,
})
```

- [ ] **Step 3: 编译验证**

```bash
gofmt -w api/panel/user.go core/xray/user.go core/sing/user.go core/hy2/user.go
go test ./api/panel ./core/hy2 -count=1
```

Expected: PASS（`core/xray`、`core/sing` 可能受 build tags 影响，最后全量验证）。

---

## Task 4：动态窗口与节点任务

**Files:**
- Create: `node/traffic.go`
- Modify: `node/controller.go`
- Modify: `node/task.go`
- Modify: `node/user.go`
- Modify: `conf/limit.go`
- Test: `node/traffic_test.go`
- Test: `conf/limit_test.go`

- [ ] **Step 1: 配置注释和 Valid**

`conf/limit.go`：

```go
type DynamicSpeedLimitConfig struct {
	// Periodic is the window length in seconds.
	Periodic int `json:"Periodic"`
	// Traffic is the trigger threshold in bytes per window.
	Traffic int64 `json:"Traffic"`
	// SpeedLimit is the temporary limit in Mbps.
	SpeedLimit int `json:"SpeedLimit"`
	// ExpireTime is how long the temporary limit lasts, in minutes.
	ExpireTime int `json:"ExpireTime"`
}

func (c *DynamicSpeedLimitConfig) Valid() bool {
	return c != nil && c.Periodic > 0 && c.Traffic > 0 && c.SpeedLimit > 0 && c.ExpireTime > 0
}
```

- [ ] **Step 2: 新增 trafficWindow**

`node/traffic.go`：

```go
package node

import "sync"

type trafficWindow struct {
	mu      sync.Mutex
	traffic map[string]int64
}

func newTrafficWindow() *trafficWindow {
	return &trafficWindow{traffic: make(map[string]int64)}
}

func (w *trafficWindow) Add(uuid string, n int64) {
	if uuid == "" || n <= 0 {
		return
	}
	w.mu.Lock()
	w.traffic[uuid] += n
	w.mu.Unlock()
}

func (w *trafficWindow) Swap() map[string]int64 {
	w.mu.Lock()
	old := w.traffic
	w.traffic = make(map[string]int64, len(old))
	w.mu.Unlock()
	return old
}

func (w *trafficWindow) Delete(uuid string) {
	w.mu.Lock()
	delete(w.traffic, uuid)
	w.mu.Unlock()
}

func (w *trafficWindow) Reset() {
	w.mu.Lock()
	w.traffic = make(map[string]int64)
	w.mu.Unlock()
}
```

- [ ] **Step 3: Controller 改成原子 limiter 指针**

`node/controller.go`：

```go
import (
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/InazumaV/V2bX/api/panel"
	"github.com/InazumaV/V2bX/common/task"
	"github.com/InazumaV/V2bX/conf"
	vCore "github.com/InazumaV/V2bX/core"
	"github.com/InazumaV/V2bX/limiter"
	log "github.com/sirupsen/logrus"
)

type Controller struct {
	server                    vCore.Core
	apiClient                 *panel.Client
	tag                       string
	limiter                   atomic.Pointer[limiter.Limiter]
	traffic                   *trafficWindow
	userList                  []panel.UserInfo
	aliveMap                  map[int]int
	info                      *panel.NodeInfo
	nodeInfoMonitorPeriodic   *task.Task
	userReportPeriodic        *task.Task
	renewCertPeriodic         *task.Task
	dynamicSpeedLimitPeriodic *task.Task
	onlineIpReportPeriodic    *task.Task
	*conf.Options
}
```

`Start` 中：

```go
l := limiter.AddLimiter(c.tag, &c.LimitConfig, c.userList, c.aliveMap)
// ...
c.limiter.Store(l)
```

- [ ] **Step 4: node/task.go 适配原子指针**

把 `c.limiter = l` 改成：

```go
c.limiter.Store(l)
```

把直接调用改成先 Load，例如：

```go
if l := c.limiter.Load(); l != nil {
	l.SetAliveList(newA)
}
```

`UpdateUser` 调用处：

```go
if l := c.limiter.Load(); l != nil {
	l.UpdateUser(c.tag, added, deleted)
}
if c.traffic != nil {
	for i := range deleted {
		c.traffic.Delete(deleted[i].Uuid)
	}
}
```

节点变化时重置窗口：

```go
if c.traffic != nil {
	c.traffic.Reset()
}
```

- [ ] **Step 5: 启动动态任务**

`startTasks` 中替换原来的动态限速块：

```go
if c.LimitConfig.EnableDynamicSpeedLimit {
	cfg := c.LimitConfig.DynamicSpeedLimitConfig
	if !cfg.Valid() {
		log.WithField("tag", c.tag).Error("Invalid dynamic speed limit config, disabled")
	} else {
		c.traffic = newTrafficWindow()
		c.dynamicSpeedLimitPeriodic = &task.Task{
			Interval: time.Duration(cfg.Periodic) * time.Second,
			Execute:  c.SpeedChecker,
		}
		if err := c.dynamicSpeedLimitPeriodic.Start(false); err != nil {
			log.WithField("err", err).Error("Start dynamic speed limit failed")
		} else {
			log.WithFields(log.Fields{
				"tag":           c.tag,
				"periodic":      cfg.Periodic,
				"traffic_bytes": cfg.Traffic,
				"speed_mbps":    cfg.SpeedLimit,
				"expire_min":    cfg.ExpireTime,
			}).Info("Start dynamic speed limit")
		}
	}
}
```

- [ ] **Step 6: reportUserTrafficTask 累计窗口**

`node/user.go` 在拿到 `userTraffic` 后：

```go
if c.traffic != nil {
	for i := range userTraffic {
		c.traffic.Add(userTraffic[i].UUID, userTraffic[i].Upload+userTraffic[i].Download)
	}
}
```

- [ ] **Step 7: SpeedChecker 真正检查窗口**

`node/task.go`：

```go
func (c *Controller) SpeedChecker() error {
	l := c.limiter.Load()
	if l == nil || c.traffic == nil {
		return nil
	}
	cfg := c.LimitConfig.DynamicSpeedLimitConfig
	if !cfg.Valid() {
		return nil
	}

	traffic := c.traffic.Swap()
	for uuid, n := range traffic {
		if n < cfg.Traffic {
			continue
		}
		err := l.UpdateDynamicSpeedLimit(l.Tag, uuid, cfg.SpeedLimit,
			time.Now().Add(time.Duration(cfg.ExpireTime)*time.Minute))
		if err != nil {
			log.WithFields(log.Fields{
				"tag":  l.Tag,
				"uuid": uuid,
				"err":  err,
			}).Debug("Update dynamic speed limit failed")
			continue
		}
		log.WithFields(log.Fields{
			"tag":        l.Tag,
			"uuid":       uuid,
			"traffic":    n,
			"speed_mbps": cfg.SpeedLimit,
			"expire_min": cfg.ExpireTime,
		}).Info("Dynamic speed limit applied")
	}
	return nil
}
```

- [ ] **Step 8: 写失败测试**

`conf/limit_test.go`：

```go
package conf

import "testing"

func TestDynamicSpeedLimitConfigValid(t *testing.T) {
	var nilCfg *DynamicSpeedLimitConfig
	if nilCfg.Valid() {
		t.Fatal("nil config must be invalid")
	}
	if (&DynamicSpeedLimitConfig{}).Valid() {
		t.Fatal("zero config must be invalid")
	}
	cfg := &DynamicSpeedLimitConfig{Periodic: 60, Traffic: 1000, SpeedLimit: 10, ExpireTime: 5}
	if !cfg.Valid() {
		t.Fatal("valid config rejected")
	}
}
```

`node/traffic_test.go`：

```go
package node

import (
	"testing"

	"github.com/InazumaV/V2bX/api/panel"
	"github.com/InazumaV/V2bX/conf"
	"github.com/InazumaV/V2bX/limiter"
)

func TestTrafficWindowSwap(t *testing.T) {
	w := newTrafficWindow()
	w.Add("u1", 10)
	w.Add("u1", 5)
	got := w.Swap()
	if got["u1"] != 15 {
		t.Fatalf("traffic = %d, want 15", got["u1"])
	}
	if next := w.Swap(); len(next) != 0 {
		t.Fatalf("window not cleared: %#v", next)
	}
	w.Add("u1", 1)
	w.Delete("u1")
	if got := w.Swap(); len(got) != 0 {
		t.Fatalf("deleted user still present: %#v", got)
	}
}

func TestSpeedCheckerTriggersAboveThreshold(t *testing.T) {
	tag := t.Name()
	cfg := &conf.LimitConfig{
		EnableDynamicSpeedLimit: true,
		DynamicSpeedLimitConfig: &conf.DynamicSpeedLimitConfig{
			Periodic: 1, Traffic: 100, SpeedLimit: 10, ExpireTime: 1,
		},
	}
	l := limiter.AddLimiter(tag, cfg, []panel.UserInfo{{Id: 1, Uuid: "u1"}}, nil)
	t.Cleanup(func() { limiter.DeleteLimiter(tag) })

	c := &Controller{
		tag:     tag,
		traffic: newTrafficWindow(),
		Options: &conf.Options{LimitConfig: *cfg},
	}
	c.limiter.Store(l)

	c.traffic.Add("u1", 99)
	if err := c.SpeedChecker(); err != nil {
		t.Fatal(err)
	}
	v, ok := l.UserLimitInfo.Load("u1")
	if !ok {
		t.Fatal("user missing")
	}
	if got := v.(*limiter.UserLimitInfo).DynamicSpeedLimit.Load(); got != 0 {
		t.Fatalf("below threshold triggered limit %d", got)
	}
	if got := c.traffic.Swap(); len(got) != 0 {
		t.Fatalf("window not cleared: %#v", got)
	}

	c.traffic.Add("u1", 100)
	if err := c.SpeedChecker(); err != nil {
		t.Fatal(err)
	}
	if got := v.(*limiter.UserLimitInfo).DynamicSpeedLimit.Load(); got != 10 {
		t.Fatalf("dynamic limit = %d, want 10", got)
	}
}
```

- [ ] **Step 9: 运行测试，确认失败**

```bash
go test ./conf ./node -run 'TestDynamicSpeedLimitConfigValid|TestTrafficWindowSwap|TestSpeedChecker' -count=1
```

Expected: 编译失败或测试失败，动态任务尚未接通。

- [ ] **Step 10: 完成实现并跑测试**

```bash
gofmt -w conf/limit.go conf/limit_test.go node/traffic.go node/traffic_test.go node/controller.go node/task.go node/user.go
go test ./conf ./node -count=1
```

Expected: PASS。

---

## Task 5：Hysteria2 应用用户限速桶

**Files:**
- Modify: `core/hy2/hook.go`

- [ ] **Step 1: 在 LogTraffic 中等待限速桶**

`core/hy2/hook.go`，在 OverLimit 判断之后、流量计数之前加入：

```go
if bucket := limiterinfo.GetSpeedBucket(id); bucket != nil {
	if n := int64(tx) + int64(rx); n > 0 {
		bucket.Wait(n)
	}
}
```

完整位置示意：

```go
func (h *HookServer) LogTraffic(id string, tx, rx uint64) (ok bool) {
	limiterinfo, err := limiter.GetLimiter(h.Tag)
	if err != nil {
		h.logger.Error("Get limiter error", zap.String("tag", h.Tag), zap.Error(err))
		return false
	}

	userLimit, ok := limiterinfo.UserLimitInfo.Load(id)
	if ok {
		userlimitInfo := userLimit.(*limiter.UserLimitInfo)
		if userlimitInfo.OverLimit.Swap(false) {
			return false
		}
	}

	if bucket := limiterinfo.GetSpeedBucket(id); bucket != nil {
		if n := int64(tx) + int64(rx); n > 0 {
			bucket.Wait(n)
		}
	}

	// ... 原有流量计数逻辑不变 ...
}
```

- [ ] **Step 2: 编译验证**

```bash
gofmt -w core/hy2/hook.go
go test ./core/hy2 -count=1
```

Expected: PASS 或该包无测试但编译通过。

---

## Task 6：文档、全量测试和手动验证

**Files:**
- Modify: `README.md`

- [ ] **Step 1: 更新 README**

把功能表中的：

```markdown
| 动态限速(未测试) | √     | √      | √           | √         |
```

改为：

```markdown
| 动态限速      | √     | √      | √           | √         |
```

把 TODO 中的：

```markdown
- [ ] 重新实现动态限速
```

改为：

```markdown
- [x] 重新实现动态限速
```

- [ ] **Step 2: 运行格式化和静态检查**

```bash
gofmt -w \
  api/panel/user.go \
  common/rate/rate.go common/rate/conn.go common/rate/writer.go \
  conf/limit.go conf/limit_test.go \
  core/hy2/hook.go core/hy2/user.go core/sing/user.go core/xray/user.go \
  limiter/limiter.go limiter/speed.go limiter/speed_test.go limiter/limiter_test.go \
  node/controller.go node/task.go node/user.go node/traffic.go node/traffic_test.go

go vet ./limiter ./node ./conf ./common/rate
```

Expected: 无输出。

- [ ] **Step 3: 运行限速相关测试和 race**

```bash
go test -race ./limiter ./node -count=1
```

Expected: PASS，无 data race。

- [ ] **Step 4: 运行全量测试**

```bash
go test ./... -count=1
```

Expected: PASS。若某些核心因 build tags 不参与默认构建，再按项目 README 的 tags 运行对应包。

- [ ] **Step 5: 手动验证 Hy2 静态限速**

在测试节点给某个用户设置 `speed_limit = 10`（Mbps），启动 Hy2 节点，用该用户跑 TCP 和 UDP 流量，确认：

- 下载速度约 10 Mbps 以内。
- 上传 + 下载合计不超过约 10 Mbps。
- 修改面板限速后，已有连接速率随之变化。

- [ ] **Step 6: 手动验证动态限速**

在节点配置中开启：

```json
{
  "LimitConfig": {
    "EnableDynamicSpeedLimit": true,
    "DynamicSpeedLimitConfig": {
      "Periodic": 60,
      "Traffic": 104857600,
      "SpeedLimit": 10,
      "ExpireTime": 5
    }
  }
}
```

用一个无静态限速的用户在 60 秒内跑超过 100 MiB，确认：

- 下一个检查周期该用户被限速到 10 Mbps。
- 已有连接立即降速。
- 5 分钟后恢复不限速或回落到静态限速。

- [ ] **Step 7: 检查最终 diff**

```bash
git status --short
git diff --stat
```

Expected: 只出现本计划涉及的文件改动；不自动提交已有工作区改动。

---

## 自检清单

- [ ] `EnableDynamicSpeedLimit` 任务已启动，且配置不合法时不会空转。
- [ ] 窗口按 `Periodic` 交换并清零。
- [ ] 动态限速触发后已有 xray/sing/Hy2 连接立即降速。
- [ ] 动态限速到期后回落，不删除用户信息。
- [ ] Hy2 `speed_limit` 对 TCP/UDP 生效。
- [ ] 未开启动态限速的节点行为不变。
- [ ] `go test -race ./limiter ./node` 通过。
- [ ] README 已更新。
