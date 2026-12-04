package hydra

import (
	"sync"
	"testing"

	"github.com/hydraide/hydraide/app/name"
)

// TestMarkShuttingDown_ClearsSubscribersWhileTheyAreRead: MarkShuttingDown
// replaced the subscriber maps with new sync.Map values while summons and
// event callbacks read them, a data race the stress soak's -race run reported
// on every racing shutdown. It clears them in place now. The race is only
// visible under -race; without it the test checks that the subscribers are
// gone.
func TestMarkShuttingDown_ClearsSubscribersWhileTheyAreRead(t *testing.T) {
	h := &hydra{}
	swampName := name.New().Sanctuary("mark-stop").Realm("r").Swamp("s")
	subscribers := &sync.Map{}
	subscribers.Store("client", struct{}{})
	h.eventSubscribers.Store(swampName.Get(), subscribers)
	h.infoSubscribers.Store(swampName.Get(), subscribers)

	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					h.hasEventSubscriber(swampName)
					h.hasInfoSubscriber(swampName)
				}
			}
		}()
	}
	h.MarkShuttingDown()
	close(stop)
	wg.Wait()

	if h.hasEventSubscriber(swampName) || h.hasInfoSubscriber(swampName) {
		t.Fatal("subscribers are still registered after MarkShuttingDown")
	}
}
