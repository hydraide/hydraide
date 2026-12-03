package gateway

import (
	"context"
	"fmt"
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

	require.False(t, getUint32Treasure(t, rig, "k").GetIsExist(), "the emptied key must be deleted")
}

// TestGateway_Uint32SliceDelete_RacingPushKeepsValue races a push against the
// delete that empties the slice. Whatever the order, the pushed value must
// survive: push first -> the delete leaves [2]; delete first -> the push
// re-creates the key with [2]. The delete runs under the guard it already
// holds, so no push can land between "slice is empty" and the delete.
func TestGateway_Uint32SliceDelete_RacingPushKeepsValue(t *testing.T) {
	rig := newStreamVigilRig(t, "u32-delete-race", "realm", "sw-1")
	ctx := context.Background()

	for i := 0; i < 2000; i++ {
		key := fmt.Sprintf("k-%d", i)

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

		tr := getUint32Treasure(t, rig, key)
		require.True(t, tr.GetIsExist(), "iteration %d: the pushed value was lost with the key", i)
		require.Equal(t, []uint32{2}, tr.GetUint32Slice(), "iteration %d", i)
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
