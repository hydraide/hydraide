package gateway

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hydraide/hydraide/app/core/hydra/swamp"
	"github.com/hydraide/hydraide/app/name"
	hydrapb "github.com/hydraide/hydraide/sdk/go/hydraidego/v3/hydraidepbgo"
	"github.com/stretchr/testify/require"
)

// vigilUnderflowCounter is a slog handler that counts the vigil's "released
// more times than it was taken" errors and passes every record on.
type vigilUnderflowCounter struct {
	next  slog.Handler
	count *atomic.Int32
}

func (h vigilUnderflowCounter) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= slog.LevelError || h.next.Enabled(ctx, l)
}

func (h vigilUnderflowCounter) Handle(ctx context.Context, r slog.Record) error {
	if strings.Contains(r.Message, "vigil released more times than it was taken") {
		h.count.Add(1)
	}
	if h.next.Enabled(ctx, r.Level) {
		return h.next.Handle(ctx, r)
	}
	return nil
}

func (h vigilUnderflowCounter) WithAttrs(attrs []slog.Attr) slog.Handler {
	return vigilUnderflowCounter{next: h.next.WithAttrs(attrs), count: h.count}
}

func (h vigilUnderflowCounter) WithGroup(n string) slog.Handler {
	return vigilUnderflowCounter{next: h.next.WithGroup(n), count: h.count}
}

// countVigilUnderflows routes the default logger through a counter for the
// rest of the test.
func countVigilUnderflows(t *testing.T) *atomic.Int32 {
	t.Helper()
	var count atomic.Int32
	prev := slog.Default()
	// A fresh handler, not prev.Handler(): wrapping the default handler while
	// it is installed as the default deadlocks (it writes through the log
	// package, which SetDefault redirects back into slog).
	next := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})
	slog.SetDefault(slog.New(vigilUnderflowCounter{next: next, count: &count}))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &count
}

// requireVigilCountZero checks that the instance's vigil count is exactly 0
// through BeginVigil/HasActiveVigils only: no active vigil, and one BeginVigil
// makes one active (a count below zero would stay inactive).
func requireVigilCountZero(t *testing.T, sw swamp.Swamp, what string) {
	t.Helper()
	require.Falsef(t, sw.HasActiveVigils(), "%s: a vigil is still active", what)
	sw.BeginVigil()
	active := sw.HasActiveVigils()
	sw.CeaseVigil()
	require.Truef(t, active, "%s: the vigil count went below zero (released more times than taken)", what)
}

// TestGateway_EveryPathReleasesItsVigilOnce runs every RPC that can empty a
// swamp and checks that the handler's vigil is released exactly once: the
// count of the instance it ran on is back to exactly 0, and no release found
// the count at 0. The shift paths used to release the handler's vigil inside
// the swamp (before the auto-destroy) and again in the handler's defer, so
// the count ended at -1. The non-emptying shift is the control case.
func TestGateway_EveryPathReleasesItsVigilOnce(t *testing.T) {
	cases := []struct {
		label       string
		emptying    bool
		uint32Slice bool
		run         func(t *testing.T, rig *gatewayPatchTestRig, swampN string)
	}{
		{label: "Delete emptying", emptying: true, run: func(t *testing.T, rig *gatewayPatchTestRig, swampN string) {
			_, err := rig.gw.Delete(context.Background(), &hydrapb.DeleteRequest{Swamps: []*hydrapb.DeleteRequest_SwampKeys{{
				IslandID: rig.islandID, SwampName: swampN, Keys: []string{gatewayKey(0), gatewayKey(1)},
			}}})
			require.NoError(t, err)
		}},
		{label: "ShiftExpired emptying", emptying: true, run: func(t *testing.T, rig *gatewayPatchTestRig, swampN string) {
			resp, err := rig.gw.ShiftExpiredTreasures(context.Background(), &hydrapb.ShiftExpiredTreasuresRequest{
				IslandID: rig.islandID, SwampName: swampN, HowMany: 10,
			})
			require.NoError(t, err)
			require.Len(t, resp.GetTreasures(), 2)
		}},
		{label: "ShiftExpiredMany emptying", emptying: true, run: func(t *testing.T, rig *gatewayPatchTestRig, swampN string) {
			resp, err := rig.gw.ShiftExpiredTreasuresMany(context.Background(), &hydrapb.ShiftExpiredTreasuresManyRequest{
				Requests: []*hydrapb.ShiftExpiredTreasuresRequest{{IslandID: rig.islandID, SwampName: swampN, HowMany: 10}},
			})
			require.NoError(t, err)
			require.Len(t, resp.GetResponses(), 1)
			require.Len(t, resp.GetResponses()[0].GetTreasures(), 2)
		}},
		{label: "ShiftByKeys emptying", emptying: true, run: func(t *testing.T, rig *gatewayPatchTestRig, swampN string) {
			resp, err := rig.gw.ShiftByKeys(context.Background(), &hydrapb.ShiftByKeysRequest{
				IslandID: rig.islandID, SwampName: swampN, Keys: []string{gatewayKey(0), gatewayKey(1)},
			})
			require.NoError(t, err)
			require.Len(t, resp.GetTreasures(), 2)
		}},
		{label: "ShiftByKeys not emptying", emptying: false, run: func(t *testing.T, rig *gatewayPatchTestRig, swampN string) {
			resp, err := rig.gw.ShiftByKeys(context.Background(), &hydrapb.ShiftByKeysRequest{
				IslandID: rig.islandID, SwampName: swampN, Keys: []string{gatewayKey(0)},
			})
			require.NoError(t, err)
			require.Len(t, resp.GetTreasures(), 1)
		}},
		{label: "ShiftMatching with cap emptying", emptying: true, run: func(t *testing.T, rig *gatewayPatchTestRig, swampN string) {
			capFilter := &hydrapb.FilterGroup{
				Logic: hydrapb.FilterLogic_AND,
				Filters: []*hydrapb.TreasureFilter{{
					BytesFieldPath: protoStr("status"),
					Operator:       hydrapb.Relational_EQUAL,
					CompareValue:   &hydrapb.TreasureFilter_StringVal{StringVal: "claimed"},
				}},
			}
			resp, err := rig.gw.ShiftMatchingTreasures(context.Background(), &hydrapb.ShiftMatchingTreasuresRequest{
				IslandID: rig.islandID, SwampName: swampN,
				IndexType: hydrapb.IndexType_KEY, OrderType: hydrapb.OrderType_ASC, HowMany: 100,
				Cap: &hydrapb.Cap{Filter: capFilter, MaxMatching: 10},
			})
			require.NoError(t, err)
			require.Len(t, resp.GetTreasures(), 2)
		}},
		{label: "ShiftMatchingMany emptying", emptying: true, run: func(t *testing.T, rig *gatewayPatchTestRig, swampN string) {
			resp, err := rig.gw.ShiftMatchingTreasuresMany(context.Background(), &hydrapb.ShiftMatchingTreasuresManyRequest{
				Requests: []*hydrapb.ShiftMatchingTreasuresRequest{{
					IslandID: rig.islandID, SwampName: swampN,
					IndexType: hydrapb.IndexType_KEY, OrderType: hydrapb.OrderType_ASC, HowMany: 100,
				}},
			})
			require.NoError(t, err)
			require.Len(t, resp.GetResponses(), 1)
			require.Len(t, resp.GetResponses()[0].GetTreasures(), 2)
		}},
		{label: "Uint32SliceDelete emptying", emptying: true, uint32Slice: true, run: func(t *testing.T, rig *gatewayPatchTestRig, swampN string) {
			_, err := rig.gw.Uint32SliceDelete(context.Background(), &hydrapb.Uint32SliceDeleteRequest{
				IslandID: rig.islandID, SwampName: swampN,
				KeySlicePairs: []*hydrapb.KeySlicePair{
					{Key: gatewayKey(0), Values: []uint32{1, 2}},
					{Key: gatewayKey(1), Values: []uint32{3}},
				},
			})
			require.NoError(t, err)
		}},
	}

	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			rig := newGatewayPatchTestRig(t, "gw-vigil-count", "realm", "sw")
			swampN := rig.swampName
			ctx := context.Background()

			if tc.uint32Slice {
				_, err := rig.gw.Uint32SlicePush(ctx, &hydrapb.AddToUint32SlicePushRequest{
					IslandID: rig.islandID, SwampName: swampN,
					KeySlicePairs: []*hydrapb.KeySlicePair{
						{Key: gatewayKey(0), Values: []uint32{1, 2}},
						{Key: gatewayKey(1), Values: []uint32{3}},
					},
				})
				require.NoError(t, err)
			} else {
				seedTreasureWithBody(t, rig, swampN, gatewayKey(0), "pending", time.Hour)
				seedTreasureWithBody(t, rig, swampN, gatewayKey(1), "pending", time.Hour)
			}

			hydraInterface := rig.gw.ZeusInterface.GetHydra()
			instance, err := hydraInterface.SummonSwamp(ctx, rig.islandID, name.Load(swampN))
			require.NoError(t, err)
			requireVigilCountZero(t, instance, "before the RPC")

			underflows := countVigilUnderflows(t)
			runWithin(t, 10*time.Second, tc.label, func() { tc.run(t, rig, swampN) })

			requireVigilCountZero(t, instance, tc.label)
			require.Zerof(t, underflows.Load(), "%s released a vigil it did not hold", tc.label)

			exists, err := hydraInterface.IsExistSwamp(rig.islandID, name.Load(swampN))
			require.NoError(t, err)
			if tc.emptying {
				require.True(t, instance.IsClosing(), "the emptied instance must be torn down")
				require.False(t, exists, "the emptied swamp must be destroyed")
			} else {
				require.False(t, instance.IsClosing(), "a swamp with data left stays open")
				require.True(t, exists)
			}
		})
	}
}
