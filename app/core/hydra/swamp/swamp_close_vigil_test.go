package swamp

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// closingFlag reads the closing flag without IsClosing, which would bump the
// idle clock and keep the idle eviction away.
func closingFlag(sw Swamp) bool {
	return atomic.LoadInt32(&sw.(*swamp).closing) == 1
}

// waitUntilClosing polls the closing flag until it is set or d runs out.
func waitUntilClosing(sw Swamp, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for !closingFlag(sw) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(time.Millisecond)
	}
	return true
}

// requireReloadedKeys reloads the swamp from disk and checks its keys.
func requireReloadedKeys(t *testing.T, dataRoot, swampN string, keys ...string) {
	t.Helper()
	var closed atomic.Int32
	reloaded, _ := openCloseTestSwamp(t, dataRoot, swampN, time.Hour, &closed)
	defer reloaded.Close()
	for _, key := range keys {
		require.Truef(t, reloaded.TreasureExists(key), "key %q was acknowledged but is missing after reload", key)
	}
	require.Equal(t, len(keys), reloaded.CountTreasures())
}

// TestClose_KeepsWriteOfVigilHolder covers a writer that took its vigil
// before Close started (as summonSwampForWrite does: vigil first, then
// IsClosing false) and saves while the close runs. Close used to wait for the
// vigils only when a delete had emptied the swamp; any other swamp was
// flushed at once, the save landed in the closed instance and was lost,
// although the writer was told it succeeded. Every close must wait for the
// vigils before the flush.
func TestClose_KeepsWriteOfVigilHolder(t *testing.T) {
	dataRoot := filepath.Join(t.TempDir(), "data")
	var closed atomic.Int32
	sw, _ := openCloseTestSwamp(t, dataRoot, "close-vigil-holder", time.Hour, &closed)
	seedAndFlush(t, sw, "seed")

	// the writer's vigil, taken before the close
	sw.BeginVigil()
	require.False(t, sw.IsClosing())

	closeDone := make(chan struct{})
	go func() {
		defer close(closeDone)
		sw.Close()
	}()
	require.True(t, waitUntilClosing(sw, 5*time.Second), "Close did not start")

	// Give a close that does not wait time to finish its flush first. A close
	// that waits stays blocked on the vigil for the whole span.
	select {
	case <-closeDone:
	case <-time.After(300 * time.Millisecond):
	}

	seedMsgpack(t, sw, "late", map[string]any{"v": int8(2)})
	sw.CeaseVigil()

	select {
	case <-closeDone:
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not return after the vigil was released")
	}
	require.NoError(t, sw.WaitForGracefulClose(context.Background()))
	require.Equal(t, int32(1), closed.Load(), "one closed event")

	requireReloadedKeys(t, dataRoot, "close-vigil-holder", "seed", "late")
}

// TestCloseWithVigilDeadline_FlushesWhenVigilOutlivesDeadline covers the
// shutdown bound: a vigil that is never released must not block the close
// past the deadline. The close then flushes what was saved so far.
func TestCloseWithVigilDeadline_FlushesWhenVigilOutlivesDeadline(t *testing.T) {
	dataRoot := filepath.Join(t.TempDir(), "data")
	var closed atomic.Int32
	sw, _ := openCloseTestSwamp(t, dataRoot, "close-vigil-deadline", time.Hour, &closed)
	seedAndFlush(t, sw, "seed")

	// saved but not flushed yet (write interval 1 s), then the vigil is leaked
	sw.BeginVigil()
	seedMsgpack(t, sw, "buffered", map[string]any{"v": int8(2)})

	start := time.Now()
	done := make(chan struct{})
	go func() {
		defer close(done)
		sw.CloseWithVigilDeadline(time.Now().Add(200 * time.Millisecond))
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("CloseWithVigilDeadline did not return after its deadline")
	}
	require.GreaterOrEqual(t, time.Since(start), 150*time.Millisecond, "the close must wait for the vigil until the deadline")
	require.Equal(t, int32(1), closed.Load(), "one closed event")
	sw.CeaseVigil()

	requireReloadedKeys(t, dataRoot, "close-vigil-deadline", "seed", "buffered")
}

// TestCloseWithVigilDeadline_BoundsARunningClose covers a close that already
// waits for a vigil without a limit (here Close; the idle eviction and
// DestroyIfEmpty run the same wait) when GracefulStop arrives: its deadline
// must reach that wait, or the shutdown is not bounded.
func TestCloseWithVigilDeadline_BoundsARunningClose(t *testing.T) {
	dataRoot := filepath.Join(t.TempDir(), "data")
	var closed atomic.Int32
	sw, _ := openCloseTestSwamp(t, dataRoot, "close-vigil-running", time.Hour, &closed)
	seedAndFlush(t, sw, "seed")

	sw.BeginVigil() // never released before the close returns
	closeDone := make(chan struct{})
	go func() {
		defer close(closeDone)
		sw.Close()
	}()
	require.True(t, waitUntilClosing(sw, 5*time.Second), "Close did not start")

	// the second close finds the teardown owned and returns; its deadline
	// stays for the running one
	sw.CloseWithVigilDeadline(time.Now().Add(100 * time.Millisecond))
	select {
	case <-closeDone:
	case <-time.After(10 * time.Second):
		t.Fatal("the running close ignored the shutdown deadline")
	}
	sw.CeaseVigil()
	require.Equal(t, int32(1), closed.Load(), "one closed event")
	requireReloadedKeys(t, dataRoot, "close-vigil-running", "seed")
}

// TestIdleClose_ExtraReleaseDoesNotHideLiveWriter covers the vigil count
// going below zero. The auto-destroy paths released the caller's vigil inside
// the swamp and the caller released it once more, one release too many. The
// count then sat at -1, the next writer's BeginVigil only brought it back to
// 0, and HasActiveVigils told the idle eviction that nobody was there: the
// swamp was closed under the live writer, whose save then landed in the
// closed instance and was lost. The extra release is made directly here; the
// count must never go below zero.
func TestIdleClose_ExtraReleaseDoesNotHideLiveWriter(t *testing.T) {
	dataRoot := filepath.Join(t.TempDir(), "data")
	var closed atomic.Int32
	sw, _ := openCloseTestSwamp(t, dataRoot, "idle-extra-release", 10*time.Millisecond, &closed)
	seedAndFlush(t, sw, "seed")

	sw.CeaseVigil() // one release too many
	sw.BeginVigil() // the live writer

	// The idle eviction decides on a 1 s tick once the swamp has been idle
	// for closeAfterIdle + 1 s. The writer holds its vigil past that; if the
	// eviction cannot see it, it closes the swamp now.
	if waitUntilClosing(sw, 3500*time.Millisecond) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = sw.WaitForGracefulClose(ctx)
	}

	seedMsgpack(t, sw, "late", map[string]any{"v": int8(2)})
	sw.CeaseVigil()

	require.True(t, waitUntilClosing(sw, 15*time.Second), "the idle eviction must close the swamp once the writer is done")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	require.NoError(t, sw.WaitForGracefulClose(ctx))

	requireReloadedKeys(t, dataRoot, "idle-extra-release", "seed", "late")
}
