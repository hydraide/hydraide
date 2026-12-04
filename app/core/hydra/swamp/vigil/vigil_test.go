package vigil

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestNew(t *testing.T) {

	vigilObj := New()
	vigilObj.BeginVigil()

	if !vigilObj.HasActiveVigils() {
		t.Errorf("Expected true, got false")
	}

	vigilObj.CeaseVigil()

	if vigilObj.HasActiveVigils() {
		t.Errorf("Expected false, got true")
	}

}

func TestWaitingForUnlock(t *testing.T) {

	vigilObj := New()

	allTransactions := int32(10000)

	counter := int32(0)
	for i := int32(0); i < allTransactions; i++ {
		vigilObj.BeginVigil()
		go func() {
			atomic.AddInt32(&counter, 1)
			vigilObj.CeaseVigil()
		}()
	}

	vigilObj.WaitForActiveVigilsClosed()

	if counter != allTransactions {
		t.Errorf("Expected 100, got %d", counter)
	}

}

// goos: windows
// goarch: amd64
// pkg: github.com/trendizz/neendb/neen/transaction
// cpu: AMD Ryzen 9 5950X 16-Core Processor
// BenchmarkNew
// BenchmarkNew-32         235088299                5.104 ns/op
// PASS
func BenchmarkNew(b *testing.B) {

	vigilObj := New()

	for i := 0; i < b.N; i++ {
		vigilObj.BeginVigil()
		vigilObj.CeaseVigil()
	}

}

// TestCeaseBetweenCheckAndWaitWakesTheWaiter puts the last CeaseVigil exactly
// between WaitForActiveVigilsClosed's count check and its cond.Wait. A
// broadcast sent there without v.mu reaches nobody (the waiter is not waiting
// yet), and the waiter then sleeps forever on a count that is already 0.
func TestCeaseBetweenCheckAndWaitWakesTheWaiter(t *testing.T) {

	v := New().(*vigil)
	v.BeginVigil()

	ceased := make(chan struct{})
	hookRan := false
	v.beforeWait = func() {
		if hookRan {
			return
		}
		hookRan = true
		go func() {
			v.CeaseVigil()
			close(ceased)
		}()
		// Give the cease time to finish if it does not need v.mu. If it does,
		// it blocks until cond.Wait releases v.mu and then wakes the waiter.
		select {
		case <-ceased:
		case <-time.After(100 * time.Millisecond):
		}
	}

	done := make(chan struct{})
	go func() {
		v.WaitForActiveVigilsClosed()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("WaitForActiveVigilsClosed missed the wakeup of a CeaseVigil between its check and its Wait")
	}
}

// TestExtraCeaseDoesNotHideNextVigil covers a release without a matching
// BeginVigil (the auto-destroy paths used to release the caller's vigil and
// the caller released it again). The count went to -1, so the next
// BeginVigil only brought it to 0: HasActiveVigils reported no operation and
// WaitForActiveVigilsClosed returned while that operation was still running,
// so a close or destroy could run under a live writer. The count must never
// go below zero.
func TestExtraCeaseDoesNotHideNextVigil(t *testing.T) {
	v := New()

	v.BeginVigil()
	v.CeaseVigil()
	v.CeaseVigil() // one release too many

	v.BeginVigil() // a live operation
	if !v.HasActiveVigils() {
		t.Fatal("an extra release hid the live vigil from HasActiveVigils")
	}

	waitReturned := make(chan struct{})
	go func() {
		v.WaitForActiveVigilsClosed()
		close(waitReturned)
	}()
	select {
	case <-waitReturned:
		t.Fatal("WaitForActiveVigilsClosed returned while a vigil was still active")
	case <-time.After(100 * time.Millisecond):
	}

	v.CeaseVigil()
	select {
	case <-waitReturned:
	case <-time.After(5 * time.Second):
		t.Fatal("WaitForActiveVigilsClosed did not return after the last release")
	}
	if v.HasActiveVigils() {
		t.Fatal("no vigil should be active")
	}
}

// TestWaitForActiveVigilsClosedWithin covers the time-limited wait: it
// reports false when the limit runs out with a vigil still active, true as
// soon as the last vigil is released, and only checks the count for a limit
// of zero.
func TestWaitForActiveVigilsClosedWithin(t *testing.T) {
	v := New()
	if !v.WaitForActiveVigilsClosedWithin(0) {
		t.Fatal("no vigil: the zero-limit check must report true")
	}

	v.BeginVigil()
	if v.WaitForActiveVigilsClosedWithin(0) {
		t.Fatal("an active vigil: the zero-limit check must report false")
	}
	start := time.Now()
	if v.WaitForActiveVigilsClosedWithin(50 * time.Millisecond) {
		t.Fatal("the vigil is still active, the wait must time out")
	}
	if waited := time.Since(start); waited < 50*time.Millisecond {
		t.Fatalf("the wait returned after %s, before its limit", waited)
	}

	go func() {
		time.Sleep(20 * time.Millisecond)
		v.CeaseVigil()
	}()
	if !v.WaitForActiveVigilsClosedWithin(5 * time.Second) {
		t.Fatal("the wait must report true once the last vigil is released")
	}
	if got := v.ActiveVigils(); got != 0 {
		t.Fatalf("ActiveVigils = %d, want 0", got)
	}
}
