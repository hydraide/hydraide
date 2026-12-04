package gateway

import (
	"context"
	"testing"

	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure"
	"github.com/hydraide/hydraide/app/name"
	hydrapb "github.com/hydraide/hydraide/sdk/go/hydraidego/v3/hydraidepbgo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// hasTypedValue reports whether a read-back treasure carries any typed value.
func hasTypedValue(tr *hydrapb.Treasure) bool {
	return tr.Int8Val != nil || tr.Int16Val != nil || tr.Int32Val != nil || tr.Int64Val != nil ||
		tr.Uint8Val != nil || tr.Uint16Val != nil || tr.Uint32Val != nil || tr.Uint64Val != nil ||
		tr.Float32Val != nil || tr.Float64Val != nil || tr.StringVal != nil || tr.BoolVal != nil ||
		tr.BytesVal != nil
}

// TestGateway_VoidWriteClearsTheHeldValue: a Set whose value is void (the SDK
// sends VoidVal=true alone for an empty `omitempty` value field) over a key
// that holds a value must leave the key void, in memory and after a reload.
// SetContentVoid used to only mark the content changed, so the old value
// stayed and was written back to disk. The SDK's other form for an empty
// value without omitempty (VoidVal=true plus the typed zero, e.g.
// StringVal=&"") keeps the typed zero: the gateway checks the typed fields
// first (6.16 keeps that zero across a reload).
func TestGateway_VoidWriteClearsTheHeldValue(t *testing.T) {
	i32 := func(v int32) *int32 { return &v }
	i64 := int64(42)
	u64 := uint64(42)
	f64 := 4.25
	str := "held"
	empty := ""
	boolTrue := hydrapb.Boolean_TRUE
	void := true

	held := map[string]*hydrapb.KeyValuePair{
		"int8":    {Int8Val: i32(7)},
		"int64":   {Int64Val: &i64},
		"uint64":  {Uint64Val: &u64},
		"float64": {Float64Val: &f64},
		"string":  {StringVal: &str},
		"bool":    {BoolVal: &boolTrue},
		"bytes":   {BytesVal: []byte("held")},
		// the SDK's non-omitempty form of an empty string value
		"string-typed-zero": {StringVal: &str},
	}

	for _, wc := range writeIntervalCases {
		t.Run(wc.label, func(t *testing.T) {
			rig := newUint32DeleteRig(t, "void-write", wc.writeIntervalSec)
			ctx := context.Background()

			set := func(kvs []*hydrapb.KeyValuePair) {
				t.Helper()
				_, err := rig.gw.Set(ctx, &hydrapb.SetRequest{Swamps: []*hydrapb.SwampRequest{{
					IslandID:         rig.islandID,
					SwampName:        rig.swampName,
					KeyValues:        kvs,
					CreateIfNotExist: true,
					Overwrite:        true,
				}}})
				require.NoError(t, err)
			}

			keys := make([]string, 0, len(held))
			first := make([]*hydrapb.KeyValuePair, 0, len(held))
			second := make([]*hydrapb.KeyValuePair, 0, len(held))
			for k, kv := range held {
				kv.Key = k
				keys = append(keys, k)
				first = append(first, kv)
				if k == "string-typed-zero" {
					second = append(second, &hydrapb.KeyValuePair{Key: k, VoidVal: &void, StringVal: &empty})
					continue
				}
				second = append(second, &hydrapb.KeyValuePair{Key: k, VoidVal: &void})
			}
			set(first)
			set(second)

			hy := rig.gw.ZeusInterface.GetHydra()
			swampName := name.Load(rig.swampName)

			check := func(step string) {
				t.Helper()
				resp, err := rig.gw.Get(ctx, &hydrapb.GetRequest{Swamps: []*hydrapb.GetSwamp{{
					IslandID: rig.islandID, SwampName: rig.swampName, Keys: keys,
				}}})
				require.NoError(t, err)
				got := map[string]*hydrapb.Treasure{}
				for _, tr := range resp.GetSwamps()[0].GetTreasures() {
					got[tr.GetKey()] = tr
				}
				sw, err := hy.SummonSwamp(ctx, rig.islandID, swampName)
				require.NoError(t, err)
				for _, k := range keys {
					tr := got[k]
					require.NotNil(t, tr, "%s %s: key missing", step, k)
					assert.True(t, tr.GetIsExist(), "%s %s: key missing", step, k)
					treasureObj, err := sw.GetTreasure(k)
					require.NoError(t, err)
					if k == "string-typed-zero" {
						assert.True(t, tr.StringVal != nil && *tr.StringVal == "", "%s %s: want the typed empty string, got %v", step, k, tr)
						assert.Equal(t, treasure.ContentTypeString, treasureObj.GetContentType(), "%s %s", step, k)
						continue
					}
					assert.False(t, hasTypedValue(tr), "%s %s: a void write kept the old value: %v", step, k, tr)
					assert.Equal(t, treasure.ContentTypeVoid, treasureObj.GetContentType(), "%s %s", step, k)
				}
			}

			check("in memory")

			sw, err := hy.SummonSwamp(ctx, rig.islandID, swampName)
			require.NoError(t, err)
			sw.Close()
			require.NoError(t, sw.WaitForGracefulClose(ctx))

			check("after reload")
		})
	}
}
