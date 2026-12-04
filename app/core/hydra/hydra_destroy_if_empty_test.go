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
