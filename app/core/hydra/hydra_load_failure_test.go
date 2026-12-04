package hydra

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hydraide/hydraide/app/core/filesystem"
	"github.com/hydraide/hydraide/app/core/hydra/lock"
	"github.com/hydraide/hydraide/app/core/safeops"
	"github.com/hydraide/hydraide/app/core/settings"
	"github.com/hydraide/hydraide/app/name"
)

// TestSummonSwamp_LoadFailureIsAnError covers a swamp whose .hyd file exists
// but cannot be read (its only block fails its checksum). The summon used to
// succeed with an empty swamp: reads answered "no data", and a write plus a
// delete removed the file. The summon must fail, the swamp must not be kept
// in the swamps map, the file must stay unchanged, and every later summon
// must fail the same way (no half-loaded swamp left behind).
func TestSummonSwamp_LoadFailureIsAnError(t *testing.T) {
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
		name.New().Sanctuary("load-failure").Realm("*").Swamp("*"),
		false, 3600,
		&settings.FileSystemSettings{WriteIntervalSec: 0, MaxFileSizeByte: 64 * 1024},
	)
	h := New(settingsInterface, safeops.New(), lock.New(), filesystem.New())
	swampName := name.New().Sanctuary("load-failure").Realm("r").Swamp("s")
	ctx := context.Background()

	sw, err := h.SummonSwamp(ctx, 10, swampName)
	if err != nil {
		t.Fatalf("SummonSwamp: %v", err)
	}
	sw.BeginVigil()
	tr := sw.CreateTreasure("stored")
	g := tr.StartTreasureGuard(true)
	tr.SetContentString(g, "data that must survive")
	tr.Save(g)
	tr.ReleaseTreasureGuard(g)
	sw.CeaseVigil()
	sw.Close()
	if err := sw.WaitForGracefulClose(ctx); err != nil {
		t.Fatalf("close: %v", err)
	}

	hydPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), 10, testMaxDepth, testMaxFolderPerLevel) + ".hyd"
	data, err := os.ReadFile(hydPath)
	if err != nil {
		t.Fatalf("read swamp file: %v", err)
	}
	data[len(data)-1] ^= 0xFF
	if err := os.WriteFile(hydPath, data, 0o644); err != nil {
		t.Fatalf("corrupt swamp file: %v", err)
	}

	for attempt := 0; attempt < 2; attempt++ {
		got, err := h.SummonSwamp(ctx, 10, swampName)
		if err == nil {
			t.Fatalf("attempt %d: summoning an unreadable swamp must fail, got a swamp with %d treasures", attempt, got.CountTreasures())
		}
		if !strings.Contains(err.Error(), "swamp files cannot be loaded") {
			t.Fatalf("attempt %d: unexpected error: %v", attempt, err)
		}
		if h.(*hydra).getSwamp(swampName) != nil {
			t.Fatalf("attempt %d: a swamp that failed to load must not stay in the swamps map", attempt)
		}
	}

	exists, err := h.IsExistSwamp(10, swampName)
	if err != nil || !exists {
		t.Fatalf("IsExistSwamp: exists=%v err=%v, want true", exists, err)
	}
	after, err := os.ReadFile(hydPath)
	if err != nil {
		t.Fatalf("the swamp file must stay: %v", err)
	}
	if !bytes.Equal(data, after) {
		t.Fatal("the swamp file changed after a failed summon")
	}
}
