package hydra

import (
	"context"
	"testing"
	"time"

	"github.com/hydraide/hydraide/app/core/hydra/swamp"
	"github.com/hydraide/hydraide/app/name"
)

// TestSummonSwamp_OneSummonPerNameEvenAfterAWaiterLeft covers PLAN 6.17 /
// 6.18: SummonSwamp must never run twice at once for one swamp name, or two
// summoners that both find the swamp missing each create and hand out their
// own instance.
//
// The old gate removed itself from the map when its waiter count hit 0. That
// happened when the summoner inside left while exactly one other waited: the
// waiter then went in on a gate that was no longer in the map, and the next
// summoner created a fresh gate and went in next to it. When the swamp was
// closed in that moment, both found it missing and each created and handed
// out its own instance (two live instances of one swamp).
//
// The interleaving is forced with a hook that holds every summoner right
// after it entered the gate; the test fails when a third summoner gets in
// while the second is still inside (deterministic on the old code).
func TestSummonSwamp_OneSummonPerNameEvenAfterAWaiterLeft(t *testing.T) {
	h, _ := newHydraForDataLoss(t, t.TempDir(), 3600)
	t.Cleanup(h.GracefulStop)
	swampName := name.New().Sanctuary(dataLossHydraSanctuary).Realm("r").Swamp("gate")
	ctx := context.Background()

	entered := make(chan chan struct{}, 8)
	hook := func(n string) {
		if n != swampName.Get() {
			return
		}
		release := make(chan struct{})
		entered <- release
		<-release
	}
	summonGateTestHook.Store(&hook)
	t.Cleanup(func() { summonGateTestHook.Store(nil) })

	type result struct {
		sw  swamp.Swamp
		err error
	}
	summon := func() chan result {
		out := make(chan result, 1)
		go func() {
			sw, err := h.SummonSwamp(ctx, 10, swampName)
			out <- result{sw, err}
		}()
		return out
	}
	nextEntry := func(within time.Duration) chan struct{} {
		select {
		case r := <-entered:
			return r
		case <-time.After(within):
			return nil
		}
	}

	// summoner 1 is inside, summoner 2 waits for it
	r1 := summon()
	g1 := nextEntry(5 * time.Second)
	if g1 == nil {
		t.Fatal("summoner 1 never entered")
	}
	r2 := summon()
	if g := nextEntry(300 * time.Millisecond); g != nil {
		t.Fatal("summoner 2 entered while summoner 1 was inside")
	}

	// summoner 1 leaves with the instance; summoner 2 goes in
	close(g1)
	first := <-r1
	if first.err != nil {
		t.Fatalf("summon 1: %v", first.err)
	}
	g2 := nextEntry(5 * time.Second)
	if g2 == nil {
		t.Fatal("summoner 2 never entered")
	}

	// the instance closes, so the next summon creates a new one
	first.sw.Close()

	// summoner 3 must wait for summoner 2
	r3 := summon()
	g3 := nextEntry(time.Second)
	twoInside := g3 != nil

	// Let summoner 2 go on. On the old code summoner 3 is inside too and goes
	// on at the same moment: both find the swamp missing and both create it.
	close(g2)
	if g3 != nil {
		close(g3)
	}
	second := <-r2
	if g3 == nil {
		g3 = nextEntry(5 * time.Second)
		if g3 == nil {
			t.Fatal("summoner 3 never entered")
		}
		close(g3)
	}
	third := <-r3
	summonGateTestHook.Store(nil)

	if second.err != nil || third.err != nil {
		t.Fatalf("summons failed: %v, %v", second.err, third.err)
	}
	if twoInside {
		t.Error("summoner 3 entered while summoner 2 was still inside")
	}
	if second.sw != third.sw {
		t.Errorf("two live instances of one swamp were handed out (%p and %p)", second.sw, third.sw)
		// close the extra one so the test leaves no goroutine behind
		third.sw.Close()
	}
}
