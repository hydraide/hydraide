package gateway

import (
	"context"
	"testing"
	"time"

	"github.com/hydraide/hydraide/app/name"
	hydrapb "github.com/hydraide/hydraide/sdk/go/hydraidego/v3/hydraidepbgo"
	"github.com/stretchr/testify/require"
)

// TestGateway_Delete_KeyReportedDeletedIsGoneAfterRacingWrite covers a Delete
// with several keys where the first key empties the swamp. DeleteTreasure
// used to destroy the swamp right then, mid-loop. A racing write that holds a
// vigil turns that destroy into a close, and the later keys of the request
// were then deleted only in the closed in-memory instance: reported DELETED
// while still on disk. Every key reported DELETED must be gone after reload.
//
// The racing write is made deterministic: the test holds a vigil on the swamp
// before the Delete starts, so the destroy has to wait for it, and writes "b"
// only once the swamp is closing.
func TestGateway_Delete_KeyReportedDeletedIsGoneAfterRacingWrite(t *testing.T) {
	rig := newUint32DeleteRig(t, "delete-multikey", 1)
	ctx := context.Background()
	hydraInterface := rig.gw.ZeusInterface.GetHydra()
	swampName := name.Load(rig.swampName)

	// seed "a" and close the swamp, so it exists on disk
	rig.summonAndSeed(t, "a")
	swampObj, err := hydraInterface.SummonSwamp(ctx, rig.islandID, swampName)
	require.NoError(t, err)
	swampObj.Close()
	require.NoError(t, swampObj.WaitForGracefulClose(ctx))

	// the racing writer's vigil, taken before the Delete starts
	swampObj, err = hydraInterface.SummonSwamp(ctx, rig.islandID, swampName)
	require.NoError(t, err)
	swampObj.BeginVigil()

	var resp *hydrapb.DeleteResponse
	var delErr error
	deleteDone := make(chan struct{})
	go func() {
		defer close(deleteDone)
		resp, delErr = rig.gw.Delete(ctx, &hydrapb.DeleteRequest{Swamps: []*hydrapb.DeleteRequest_SwampKeys{{
			IslandID: rig.islandID, SwampName: rig.swampName, Keys: []string{"a", "b"},
		}}})
	}()

	// write "b" once the emptied swamp is being torn down (or after the
	// Delete returned, if it never tears it down while the vigil is held)
	runWithin(t, 5*time.Second, "waiting for the emptied swamp to close", func() {
		for {
			select {
			case <-deleteDone:
				return
			default:
			}
			if swampObj.IsClosing() {
				return
			}
			time.Sleep(time.Millisecond)
		}
	})
	tr := swampObj.CreateTreasure("b")
	gid := tr.StartTreasureGuard(true)
	tr.SetContentString(gid, "racing-b")
	tr.Save(gid)
	tr.ReleaseTreasureGuard(gid)
	swampObj.CeaseVigil()

	runWithin(t, 5*time.Second, "Delete", func() { <-deleteDone })
	require.NoError(t, delErr)
	require.Len(t, resp.GetResponses(), 1)
	statuses := map[string]hydrapb.Status_Code{}
	for _, ks := range resp.GetResponses()[0].GetKeyStatuses() {
		statuses[ks.GetKey()] = ks.GetStatus()
	}
	require.Equal(t, hydrapb.Status_DELETED, statuses["a"])

	// read back from disk: wait for the old instance to finish its teardown
	require.NoError(t, swampObj.WaitForGracefulClose(ctx))
	exists, err := hydraInterface.IsExistSwamp(rig.islandID, swampName)
	require.NoError(t, err)
	require.True(t, exists, "the racing write keeps the swamp")

	require.False(t, getUint32Treasure(t, rig, "a").GetIsExist(), "a was reported deleted")
	b := getUint32Treasure(t, rig, "b")
	if statuses["b"] == hydrapb.Status_DELETED {
		require.False(t, b.GetIsExist(), "b was reported DELETED but is still on disk")
	} else {
		require.True(t, b.GetIsExist(), "the racing write of b must survive")
		require.Equal(t, "racing-b", b.GetStringVal())
	}
}
