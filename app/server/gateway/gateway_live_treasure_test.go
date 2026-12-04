package gateway

import (
	"context"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/hydraide/hydraide/app/core/hydra"
	"github.com/hydraide/hydraide/app/core/hydra/swamp"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure/guard"
	"github.com/hydraide/hydraide/app/name"
	hydrapb "github.com/hydraide/hydraide/sdk/go/hydraidego/v3/hydraidepbgo"
	"github.com/stretchr/testify/require"
	"github.com/vmihailenco/msgpack/v5"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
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

// TestGateway_LiveTreasureKeepsChanging_IsNotAShutdown (6.26, 6.28): Set and
// Uint32SlicePush answered a key whose treasure kept being replaced with
// codes.Aborted, which the Go SDK reports as ErrorShuttingDown. A request that
// wrote nothing is answered with codes.ResourceExhausted, which the SDK
// client's retry policy retries; one that already saved another key gets
// codes.OutOfRange, which it does not retry (a replay would save those keys
// again), and the message says what was saved.
func TestGateway_LiveTreasureKeepsChanging_IsNotAShutdown(t *testing.T) {
	rig := newUint32DeleteRig(t, "live-keeps-changing", 0)
	ctx := context.Background()
	keepSwampAlive(t, rig)
	failGuardFor(t, "b")

	set := func(keys ...string) error {
		kvs := make([]*hydrapb.KeyValuePair, 0, len(keys))
		for _, k := range keys {
			v := "v" + k
			kvs = append(kvs, &hydrapb.KeyValuePair{Key: k, StringVal: &v})
		}
		_, err := rig.gw.Set(ctx, &hydrapb.SetRequest{Swamps: []*hydrapb.SwampRequest{{
			IslandID: rig.islandID, SwampName: rig.swampName, CreateIfNotExist: true, Overwrite: true, KeyValues: kvs,
		}}})
		return err
	}
	push := func(keys ...string) error {
		pairs := make([]*hydrapb.KeySlicePair, 0, len(keys))
		for _, k := range keys {
			pairs = append(pairs, &hydrapb.KeySlicePair{Key: k, Values: []uint32{1}})
		}
		_, err := rig.gw.Uint32SlicePush(ctx, &hydrapb.AddToUint32SlicePushRequest{IslandID: rig.islandID, SwampName: rig.swampName,
			KeySlicePairs: pairs})
		return err
	}

	// the failing key is the first one: nothing written, retryable
	err := set("b", "a")
	require.Equal(t, codes.ResourceExhausted, status.Code(err), "Set: %v", err)
	require.Contains(t, status.Convert(err).Message(), "nothing in this request was written")
	err = push("b")
	require.Equal(t, codes.ResourceExhausted, status.Code(err), "Uint32SlicePush: %v", err)

	// a key before the failing one was saved: not retryable
	err = set("a", "b")
	require.Equal(t, codes.OutOfRange, status.Code(err), "Set: %v", err)
	require.Contains(t, status.Convert(err).Message(), "before it in this request were saved")
	require.Equal(t, "va", getUint32Treasure(t, rig, "a").GetStringVal(), "the key before the failing one is saved")

	// a push goes on with the keys after the failing one: also not retryable
	err = push("b", "c")
	require.Equal(t, codes.OutOfRange, status.Code(err), "Uint32SlicePush: %v", err)
	require.Contains(t, status.Convert(err).Message(), "other keys of this request were pushed")
	require.Equal(t, []uint32{1}, getUint32Treasure(t, rig, "c").GetUint32Slice())
}

// sdkRetryableStatusCodes is the RetryableStatusCodes list of the Go SDK
// client's service config (sdk/go/hydraidego/client/client.go).
const sdkRetryableStatusCodes = `["UNAVAILABLE", "DEADLINE_EXCEEDED", "RESOURCE_EXHAUSTED", "INTERNAL", "UNKNOWN"]`

// dialGatewayWithSDKRetry serves the rig's gateway over an in-memory gRPC
// connection (with the given server options) and returns a client with the
// SDK's retry policy (shorter backoff), so a test sees what grpc-go replays.
func dialGatewayWithSDKRetry(t *testing.T, rig *streamVigilRig, opts ...grpc.ServerOption) hydrapb.HydraideServiceClient {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer(opts...)
	hydrapb.RegisterHydraideServiceServer(srv, rig.gw)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	serviceConfig := `{"methodConfig": [{
		"name": [{"service": "hydraidepbgo.HydraideService"}],
		"waitForReady": true,
		"retryPolicy": {"MaxAttempts": 100, "InitialBackoff": ".01s", "MaxBackoff": ".05s", "BackoffMultiplier": 1.5,
			"RetryableStatusCodes": ` + sdkRetryableStatusCodes + `}}]}`
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultServiceConfig(serviceConfig))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return hydrapb.NewHydraideServiceClient(conn)
}

// TestGateway_LiveTreasureKeepsChanging_NoReplayAfterAWrite (6.28): with
// codes.ResourceExhausted for every such failure, the SDK client replayed a
// request whose earlier keys were already saved, so they were saved again
// (CatalogCreateMany then reports its own keys as existing, a push puts back
// values a racing delete removed). Through a real gRPC client with the SDK's
// retry policy, the saved keys go through the guard and Save exactly once; a
// request that wrote nothing is still replayed.
func TestGateway_LiveTreasureKeepsChanging_NoReplayAfterAWrite(t *testing.T) {
	rig := newUint32DeleteRig(t, "live-keeps-changing-replay", 0)
	keepSwampAlive(t, rig)

	var mu sync.Mutex
	calls := map[string]int{}
	orig := guardLiveTreasure
	guardLiveTreasure = func(s swamp.TreasureCreator, k string) (treasure.Treasure, guard.ID, error) {
		mu.Lock()
		calls[k]++
		mu.Unlock()
		if k == "b" {
			return nil, 0, swamp.ErrLiveTreasureKeepsChanging
		}
		return orig(s, k)
	}
	t.Cleanup(func() { guardLiveTreasure = orig })
	count := func(k string) int {
		mu.Lock()
		defer mu.Unlock()
		return calls[k]
	}

	client := dialGatewayWithSDKRetry(t, rig)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	va, vb := "va", "vb"
	_, err := client.Set(ctx, &hydrapb.SetRequest{Swamps: []*hydrapb.SwampRequest{{
		IslandID: rig.islandID, SwampName: rig.swampName, CreateIfNotExist: true, Overwrite: true,
		KeyValues: []*hydrapb.KeyValuePair{{Key: "a", StringVal: &va}, {Key: "b", StringVal: &vb}},
	}}})
	require.Error(t, err)
	require.NotEqual(t, codes.ResourceExhausted, status.Code(err), "Set: %v", err)
	require.Equal(t, 1, count("a"), "Set: the saved key a was written by a replay")

	_, err = client.Uint32SlicePush(ctx, &hydrapb.AddToUint32SlicePushRequest{IslandID: rig.islandID, SwampName: rig.swampName,
		KeySlicePairs: []*hydrapb.KeySlicePair{{Key: "c", Values: []uint32{7}}, {Key: "b", Values: []uint32{8}}}})
	require.Error(t, err)
	require.Equal(t, 1, count("c"), "Uint32SlicePush: the pushed key c was pushed by a replay")

	// a request that wrote nothing is replayed by the client
	before := count("b")
	_, err = client.Uint32SlicePush(ctx, &hydrapb.AddToUint32SlicePushRequest{IslandID: rig.islandID, SwampName: rig.swampName,
		KeySlicePairs: []*hydrapb.KeySlicePair{{Key: "b", Values: []uint32{9}}}})
	require.Equal(t, codes.ResourceExhausted, status.Code(err), "Uint32SlicePush: %v", err)
	require.Greater(t, count("b")-before, 1, "the client retries a request that wrote nothing")
}

// failSummonFor makes summonForWrite fail for the swamp named failing the way
// summonSwampForWrite does for a swamp that kept closing (codes.Unavailable,
// in the SDK client's retry list), and counts the summons per swamp name.
func failSummonFor(t *testing.T, failing string) func(swampName string) int {
	t.Helper()
	var mu sync.Mutex
	calls := map[string]int{}
	orig := summonForWrite
	summonForWrite = func(ctx context.Context, h hydra.Hydra, islandID uint64, n name.Name) (swamp.Swamp, func(), error) {
		mu.Lock()
		calls[n.Get()]++
		mu.Unlock()
		if n.Get() == failing {
			return nil, nil, status.Error(codes.Unavailable, "swamp "+failing+" kept closing across 3 summon attempts, write not applied")
		}
		return orig(ctx, h, islandID, n)
	}
	t.Cleanup(func() { summonForWrite = orig })
	return func(swampName string) int {
		mu.Lock()
		defer mu.Unlock()
		return calls[swampName]
	}
}

// TestGateway_LaterSwampFailure_NoReplayAfterAWrite (6.32): Set answered a
// later swamp's failed summon with the summon's code (Unavailable; a shutdown
// is Unavailable too, an IsExistSwamp error Internal), which the SDK client
// retries, after an earlier swamp of the request had saved a key: grpc-go
// replayed the request and wrote that key again. The same held for a
// multi-swamp Delete. Through a real gRPC client with the SDK's retry policy:
// once a key was written the answer is codes.OutOfRange naming the failing
// swamp, its reason and what was applied, and the earlier swamp is summoned
// once; a request that wrote nothing is still replayed.
func TestGateway_LaterSwampFailure_NoReplayAfterAWrite(t *testing.T) {
	rig := newUint32DeleteRig(t, "later-swamp-fails", 0)
	swampA := rig.swampName
	swampB := name.New().Sanctuary("later-swamp-fails").Realm("realm").Swamp("sw-2").Get()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	set := func(c hydrapb.HydraideServiceClient, value string, swamps ...string) error {
		reqs := make([]*hydrapb.SwampRequest, 0, len(swamps))
		for _, s := range swamps {
			v := value
			reqs = append(reqs, &hydrapb.SwampRequest{IslandID: rig.islandID, SwampName: s, CreateIfNotExist: true, Overwrite: true,
				KeyValues: []*hydrapb.KeyValuePair{{Key: "a", StringVal: &v}}})
		}
		_, err := c.Set(ctx, &hydrapb.SetRequest{Swamps: reqs})
		return err
	}

	// both swamps exist (Delete only summons an existing swamp)
	_, err := rig.gw.Set(ctx, &hydrapb.SetRequest{Swamps: []*hydrapb.SwampRequest{
		{IslandID: rig.islandID, SwampName: swampB, CreateIfNotExist: true, Overwrite: true,
			KeyValues: []*hydrapb.KeyValuePair{{Key: "keep", StringVal: protoStr("keep")}}},
	}})
	require.NoError(t, err)

	summons := failSummonFor(t, swampB)
	client := dialGatewayWithSDKRetry(t, rig)

	t.Run("Set", func(t *testing.T) {
		before := summons(swampA)
		err := set(client, "v1", swampA, swampB)
		require.Equal(t, codes.OutOfRange, status.Code(err), "Set: %v", err)
		msg := status.Convert(err).Message()
		require.Contains(t, msg, swampB)
		require.Contains(t, msg, "kept closing")
		require.Contains(t, msg, "swamps before it in this request were saved")
		require.Equal(t, 1, summons(swampA)-before, "the saved swamp was written again by a replay")
		require.Equal(t, "v1", getUint32Treasure(t, rig, "a").GetStringVal())
	})

	t.Run("SetThatWroteNothingIsRetried", func(t *testing.T) {
		before := summons(swampB)
		err := set(client, "v2", swampB)
		require.Equal(t, codes.Unavailable, status.Code(err), "Set: %v", err)
		require.Greater(t, summons(swampB)-before, 1, "the client retries a request that wrote nothing")
	})

	t.Run("Delete", func(t *testing.T) {
		before := summons(swampA)
		_, err := client.Delete(ctx, &hydrapb.DeleteRequest{Swamps: []*hydrapb.DeleteRequest_SwampKeys{
			{IslandID: rig.islandID, SwampName: swampA, Keys: []string{"a"}},
			{IslandID: rig.islandID, SwampName: swampB, Keys: []string{"keep"}},
		}})
		require.Equal(t, codes.OutOfRange, status.Code(err), "Delete: %v", err)
		msg := status.Convert(err).Message()
		require.Contains(t, msg, swampB)
		require.Contains(t, msg, "were deleted")
		require.Equal(t, 1, summons(swampA)-before, "the deleted swamp was deleted again by a replay")
	})
}

// TestGateway_Uint32SlicePush_UnchangedPushIsRetried (6.32): a push whose
// values were all present changed nothing, so a later key's failure leaves the
// request retryable (ResourceExhausted), not OutOfRange.
func TestGateway_Uint32SlicePush_UnchangedPushIsRetried(t *testing.T) {
	rig := newUint32DeleteRig(t, "push-unchanged", 0)
	ctx := context.Background()
	keepSwampAlive(t, rig)
	push := func(keys ...string) error {
		pairs := make([]*hydrapb.KeySlicePair, 0, len(keys))
		for _, k := range keys {
			pairs = append(pairs, &hydrapb.KeySlicePair{Key: k, Values: []uint32{1}})
		}
		_, err := rig.gw.Uint32SlicePush(ctx, &hydrapb.AddToUint32SlicePushRequest{IslandID: rig.islandID, SwampName: rig.swampName,
			KeySlicePairs: pairs})
		return err
	}
	require.NoError(t, push("c"))
	// reload the swamp from disk: the change flags of a treasure stay set
	// after a save, so only a loaded treasure saves as unchanged
	hy := rig.gw.ZeusInterface.GetHydra()
	sw, err := hy.SummonSwamp(ctx, rig.islandID, name.Load(rig.swampName))
	require.NoError(t, err)
	sw.Close()
	require.NoError(t, sw.WaitForGracefulClose(ctx))

	failGuardFor(t, "b")
	err = push("c", "b")
	require.Equal(t, codes.ResourceExhausted, status.Code(err), "Uint32SlicePush: %v", err)
}
