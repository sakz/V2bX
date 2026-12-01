package rate

// Waiter is the minimal rate-limiting interface used by connection wrappers.
type Waiter interface {
	Wait(count int64)
}
