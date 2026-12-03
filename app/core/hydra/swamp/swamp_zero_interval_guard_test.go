package swamp

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hydraide/hydraide/app/core/hydra/swamp/chronicler"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/metadata"
	"github.com/hydraide/hydraide/app/name"
	"github.com/stretchr/testify/require"
)

// TestZeroWriteInterval_CallerReleaseAfterSaveKeepsNextHolder covers the
// usual handler pattern on a zero write interval swamp: take the guard,
// change the treasure, Save, and release the guard in a defer. Save writes at
// once and releases the caller's guard before the write, so the deferred
// release is a second release of the same ID. Guard IDs used to restart at 1
// whenever the queue emptied: the next caller got ID 1 too, the late release
// dropped its guard, and a third caller (e.g. the file writer) ran alongside
// it. In the gateway that lost an update on reload when Uint32SlicePush and
// Uint32SliceDelete raced on one key.
func TestZeroWriteInterval_CallerReleaseAfterSaveKeepsNextHolder(t *testing.T) {
	dataRoot := filepath.Join(t.TempDir(), "hydraide-data")
	require.NoError(t, os.MkdirAll(dataRoot, 0o755))
	swampName := name.New().Sanctuary("zero-interval-guard").Realm("r").Swamp("s")
	hashPath := swampName.GetFullHashPath(dataRoot, dataLossIslandID, dataLossMaxDepth, dataLossMaxFolders)
	chron := chronicler.NewV2WithName(hashPath, dataLossMaxDepth, swampName.Get())
	chron.CreateDirectoryIfNotExists()
	meta := metadata.NewNoop()
	meta.SetSwampName(swampName)
	fss := &FilesystemSettings{ChroniclerInterface: chron, WriteInterval: 0}
	sw := New(swampName, time.Hour, fss, func(*Event) {}, func(*Info) {}, func(name.Name) {}, meta)
	sw.BeginVigil()
	t.Cleanup(func() {
		sw.CeaseVigil()
		sw.Destroy()
	})

	// caller A: guard, change, Save (writes at once, releases A's guard)
	tr := sw.CreateTreasure("k")
	first := tr.StartTreasureGuard(true)
	tr.SetContentString(first, "v1")
	tr.Save(first)

	// caller B takes the guard before A's deferred release runs
	second := tr.StartTreasureGuard(true)
	tr.ReleaseTreasureGuard(first)

	require.NoError(t, tr.CanExecute(second), "A's late release dropped B's guard")
	require.Zero(t, tr.StartTreasureGuard(false), "a third caller got the guard while B holds it")
	tr.ReleaseTreasureGuard(second)
}
