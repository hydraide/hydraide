package swamp

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hydraide/hydraide/app/core/hydra/swamp/chronicler"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/metadata"
	"github.com/hydraide/hydraide/app/name"
	"github.com/stretchr/testify/require"
)

// openCloseTestSwamp builds (or reloads) a V2 swamp under dataRoot with the
// given idle timeout and counts its closed events. Returns the swamp and the
// path of its .hyd file.
func openCloseTestSwamp(t *testing.T, dataRoot, swampN string, closeAfterIdle time.Duration, closedEvents *atomic.Int32) (Swamp, string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dataRoot, 0o755))
	swampName := name.New().Sanctuary("close-teardown").Realm("r").Swamp(swampN)
	hashPath := swampName.GetFullHashPath(dataRoot, dataLossIslandID, dataLossMaxDepth, dataLossMaxFolders)
	chron := chronicler.NewV2WithName(hashPath, dataLossMaxDepth, swampName.Get())
	chron.CreateDirectoryIfNotExists()
	meta := metadata.NewNoop()
	meta.SetSwampName(swampName)
	fss := &FilesystemSettings{ChroniclerInterface: chron, WriteInterval: time.Second}
	sw := New(swampName, closeAfterIdle, fss, func(*Event) {}, func(*Info) {},
		func(name.Name) { closedEvents.Add(1) }, meta)
	return sw, hashPath + ".hyd"
}

// seedAndFlush writes one key and flushes it, so the swamp has a .hyd file.
func seedAndFlush(t *testing.T, sw Swamp, key string) {
	t.Helper()
	sw.BeginVigil()
	seedMsgpack(t, sw, key, map[string]any{"v": int8(1)})
	sw.WriteTreasuresToFilesystem()
	sw.CeaseVigil()
}

// emptyWithoutDestroy deletes key without the auto-destroy: the state a swamp
// is in when its DestroyIfEmpty lost the teardown to another close.
func emptyWithoutDestroy(t *testing.T, sw Swamp, key string) {
	t.Helper()
	sw.BeginVigil()
	defer sw.CeaseVigil()
	tr, err := sw.GetTreasure(key)
	require.NoError(t, err)
	gid := tr.StartTreasureGuard(true)
	require.NoError(t, sw.DeleteTreasureGuarded(tr, gid))
	tr.ReleaseTreasureGuard(gid)
	require.Equal(t, 0, sw.CountTreasures())
}

func requireNoFile(t *testing.T, path, msg string) {
	t.Helper()
	_, err := os.Stat(path)
	require.Truef(t, os.IsNotExist(err), "%s (stat err: %v)", msg, err)
}

func waitForClosedEvents(t *testing.T, closed *atomic.Int32, want int32, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for closed.Load() < want {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d closed event(s), got %d", want, closed.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestClose_RemovesOnlyAnEmptiedSwamp covers an emptied swamp whose
// DestroyIfEmpty lost the teardown to hydra's GracefulStop Close. Close used
// to flush the delete marker and keep the empty .hyd file on disk. The other
// close outcomes must not change: a swamp with data keeps its file and
// reloads with the data, and a swamp that never had data writes no file.
func TestClose_RemovesOnlyAnEmptiedSwamp(t *testing.T) {
	dataRoot := filepath.Join(t.TempDir(), "data")

	var closed atomic.Int32
	sw, hydFile := openCloseTestSwamp(t, dataRoot, "close-emptied", time.Hour, &closed)

	seedAndFlush(t, sw, "only")
	_, err := os.Stat(hydFile)
	require.NoError(t, err, "the seed must reach the file")

	emptyWithoutDestroy(t, sw, "only")

	sw.Close()
	// the auto-destroy that lost the race returns without another teardown
	sw.DestroyIfEmpty()

	require.Equal(t, int32(1), closed.Load(), "one closed event")
	requireNoFile(t, hydFile, "Close kept the file of an emptied swamp")

	var closedData atomic.Int32
	withData, dataFile := openCloseTestSwamp(t, dataRoot, "with-data", time.Hour, &closedData)
	seedAndFlush(t, withData, "a")
	withData.BeginVigil()
	seedMsgpack(t, withData, "b", map[string]any{"v": int8(2)})
	withData.CeaseVigil()
	withData.Close()
	require.Equal(t, int32(1), closedData.Load())
	_, err = os.Stat(dataFile)
	require.NoError(t, err, "a swamp with data keeps its file")

	var closedReload atomic.Int32
	reloaded, _ := openCloseTestSwamp(t, dataRoot, "with-data", time.Hour, &closedReload)
	require.Equal(t, 2, reloaded.CountTreasures(), "the closed swamp reloads with every key")
	reloaded.Close()

	var closedEmpty atomic.Int32
	neverWritten, emptyFile := openCloseTestSwamp(t, dataRoot, "never-written", time.Hour, &closedEmpty)
	neverWritten.Close()
	require.Equal(t, int32(1), closedEmpty.Load())
	requireNoFile(t, emptyFile, "a never-written swamp must not get a file")
}

// TestIdleClose_EmptiedSwampLeavesNoFile is the same with the idle eviction
// winning the teardown.
func TestIdleClose_EmptiedSwampLeavesNoFile(t *testing.T) {
	var closed atomic.Int32
	sw, hydFile := openCloseTestSwamp(t, filepath.Join(t.TempDir(), "data"), "idle-emptied", 10*time.Millisecond, &closed)

	seedAndFlush(t, sw, "only")
	emptyWithoutDestroy(t, sw, "only")

	waitForClosedEvents(t, &closed, 1, 10*time.Second)
	requireNoFile(t, hydFile, "the idle close kept the file of an emptied swamp")
}

// TestClose_EmptiedSwampKeepsWriteThatLandsDuringClose covers a writer that
// took its vigil before Close started tearing down an emptied swamp. Its save must
// survive: Close waits for it and then flushes instead of destroying.
func TestClose_EmptiedSwampKeepsWriteThatLandsDuringClose(t *testing.T) {
	dataRoot := filepath.Join(t.TempDir(), "data")
	var closed atomic.Int32
	sw, _ := openCloseTestSwamp(t, dataRoot, "close-racing-write", time.Hour, &closed)

	seedAndFlush(t, sw, "old")
	emptyWithoutDestroy(t, sw, "old")

	// the writer holds its vigil before the close starts
	sw.BeginVigil()
	closeDone := make(chan struct{})
	go func() {
		defer close(closeDone)
		sw.Close()
	}()
	waitForClosing(t, sw)

	seedMsgpack(t, sw, "new", map[string]any{"v": int8(2)})
	sw.CeaseVigil()

	select {
	case <-closeDone:
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not return after the writer released its vigil")
	}
	require.Equal(t, int32(1), closed.Load())

	var closed2 atomic.Int32
	reloaded, _ := openCloseTestSwamp(t, dataRoot, "close-racing-write", time.Hour, &closed2)
	defer reloaded.Close()
	require.Equal(t, 1, reloaded.CountTreasures(), "the acknowledged write was lost")
	_, err := reloaded.GetTreasure("new")
	require.NoError(t, err)
}

// TestDestroy_StaleInstanceClosedByCloseIsNotTornDownAgain covers an explicit
// Destroy on an instance that Close or the idle eviction already tore down.
// The gateway summons the instance first and calls Destroy afterwards, so it
// can hold such a stale instance. Destroy used to run a second teardown on
// it: a second closed event, which can drop the next instance from hydra's
// map, and a delete of the files the next instance loads from.
func TestDestroy_StaleInstanceClosedByCloseIsNotTornDownAgain(t *testing.T) {
	for _, tc := range []struct {
		name  string
		idle  time.Duration
		close func(t *testing.T, sw Swamp, closed *atomic.Int32)
	}{
		{"Close", time.Hour, func(t *testing.T, sw Swamp, closed *atomic.Int32) { sw.Close() }},
		{"IdleEviction", 10 * time.Millisecond, func(t *testing.T, sw Swamp, closed *atomic.Int32) {
			waitForClosedEvents(t, closed, 1, 10*time.Second)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var closed atomic.Int32
			sw, hydFile := openCloseTestSwamp(t, filepath.Join(t.TempDir(), "data"), "stale-"+tc.name, tc.idle, &closed)
			seedAndFlush(t, sw, "k")

			tc.close(t, sw, &closed)
			require.Equal(t, int32(1), closed.Load())

			destroyed := sw.Destroy()

			require.Equal(t, int32(1), closed.Load(), "a stale Destroy sent a second closed event")
			_, err := os.Stat(hydFile)
			require.NoError(t, err, "a stale Destroy deleted the files the next instance loads")
			require.False(t, destroyed, "Destroy must report that it destroyed nothing")
		})
	}
}

// TestDestroyIfEmpty_NeverEmptiedSwampKeepsWriteThatLandsDuringClose covers
// the auto-destroy of a swamp that no delete emptied: a shift on a swamp that
// was already empty (an idle queue polled with ShiftExpired) still ends in
// DestroyIfEmpty. A writer that took its vigil before that teardown started
// must not lose its save: DestroyIfEmpty waits for it and then flushes.
func TestDestroyIfEmpty_NeverEmptiedSwampKeepsWriteThatLandsDuringClose(t *testing.T) {
	dataRoot := filepath.Join(t.TempDir(), "data")
	var closed atomic.Int32
	sw, _ := openCloseTestSwamp(t, dataRoot, "never-emptied-racing-write", time.Hour, &closed)

	// the writer holds its vigil before the auto-destroy starts
	sw.BeginVigil()

	shiftDone := make(chan struct{})
	var shiftErr error
	go func() {
		defer close(shiftDone)
		// the auto-destroy caller: it releases its vigil after the shift,
		// then destroys the (still) empty swamp
		sw.BeginVigil()
		_, shiftErr = sw.CloneAndDeleteExpiredTreasures(1)
		sw.CeaseVigil()
		sw.DestroyIfEmpty()
	}()
	waitForClosing(t, sw)

	// give a teardown that does not wait for the writer time to finish
	select {
	case <-shiftDone:
	case <-time.After(200 * time.Millisecond):
	}

	seedMsgpack(t, sw, "new", map[string]any{"v": int8(1)})
	sw.CeaseVigil()

	select {
	case <-shiftDone:
	case <-time.After(10 * time.Second):
		t.Fatal("DestroyIfEmpty did not return after the writer released its vigil")
	}
	require.NoError(t, shiftErr)
	require.Equal(t, int32(1), closed.Load())

	var closed2 atomic.Int32
	reloaded, _ := openCloseTestSwamp(t, dataRoot, "never-emptied-racing-write", time.Hour, &closed2)
	defer reloaded.Close()
	require.Equal(t, 1, reloaded.CountTreasures(), "the acknowledged write was lost")
}
