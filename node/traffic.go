package node

import "sync"

// trafficWindow accumulates per-user traffic for the current dynamic speed
// limit window. Swap atomically starts a new window.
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
