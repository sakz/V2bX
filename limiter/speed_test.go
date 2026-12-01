package limiter

import (
	"sync"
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
	if got := b.currentLimit(); got != static {
		t.Fatalf("after clearing dynamic limit = %d, want %d", got, static)
	}
}

func TestSpeedBucketDynamicFallsBackToUnlimited(t *testing.T) {
	b := newSpeedBucket(0)
	b.SetDynamic(mbpsToBytes(10), time.Now().Add(time.Hour))
	if got := b.currentLimit(); got != mbpsToBytes(10) {
		t.Fatalf("dynamic limit = %d, want %d", got, mbpsToBytes(10))
	}

	b.SetDynamic(mbpsToBytes(10), time.Now().Add(-time.Second))
	if got := b.currentLimit(); got != 0 {
		t.Fatalf("after clearing dynamic limit = %d, want 0", got)
	}
}

func TestSpeedBucketUsesSmallerLimit(t *testing.T) {
	b := newSpeedBucket(mbpsToBytes(30))
	b.SetDynamic(mbpsToBytes(80), time.Now().Add(time.Hour))
	if got := b.currentLimit(); got != mbpsToBytes(30) {
		t.Fatalf("static limit must win, got %d", got)
	}

	b.SetDynamic(mbpsToBytes(10), time.Now().Add(time.Hour))
	if got := b.currentLimit(); got != mbpsToBytes(10) {
		t.Fatalf("dynamic limit must win, got %d", got)
	}
}

func TestSpeedBucketExpiresWhileWaiting(t *testing.T) {
	b := newSpeedBucket(0)
	b.SetDynamic(mbpsToBytes(10), time.Now().Add(20*time.Millisecond))
	time.Sleep(40 * time.Millisecond)
	// Any traffic after the expiry must fall back to the static rate.
	b.Wait(1)
	if got := b.currentLimit(); got != 0 {
		t.Fatalf("expired dynamic limit = %d, want 0", got)
	}
}

func TestSpeedBucketStaticCanBeUpdated(t *testing.T) {
	b := newSpeedBucket(mbpsToBytes(100))
	b.SetStatic(mbpsToBytes(50))
	if got := b.currentLimit(); got != mbpsToBytes(50) {
		t.Fatalf("limit = %d, want %d", got, mbpsToBytes(50))
	}
}

func TestSpeedBucketUnlimitedReturnsImmediately(t *testing.T) {
	b := newSpeedBucket(0)
	start := time.Now()
	b.Wait(1 << 20)
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("unlimited wait took %v", elapsed)
	}
}

func TestSpeedBucketPacesToRate(t *testing.T) {
	// 100 Mbps = 12.5 MB/s. Sending 2 MB must take at least the time to
	// pace everything beyond the 100 ms burst credit: (2-1.25)/12.5 = 60 ms.
	b := newSpeedBucket(mbpsToBytes(100))
	start := time.Now()
	const chunks = 64
	const size = 32 * 1024
	for i := 0; i < chunks; i++ {
		b.Wait(size)
	}
	elapsed := time.Since(start)
	if elapsed < 45*time.Millisecond {
		t.Fatalf("paced 2MB in %v, rate limit not enforced", elapsed)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("paced 2MB in %v, way over the limit", elapsed)
	}
}

func TestSpeedBucketIdleBurstAllowed(t *testing.T) {
	// 8 Mbps = 1 MB/s; after idling, 80 KB (=80 ms of credit) fits inside
	// the 100 ms burst window and must not sleep.
	b := newSpeedBucket(mbpsToBytes(8))
	time.Sleep(150 * time.Millisecond)
	start := time.Now()
	b.Wait(80 * 1024)
	if elapsed := time.Since(start); elapsed > 60*time.Millisecond {
		t.Fatalf("burst-credit wait slept %v", elapsed)
	}
}

func TestSpeedBucketConcurrentWaiters(t *testing.T) {
	b := newSpeedBucket(mbpsToBytes(500))
	var wg sync.WaitGroup
	start := time.Now()
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				b.Wait(16 * 1024)
			}
		}()
	}
	wg.Wait()
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("concurrent pacing took %v", elapsed)
	}
}

func TestSpeedBucketRateChangeRescalesDebt(t *testing.T) {
	b := newSpeedBucket(1_000_000) // 1 MB/s
	b.nextSend.Store(nowNanos() + 2_000_000_000)
	b.SetStatic(10_000_000) // 10 MB/s -> 2s debt should shrink to ~200ms
	debt := b.nextSend.Load() - nowNanos()
	if debt < 150*time.Millisecond.Nanoseconds() || debt > 300*time.Millisecond.Nanoseconds() {
		t.Fatalf("debt after 10x rate increase = %v, want ~200ms", time.Duration(debt))
	}
	b.SetStatic(0) // unlimited clears debt
	if debt := b.nextSend.Load() - nowNanos(); debt > 10*time.Millisecond.Nanoseconds() {
		t.Fatalf("debt after unlimited = %v, want ~0", time.Duration(debt))
	}
}
