package limiter

import (
	"sync"
	"sync/atomic"
	"time"
)

// SpeedBucket is a rate limiter whose rate can be changed while connections
// keep a stable pointer to it. A temporary dynamic rate can be applied and it
// automatically falls back to the static rate once its expiry is reached.
//
// The data path is a lock-free deadline pacer: a single atomic "next send
// time" is advanced by the byte cost of each Wait, so bytes leave at the
// configured rate without any mutex on the hot path. Waiters may burst up to
// burstNanos of credit (the pacing window), which replaces the former
// 1-second full-bucket refill and removes its burst-then-stall sawtooth.
type SpeedBucket struct {
	mu           sync.Mutex
	staticLimit  int64 // bytes per second, 0 means unlimited
	dynamicLimit int64 // bytes per second, 0 means no dynamic limit
	expireAt     atomic.Int64
	limit        atomic.Int64 // effective bytes per second, 0 means unlimited
	nsPerUnit    atomic.Int64 // nanoseconds per pacingUnit bytes at the effective rate; 0 = unlimited
	nextSend     atomic.Int64 // unix nanos until which traffic is fully booked
}

const (
	pacingUnit = int64(4096)                   // byte quantum for rate math
	burstNanos = int64(100 * time.Millisecond) // bookable burst credit window
)

func nowNanos() int64 { return time.Now().UnixNano() }

func newSpeedBucket(staticLimit int64) *SpeedBucket {
	b := &SpeedBucket{staticLimit: staticLimit}
	b.rebuildLocked()
	return b
}

// Wait blocks until count bytes are allowed by the current rate.
func (b *SpeedBucket) Wait(count int64) {
	if count <= 0 {
		return
	}
	if e := b.expireAt.Load(); e != 0 && nowNanos() >= e {
		b.expireDynamic()
	}
	for {
		npu := b.nsPerUnit.Load()
		if npu == 0 {
			return // unlimited
		}
		now := nowNanos()
		old := b.nextSend.Load()
		// An idle connection may catch up one burst window of credit.
		base := old
		if earliest := now - burstNanos; base < earliest {
			base = earliest
		}
		newNext := base + paceNanos(count, npu)
		if b.nextSend.CompareAndSwap(old, newNext) {
			if d := newNext - now; d > 0 {
				time.Sleep(time.Duration(d))
			}
			return
		}
	}
}

// paceNanos converts a byte count to pacing time. Whole/remainder is split
// first so the multiplies cannot overflow for any int64 count.
func paceNanos(count, nsPerUnit int64) int64 {
	whole := count / pacingUnit
	rem := count % pacingUnit
	inc := whole*nsPerUnit + rem*nsPerUnit/pacingUnit
	if inc <= 0 {
		inc = 1 // an extremely low rate must still pace minimally
	}
	return inc
}

// SetStatic updates the permanent rate. An active dynamic limit, if any, is
// still applied on top of it.
func (b *SpeedBucket) SetStatic(limit int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.staticLimit = limit
	b.rebuildLocked()
}

// SetDynamic applies a temporary rate that lasts until expire. Passing a
// non-positive limit or a zero/past expire clears the dynamic limit.
func (b *SpeedBucket) SetDynamic(limit int64, expire time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if limit <= 0 || expire.IsZero() || !expire.After(time.Now()) {
		b.dynamicLimit = 0
		b.expireAt.Store(0)
	} else {
		b.dynamicLimit = limit
		b.expireAt.Store(expire.UnixNano())
	}
	b.rebuildLocked()
}

func (b *SpeedBucket) expireDynamic() {
	now := nowNanos()
	b.mu.Lock()
	defer b.mu.Unlock()
	if expire := b.expireAt.Load(); expire == 0 || now < expire {
		return
	}
	b.dynamicLimit = 0
	b.expireAt.Store(0)
	b.rebuildLocked()
}

func (b *SpeedBucket) effectiveLimitLocked() int64 {
	if b.dynamicLimit > 0 && b.expireAt.Load() > nowNanos() {
		if b.staticLimit > 0 && b.staticLimit < b.dynamicLimit {
			return b.staticLimit
		}
		return b.dynamicLimit
	}
	return b.staticLimit
}

// rebuildLocked republishes the effective rate. When the rate changes, the
// outstanding pacing debt is rescaled proportionally (and only ever shrinks),
// so queued waiters are neither over- nor under-blocked by the change.
func (b *SpeedBucket) rebuildLocked() {
	limit := b.effectiveLimitLocked()
	if b.limit.Load() == limit {
		return
	}
	b.limit.Store(limit)
	oldNPU := b.nsPerUnit.Load()
	newNPU := int64(0)
	if limit > 0 {
		newNPU = 1e9 * pacingUnit / limit
	}
	b.nsPerUnit.Store(newNPU)
	now := nowNanos()
	next := b.nextSend.Load()
	switch {
	case newNPU == 0 || oldNPU == 0:
		// Unlimited, or newly limited: start pacing from now.
		b.nextSend.Store(now)
	default:
		if next > now {
			if scaled := now + (next-now)*newNPU/oldNPU; scaled < next {
				b.nextSend.Store(scaled)
			}
		}
	}
}

// currentLimit is used by tests to inspect the effective bytes/second rate.
func (b *SpeedBucket) currentLimit() int64 {
	return b.limit.Load()
}
