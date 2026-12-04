package gateway

import (
	"context"
	"testing"

	"github.com/hydraide/hydraide/app/name"
	hydrapb "github.com/hydraide/hydraide/sdk/go/hydraidego/v3/hydraidepbgo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGateway_ZeroValueKeepsItsTypeAfterReload writes every content type at
// its zero value through the gateway, closes the swamp, loads it again and
// reads the key back. Treasures are gob-encoded on disk and gob omits zero
// values, so before v3.19.12 each of these keys came back as a void treasure:
// no typed value on Get, and an EQUAL-to-zero filter no longer matched.
func TestGateway_ZeroValueKeepsItsTypeAfterReload(t *testing.T) {
	i32 := func(v int32) *int32 { return &v }
	u32 := func(v uint32) *uint32 { return &v }
	i64 := int64(0)
	u64 := uint64(0)
	f32 := float32(0)
	f64 := float64(0)
	str := ""
	boolFalse := hydrapb.Boolean_FALSE

	cases := []struct {
		name string
		kv   *hydrapb.KeyValuePair
		// has reports whether the read-back treasure carries the typed zero
		has    func(tr *hydrapb.Treasure) bool
		filter *hydrapb.TreasureFilter // EQUAL to the zero value; nil if no value filter exists
	}{
		{"int8", &hydrapb.KeyValuePair{Int8Val: i32(0)}, func(tr *hydrapb.Treasure) bool { return tr.Int8Val != nil && *tr.Int8Val == 0 },
			&hydrapb.TreasureFilter{CompareValue: &hydrapb.TreasureFilter_Int8Val{Int8Val: 0}}},
		{"int16", &hydrapb.KeyValuePair{Int16Val: i32(0)}, func(tr *hydrapb.Treasure) bool { return tr.Int16Val != nil && *tr.Int16Val == 0 },
			&hydrapb.TreasureFilter{CompareValue: &hydrapb.TreasureFilter_Int16Val{Int16Val: 0}}},
		{"int32", &hydrapb.KeyValuePair{Int32Val: i32(0)}, func(tr *hydrapb.Treasure) bool { return tr.Int32Val != nil && *tr.Int32Val == 0 },
			&hydrapb.TreasureFilter{CompareValue: &hydrapb.TreasureFilter_Int32Val{Int32Val: 0}}},
		{"int64", &hydrapb.KeyValuePair{Int64Val: &i64}, func(tr *hydrapb.Treasure) bool { return tr.Int64Val != nil && *tr.Int64Val == 0 },
			&hydrapb.TreasureFilter{CompareValue: &hydrapb.TreasureFilter_Int64Val{Int64Val: 0}}},
		{"uint8", &hydrapb.KeyValuePair{Uint8Val: u32(0)}, func(tr *hydrapb.Treasure) bool { return tr.Uint8Val != nil && *tr.Uint8Val == 0 },
			&hydrapb.TreasureFilter{CompareValue: &hydrapb.TreasureFilter_Uint8Val{Uint8Val: 0}}},
		{"uint16", &hydrapb.KeyValuePair{Uint16Val: u32(0)}, func(tr *hydrapb.Treasure) bool { return tr.Uint16Val != nil && *tr.Uint16Val == 0 },
			&hydrapb.TreasureFilter{CompareValue: &hydrapb.TreasureFilter_Uint16Val{Uint16Val: 0}}},
		{"uint32", &hydrapb.KeyValuePair{Uint32Val: u32(0)}, func(tr *hydrapb.Treasure) bool { return tr.Uint32Val != nil && *tr.Uint32Val == 0 },
			&hydrapb.TreasureFilter{CompareValue: &hydrapb.TreasureFilter_Uint32Val{Uint32Val: 0}}},
		{"uint64", &hydrapb.KeyValuePair{Uint64Val: &u64}, func(tr *hydrapb.Treasure) bool { return tr.Uint64Val != nil && *tr.Uint64Val == 0 },
			&hydrapb.TreasureFilter{CompareValue: &hydrapb.TreasureFilter_Uint64Val{Uint64Val: 0}}},
		{"float32", &hydrapb.KeyValuePair{Float32Val: &f32}, func(tr *hydrapb.Treasure) bool { return tr.Float32Val != nil && *tr.Float32Val == 0 },
			&hydrapb.TreasureFilter{CompareValue: &hydrapb.TreasureFilter_Float32Val{Float32Val: 0}}},
		{"float64", &hydrapb.KeyValuePair{Float64Val: &f64}, func(tr *hydrapb.Treasure) bool { return tr.Float64Val != nil && *tr.Float64Val == 0 },
			&hydrapb.TreasureFilter{CompareValue: &hydrapb.TreasureFilter_Float64Val{Float64Val: 0}}},
		{"string", &hydrapb.KeyValuePair{StringVal: &str}, func(tr *hydrapb.Treasure) bool { return tr.StringVal != nil && *tr.StringVal == "" },
			&hydrapb.TreasureFilter{CompareValue: &hydrapb.TreasureFilter_StringVal{StringVal: ""}}},
		{"bool", &hydrapb.KeyValuePair{BoolVal: &boolFalse}, func(tr *hydrapb.Treasure) bool { return tr.BoolVal != nil && *tr.BoolVal == hydrapb.Boolean_FALSE },
			&hydrapb.TreasureFilter{CompareValue: &hydrapb.TreasureFilter_BoolVal{BoolVal: hydrapb.Boolean_FALSE}}},
		// In process the request keeps an empty, non-nil slice; over gRPC an
		// empty optional bytes field keeps its presence the same way.
		{"bytes", &hydrapb.KeyValuePair{BytesVal: []byte{}}, func(tr *hydrapb.Treasure) bool { return tr.BytesVal != nil && len(tr.BytesVal) == 0 },
			nil},
	}

	for _, wc := range writeIntervalCases {
		t.Run(wc.label, func(t *testing.T) {
			rig := newUint32DeleteRig(t, "zero-value-reload", wc.writeIntervalSec)
			ctx := context.Background()

			kvs := make([]*hydrapb.KeyValuePair, 0, len(cases))
			keys := make([]string, 0, len(cases))
			for _, tc := range cases {
				tc.kv.Key = tc.name
				kvs = append(kvs, tc.kv)
				keys = append(keys, tc.name)
			}
			_, err := rig.gw.Set(ctx, &hydrapb.SetRequest{Swamps: []*hydrapb.SwampRequest{{
				IslandID:         rig.islandID,
				SwampName:        rig.swampName,
				KeyValues:        kvs,
				CreateIfNotExist: true,
				Overwrite:        true,
			}}})
			require.NoError(t, err)
			// an empty uint32 slice: a push of no values creates the typed,
			// empty slice (the emptying delete removes the key instead)
			_, err = rig.gw.Uint32SlicePush(ctx, &hydrapb.AddToUint32SlicePushRequest{
				IslandID:      rig.islandID,
				SwampName:     rig.swampName,
				KeySlicePairs: []*hydrapb.KeySlicePair{{Key: "uint32slice", Values: []uint32{}}},
			})
			require.NoError(t, err)

			hy := rig.gw.ZeusInterface.GetHydra()
			swampName := name.Load(rig.swampName)
			sw, err := hy.SummonSwamp(ctx, rig.islandID, swampName)
			require.NoError(t, err)
			sw.Close()
			require.NoError(t, sw.WaitForGracefulClose(ctx))

			resp, err := rig.gw.Get(ctx, &hydrapb.GetRequest{Swamps: []*hydrapb.GetSwamp{{
				IslandID: rig.islandID, SwampName: rig.swampName, Keys: keys,
			}}})
			require.NoError(t, err)
			got := map[string]*hydrapb.Treasure{}
			for _, tr := range resp.GetSwamps()[0].GetTreasures() {
				got[tr.GetKey()] = tr
			}

			reloaded, err := hy.SummonSwamp(ctx, rig.islandID, swampName)
			require.NoError(t, err)
			for _, tc := range cases {
				tr := got[tc.name]
				require.NotNil(t, tr, "%s: key missing after reload", tc.name)
				assert.True(t, tr.GetIsExist(), "%s: key missing after reload", tc.name)
				assert.True(t, tc.has(tr), "%s: zero value lost its type after reload: %v", tc.name, tr)
				if tc.filter != nil {
					treasureObj, err := reloaded.GetTreasure(tc.name)
					require.NoError(t, err)
					tc.filter.Operator = hydrapb.Relational_EQUAL
					assert.True(t, evaluateNativeSingleFilter(treasureObj, tc.filter), "%s: EQUAL-to-zero filter must match after reload", tc.name)
				}
			}

			size, err := rig.gw.Uint32SliceSize(ctx, &hydrapb.Uint32SliceSizeRequest{
				IslandID: rig.islandID, SwampName: rig.swampName, Key: "uint32slice",
			})
			assert.NoError(t, err, "uint32slice: an empty slice must stay a slice after reload")
			assert.Zero(t, size.GetSize())
		})
	}
}
