package swamp

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hydraide/hydraide/app/core/hydra/swamp/chronicler"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/metadata"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure"
	"github.com/hydraide/hydraide/app/name"
	"github.com/stretchr/testify/require"
)

// TestZeroWriteInterval_ConcurrentFlushesKeepBatchOrder covers PLAN 6.17
// (F5 of the stress soak). With a zero write interval every Save flushes the
// write buffer from its own goroutine. Two flushes used to run side by side
// (the "already writing" check returned only from its inner closure), so a
// flush that took a delete marker and was slow to reach the chronicler wrote
// it AFTER a later flush had written the key's re-created value. The file
// then replayed "insert, delete": the acknowledged value was live in memory
// and gone after the next load.
//
// The hook holds flush A (it took k's delete marker) between taking the
// buffer and writing it, while the Save of k's new value runs its own flush
// B. Flushes are serialised now, so B waits for A and the value is written
// after the delete. On the old code B finished first and the value was lost.
func TestZeroWriteInterval_ConcurrentFlushesKeepBatchOrder(t *testing.T) {
	dataRoot := filepath.Join(t.TempDir(), "hydraide-data")
	require.NoError(t, os.MkdirAll(dataRoot, 0o755))
	swampName := name.New().Sanctuary("flush-order").Realm("r").Swamp("s")
	hashPath := swampName.GetFullHashPath(dataRoot, dataLossIslandID, dataLossMaxDepth, dataLossMaxFolders)

	open := func() Swamp {
		chron := chronicler.NewV2WithName(hashPath, dataLossMaxDepth, swampName.Get())
		chron.CreateDirectoryIfNotExists()
		meta := metadata.NewNoop()
		meta.SetSwampName(swampName)
		fss := &FilesystemSettings{ChroniclerInterface: chron, WriteInterval: 0}
		sw, err := Open(swampName, time.Hour, fss, func(*Event) {}, func(*Info) {}, func(name.Name) {}, meta)
		require.NoError(t, err)
		return sw
	}
	save := func(sw Swamp, key, value string) treasure.TreasureStatus {
		tr := sw.CreateTreasure(key)
		g := tr.StartTreasureGuard(true)
		defer tr.ReleaseTreasureGuard(g)
		tr.SetContentString(g, value)
		return tr.Save(g)
	}

	sw := open()
	sw.BeginVigil()
	// k is on disk (written at once, file pointer set)
	require.Equal(t, treasure.StatusNew, save(sw, "k", "v1"))
	// the delete only marks it in the write buffer (no flush at delete time)
	require.NoError(t, sw.DeleteTreasure("k", false))

	// flush A takes the delete marker and stops before the chronicler
	tookDelete := make(chan struct{})
	releaseA := make(chan struct{})
	hook := func(batch []treasure.Treasure) {
		for _, tr := range batch {
			if tr.GetKey() == "k" && tr.GetDeletedAt() != 0 {
				close(tookDelete)
				<-releaseA
				return
			}
		}
	}
	fileWriterAfterTakeHook.Store(&hook)
	t.Cleanup(func() { fileWriterAfterTakeHook.Store(nil) })

	flushADone := make(chan struct{})
	go func() {
		defer close(flushADone)
		sw.WriteTreasuresToFilesystem()
	}()
	<-tookDelete

	// the key is re-created; its Save runs flush B
	saveDone := make(chan treasure.TreasureStatus, 1)
	go func() { saveDone <- save(sw, "k", "v2") }()

	// Give flush B the time to overtake A where it can (old code), then let
	// A write. With serialised flushes B is still waiting for A here.
	select {
	case st := <-saveDone:
		saveDone <- st
	case <-time.After(2 * time.Second):
	}
	close(releaseA)
	<-flushADone
	require.Equal(t, treasure.StatusNew, <-saveDone)
	fileWriterAfterTakeHook.Store(nil)

	got, err := sw.GetTreasure("k")
	require.NoError(t, err)
	v, _ := got.GetContentString()
	require.Equal(t, "v2", v)

	sw.CeaseVigil()
	sw.Close()

	// reload from disk: the acknowledged v2 must be there
	reopened := open()
	t.Cleanup(func() { reopened.Destroy() })
	got, err = reopened.GetTreasure("k")
	require.NoError(t, err, "the acknowledged value was lost: its delete marker was written after it")
	v, _ = got.GetContentString()
	require.Equal(t, "v2", v)
}
