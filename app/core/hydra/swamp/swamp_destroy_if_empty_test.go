package swamp

import (
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hydraide/hydraide/app/core/hydra/swamp/chronicler"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/metadata"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure"
	"github.com/hydraide/hydraide/app/name"
	"github.com/stretchr/testify/require"
)

// newTeardownTestSwamp builds a V2 swamp on its own temp root and counts its
// closed events. It takes no vigil: each test takes the vigils it needs.
// Returns the swamp and the path of its .hyd file.
func newTeardownTestSwamp(t *testing.T, swampN string, closedEvents *atomic.Int32) (Swamp, string) {
	t.Helper()
	dataRoot := filepath.Join(t.TempDir(), "hydraide-data")
	require.NoError(t, os.MkdirAll(dataRoot, 0o755))
	swampName := name.New().Sanctuary("destroy-if-empty").Realm("r").Swamp(swampN)
	hashPath := swampName.GetFullHashPath(dataRoot, dataLossIslandID, dataLossMaxDepth, dataLossMaxFolders)
	chron := chronicler.NewV2WithName(hashPath, dataLossMaxDepth, swampName.Get())
	chron.CreateDirectoryIfNotExists()
	meta := metadata.NewNoop()
	meta.SetSwampName(swampName)
	fss := &FilesystemSettings{ChroniclerInterface: chron, WriteInterval: time.Second}
	sw := New(swampName, time.Hour, fss, func(*Event) {}, func(*Info) {},
		func(name.Name) { closedEvents.Add(1) }, meta)
	return sw, hashPath + ".hyd"
}

// waitForClosing spins until the swamp reports closing.
func waitForClosing(t *testing.T, sw Swamp) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !sw.IsClosing() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for the swamp to start closing")
		}
		runtime.Gosched()
	}
}

// TestShiftMatchingCap_EmptiedSwampWithCapWaiterDoesNotDeadlock covers two
// Cap-bearing ShiftMatching callers on one swamp. Both took their vigil
// before the swamp started closing; the first holds capMu, shifts the last
// treasure and auto-destroys the emptied swamp, which waits for every vigil.
// The second waits for capMu with its vigil held. capMu used to stay locked
// (deferred) until the auto-destroy returned, so neither could move on.
func TestShiftMatchingCap_EmptiedSwampWithCapWaiterDoesNotDeadlock(t *testing.T) {
	var closed atomic.Int32
	sw, _ := newTeardownTestSwamp(t, "cap-waiter", &closed)

	sw.BeginVigil()
	seedMsgpack(t, sw, "only", map[string]any{"v": int8(1)})
	sw.CeaseVigil()

	// the second caller's vigil, taken before the first caller starts
	sw.BeginVigil()

	matchAll := func(treasure.Treasure) bool { return true }
	capNone := func(treasure.Treasure) bool { return false }
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		sw.BeginVigil()
		shifted, _, err := sw.CloneAndDeleteMatchingTreasures(BeaconTypeKey, IndexOrderAsc, 10, matchAll, capNone, 100)
		if err != nil || len(shifted) != 1 {
			t.Errorf("shift: err=%v shifted=%d, want 1 shifted", err, len(shifted))
		}
		// releases its own vigil, then destroys the emptied swamp
		sw.CeaseVigil()
		sw.DestroyIfEmpty()
	}()

	// the auto-destroy now waits for the second caller's vigil
	waitForClosing(t, sw)

	// the second caller enters the Cap-bearing flow and needs capMu
	secondDone := make(chan struct{})
	go func() {
		defer close(secondDone)
		sw.LockCapMu()
		sw.UnlockCapMu()
		sw.CeaseVigil()
	}()

	for what, ch := range map[string]chan struct{}{"the first shift": firstDone, "the second caller": secondDone} {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s did not finish: the auto-destroy and the capMu waiter deadlocked", what)
		}
	}
	require.Equal(t, int32(1), closed.Load(), "the emptied swamp sends one closed event")
}

// TestDestroy_StaleInstanceClosedByDestroyIfEmptyIsNotTornDownAgain covers an
// explicit Destroy on an instance that DestroyIfEmpty already closed with a
// flush, because a write landed while it waited for the vigils. The gateway
// summons the instance first and calls Destroy afterwards, so it can hold
// such a stale instance. Destroy used to run a second teardown on it: a
// second closed event, which can drop the next instance from hydra's map, and
// a delete of the files the next instance loads from. It must leave the
// files alone and report that it destroyed nothing.
func TestDestroy_StaleInstanceClosedByDestroyIfEmptyIsNotTornDownAgain(t *testing.T) {
	var closed atomic.Int32
	sw, hydFile := newTeardownTestSwamp(t, "stale-destroy", &closed)

	sw.BeginVigil()
	seedMsgpack(t, sw, "old", map[string]any{"v": int8(1)})
	sw.CeaseVigil()

	// the writer holds its vigil before the delete empties the swamp
	sw.BeginVigil()

	deleteDone := make(chan error, 1)
	go func() {
		sw.BeginVigil()
		err := sw.DeleteTreasure("old", false)
		// releases its own vigil, then destroys the emptied swamp
		sw.CeaseVigil()
		sw.DestroyIfEmpty()
		deleteDone <- err
	}()
	waitForClosing(t, sw)

	// the write lands while the auto-destroy waits for the vigil
	seedMsgpack(t, sw, "new", map[string]any{"v": int8(2)})
	sw.CeaseVigil()

	select {
	case err := <-deleteDone:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("DeleteTreasure did not return after the writer released its vigil")
	}
	require.Equal(t, int32(1), closed.Load(), "the close sends one closed event")
	_, err := os.Stat(hydFile)
	require.NoError(t, err, "the close keeps the swamp file")

	// an explicit Destroy that summoned this instance before the teardown
	destroyed := sw.Destroy()

	require.Equal(t, int32(1), closed.Load(), "a stale Destroy sent a second closed event")
	_, err = os.Stat(hydFile)
	require.NoError(t, err, "a stale Destroy deleted the files the next instance loads")
	require.False(t, destroyed, "Destroy must report that it destroyed nothing")
}
