package hydra

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hydraide/hydraide/app/core/filesystem"
	"github.com/hydraide/hydraide/app/core/hydra/lock"
	"github.com/hydraide/hydraide/app/core/safeops"
	"github.com/hydraide/hydraide/app/core/settings"
	"github.com/hydraide/hydraide/app/name"
)

// TestIdleClose_EmptiedSwampIsGone covers an emptied swamp whose
// auto-destroy lost the teardown to the idle eviction (here: a delete that
// never destroys, as the gateway's guarded deletes do before their own
// DestroyIfEmpty). The idle close used to flush the delete marker and keep
// the empty .hyd file, so the swamp still existed. It must be gone.
func TestIdleClose_EmptiedSwampIsGone(t *testing.T) {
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
	// write interval 0: every save reaches the file at once; idle close after 1 s
	settingsInterface.RegisterPattern(
		name.New().Sanctuary("idle-emptied").Realm("*").Swamp("*"),
		false, 1,
		&settings.FileSystemSettings{WriteIntervalSec: 0, MaxFileSizeByte: 64 * 1024},
	)
	h := New(settingsInterface, safeops.New(), lock.New(), filesystem.New())
	swampName := name.New().Sanctuary("idle-emptied").Realm("r").Swamp("s")

	sw, err := h.SummonSwamp(context.Background(), 10, swampName)
	if err != nil {
		t.Fatalf("SummonSwamp: %v", err)
	}
	sw.BeginVigil()
	tr := sw.CreateTreasure("only")
	g := tr.StartTreasureGuard(true)
	tr.SetContentString(g, "v")
	tr.Save(g)
	tr.ReleaseTreasureGuard(g)

	g = tr.StartTreasureGuard(true)
	if err := sw.DeleteTreasureGuarded(tr, g); err != nil {
		t.Fatalf("DeleteTreasureGuarded: %v", err)
	}
	tr.ReleaseTreasureGuard(g)
	sw.CeaseVigil()

	deadline := time.Now().Add(15 * time.Second)
	for {
		exists, err := h.IsExistSwamp(10, swampName)
		if err != nil {
			t.Fatalf("IsExistSwamp: %v", err)
		}
		if !exists {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the idle-closed emptied swamp still exists")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
