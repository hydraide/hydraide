package gateway

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/hydraide/hydraide/app/core/hydra/swamp"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure/guard"
	"github.com/hydraide/hydraide/app/name"
	hydrapb "github.com/hydraide/hydraide/sdk/go/hydraidego/v3/hydraidepbgo"
	"github.com/stretchr/testify/require"
	"github.com/vmihailenco/msgpack/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// raceDetachedTreasure makes a write wait for the guard of key's treasure
// while the key is deleted and re-created with a new object, the
// interleaving a racing emptying delete and a second writer produce.
//
// It holds the guard of the live treasure, starts waiting (which must block
// on that guard), deletes the key under the held guard, runs recreate (which
// re-creates the key with a new treasure and returns), releases the guard and
// returns waiting's error. If waiting has not reached its lookup by the time
// the key is deleted, it finds the new treasure and the round passes without
// exercising the race; the callers repeat the round for that reason.
func raceDetachedTreasure(t *testing.T, rig *streamVigilRig, key string, waiting func() error, recreate func() error) error {
	t.Helper()
	ctx := context.Background()
	swampObj, err := rig.gw.ZeusInterface.GetHydra().SummonSwamp(ctx, rig.islandID, name.Load(rig.swampName))
	require.NoError(t, err)
	swampObj.BeginVigil()
	defer swampObj.CeaseVigil()

	treasureObj, err := swampObj.GetTreasure(key)
	require.NoError(t, err)
	guardID := treasureObj.StartTreasureGuard(true)

	done := make(chan error, 1)
	go func() { done <- waiting() }()

	// let the write look the treasure up and block on its guard
	time.Sleep(50 * time.Millisecond)
	require.NoError(t, swampObj.DeleteTreasureGuarded(treasureObj, guardID))
	require.NoError(t, recreate())
	treasureObj.ReleaseTreasureGuard(guardID)

	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatalf("the waiting write did not return (deadlock)")
		return nil
	}
}

// liveTreasureRounds is how many times each race is repeated.
const liveTreasureRounds = 5

// keepSwampAlive stores a second key, so deleting the raced key never empties
// (and destroys) the swamp.
func keepSwampAlive(t *testing.T, rig *streamVigilRig) {
	t.Helper()
	v := "keep"
	_, err := rig.gw.Set(context.Background(), &hydrapb.SetRequest{Swamps: []*hydrapb.SwampRequest{{
		IslandID: rig.islandID, SwampName: rig.swampName, CreateIfNotExist: true, Overwrite: true,
		KeyValues: []*hydrapb.KeyValuePair{{Key: "keep", StringVal: &v}},
	}}})
	require.NoError(t, err)
}

// TestGateway_Uint32SlicePush_DetachedTreasureKeepsPush covers a push that
// waited for the guard of a treasure that an emptying Uint32SliceDelete
// removed meanwhile, while a second push re-created the key. The waiting push
// wrote into the detached object, whose Save found the key taken by the new
// object, so its value never reached the live slice (found by the stress
// test, TestGateway_Stress_PushRacingEmptyingSliceDelete).
func TestGateway_Uint32SlicePush_DetachedTreasureKeepsPush(t *testing.T) {
	for _, tc := range writeIntervalCases {
		t.Run(tc.label, func(t *testing.T) {
			rig := newUint32DeleteRig(t, "live-push", tc.writeIntervalSec)
			ctx := context.Background()
			keepSwampAlive(t, rig)
			push := func(key string, v uint32) error {
				_, err := rig.gw.Uint32SlicePush(ctx, &hydrapb.AddToUint32SlicePushRequest{IslandID: rig.islandID, SwampName: rig.swampName,
					KeySlicePairs: []*hydrapb.KeySlicePair{{Key: key, Values: []uint32{v}}}})
				return err
			}
			for i := 0; i < liveTreasureRounds; i++ {
				key := fmt.Sprintf("u-%d", i)
				require.NoError(t, push(key, 1))
				err := raceDetachedTreasure(t, rig, key, func() error { return push(key, 2) }, func() error { return push(key, 3) })
				require.NoError(t, err)
				require.ElementsMatch(t, []uint32{2, 3}, getUint32Treasure(t, rig, key).GetUint32Slice(), "round %d: an acknowledged push was lost", i)
			}
		})
	}
}

// TestGateway_Set_DetachedTreasureKeepsLastWrite is the same race for Set:
// the waiting Set returns last, so its value must be the one stored.
func TestGateway_Set_DetachedTreasureKeepsLastWrite(t *testing.T) {
	for _, tc := range writeIntervalCases {
		t.Run(tc.label, func(t *testing.T) {
			rig := newUint32DeleteRig(t, "live-set", tc.writeIntervalSec)
			ctx := context.Background()
			keepSwampAlive(t, rig)
			set := func(key, v string) error {
				_, err := rig.gw.Set(ctx, &hydrapb.SetRequest{Swamps: []*hydrapb.SwampRequest{{
					IslandID: rig.islandID, SwampName: rig.swampName, CreateIfNotExist: true, Overwrite: true,
					KeyValues: []*hydrapb.KeyValuePair{{Key: key, StringVal: &v}},
				}}})
				return err
			}
			for i := 0; i < liveTreasureRounds; i++ {
				key := fmt.Sprintf("s-%d", i)
				require.NoError(t, set(key, "seed"))
				err := raceDetachedTreasure(t, rig, key, func() error { return set(key, "waiting") }, func() error { return set(key, "recreate") })
				require.NoError(t, err)
				tr := getUint32Treasure(t, rig, key)
				require.True(t, tr.GetIsExist(), "round %d", i)
				require.Equal(t, "waiting", tr.GetStringVal(), "round %d: the last acknowledged Set was lost", i)
			}
		})
	}
}

// TestGateway_IncrementInt64_DetachedTreasureKeepsIncrement is the same race
// for an increment (the swamp's Increment* functions).
func TestGateway_IncrementInt64_DetachedTreasureKeepsIncrement(t *testing.T) {
	for _, tc := range writeIntervalCases {
		t.Run(tc.label, func(t *testing.T) {
			rig := newUint32DeleteRig(t, "live-incr", tc.writeIntervalSec)
			ctx := context.Background()
			keepSwampAlive(t, rig)
			incr := func(key string, by int64) error {
				_, err := rig.gw.IncrementInt64(ctx, &hydrapb.IncrementInt64Request{IslandID: rig.islandID, SwampName: rig.swampName, Key: key, IncrementBy: by})
				return err
			}
			for i := 0; i < liveTreasureRounds; i++ {
				key := fmt.Sprintf("c-%d", i)
				require.NoError(t, incr(key, 100))
				err := raceDetachedTreasure(t, rig, key, func() error { return incr(key, 1) }, func() error { return incr(key, 10) })
				require.NoError(t, err)
				require.Equal(t, int64(11), getUint32Treasure(t, rig, key).GetInt64Val(), "round %d: an acknowledged increment was lost", i)
			}
		})
	}
}

// TestGateway_PatchTreasures_DetachedTreasureIsPatched is the same race for a
// patch without create-if-not-exist: the key exists again when the waiting
// patch gets the guard, so it must be patched, not reported KEY_NOT_FOUND.
func TestGateway_PatchTreasures_DetachedTreasureIsPatched(t *testing.T) {
	for _, tc := range writeIntervalCases {
		t.Run(tc.label, func(t *testing.T) {
			rig := newUint32DeleteRig(t, "live-patch", tc.writeIntervalSec)
			ctx := context.Background()
			keepSwampAlive(t, rig)
			patch := func(key, field string, create bool) (*hydrapb.PatchResult, error) {
				resp, err := rig.gw.PatchTreasures(ctx, &hydrapb.PatchTreasuresRequest{
					IslandID: rig.islandID, SwampName: rig.swampName, CreateIfNotExist: create,
					Patches: []*hydrapb.TreasurePatch{{Key: key, Ops: []*hydrapb.PatchOp{
						{Op: hydrapb.PatchOp_SET, Path: field, Value: encMsgpack(t, 1)},
					}}},
				})
				if err != nil {
					return nil, err
				}
				require.Len(t, resp.GetResults(), 1)
				return resp.GetResults()[0], nil
			}
			for i := 0; i < liveTreasureRounds; i++ {
				key := fmt.Sprintf("p-%d", i)
				_, err := patch(key, "seed", true)
				require.NoError(t, err)
				var waitingResult *hydrapb.PatchResult
				err = raceDetachedTreasure(t, rig, key,
					func() error {
						res, err := patch(key, "waiting", false)
						waitingResult = res
						return err
					},
					func() error {
						res, err := patch(key, "recreate", true)
						if err == nil && res.GetStatus() != hydrapb.PatchResult_CREATED {
							return fmt.Errorf("re-create patch: status %v", res.GetStatus())
						}
						return err
					})
				require.NoError(t, err)
				require.Equal(t, hydrapb.PatchResult_PATCHED, waitingResult.GetStatus(), "round %d: the waiting patch missed the re-created key", i)
				// the stored body: a 2-byte msgpack magic prefix, then the msgpack map
				raw := getUint32Treasure(t, rig, key).GetBytesVal()
				require.Greater(t, len(raw), 2, "round %d: no stored body", i)
				var body map[string]any
				require.NoError(t, msgpack.Unmarshal(raw[2:], &body))
				require.Contains(t, body, "recreate", "round %d", i)
				require.Contains(t, body, "waiting", "round %d", i)
				require.NotContains(t, body, "seed", "round %d: patched the deleted content", i)
			}
		})
	}
}

// failGuardFor makes guardLiveTreasure fail for key, as it does when the
// key's treasure is replaced on every attempt.
func failGuardFor(t *testing.T, key string) {
	t.Helper()
	orig := guardLiveTreasure
	guardLiveTreasure = func(s swamp.TreasureCreator, k string) (treasure.Treasure, guard.ID, error) {
		if k == key {
			return nil, 0, swamp.ErrLiveTreasureKeepsChanging
		}
		return orig(s, k)
	}
	t.Cleanup(func() { guardLiveTreasure = orig })
}

// TestGateway_LiveTreasureKeepsChanging_IsNotAShutdown (6.26): Set and
// Uint32SlicePush answered a key whose treasure kept being replaced with
// codes.Aborted, which the Go SDK reports as ErrorShuttingDown. The answer is
// codes.ResourceExhausted, which the SDK client's retry policy retries, and
// the message says what the request already wrote.
func TestGateway_LiveTreasureKeepsChanging_IsNotAShutdown(t *testing.T) {
	rig := newUint32DeleteRig(t, "live-keeps-changing", 0)
	ctx := context.Background()
	keepSwampAlive(t, rig)
	failGuardFor(t, "b")

	va, vb := "va", "vb"
	_, err := rig.gw.Set(ctx, &hydrapb.SetRequest{Swamps: []*hydrapb.SwampRequest{{
		IslandID: rig.islandID, SwampName: rig.swampName, CreateIfNotExist: true, Overwrite: true,
		KeyValues: []*hydrapb.KeyValuePair{{Key: "a", StringVal: &va}, {Key: "b", StringVal: &vb}},
	}}})
	require.Error(t, err)
	require.Equal(t, codes.ResourceExhausted, status.Code(err), "Set: %v", err)
	require.Contains(t, status.Convert(err).Message(), "before it in this request were saved")
	require.Equal(t, "va", getUint32Treasure(t, rig, "a").GetStringVal(), "the key before the failing one is saved")

	_, err = rig.gw.Uint32SlicePush(ctx, &hydrapb.AddToUint32SlicePushRequest{IslandID: rig.islandID, SwampName: rig.swampName,
		KeySlicePairs: []*hydrapb.KeySlicePair{{Key: "b", Values: []uint32{1}}}})
	require.Error(t, err)
	require.Equal(t, codes.ResourceExhausted, status.Code(err), "Uint32SlicePush: %v", err)
}
