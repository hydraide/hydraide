package gateway

import (
	"context"
	"testing"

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
