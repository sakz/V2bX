package limiter

import (
	"sync"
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

func TestStaticUpdateAffectsExistingBucket(t *testing.T) {
	tag := t.Name()
	user := panel.UserInfo{Id: 1, Uuid: "u1", SpeedLimit: 100}
	l := AddLimiter(tag, &conf.LimitConfig{}, []panel.UserInfo{user}, nil)
	t.Cleanup(func() { DeleteLimiter(tag) })

	b, reject := l.CheckLimit("u1", "1.2.3.4", true, false)
	if reject || b == nil {
		t.Fatal("expected bucket")
	}
	old := b
	user.SpeedLimit = 20
	l.UpdateUser(tag, []panel.UserInfo{user}, []panel.UserInfo{user})
	b, reject = l.CheckLimit("u1", "1.2.3.4", true, false)
	if reject || b == nil {
		t.Fatal("expected bucket")
	}
	if b != old {
		t.Fatal("static limit update must keep the bucket pointer")
	}
	if got := b.currentLimit(); got != mbpsToBytes(20) {
		t.Fatalf("limit = %d, want %d", got, mbpsToBytes(20))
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

func TestDynamicEnabledReturnsBucketWithoutLimit(t *testing.T) {
	tag := t.Name()
	l := AddLimiter(tag, dynamicConfig(10), []panel.UserInfo{{Id: 1, Uuid: "u1"}}, nil)
	t.Cleanup(func() { DeleteLimiter(tag) })

	b, reject := l.CheckLimit("u1", "1.2.3.4", true, false)
	if reject {
		t.Fatal("unexpected reject")
	}
	if b == nil {
		t.Fatal("dynamic-enabled user must receive a refreshable bucket")
	}
	if got := b.currentLimit(); got != 0 {
		t.Fatalf("limit = %d, want 0", got)
	}
}

func TestDynamicConcurrentRefresh(t *testing.T) {
	tag := t.Name()
	l := AddLimiter(tag, dynamicConfig(10), []panel.UserInfo{{Id: 1, Uuid: "u1", SpeedLimit: 100}}, nil)
	t.Cleanup(func() { DeleteLimiter(tag) })

	b, reject := l.CheckLimit("u1", "1.2.3.4", true, false)
	if reject || b == nil {
		t.Fatal("expected bucket")
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			b.Wait(1)
		}
	}()
	for i := 0; i < 200; i++ {
		if err := l.UpdateDynamicSpeedLimit(tag, "u1", 10, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if err := l.UpdateDynamicSpeedLimit(tag, "u1", 0, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
}

func TestCleanUserKeyTagMayContainSeparator(t *testing.T) {
	cases := map[string]string{
		"u1":                         "u1",
		"tag|u1":                     "u1",
		"a|b|u1":                     "u1", // tag containing '|'
		"[https://x.com]-vless:1|u1": "u1",
	}
	for in, want := range cases {
		if got := cleanUserKey(in); got != want {
			t.Fatalf("cleanUserKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUpdateUserKeepsActiveDynamicLimit(t *testing.T) {
	tag := t.Name()
	user := panel.UserInfo{Id: 1, Uuid: "u1", SpeedLimit: 100}
	l := AddLimiter(tag, dynamicConfig(10), []panel.UserInfo{user}, nil)
	t.Cleanup(func() { DeleteLimiter(tag) })

	if err := l.UpdateDynamicSpeedLimit(tag, "u1", 5, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	b, reject := l.CheckLimit("u1", "1.2.3.4", true, false)
	if reject || b == nil {
		t.Fatal("expected bucket")
	}

	// Panel changes the user's static speed limit -> delete + re-add.
	user.SpeedLimit = 50
	l.UpdateUser(tag, []panel.UserInfo{user}, []panel.UserInfo{user})

	b2, reject := l.CheckLimit("u1", "1.2.3.4", true, false)
	if reject || b2 == nil {
		t.Fatal("expected bucket after re-add")
	}
	if b2 != b {
		t.Fatal("bucket pointer must be kept across re-add")
	}
	if got := b2.currentLimit(); got != mbpsToBytes(5) {
		t.Fatalf("dynamic limit lost on re-add: limit = %d, want %d", got, mbpsToBytes(5))
	}
	v, ok := l.UserLimitInfo.Load("u1")
	if !ok {
		t.Fatal("user info missing")
	}
	u := v.(*UserLimitInfo)
	if got := u.DynamicSpeedLimit.Load(); got != 5 {
		t.Fatalf("record dynamic limit = %d, want 5", got)
	}
	if got := u.ExpireTime.Load(); got <= time.Now().Unix() {
		t.Fatalf("record expire = %d, want future", got)
	}
}

func TestUpdateRuleKeepsSnapshotOnBadRegexp(t *testing.T) {
	tag := t.Name()
	l := AddLimiter(tag, &conf.LimitConfig{}, nil, nil)
	t.Cleanup(func() { DeleteLimiter(tag) })

	if err := l.UpdateRule(&panel.Rules{Regexp: []string{"^example\\.com$"}}); err != nil {
		t.Fatal(err)
	}
	before := l.Rules.Load()
	if err := l.UpdateRule(&panel.Rules{Regexp: []string{"("}}); err == nil {
		t.Fatal("invalid regexp must be rejected")
	}
	if l.Rules.Load() != before {
		t.Fatal("rule snapshot must stay unchanged when compilation fails")
	}
	if !l.CheckDomainRule("example.com") {
		t.Fatal("previous rules must stay effective")
	}
}
