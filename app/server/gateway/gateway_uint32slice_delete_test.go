package gateway

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hydraide/hydraide/app/core/filesystem"
	"github.com/hydraide/hydraide/app/core/settings"
	"github.com/hydraide/hydraide/app/core/zeus"
	"github.com/hydraide/hydraide/app/name"
	hydrapb "github.com/hydraide/hydraide/sdk/go/hydraidego/v3/hydraidepbgo"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestGateway_Uint32SliceDelete_SizeErrorKeepsTreasure covers the cleanup step
// of Uint32SliceDelete: it deletes a treasure whose slice became empty. It used
// to take the delete branch also when the size read failed, so a
// Uint32SliceDelete aimed at a key that holds other content (here a string)
// went on to delete that content. (On the old code this test hangs instead:
// the delete branch calls DeleteTreasure while the handler still holds the
// treasure guard, a separate deadlock.) A failed size read must be reported
// and must never reach the delete.
func TestGateway_Uint32SliceDelete_SizeErrorKeepsTreasure(t *testing.T) {
	rig := newStreamVigilRig(t, "u32-delete", "realm", "sw-1")
	rig.summonAndSeed(t, "k")
	ctx := context.Background()

	_, err := rig.gw.Uint32SliceDelete(ctx, &hydrapb.Uint32SliceDeleteRequest{
		IslandID:      rig.islandID,
		SwampName:     rig.swampName,
		KeySlicePairs: []*hydrapb.KeySlicePair{{Key: "k", Values: []uint32{1}}},
	})
	require.Error(t, err, "a size read error must be reported")
	require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)

	got, err := rig.gw.Get(ctx, &hydrapb.GetRequest{Swamps: []*hydrapb.GetSwamp{{
		IslandID: rig.islandID, SwampName: rig.swampName, Keys: []string{"k"},
	}}})
	require.NoError(t, err)
	require.Len(t, got.GetSwamps(), 1)
	require.Len(t, got.GetSwamps()[0].GetTreasures(), 1)
	tr := got.GetSwamps()[0].GetTreasures()[0]
	require.True(t, tr.GetIsExist(), "the string treasure must survive")
	require.Equal(t, "seed-k", tr.GetStringVal())
}

// runWithin runs fn in a goroutine and fails the test if it does not return
// within d. A deadlocked handler then fails the test instead of hanging the
// whole package run (the stuck goroutine is leaked on purpose).
func runWithin(t *testing.T, d time.Duration, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not return within %s (deadlock)", what, d)
	}
}

// getUint32Treasure reads one key through the gateway Get.
func getUint32Treasure(t *testing.T, rig *streamVigilRig, key string) *hydrapb.Treasure {
	t.Helper()
	got, err := rig.gw.Get(context.Background(), &hydrapb.GetRequest{Swamps: []*hydrapb.GetSwamp{{
		IslandID: rig.islandID, SwampName: rig.swampName, Keys: []string{key},
	}}})
	require.NoError(t, err)
	require.Len(t, got.GetSwamps(), 1)
	require.Len(t, got.GetSwamps()[0].GetTreasures(), 1)
	return got.GetSwamps()[0].GetTreasures()[0]
}

// TestGateway_Uint32SliceDelete_EmptiedSliceDeletesKey covers the delete
// branch of Uint32SliceDelete: when the slice becomes empty the treasure is
// deleted. The handler used to call swamp.DeleteTreasure while it still held
// the treasure guard, and DeleteTreasure waits for that same guard, so the
// call never returned (holding the safeops system lock and the swamp vigil).
func TestGateway_Uint32SliceDelete_EmptiedSliceDeletesKey(t *testing.T) {
	rig := newStreamVigilRig(t, "u32-delete-empty", "realm", "sw-1")
	ctx := context.Background()

	_, err := rig.gw.Uint32SlicePush(ctx, &hydrapb.AddToUint32SlicePushRequest{
		IslandID:      rig.islandID,
		SwampName:     rig.swampName,
		KeySlicePairs: []*hydrapb.KeySlicePair{{Key: "k", Values: []uint32{1, 2}}},
	})
	require.NoError(t, err)

	var delErr error
	runWithin(t, 5*time.Second, "Uint32SliceDelete emptying the slice", func() {
		_, delErr = rig.gw.Uint32SliceDelete(ctx, &hydrapb.Uint32SliceDeleteRequest{
			IslandID:      rig.islandID,
			SwampName:     rig.swampName,
			KeySlicePairs: []*hydrapb.KeySlicePair{{Key: "k", Values: []uint32{1, 2}}},
		})
	})
	require.NoError(t, delErr)

	// the key was the only one: the emptied swamp is destroyed with it
	exists, err := rig.gw.ZeusInterface.GetHydra().IsExistSwamp(rig.islandID, name.Load(rig.swampName))
	require.NoError(t, err)
	require.False(t, exists, "the emptied key must be deleted, and its emptied swamp with it")
}

// newUint32DeleteRig builds a gateway rig on its own temp root with the given
// write interval (V2 engine), so a test can run for both the immediate-write
// and the buffered-write paths.
func newUint32DeleteRig(t *testing.T, sanctuary string, writeIntervalSec int64) *streamVigilRig {
	t.Helper()
	t.Setenv("HYDRAIDE_ROOT_PATH", t.TempDir())
	settingsInterface := settings.New(3, 2000)
	require.NoError(t, settingsInterface.SetEngine(settings.EngineV2))
	settingsInterface.RegisterPattern(
		name.New().Sanctuary(sanctuary).Realm("*").Swamp("*"),
		false, 1,
		&settings.FileSystemSettings{WriteIntervalSec: writeIntervalSec, MaxFileSizeByte: 8192},
	)
	zeusInterface := zeus.New(settingsInterface, filesystem.New())
	zeusInterface.StartHydra()
	return &streamVigilRig{
		gw: Gateway{
			SettingsInterface:     settingsInterface,
			ZeusInterface:         zeusInterface,
			DefaultCloseAfterIdle: 1,
			DefaultWriteInterval:  writeIntervalSec,
			DefaultFileSize:       8192,
		},
		swampName: name.New().Sanctuary(sanctuary).Realm("realm").Swamp("sw-1").Get(),
		islandID:  1,
	}
}

// writeIntervalCases are the two write paths the emptying delete must handle.
var writeIntervalCases = []struct {
	label            string
	writeIntervalSec int64
}{
	{"zero-write-interval", 0},
	{"buffered-write-interval", 1},
}

// hydFilesUnder lists every .hyd swamp file below root.
func hydFilesUnder(t *testing.T, root string) []string {
	t.Helper()
	var found []string
	require.NoError(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ".hyd") {
			found = append(found, path)
		}
		return nil
	}))
	return found
}

// TestGateway_Uint32SliceDelete_EmptiedSwampIsDestroyed covers the cleanup
// after Uint32SliceDelete removes the last key of a swamp: the swamp must be
// destroyed, in memory and on disk, for both write intervals. The handler
// used to delete the key without ever destroying the swamp, so an empty
// swamp (and its file) stayed behind.
func TestGateway_Uint32SliceDelete_EmptiedSwampIsDestroyed(t *testing.T) {
	for _, tc := range writeIntervalCases {
		t.Run(tc.label, func(t *testing.T) {
			rig := newUint32DeleteRig(t, "u32-delete-destroy", tc.writeIntervalSec)
			ctx := context.Background()
			hydraInterface := rig.gw.ZeusInterface.GetHydra()
			swampName := name.Load(rig.swampName)

			_, err := rig.gw.Uint32SlicePush(ctx, &hydrapb.AddToUint32SlicePushRequest{
				IslandID:      rig.islandID,
				SwampName:     rig.swampName,
				KeySlicePairs: []*hydrapb.KeySlicePair{{Key: "k", Values: []uint32{1, 2}}},
			})
			require.NoError(t, err)

			// close the swamp so its file is on disk before the delete
			swampObj, err := hydraInterface.SummonSwamp(ctx, rig.islandID, swampName)
			require.NoError(t, err)
			swampObj.Close()
			require.NoError(t, swampObj.WaitForGracefulClose(ctx))
			root := os.Getenv("HYDRAIDE_ROOT_PATH")
			require.NotEmpty(t, hydFilesUnder(t, root), "precondition: the swamp file must exist")

			var delErr error
			runWithin(t, 5*time.Second, "Uint32SliceDelete emptying the swamp", func() {
				_, delErr = rig.gw.Uint32SliceDelete(ctx, &hydrapb.Uint32SliceDeleteRequest{
					IslandID:      rig.islandID,
					SwampName:     rig.swampName,
					KeySlicePairs: []*hydrapb.KeySlicePair{{Key: "k", Values: []uint32{1, 2}}},
				})
			})
			require.NoError(t, delErr)

			exists, err := hydraInterface.IsExistSwamp(rig.islandID, swampName)
			require.NoError(t, err)
			require.False(t, exists, "the emptied swamp must be destroyed")
			require.Empty(t, hydFilesUnder(t, root), "the emptied swamp's file must be removed")
		})
	}
}

// TestGateway_Uint32SliceDelete_RacingPushKeepsValue races a push against the
// delete that empties the slice. Whatever the order, the pushed value must
// survive: push first -> the delete leaves [2]; delete first -> the push
// re-creates the key with [2]. The delete runs under the guard it already
// holds, so no push can land between "slice is empty" and the delete.
//
// Every iteration uses a fresh swamp whose only key is the raced one, so a
// delete that wins empties the swamp and destroys it through DestroyIfEmpty
// while the push may still hold its vigil. A push that lands during that
// teardown must turn it into a normal close, never be deleted with the files:
// the value is read back from disk, by a fresh summon.
//
// With a zero write interval this race also lost an update on reload (the
// delete of 1, or the push of 2): Save releases the caller's guard before it
// writes, the handler's deferred release then ran a second time, and guard
// IDs restarted at 1 whenever the queue emptied, so that late release dropped
// the next holder's guard (the file writer's, which then skipped the
// treasure it had already taken from the write buffer). See
// guard.TestStaleReleaseKeepsNextHolder.
func TestGateway_Uint32SliceDelete_RacingPushKeepsValue(t *testing.T) {
	for _, tc := range writeIntervalCases {
		t.Run(tc.label, func(t *testing.T) {
			base := newUint32DeleteRig(t, "u32-delete-race", tc.writeIntervalSec)
			ctx := context.Background()

			for i := 0; i < 1000; i++ {
				rig := *base
				rig.swampName = name.New().Sanctuary("u32-delete-race").Realm("realm").Swamp(fmt.Sprintf("sw-%d", i)).Get()
				const key = "k"

				_, err := rig.gw.Uint32SlicePush(ctx, &hydrapb.AddToUint32SlicePushRequest{
					IslandID:      rig.islandID,
					SwampName:     rig.swampName,
					KeySlicePairs: []*hydrapb.KeySlicePair{{Key: key, Values: []uint32{1}}},
				})
				require.NoError(t, err)

				var delErr, pushErr error
				runWithin(t, 5*time.Second, "racing Uint32SliceDelete and Uint32SlicePush", func() {
					start := make(chan struct{})
					var wg sync.WaitGroup
					wg.Add(2)
					go func() {
						defer wg.Done()
						<-start
						_, delErr = rig.gw.Uint32SliceDelete(ctx, &hydrapb.Uint32SliceDeleteRequest{
							IslandID:      rig.islandID,
							SwampName:     rig.swampName,
							KeySlicePairs: []*hydrapb.KeySlicePair{{Key: key, Values: []uint32{1}}},
						})
					}()
					go func() {
						defer wg.Done()
						<-start
						_, pushErr = rig.gw.Uint32SlicePush(ctx, &hydrapb.AddToUint32SlicePushRequest{
							IslandID:      rig.islandID,
							SwampName:     rig.swampName,
							KeySlicePairs: []*hydrapb.KeySlicePair{{Key: key, Values: []uint32{2}}},
						})
					}()
					close(start)
					wg.Wait()
				})
				require.NoError(t, delErr, "iteration %d", i)
				require.NoError(t, pushErr, "iteration %d", i)

				// read the value back from disk, not from the instance that
				// took the push
				hydraInterface := rig.gw.ZeusInterface.GetHydra()
				swampObj, err := hydraInterface.SummonSwamp(ctx, rig.islandID, name.Load(rig.swampName))
				require.NoError(t, err)
				swampObj.Close()
				require.NoError(t, swampObj.WaitForGracefulClose(ctx))

				tr := getUint32Treasure(t, &rig, key)
				require.True(t, tr.GetIsExist(), "iteration %d: the pushed value was lost with the key", i)
				require.Equal(t, []uint32{2}, tr.GetUint32Slice(), "iteration %d", i)
			}
		})
	}
}

// TestGateway_Uint32SliceDelete_ZeroWriteIntervalDeleteSurvivesReload covers
// a swamp with a zero write interval, where Save writes at once and releases
// the treasure guard on the way. The emptying delete must therefore run
// before any Save: deleted after it, the delete ran without the guard, the
// delete marker was skipped, and the key came back on the next load.
func TestGateway_Uint32SliceDelete_ZeroWriteIntervalDeleteSurvivesReload(t *testing.T) {
	const sanctuary = "u32-delete-wi0"
	t.Setenv("HYDRAIDE_ROOT_PATH", t.TempDir())
	settingsInterface := settings.New(3, 2000)
	settingsInterface.RegisterPattern(
		name.New().Sanctuary(sanctuary).Realm("*").Swamp("*"),
		false, 0,
		&settings.FileSystemSettings{WriteIntervalSec: 0, MaxFileSizeByte: 8192},
	)
	zeusInterface := zeus.New(settingsInterface, filesystem.New())
	zeusInterface.StartHydra()
	rig := &streamVigilRig{
		gw: Gateway{
			SettingsInterface:     settingsInterface,
			ZeusInterface:         zeusInterface,
			DefaultCloseAfterIdle: 1,
			DefaultWriteInterval:  0,
			DefaultFileSize:       8192,
		},
		swampName: name.New().Sanctuary(sanctuary).Realm("realm").Swamp("sw-1").Get(),
		islandID:  1,
	}
	ctx := context.Background()

	_, err := rig.gw.Uint32SlicePush(ctx, &hydrapb.AddToUint32SlicePushRequest{
		IslandID:  rig.islandID,
		SwampName: rig.swampName,
		KeySlicePairs: []*hydrapb.KeySlicePair{
			{Key: "k", Values: []uint32{1}},
			{Key: "other", Values: []uint32{7}},
		},
	})
	require.NoError(t, err)

	var delErr error
	runWithin(t, 5*time.Second, "Uint32SliceDelete emptying the slice", func() {
		_, delErr = rig.gw.Uint32SliceDelete(ctx, &hydrapb.Uint32SliceDeleteRequest{
			IslandID:      rig.islandID,
			SwampName:     rig.swampName,
			KeySlicePairs: []*hydrapb.KeySlicePair{{Key: "k", Values: []uint32{1}}},
		})
	})
	require.NoError(t, delErr)
	require.False(t, getUint32Treasure(t, rig, "k").GetIsExist(), "the emptied key must be deleted")

	// close the swamp so the next summon loads it from disk
	hydraInterface := zeusInterface.GetHydra()
	swampObj, err := hydraInterface.SummonSwamp(ctx, rig.islandID, name.Load(rig.swampName))
	require.NoError(t, err)
	swampObj.Close()
	require.NoError(t, swampObj.WaitForGracefulClose(ctx))

	require.False(t, getUint32Treasure(t, rig, "k").GetIsExist(), "the deleted key came back after reload")
	other := getUint32Treasure(t, rig, "other")
	require.True(t, other.GetIsExist(), "the untouched key must survive the reload")
	require.Equal(t, []uint32{7}, other.GetUint32Slice())
}

// TestGateway_Uint32SliceIsValueExist_NonSliceKeyIsError covers a key that
// holds other content (here a string). The handler used to ignore the slice
// read error and answer IsExist=false, so "the key is not a uint32 slice" read
// as "the value is not in the slice". It must be reported as an error.
func TestGateway_Uint32SliceIsValueExist_NonSliceKeyIsError(t *testing.T) {
	rig := newStreamVigilRig(t, "u32-isexist-err", "realm", "sw-1")
	rig.summonAndSeed(t, "k")

	resp, err := rig.gw.Uint32SliceIsValueExist(context.Background(), &hydrapb.Uint32SliceIsValueExistRequest{
		IslandID: rig.islandID, SwampName: rig.swampName, Key: "k", Value: 1,
	})
	require.Error(t, err, "a non-slice key must not answer IsExist=false (resp: %v)", resp)
	require.Equal(t, codes.FailedPrecondition, status.Code(err), "%v", err)
}

// TestGateway_Uint32SliceIsValueExist_PresentAndAbsent guards the normal path:
// a value in the slice answers true, a value not in it answers false.
func TestGateway_Uint32SliceIsValueExist_PresentAndAbsent(t *testing.T) {
	rig := newStreamVigilRig(t, "u32-isexist-ok", "realm", "sw-1")
	ctx := context.Background()

	_, err := rig.gw.Uint32SlicePush(ctx, &hydrapb.AddToUint32SlicePushRequest{
		IslandID:      rig.islandID,
		SwampName:     rig.swampName,
		KeySlicePairs: []*hydrapb.KeySlicePair{{Key: "k", Values: []uint32{7, 9}}},
	})
	require.NoError(t, err)

	for _, tc := range []struct {
		value uint32
		want  bool
	}{{7, true}, {9, true}, {8, false}} {
		resp, err := rig.gw.Uint32SliceIsValueExist(ctx, &hydrapb.Uint32SliceIsValueExistRequest{
			IslandID: rig.islandID, SwampName: rig.swampName, Key: "k", Value: tc.value,
		})
		require.NoError(t, err, "value %d", tc.value)
		require.Equal(t, tc.want, resp.GetIsExist(), "value %d", tc.value)
	}
}

// TestGateway_Uint32SliceDelete_KeyDeletedWhileWaitingStaysDeleted covers a
// Uint32SliceDelete that looked the treasure up and then waited for its guard
// while another call deleted the key. The handler then held a detached
// treasure (content cleared by the delete): the size read failed, it saved
// the detached treasure, which re-created the key with no content, and it
// reported an error for a key that was simply gone. Deleting values from a
// key that no longer exists must be a no-op that leaves the key deleted.
//
// The test holds the treasure guard while the handler starts, so the handler
// blocks on the guard after its lookup, then deletes the key under that guard
// and releases it. If the handler has not reached its lookup by the time the
// key is deleted, it finds no key and the iteration passes without exercising
// the race; the repetitions make that irrelevant under normal load.
func TestGateway_Uint32SliceDelete_KeyDeletedWhileWaitingStaysDeleted(t *testing.T) {
	rig := newStreamVigilRig(t, "u32-delete-detached", "realm", "sw-1")
	ctx := context.Background()
	hydraInterface := rig.gw.ZeusInterface.GetHydra()

	for i := 0; i < 10; i++ {
		key := fmt.Sprintf("k-%d", i)

		_, err := rig.gw.Uint32SlicePush(ctx, &hydrapb.AddToUint32SlicePushRequest{
			IslandID:  rig.islandID,
			SwampName: rig.swampName,
			KeySlicePairs: []*hydrapb.KeySlicePair{
				{Key: key, Values: []uint32{1, 2, 3}},
				// keeps the swamp non-empty across iterations
				{Key: "keep", Values: []uint32{9}},
			},
		})
		require.NoError(t, err)

		swampObj, err := hydraInterface.SummonSwamp(ctx, rig.islandID, name.Load(rig.swampName))
		require.NoError(t, err)
		swampObj.BeginVigil()
		treasureObj, err := swampObj.GetTreasure(key)
		require.NoError(t, err)
		guardID := treasureObj.StartTreasureGuard(true)

		done := make(chan error, 1)
		go func() {
			_, delErr := rig.gw.Uint32SliceDelete(ctx, &hydrapb.Uint32SliceDeleteRequest{
				IslandID:      rig.islandID,
				SwampName:     rig.swampName,
				KeySlicePairs: []*hydrapb.KeySlicePair{{Key: key, Values: []uint32{1}}},
			})
			done <- delErr
		}()

		// let the handler look the treasure up and block on the guard
		time.Sleep(50 * time.Millisecond)
		require.NoError(t, swampObj.DeleteTreasureGuarded(treasureObj, guardID))
		treasureObj.ReleaseTreasureGuard(guardID)
		swampObj.CeaseVigil()

		select {
		case delErr := <-done:
			require.NoError(t, delErr, "iteration %d: values deleted from a gone key must not be an error", i)
		case <-time.After(5 * time.Second):
			t.Fatalf("iteration %d: Uint32SliceDelete did not return (deadlock)", i)
		}

		require.False(t, getUint32Treasure(t, rig, key).GetIsExist(), "iteration %d: the deleted key came back", i)
	}
}
