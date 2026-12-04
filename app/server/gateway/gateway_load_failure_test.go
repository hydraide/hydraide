package gateway

import (
	"bytes"
	"context"
	"os"
	"testing"

	"github.com/hydraide/hydraide/app/name"
	hydrapb "github.com/hydraide/hydraide/sdk/go/hydraidego/v3/hydraidepbgo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestGateway_LoadFailure_WriteAndDeleteNeverDeleteFile covers a swamp whose
// .hyd file exists but cannot be read (its only block fails its checksum).
// The swamp used to load empty: Get answered "not found", a Set landed in the
// empty swamp, and the Delete of that key emptied it and destroyed the file
// with all its data. Every call must now fail with codes.Internal and the
// file must stay unchanged, for both write intervals.
func TestGateway_LoadFailure_WriteAndDeleteNeverDeleteFile(t *testing.T) {
	for _, tc := range writeIntervalCases {
		t.Run(tc.label, func(t *testing.T) {
			rig := newUint32DeleteRig(t, "load-failure", tc.writeIntervalSec)
			ctx := context.Background()
			hydraInterface := rig.gw.ZeusInterface.GetHydra()
			swampName := name.Load(rig.swampName)
			root := os.Getenv("HYDRAIDE_ROOT_PATH")

			stored := "data that must survive"
			_, err := rig.gw.Set(ctx, &hydrapb.SetRequest{Swamps: []*hydrapb.SwampRequest{{
				IslandID:         rig.islandID,
				SwampName:        rig.swampName,
				KeyValues:        []*hydrapb.KeyValuePair{{Key: "stored", StringVal: &stored}},
				CreateIfNotExist: true,
				Overwrite:        true,
			}}})
			require.NoError(t, err)
			swampObj, err := hydraInterface.SummonSwamp(ctx, rig.islandID, swampName)
			require.NoError(t, err)
			swampObj.Close()
			require.NoError(t, swampObj.WaitForGracefulClose(ctx))

			files := hydFilesUnder(t, root)
			require.Len(t, files, 1, "precondition: one swamp file on disk")
			hydPath := files[0]
			data, err := os.ReadFile(hydPath)
			require.NoError(t, err)
			data[len(data)-1] ^= 0xFF // bit rot in the only block
			require.NoError(t, os.WriteFile(hydPath, data, 0o644))

			_, err = rig.gw.Get(ctx, &hydrapb.GetRequest{Swamps: []*hydrapb.GetSwamp{{
				IslandID: rig.islandID, SwampName: rig.swampName, Keys: []string{"stored"},
			}}})
			assert.Equal(t, codes.Internal, status.Code(err), "Get on an unreadable swamp: %v", err)

			value := "new"
			_, err = rig.gw.Set(ctx, &hydrapb.SetRequest{Swamps: []*hydrapb.SwampRequest{{
				IslandID:         rig.islandID,
				SwampName:        rig.swampName,
				KeyValues:        []*hydrapb.KeyValuePair{{Key: "new", StringVal: &value}},
				CreateIfNotExist: true,
				Overwrite:        true,
			}}})
			assert.Equal(t, codes.Internal, status.Code(err), "Set on an unreadable swamp: %v", err)

			_, err = rig.gw.Delete(ctx, &hydrapb.DeleteRequest{Swamps: []*hydrapb.DeleteRequest_SwampKeys{{
				IslandID: rig.islandID, SwampName: rig.swampName, Keys: []string{"new"},
			}}})
			assert.Equal(t, codes.Internal, status.Code(err), "Delete on an unreadable swamp: %v", err)

			after, err := os.ReadFile(hydPath)
			require.NoError(t, err, "the unreadable swamp file must not be deleted")
			require.True(t, bytes.Equal(data, after), "the unreadable swamp file must stay unchanged")
		})
	}
}
