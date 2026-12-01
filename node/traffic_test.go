package node

import (
	"fmt"
	"sync"
	"testing"
	"time"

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
	w.Add("u1", 3)
	w.Reset()
	if got := w.Swap(); len(got) != 0 {
		t.Fatalf("reset window not cleared: %#v", got)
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
	user := v.(*limiter.UserLimitInfo)
	if got := user.DynamicSpeedLimit.Load(); got != 0 {
		t.Fatalf("below threshold triggered limit %d", got)
	}
	if got := c.traffic.Swap(); len(got) != 0 {
		t.Fatalf("window not cleared: %#v", got)
	}

	c.traffic.Add("u1", 100)
	if err := c.SpeedChecker(); err != nil {
		t.Fatal(err)
	}
	if got := user.DynamicSpeedLimit.Load(); got != 10 {
		t.Fatalf("dynamic limit = %d, want 10", got)
	}

	b, reject := l.CheckLimit("u1", "1.2.3.4", true, false)
	if reject || b == nil {
		t.Fatal("expected bucket after dynamic trigger")
	}
	b.Wait(0)
}

func TestSpeedCheckerIgnoresInvalidConfig(t *testing.T) {
	tag := t.Name()
	cfg := &conf.LimitConfig{EnableDynamicSpeedLimit: true}
	l := limiter.AddLimiter(tag, cfg, []panel.UserInfo{{Id: 1, Uuid: "u1"}}, nil)
	t.Cleanup(func() { limiter.DeleteLimiter(tag) })

	c := &Controller{
		tag:     tag,
		traffic: newTrafficWindow(),
		Options: &conf.Options{LimitConfig: *cfg},
	}
	c.limiter.Store(l)
	c.traffic.Add("u1", 1<<30)
	if err := c.SpeedChecker(); err != nil {
		t.Fatal(err)
	}
	v, _ := l.UserLimitInfo.Load("u1")
	if got := v.(*limiter.UserLimitInfo).DynamicSpeedLimit.Load(); got != 0 {
		t.Fatalf("invalid config applied limit %d", got)
	}
}

func TestTrafficWindowConcurrent(t *testing.T) {
	w := newTrafficWindow()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				w.Add(fmt.Sprintf("u%d", i%3), 1)
				w.Delete(fmt.Sprintf("u%d", (i+1)%3))
				_ = w.Swap()
				if i == 0 {
					w.Reset()
				}
			}
		}(i)
	}
	time.Sleep(50 * time.Millisecond)
	close(stop)
	wg.Wait()
}
