package hydra

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hydraide/hydraide/app/core/hydra/swamp"
	"github.com/hydraide/hydraide/app/name"
)

// TestSummonRacingGracefulStop_RefusedAfterShutdown covers a summon that
// passed SummonSwamp's first shutdown check just before GracefulStop started
// and creates its swamp only after the stop's close pass. That swamp used to
// be stored in the map after GracefulStop returned, so it stayed open and its
// buffered writes were never flushed. The creation must be refused instead.
func TestSummonRacingGracefulStop_RefusedAfterShutdown(t *testing.T) {
	hi, _ := newHydraForDataLoss(t, t.TempDir(), 3600)
	h := hi.(*hydra)
	swampName := name.New().Sanctuary(dataLossHydraSanctuary).Realm("r").Swamp("summon-after-check")

	reached := make(chan struct{})
	release := make(chan struct{})
	var once atomic.Bool
	h.afterShutdownCheck = func() {
		if once.CompareAndSwap(false, true) {
			close(reached)
			<-release
		}
	}

	type result struct{ err error }
	summoned := make(chan result, 1)
	go func() {
		_, err := h.SummonSwamp(context.Background(), 10, swampName)
		summoned <- result{err}
	}()
	<-reached

	stopDone := make(chan struct{})
	go func() {
		defer close(stopDone)
		h.gracefulStopWithin(5*time.Second, 10*time.Second, 5*time.Millisecond, time.Second)
	}()
	select {
	case <-stopDone:
	case <-time.After(10 * time.Second):
		t.Fatal("GracefulStop did not return")
	}

	close(release)
	res := <-summoned
	if res.err == nil || res.err.Error() != ErrorHydraIsShuttingDown {
		t.Errorf("summon after the shutdown check = %v, want %q", res.err, ErrorHydraIsShuttingDown)
	}
	if n := h.CountActiveSwamps(); n != 0 {
		t.Fatalf("%d swamp(s) open after GracefulStop returned and the summon finished: %v", n, h.ListActiveSwamps())
	}
}

// TestSummonRacingGracefulStop_CreationInFlightIsClosed covers a summon that
// was already building its swamp when GracefulStop started. GracefulStop must
// not return before that creation finished, and it must close the swamp it
// created, so a write acknowledged into it (vigil held, swamp not closing, as
// summonSwampForWrite checks) is on disk after the stop.
func TestSummonRacingGracefulStop_CreationInFlightIsClosed(t *testing.T) {
	dataRoot := t.TempDir()
	hi, _ := newHydraForDataLoss(t, dataRoot, 3600)
	h := hi.(*hydra)
	swampName := name.New().Sanctuary(dataLossHydraSanctuary).Realm("r").Swamp("creation-in-flight")

	reached := make(chan struct{})
	release := make(chan struct{})
	var once atomic.Bool
	h.duringSwampCreation = func() {
		if once.CompareAndSwap(false, true) {
			close(reached)
			<-release
		}
	}

	type result struct {
		acked bool
		err   error
	}
	summoned := make(chan result, 1)
	go func() {
		sw, err := h.SummonSwamp(context.Background(), 10, swampName)
		if err != nil {
			summoned <- result{err: err}
			return
		}
		sw.BeginVigil()
		defer sw.CeaseVigil()
		if sw.IsClosing() {
			// the write path re-summons here and the write is not acknowledged
			summoned <- result{}
			return
		}
		tr := sw.CreateTreasure("raced")
		g := tr.StartTreasureGuard(true)
		tr.SetContentString(g, "raced-value")
		tr.Save(g)
		tr.ReleaseTreasureGuard(g)
		summoned <- result{acked: true}
	}()
	<-reached

	stopDone := make(chan struct{})
	go func() {
		defer close(stopDone)
		h.gracefulStopWithin(20*time.Second, 30*time.Second, 5*time.Millisecond, 5*time.Second)
	}()
	select {
	case <-stopDone:
		close(release)
		<-summoned
		t.Fatalf("GracefulStop returned while a swamp creation was still running (open swamps afterwards: %d)", h.CountActiveSwamps())
	case <-time.After(300 * time.Millisecond):
	}

	close(release)
	res := <-summoned
	select {
	case <-stopDone:
	case <-time.After(30 * time.Second):
		t.Fatal("GracefulStop did not return after the creation finished")
	}
	if res.err != nil {
		t.Fatalf("summon that passed the creation check failed: %v", res.err)
	}
	if n := h.CountActiveSwamps(); n != 0 {
		t.Fatalf("%d swamp(s) open after GracefulStop returned: %v", n, h.ListActiveSwamps())
	}
	if !res.acked {
		t.Log("the swamp was already closing when the writer got it; the write was not acknowledged")
		return
	}

	h2, _ := newHydraForDataLoss(t, dataRoot, 3600)
	reloaded, err := h2.SummonSwamp(context.Background(), 10, swampName)
	if err != nil {
		t.Fatalf("SummonSwamp after restart: %v", err)
	}
	reloaded.BeginVigil()
	defer reloaded.CeaseVigil()
	if !reloaded.TreasureExists("raced") {
		t.Fatal("a write acknowledged into a swamp created during GracefulStop is missing after restart")
	}
	h2.GracefulStop()
}

// TestMarkShuttingDown_NoRaceWithSubscriberReads runs MarkShuttingDown while
// other goroutines read the subscriber maps, as SummonSwamp, the event and
// info callbacks and the subscribe calls do. MarkShuttingDown used to assign
// new sync.Map values to the fields, a plain write the race detector reports
// against those reads. Run with -race.
func TestMarkShuttingDown_NoRaceWithSubscriberReads(t *testing.T) {
	hi, _ := newHydraForDataLoss(t, t.TempDir(), 3600)
	h := hi.(*hydra)
	swampName := name.New().Sanctuary(dataLossHydraSanctuary).Realm("r").Swamp("subscribers")
	if err := h.SubscribeToSwampEvents(uuid.New(), swampName, func(*swamp.Event) {}); err != nil {
		t.Fatal(err)
	}

	var stop atomic.Bool
	readersDone := make(chan struct{})
	const readers = 4
	finished := make(chan struct{}, readers)
	for i := 0; i < readers; i++ {
		go func() {
			defer func() { finished <- struct{}{} }()
			for !stop.Load() {
				h.hasEventSubscriber(swampName)
				h.hasInfoSubscriber(swampName)
			}
		}()
	}
	go func() {
		for i := 0; i < readers; i++ {
			<-finished
		}
		close(readersDone)
	}()

	// no synchronisation with the readers on purpose: the race detector must
	// see the flag flip's map reset next to their reads
	time.Sleep(50 * time.Millisecond)
	h.MarkShuttingDown()
	time.Sleep(50 * time.Millisecond)
	stop.Store(true)
	<-readersDone

	if h.hasEventSubscriber(swampName) {
		t.Fatal("MarkShuttingDown must drop the event subscribers")
	}
	if err := h.SubscribeToSwampEvents(uuid.New(), swampName, func(*swamp.Event) {}); err == nil {
		t.Fatal("subscribe after MarkShuttingDown must be refused")
	}
}
