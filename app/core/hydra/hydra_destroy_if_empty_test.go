package hydra

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/hydraide/hydraide/app/core/filesystem"
	"github.com/hydraide/hydraide/app/core/hydra/lock"
	"github.com/hydraide/hydraide/app/core/hydra/swamp"
	"github.com/hydraide/hydraide/app/core/safeops"
	"github.com/hydraide/hydraide/app/core/settings"
	"github.com/hydraide/hydraide/app/name"
)

const destroyIfEmptySanctuary = "destroy-if-empty"

// newHydraForDestroyIfEmpty builds a hydra on its own temp root with the given
// write interval, so the auto-destroy tests run for both the immediate-write
// and the buffered-write paths.
func newHydraForDestroyIfEmpty(t *testing.T, writeIntervalSec int64) Hydra {
	t.Helper()
	dataRoot := t.TempDir()
	t.Setenv("HYDRAIDE_ROOT_PATH", dataRoot)
	for _, dir := range []string{"data", "settings"} {
		if err := os.MkdirAll(filepath.Join(dataRoot, dir), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	settingsInterface := settings.New(testMaxDepth, testMaxFolderPerLevel)
	if err := settingsInterface.SetEngine(settings.EngineV2); err != nil {
		t.Fatalf("set engine V2: %v", err)
	}
	settingsInterface.RegisterPattern(
		name.New().Sanctuary(destroyIfEmptySanctuary).Realm("*").Swamp("*"),
		false, 60,
		&settings.FileSystemSettings{WriteIntervalSec: writeIntervalSec, MaxFileSizeByte: 64 * 1024},
	)
	return New(settingsInterface, safeops.New(), lock.New(), filesystem.New())
}

// waitUntil spins (yielding) until cond is true or the deadline passes.
func waitUntil(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for: %s", what)
		}
		runtime.Gosched()
	}
}

// TestAutoDestroy_WriteDuringVigilDrainSurvives reproduces the lost write of
// the auto-destroy-on-empty paths. A writer summons the swamp and takes its
// vigil while the swamp still has one key. Another caller deletes that key,
// the count hits 0 and the swamp starts destroying itself: it flips closing
// and waits for the writer's vigil. The writer, still holding a live
// reference, saves a new key, gets success and releases its vigil.
//
// Destroy used to delete the files at that point without looking at the
// count again, so the acknowledged write was gone after the next summon. The
// swamp must instead notice it is no longer empty and close normally, with a
// flush, so the reloaded swamp holds the new key and not the deleted one.
func TestAutoDestroy_WriteDuringVigilDrainSurvives(t *testing.T) {
	for _, tc := range []struct {
		label            string
		writeIntervalSec int64
	}{
		{"zero-write-interval", 0},
		{"buffered-write-interval", 1},
	} {
		t.Run(tc.label, func(t *testing.T) {
			h := newHydraForDestroyIfEmpty(t, tc.writeIntervalSec)
			ctx := context.Background()
			swampName := name.New().Sanctuary(destroyIfEmptySanctuary).Realm("r").Swamp(tc.label)

			// seed the only key
			seed, err := h.SummonSwamp(ctx, 10, swampName)
			if err != nil {
				t.Fatalf("SummonSwamp seed: %v", err)
			}
			seed.BeginVigil()
			tr := seed.CreateTreasure("old")
			g := tr.StartTreasureGuard(true)
			tr.SetContentString(g, "old-value")
			tr.Save(g)
			tr.ReleaseTreasureGuard(g)
			seed.CeaseVigil()

			// the writer gets the live instance and holds its vigil
			writer, err := h.SummonSwamp(ctx, 10, swampName)
			if err != nil {
				t.Fatalf("SummonSwamp writer: %v", err)
			}
			writer.BeginVigil()
			if writer.IsClosing() {
				t.Fatalf("the swamp must not be closing before the delete")
			}

			// the deleter empties the swamp, which starts the auto-destroy
			deleter, err := h.SummonSwamp(ctx, 10, swampName)
			if err != nil {
				t.Fatalf("SummonSwamp deleter: %v", err)
			}
			deleter.BeginVigil()
			deleteDone := make(chan error, 1)
			go func() {
				// the deleter releases its vigil, then destroys the emptied
				// swamp (what the gateway does after an emptying delete)
				err := deleter.DeleteTreasure("old", false)
				deleter.CeaseVigil()
				deleter.DestroyIfEmpty()
				deleteDone <- err
			}()

			// the teardown flips closing first, then waits for our vigil
			waitUntil(t, 5*time.Second, "the auto-destroy to start", writer.IsClosing)
			select {
			case err := <-deleteDone:
				t.Fatalf("the teardown finished while the writer still held its vigil (err %v)", err)
			default:
			}

			// the write lands while the teardown waits for the vigil
			nt := writer.CreateTreasure("new")
			ng := nt.StartTreasureGuard(true)
			nt.SetContentString(ng, "new-value")
			nt.Save(ng)
			nt.ReleaseTreasureGuard(ng)
			writer.CeaseVigil()

			select {
			case err := <-deleteDone:
				if err != nil {
					t.Fatalf("DeleteTreasure: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("DeleteTreasure did not return after the writer released its vigil")
			}

			// the next summon waits for the teardown and loads the swamp from disk
			reloaded, err := h.SummonSwamp(ctx, 10, swampName)
			if err != nil {
				t.Fatalf("SummonSwamp reload: %v", err)
			}
			if reloaded == writer {
				t.Fatalf("the reload must build a new instance from disk")
			}
			reloaded.BeginVigil()
			defer reloaded.CeaseVigil()

			got, err := reloaded.GetTreasure("new")
			if err != nil {
				t.Fatalf("the write acknowledged during the teardown was lost: %v", err)
			}
			if v, _ := got.GetContentString(); v != "new-value" {
				t.Fatalf("new key content = %q, want %q", v, "new-value")
			}
			if reloaded.TreasureExists("old") {
				t.Fatalf("the deleted key came back after the reload")
			}
		})
	}
}

// newInMemHydraForDestroyIfEmpty is newHydraForDestroyIfEmpty for in-memory
// swamps.
func newInMemHydraForDestroyIfEmpty(t *testing.T) Hydra {
	t.Helper()
	dataRoot := t.TempDir()
	t.Setenv("HYDRAIDE_ROOT_PATH", dataRoot)
	for _, dir := range []string{"data", "settings"} {
		if err := os.MkdirAll(filepath.Join(dataRoot, dir), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	settingsInterface := settings.New(testMaxDepth, testMaxFolderPerLevel)
	if err := settingsInterface.SetEngine(settings.EngineV2); err != nil {
		t.Fatalf("set engine V2: %v", err)
	}
	settingsInterface.RegisterPattern(
		name.New().Sanctuary(destroyIfEmptySanctuary).Realm("*").Swamp("*"),
		true, 60, nil,
	)
	return New(settingsInterface, safeops.New(), lock.New(), filesystem.New())
}

// inMemTeardownRace sets up the in-memory version of the race above: the only
// key is deleted, DestroyIfEmpty waits for the writer's vigil, and the writer
// has saved a new key under that vigil. During the wait it runs duringDrain.
// It returns the writer's instance (vigil already released) and the channel
// DestroyIfEmpty's return is reported on.
func inMemTeardownRace(t *testing.T, h Hydra, swampName name.Name, duringDrain func(writer swamp.Swamp)) (swamp.Swamp, chan struct{}) {
	t.Helper()
	ctx := context.Background()

	seed, err := h.SummonSwamp(ctx, 10, swampName)
	if err != nil {
		t.Fatalf("SummonSwamp seed: %v", err)
	}
	seed.BeginVigil()
	tr := seed.CreateTreasure("old")
	g := tr.StartTreasureGuard(true)
	tr.SetContentString(g, "old-value")
	tr.Save(g)
	tr.ReleaseTreasureGuard(g)
	seed.CeaseVigil()

	writer, err := h.SummonSwamp(ctx, 10, swampName)
	if err != nil {
		t.Fatalf("SummonSwamp writer: %v", err)
	}
	writer.BeginVigil()

	deleter, err := h.SummonSwamp(ctx, 10, swampName)
	if err != nil {
		t.Fatalf("SummonSwamp deleter: %v", err)
	}
	deleter.BeginVigil()
	destroyDone := make(chan struct{})
	go func() {
		defer close(destroyDone)
		if err := deleter.DeleteTreasure("old", false); err != nil {
			t.Errorf("DeleteTreasure: %v", err)
		}
		deleter.CeaseVigil()
		deleter.DestroyIfEmpty()
	}()

	waitUntil(t, 5*time.Second, "the auto-destroy to start", writer.IsClosing)

	nt := writer.CreateTreasure("new")
	ng := nt.StartTreasureGuard(true)
	nt.SetContentString(ng, "new-value")
	nt.Save(ng)
	nt.ReleaseTreasureGuard(ng)

	if duringDrain != nil {
		duringDrain(writer)
	}
	writer.CeaseVigil()
	return writer, destroyDone
}

func waitClosed(t *testing.T, ch chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not return", what)
	}
}

// TestAutoDestroy_InMemoryWriteDuringVigilDrainKeepsSwamp is the in-memory
// version of TestAutoDestroy_WriteDuringVigilDrainSurvives. An in-memory swamp
// has nothing to flush: closing it instead of destroying it dropped the write
// acknowledged during the teardown (found by the stress test,
// TestGateway_Stress_WriteRacingEmptyingDelete/in-memory). The teardown must
// be aborted instead: the same instance stays in hydra, serves the new key,
// and a summoner that waited for the teardown gets that instance.
func TestAutoDestroy_InMemoryWriteDuringVigilDrainKeepsSwamp(t *testing.T) {
	h := newInMemHydraForDestroyIfEmpty(t)
	ctx := context.Background()
	swampName := name.New().Sanctuary(destroyIfEmptySanctuary).Realm("r").Swamp("in-memory")

	summoned := make(chan swamp.Swamp, 1)
	writer, destroyDone := inMemTeardownRace(t, h, swampName, func(_ swamp.Swamp) {
		// a summoner that arrives during the teardown waits for it
		go func() {
			s, err := h.SummonSwamp(ctx, 10, swampName)
			if err != nil {
				t.Errorf("SummonSwamp during the teardown: %v", err)
			}
			summoned <- s
		}()
	})
	waitClosed(t, destroyDone, "DestroyIfEmpty")

	if writer.IsClosing() {
		t.Fatalf("the swamp must stay open after the aborted teardown")
	}
	select {
	case s := <-summoned:
		if s != writer {
			t.Fatalf("the waiting summoner got a new instance, want the live one")
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the summoner waiting for the teardown was not woken by the abort")
	}

	again, err := h.SummonSwamp(ctx, 10, swampName)
	if err != nil {
		t.Fatalf("SummonSwamp after the teardown: %v", err)
	}
	if again != writer {
		t.Fatalf("the next summon built a new instance: the in-memory swamp was torn down")
	}
	again.BeginVigil()
	defer again.CeaseVigil()
	got, err := again.GetTreasure("new")
	if err != nil {
		t.Fatalf("the write acknowledged during the teardown was lost: %v", err)
	}
	if v, _ := got.GetContentString(); v != "new-value" {
		t.Fatalf("new key content = %q, want %q", v, "new-value")
	}
	if again.TreasureExists("old") {
		t.Fatalf("the deleted key came back")
	}
}

// TestAutoDestroy_InMemoryAbortedTeardownThenEmptyIsDestroyed: the swamp kept
// alive by an aborted teardown is a normal instance again. Emptying it once
// more destroys it (no double teardown, no stale state from the abort).
func TestAutoDestroy_InMemoryAbortedTeardownThenEmptyIsDestroyed(t *testing.T) {
	h := newInMemHydraForDestroyIfEmpty(t)
	ctx := context.Background()
	swampName := name.New().Sanctuary(destroyIfEmptySanctuary).Realm("r").Swamp("abort-then-empty")

	writer, destroyDone := inMemTeardownRace(t, h, swampName, nil)
	waitClosed(t, destroyDone, "DestroyIfEmpty")
	if writer.IsClosing() {
		t.Fatalf("the swamp must stay open after the aborted teardown")
	}

	writer.BeginVigil()
	if err := writer.DeleteTreasure("new", false); err != nil {
		t.Fatalf("DeleteTreasure: %v", err)
	}
	writer.CeaseVigil()
	done := make(chan struct{})
	go func() { defer close(done); writer.DestroyIfEmpty() }()
	waitClosed(t, done, "the second DestroyIfEmpty")

	if !writer.IsClosing() {
		t.Fatalf("the emptied swamp must be torn down")
	}
	next, err := h.SummonSwamp(ctx, 10, swampName)
	if err != nil {
		t.Fatalf("SummonSwamp: %v", err)
	}
	if next == writer {
		t.Fatalf("the destroyed instance is still in hydra's map")
	}
	if next.CountTreasures() != 0 {
		t.Fatalf("the new instance holds %d treasures, want 0", next.CountTreasures())
	}
}

// TestAutoDestroy_InMemoryCloseDuringTeardownIsNotAborted: a Close that
// arrives while DestroyIfEmpty owns the teardown (GracefulStop, an explicit
// close) returns at once and relies on that teardown. DestroyIfEmpty must then
// finish the close, not abort it, or the swamp would stay open.
func TestAutoDestroy_InMemoryCloseDuringTeardownIsNotAborted(t *testing.T) {
	h := newInMemHydraForDestroyIfEmpty(t)
	ctx := context.Background()
	swampName := name.New().Sanctuary(destroyIfEmptySanctuary).Realm("r").Swamp("close-during")

	writer, destroyDone := inMemTeardownRace(t, h, swampName, func(w swamp.Swamp) {
		w.Close()
	})
	waitClosed(t, destroyDone, "DestroyIfEmpty")

	if err := writer.WaitForGracefulClose(ctx); err != nil {
		t.Fatalf("WaitForGracefulClose: %v", err)
	}
	next, err := h.SummonSwamp(ctx, 10, swampName)
	if err != nil {
		t.Fatalf("SummonSwamp: %v", err)
	}
	if next == writer {
		t.Fatalf("the swamp stayed open although a Close asked for the teardown")
	}
}

// TestAutoDestroy_InMemoryDestroyDuringAbortedTeardown: an explicit Destroy
// that waits for DestroyIfEmpty's teardown reports false when the teardown is
// aborted; a Destroy on the summoned (same, live) instance then destroys it.
func TestAutoDestroy_InMemoryDestroyDuringAbortedTeardown(t *testing.T) {
	h := newInMemHydraForDestroyIfEmpty(t)
	ctx := context.Background()
	swampName := name.New().Sanctuary(destroyIfEmptySanctuary).Realm("r").Swamp("destroy-during")

	destroyResult := make(chan bool, 1)
	writer, destroyDone := inMemTeardownRace(t, h, swampName, func(w swamp.Swamp) {
		go func() { destroyResult <- w.Destroy() }()
		// let Destroy reach its wait for the teardown
		time.Sleep(50 * time.Millisecond)
	})
	waitClosed(t, destroyDone, "DestroyIfEmpty")

	select {
	case destroyed := <-destroyResult:
		if destroyed {
			t.Fatalf("Destroy reported true for a teardown that was aborted")
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("Destroy waiting for the teardown was not woken by the abort")
	}

	live, err := h.SummonSwamp(ctx, 10, swampName)
	if err != nil {
		t.Fatalf("SummonSwamp: %v", err)
	}
	if live != writer {
		t.Fatalf("the aborted teardown must leave the same instance in hydra")
	}
	if !live.Destroy() {
		t.Fatalf("Destroy of the live instance must destroy it")
	}
	next, err := h.SummonSwamp(ctx, 10, swampName)
	if err != nil {
		t.Fatalf("SummonSwamp after Destroy: %v", err)
	}
	if next == writer || next.CountTreasures() != 0 {
		t.Fatalf("the destroyed swamp is still served (same=%v, count=%d)", next == writer, next.CountTreasures())
	}
}
