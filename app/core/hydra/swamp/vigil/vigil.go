// Package vigil is a simple synchronization tool that helps monitor whether there is any ongoing operation on
// the bridge in the swamp. The server needs this when the graceful stop command has to wait for the completion
// of the last database operation before shutting down Hydra and all other services.
// At the beginning of each database operation, we signal the presence of an active operation by calling the BeginVigil() method.
// At the completion of each database operation, we signal that there are no more active operations by calling the CeaseVigil() method.
package vigil

import (
	"log/slog"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"
)

// Vigil is an interface for managing the state of ongoing operations within the Hydra database.
// It ensures that the database remains operational as long as there are active operations to monitor,
// such as reads and writes. By providing an operation count mechanism, it acts as a safeguard against
// accidentally terminating the database, thus preventing data corruption or loss.
type Vigil interface {

	// BeginVigil indicates that a new operation has started.
	// !!! IMPORTANT !!!: Always call this method before executing any database-related operations.
	// When this method is called, it means that the Hydra database is actively being used
	// and should not be stopped. Each BeginVigil call should be paired with a corresponding CeaseVigil call.
	// Failure to call CeaseVigil will prevent the Hydra database from ever being properly shut down.
	BeginVigil()

	// CeaseVigil indicates that an operation has been completed.
	// When this method is called, it decrements the count of active operations.
	// If there are no more active operations, the Hydra database can be safely shut down.
	//
	// The count never goes below zero. A release without a matching BeginVigil
	// is a caller bug: it is logged loudly and ignored. Letting the count go
	// negative would hide the next BeginVigil from HasActiveVigils and
	// WaitForActiveVigilsClosed, so a close or destroy could run under a live
	// writer and lose its write.
	CeaseVigil()

	// ActiveVigils returns the number of active vigils.
	ActiveVigils() int64

	// HasActiveVigils returns a boolean value that indicates whether there are ongoing operations that
	// are currently being monitored. Returns true if active operations exist, false otherwise.
	//
	// Important Note: The function should not be invoked by the Hydra Head because it's the responsibility of the
	// Hydra to determine whether it can be shut down or not using this function!
	HasActiveVigils() bool

	// WaitForActiveVigilsClosed blocks the calling goroutine until all active operations are complete.
	// This ensures that you do not terminate the Hydra database while it's being used, preventing
	// potential data corruption or loss.
	//
	// Important Note: The function should not be invoked by the Hydra Head because it's the responsibility of the
	// Hydra to determine whether it can be shut down or not using this function!
	WaitForActiveVigilsClosed()

	// WaitForActiveVigilsClosedWithin is WaitForActiveVigilsClosed with a time
	// limit. It reports true when no vigil is active, false when the limit ran
	// out first. A limit of zero or less only checks the count.
	WaitForActiveVigilsClosedWithin(limit time.Duration) bool
}

type vigil struct {
	mu     sync.RWMutex
	cond   *sync.Cond
	vigils int64

	// underflows counts the releases that found no active vigil. Only the
	// first one is logged with a stack trace.
	underflows int64

	// beforeWait is a test hook, nil outside tests. It runs in
	// WaitForActiveVigilsClosed after the count check and before cond.Wait,
	// with v.mu held, so a test can put a CeaseVigil into exactly that window.
	beforeWait func()
}

func New() Vigil {
	v := &vigil{}
	v.cond = sync.NewCond(&v.mu)
	return v
}

func (v *vigil) BeginVigil() {
	atomic.AddInt64(&v.vigils, 1)
}

func (v *vigil) CeaseVigil() {
	for {
		current := atomic.LoadInt64(&v.vigils)
		if current <= 0 {
			v.logUnderflow(current)
			return
		}
		if atomic.CompareAndSwapInt64(&v.vigils, current, current-1) {
			// Waiters only care about the count reaching zero, so the other
			// releases stay lock-free.
			if current > 1 {
				return
			}
			break
		}
	}
	// Broadcast under v.mu. WaitForActiveVigilsClosed checks the count and
	// enters cond.Wait under v.mu; a broadcast sent between the two without
	// the lock wakes nobody, and the waiter then sleeps forever on a count
	// that is already zero. v.mu is a leaf lock (held only for that check and
	// here), so taking it cannot deadlock with whatever the caller holds.
	v.mu.Lock()
	v.cond.Broadcast()
	v.mu.Unlock()
}

// logUnderflow reports a CeaseVigil without a matching BeginVigil. The first
// one carries a stack trace, so the caller that released twice can be found.
func (v *vigil) logUnderflow(current int64) {
	if atomic.AddInt64(&v.underflows, 1) == 1 {
		slog.Error("vigil released more times than it was taken, the release is ignored",
			"activeVigils", current,
			"stack", string(debug.Stack()))
		return
	}
	slog.Error("vigil released more times than it was taken, the release is ignored",
		"activeVigils", current,
		"underflows", atomic.LoadInt64(&v.underflows))
}

func (v *vigil) ActiveVigils() int64 {
	return atomic.LoadInt64(&v.vigils)
}

func (v *vigil) HasActiveVigils() bool {
	return atomic.LoadInt64(&v.vigils) > 0
}

func (v *vigil) WaitForActiveVigilsClosed() {
	v.cond.L.Lock()
	defer v.cond.L.Unlock()
	for v.HasActiveVigils() {
		if v.beforeWait != nil {
			v.beforeWait()
		}
		v.cond.Wait()
	}
}

func (v *vigil) WaitForActiveVigilsClosedWithin(limit time.Duration) bool {
	if limit <= 0 {
		return !v.HasActiveVigils()
	}
	// expired is guarded by v.mu. The timer sets it and broadcasts under v.mu,
	// like the last CeaseVigil, so the wakeup cannot fall between the checks
	// below and cond.Wait.
	expired := false
	timer := time.AfterFunc(limit, func() {
		v.mu.Lock()
		expired = true
		v.cond.Broadcast()
		v.mu.Unlock()
	})
	defer timer.Stop()

	v.cond.L.Lock()
	defer v.cond.L.Unlock()
	for v.HasActiveVigils() {
		if expired {
			return false
		}
		if v.beforeWait != nil {
			v.beforeWait()
		}
		v.cond.Wait()
	}
	return true
}
