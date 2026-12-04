package hydra

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/hydraide/hydraide/app/core/filesystem"
	"github.com/hydraide/hydraide/app/core/hydra/lock"
	"github.com/hydraide/hydraide/app/core/safeops"
	"github.com/hydraide/hydraide/app/core/settings"
	"github.com/hydraide/hydraide/app/name"
)

// Shared test helpers for hydra-level tests that go through SummonSwamp and
// SaveFunction without the gRPC layer. Used by tracked tests
// (hydra_flushlimit_test.go) and by local-only stress tests.

const dataLossHydraSanctuary = "dataloss-hydra"

func newHydraForDataLoss(t *testing.T, dataRoot string, closeAfterIdleSec int64) (Hydra, settings.Settings) {
	t.Helper()

	// settings.New() reads HYDRAIDE_ROOT_PATH and computes data/settings paths,
	// so we must override the env var BEFORE constructing settings.
	prev, hadPrev := os.LookupEnv("HYDRAIDE_ROOT_PATH")
	if err := os.Setenv("HYDRAIDE_ROOT_PATH", dataRoot); err != nil {
		t.Fatalf("setenv: %v", err)
	}
	t.Cleanup(func() {
		if hadPrev {
			_ = os.Setenv("HYDRAIDE_ROOT_PATH", prev)
		} else {
			_ = os.Unsetenv("HYDRAIDE_ROOT_PATH")
		}
	})
	if err := os.MkdirAll(filepath.Join(dataRoot, "data"), 0o755); err != nil {
		t.Fatalf("mkdir data: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dataRoot, "settings"), 0o755); err != nil {
		t.Fatalf("mkdir settings: %v", err)
	}

	settingsInterface := settings.New(testMaxDepth, testMaxFolderPerLevel)
	if err := settingsInterface.SetEngine(settings.EngineV2); err != nil {
		t.Fatalf("set engine V2: %v", err)
	}

	fss := &settings.FileSystemSettings{
		WriteIntervalSec: 1,
		MaxFileSizeByte:  64 * 1024 * 1024,
	}
	pat := name.New().Sanctuary(dataLossHydraSanctuary).Realm("*").Swamp("*")
	settingsInterface.RegisterPattern(pat, false, closeAfterIdleSec, fss)

	hydraInterface := New(settingsInterface, safeops.New(), lock.New(), filesystem.New())
	return hydraInterface, settingsInterface
}

func saveTreasuresViaHydra(t *testing.T, h Hydra, swampName name.Name, fromIdx, count int) {
	t.Helper()
	ctx := context.Background()
	sw, err := h.SummonSwamp(ctx, 10, swampName)
	if err != nil {
		t.Fatalf("SummonSwamp: %v", err)
	}
	sw.BeginVigil()
	defer sw.CeaseVigil()

	for i := fromIdx; i < fromIdx+count; i++ {
		key := fmt.Sprintf("test%07d.hu", i)
		tr := sw.CreateTreasure(key)
		guardID := tr.StartTreasureGuard(true)
		tr.SetContentString(guardID, fmt.Sprintf(
			"asn=12345 https=true rawq=false readyq=true crawled=%d "+
				"indexed=%d title=test-domain-%d ts=1715238912",
			i%2, i%3, i,
		))
		_ = tr.Save(guardID)
		tr.ReleaseTreasureGuard(guardID)
	}
}

func countViaHydra(t *testing.T, h Hydra, swampName name.Name) int {
	t.Helper()
	sw, err := h.SummonSwamp(context.Background(), 10, swampName)
	if err != nil {
		t.Fatalf("SummonSwamp for count: %v", err)
	}
	sw.BeginVigil()
	defer sw.CeaseVigil()
	return sw.CountTreasures()
}
