package hydra

import (
	"context"
	"testing"
	"time"

	"github.com/hydraide/hydraide/app/name"
)

// TestGracefulStop_KeepsWriteOfVigilHolder covers a writer that holds a vigil
// (taken before the shutdown, as summonSwampForWrite does) while GracefulStop
// closes its swamp. The close used to flush without waiting for the vigils,
// so the writer's save landed in the closed instance and was lost although it
// was acknowledged. GracefulStop must wait for the vigil before the flush.
func TestGracefulStop_KeepsWriteOfVigilHolder(t *testing.T) {
	dataRoot := t.TempDir()
	h, _ := newHydraForDataLoss(t, dataRoot, 3600)
	swampName := name.New().Sanctuary(dataLossHydraSanctuary).Realm("r").Swamp("stop-vigil-holder")

	saveTreasuresViaHydra(t, h, swampName, 0, 1)

	sw, err := h.SummonSwamp(context.Background(), 10, swampName)
	if err != nil {
		t.Fatalf("SummonSwamp: %v", err)
	}
	sw.BeginVigil()
	if sw.IsClosing() {
		t.Fatal("the swamp must be open before the stop")
	}

	stopDone := make(chan struct{})
	go func() {
		defer close(stopDone)
		h.GracefulStop()
	}()

	deadline := time.Now().Add(5 * time.Second)
	for !sw.IsClosing() {
		if time.Now().After(deadline) {
			t.Fatal("GracefulStop did not start closing the swamp")
		}
		time.Sleep(time.Millisecond)
	}
	// Give a stop that does not wait time to finish its flush first. A stop
	// that waits stays blocked on the vigil for the whole span.
	select {
	case <-stopDone:
	case <-time.After(300 * time.Millisecond):
	}

	tr := sw.CreateTreasure("late")
	g := tr.StartTreasureGuard(true)
	tr.SetContentString(g, "late-value")
	tr.Save(g)
	tr.ReleaseTreasureGuard(g)
	sw.CeaseVigil()

	select {
	case <-stopDone:
	case <-time.After(60 * time.Second):
		t.Fatal("GracefulStop did not return after the vigil was released")
	}

	h2, _ := newHydraForDataLoss(t, dataRoot, 3600)
	reloaded, err := h2.SummonSwamp(context.Background(), 10, swampName)
	if err != nil {
		t.Fatalf("SummonSwamp after restart: %v", err)
	}
	reloaded.BeginVigil()
	defer reloaded.CeaseVigil()
	if !reloaded.TreasureExists("late") {
		t.Fatal("the write saved under a vigil during GracefulStop is missing after restart")
	}
	if got := reloaded.CountTreasures(); got != 2 {
		t.Fatalf("CountTreasures after restart = %d, want 2", got)
	}
}
