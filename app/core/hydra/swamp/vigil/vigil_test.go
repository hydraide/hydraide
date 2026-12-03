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
