package swamp

import (
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/hydraide/hydraide/app/core/hydra/swamp/chronicler"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/metadata"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure/guard"
	"github.com/hydraide/hydraide/app/name"
)

// newBeaconOrderTestSwamp opens a persisted swamp under t.TempDir() with a long
// write interval and idle timeout, so only the beacon logic is exercised.
func newBeaconOrderTestSwamp(t testing.TB, swampID string) Swamp {
	t.Helper()
	swampName := name.New().Sanctuary("beacon-order").Realm("value").Swamp(swampID)
	hashPath := swampName.GetFullHashPath(t.TempDir(), dataLossIslandID, dataLossMaxDepth, dataLossMaxFolders)
	chron := chronicler.NewV2WithName(hashPath, dataLossMaxDepth, swampName.Get())
	chron.CreateDirectoryIfNotExists()
	meta := metadata.NewNoop()
	meta.SetSwampName(swampName)
	fss := &FilesystemSettings{ChroniclerInterface: chron, WriteInterval: time.Hour}
	sw := New(swampName, time.Hour, fss, func(*Event) {}, func(*Info) {}, func(name.Name) {}, meta)
	sw.BeginVigil()
	t.Cleanup(func() {
		sw.CeaseVigil()
		sw.Close()
	})
	return sw
}

// valueTypeCase sets an int test value as the content type under test. The
// mapping keeps the int order (signed types go negative, strings are padded).
type valueTypeCase struct {
	name string
	bc   BeaconType
	set  func(tr treasure.Treasure, g guard.ID, v int)
}

func valueTypeCases() []valueTypeCase {
	return []valueTypeCase{
		{"uint8", BeaconTypeValueUint8, func(tr treasure.Treasure, g guard.ID, v int) { tr.SetContentUint8(g, uint8(v)) }},
		{"uint16", BeaconTypeValueUint16, func(tr treasure.Treasure, g guard.ID, v int) { tr.SetContentUint16(g, uint16(v*1000)) }},
		{"uint32", BeaconTypeValueUint32, func(tr treasure.Treasure, g guard.ID, v int) { tr.SetContentUint32(g, uint32(v)*100000) }},
		{"uint64", BeaconTypeValueUint64, func(tr treasure.Treasure, g guard.ID, v int) { tr.SetContentUint64(g, uint64(v)<<40) }},
		{"int8", BeaconTypeValueInt8, func(tr treasure.Treasure, g guard.ID, v int) { tr.SetContentInt8(g, int8(v-30)) }},
		{"int16", BeaconTypeValueInt16, func(tr treasure.Treasure, g guard.ID, v int) { tr.SetContentInt16(g, int16((v-30)*500)) }},
		{"int32", BeaconTypeValueInt32, func(tr treasure.Treasure, g guard.ID, v int) { tr.SetContentInt32(g, int32(v-30)*100000) }},
		{"int64", BeaconTypeValueInt64, func(tr treasure.Treasure, g guard.ID, v int) { tr.SetContentInt64(g, int64(v-30)<<40) }},
		{"float32", BeaconTypeValueFloat32, func(tr treasure.Treasure, g guard.ID, v int) { tr.SetContentFloat32(g, float32(v-30)+0.25) }},
		{"float64", BeaconTypeValueFloat64, func(tr treasure.Treasure, g guard.ID, v int) { tr.SetContentFloat64(g, float64(v-30)+0.125) }},
		{"string", BeaconTypeValueString, func(tr treasure.Treasure, g guard.ID, v int) { tr.SetContentString(g, fmt.Sprintf("v%03d", v)) }},
	}
}

func saveValue(t *testing.T, sw Swamp, tc valueTypeCase, key string, v int) {
	t.Helper()
	tr, g, err := GuardLiveTreasure(sw, key)
	if err != nil {
		t.Fatalf("guard %s: %v", key, err)
	}
	tc.set(tr, g, v)
	_ = tr.Save(g)
	tr.ReleaseTreasureGuard(g)
}

func beaconKeys(t *testing.T, sw Swamp, bc BeaconType, order BeaconOrder) []string {
	t.Helper()
	trs, err := sw.GetTreasuresByBeacon(bc, order, 0, 0, nil, nil)
	if err != nil {
		t.Fatalf("GetTreasuresByBeacon: %v", err)
	}
	keys := make([]string, 0, len(trs))
	for _, tr := range trs {
		keys = append(keys, tr.GetKey())
	}
	return keys
}

// expectedOrder returns the keys sorted by value (values are distinct).
func expectedOrder(values map[string]int, order BeaconOrder) []string {
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if order == IndexOrderDesc {
			return values[keys[i]] > values[keys[j]]
		}
		return values[keys[i]] < values[keys[j]]
	})
	return keys
}

func assertOrder(t *testing.T, step string, got, want []string) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%s: got %v, want %v", step, got, want)
	}
}

// TestValueBeacon_IncrementalMaintenanceKeepsTypeOrder: once a value index is
// built, inserts and value updates must keep it in the order a fresh build
// gives, for every value type. The old maintenance re-sorted with the int64
// comparator whatever the index type was (non-int64 inserts stayed at the end
// in arrival order), and a value update of an existing key was never re-sorted.
func TestValueBeacon_IncrementalMaintenanceKeepsTypeOrder(t *testing.T) {
	for _, tc := range valueTypeCases() {
		t.Run(tc.name, func(t *testing.T) {
			sw := newBeaconOrderTestSwamp(t, tc.name)
			values := map[string]int{}
			put := func(key string, v int) {
				saveValue(t, sw, tc, key, v)
				values[key] = v
			}

			put("k0", 50)
			put("k1", 10)
			put("k2", 30)
			// build the index
			assertOrder(t, "built asc", beaconKeys(t, sw, tc.bc, IndexOrderAsc), expectedOrder(values, IndexOrderAsc))
			assertOrder(t, "built desc", beaconKeys(t, sw, tc.bc, IndexOrderDesc), expectedOrder(values, IndexOrderDesc))

			// inserts out of order into the built index
			put("k3", 5)
			put("k4", 40)
			put("k5", 20)
			put("k6", 60)
			assertOrder(t, "after inserts asc", beaconKeys(t, sw, tc.bc, IndexOrderAsc), expectedOrder(values, IndexOrderAsc))
			assertOrder(t, "after inserts desc", beaconKeys(t, sw, tc.bc, IndexOrderDesc), expectedOrder(values, IndexOrderDesc))

			// value updates of existing keys
			put("k0", 1)
			put("k1", 55)
			assertOrder(t, "after updates asc", beaconKeys(t, sw, tc.bc, IndexOrderAsc), expectedOrder(values, IndexOrderAsc))
			assertOrder(t, "after updates desc", beaconKeys(t, sw, tc.bc, IndexOrderDesc), expectedOrder(values, IndexOrderDesc))

			// a fresh build over the same final values gives the same order
			fresh := newBeaconOrderTestSwamp(t, tc.name+"-fresh")
			for k, v := range values {
				saveValue(t, fresh, tc, k, v)
			}
			assertOrder(t, "fresh build asc", beaconKeys(t, fresh, tc.bc, IndexOrderAsc), beaconKeys(t, sw, tc.bc, IndexOrderAsc))
			assertOrder(t, "fresh build desc", beaconKeys(t, fresh, tc.bc, IndexOrderDesc), beaconKeys(t, sw, tc.bc, IndexOrderDesc))
		})
	}
}

// TestValueBeacon_ZeroValueSortsLikeABuild: a typed zero (kept since the
// zero-value fix) sorts as 0 in the incremental path exactly as in a build.
func TestValueBeacon_ZeroValueSortsLikeABuild(t *testing.T) {
	for _, tc := range valueTypeCases() {
		// the int that maps to the type's zero value; the float mappings carry
		// an offset and never hit 0, and the string "v000" is not ""
		zero := 0
		switch tc.bc {
		case BeaconTypeValueFloat32, BeaconTypeValueFloat64, BeaconTypeValueString:
			continue
		case BeaconTypeValueInt8, BeaconTypeValueInt16, BeaconTypeValueInt32, BeaconTypeValueInt64:
			zero = 30
		}
		t.Run(tc.name, func(t *testing.T) {
			sw := newBeaconOrderTestSwamp(t, tc.name)
			values := map[string]int{"a": zero + 20, "b": zero + 10}
			for k, v := range values {
				saveValue(t, sw, tc, k, v)
			}
			assertOrder(t, "built", beaconKeys(t, sw, tc.bc, IndexOrderAsc), expectedOrder(values, IndexOrderAsc))
			saveValue(t, sw, tc, "z", zero)
			values["z"] = zero
			assertOrder(t, "zero inserted", beaconKeys(t, sw, tc.bc, IndexOrderAsc), expectedOrder(values, IndexOrderAsc))
			assertOrder(t, "zero inserted desc", beaconKeys(t, sw, tc.bc, IndexOrderDesc), expectedOrder(values, IndexOrderDesc))
		})
	}
}

// TestValueBeacon_ReadWithAnotherValueTypeResorts: every value type shared one
// beacon pair. A read with a second value type got the order of the type the
// pair was first built with (here: int8, whose getter fails on uint8 content,
// so that order is arbitrary). Each type has its own pair now (6.27).
func TestValueBeacon_ReadWithAnotherValueTypeResorts(t *testing.T) {
	tc := valueTypeCases()[0] // uint8
	sw := newBeaconOrderTestSwamp(t, "type-switch")
	values := map[string]int{"a": 50, "b": 10, "c": 30, "d": 5, "e": 40, "f": 20, "g": 60}
	for k, v := range values {
		saveValue(t, sw, tc, k, v)
	}
	_ = beaconKeys(t, sw, BeaconTypeValueInt8, IndexOrderAsc)
	assertOrder(t, "uint8 asc", beaconKeys(t, sw, BeaconTypeValueUint8, IndexOrderAsc), expectedOrder(values, IndexOrderAsc))
	assertOrder(t, "uint8 desc", beaconKeys(t, sw, BeaconTypeValueUint8, IndexOrderDesc), expectedOrder(values, IndexOrderDesc))
	// the insert is filed in each built type's index in that type's order
	saveValue(t, sw, tc, "h", 1)
	values["h"] = 1
	assertOrder(t, "uint8 after insert", beaconKeys(t, sw, BeaconTypeValueUint8, IndexOrderAsc), expectedOrder(values, IndexOrderAsc))
}

// TestValueBeacon_ShiftMatchingByEveryValueType: GetBeacon knew only the
// int64/float64/string value types, so a shift by a uint8..int32 or float32
// index failed with "beacon not available".
func TestValueBeacon_ShiftMatchingByEveryValueType(t *testing.T) {
	for _, tc := range valueTypeCases() {
		t.Run(tc.name, func(t *testing.T) {
			sw := newBeaconOrderTestSwamp(t, tc.name)
			values := map[string]int{"a": 50, "b": 10, "c": 30}
			for k, v := range values {
				saveValue(t, sw, tc, k, v)
			}
			_ = beaconKeys(t, sw, tc.bc, IndexOrderAsc)
			saveValue(t, sw, tc, "d", 5)
			shifted, _, err := sw.CloneAndDeleteMatchingTreasures(tc.bc, IndexOrderAsc, 2,
				func(treasure.Treasure) bool { return true }, nil, 0)
			if err != nil {
				t.Fatalf("CloneAndDeleteMatchingTreasures: %v", err)
			}
			got := make([]string, 0, len(shifted))
			for _, tr := range shifted {
				got = append(got, tr.GetKey())
			}
			assertOrder(t, "shifted", got, []string{"d", "b"})
		})
	}
}

// TestTimeBeacons_ModifiedTimesAreRefiled: a treasure modified in place keeps
// its position in the update-time / creation-time index unless it is re-filed;
// one whose ModifiedAt was 0 at insert never entered the update-time index.
func TestTimeBeacons_ModifiedTimesAreRefiled(t *testing.T) {
	base := time.Now().Add(-time.Hour)
	at := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }

	save := func(sw Swamp, key, content string, created, modified int) {
		tr, g, err := GuardLiveTreasure(sw, key)
		if err != nil {
			t.Fatalf("guard %s: %v", key, err)
		}
		tr.SetContentString(g, content)
		if created > 0 {
			tr.SetCreatedAt(g, at(created))
		}
		if modified > 0 {
			tr.SetModifiedAt(g, at(modified))
		}
		_ = tr.Save(g)
		tr.ReleaseTreasureGuard(g)
	}

	t.Run("update-time", func(t *testing.T) {
		sw := newBeaconOrderTestSwamp(t, "update-time")
		save(sw, "a", "x", 1, 1)
		save(sw, "b", "x", 2, 2)
		save(sw, "c", "x", 3, 3)
		save(sw, "d", "x", 4, 0) // not modified yet: not in the update-time index
		assertOrder(t, "built", beaconKeys(t, sw, BeaconTypeUpdateTime, IndexOrderAsc), []string{"a", "b", "c"})
		save(sw, "a", "y", 0, 10)
		save(sw, "d", "y", 0, 5)
		assertOrder(t, "after modify asc", beaconKeys(t, sw, BeaconTypeUpdateTime, IndexOrderAsc), []string{"b", "c", "d", "a"})
		assertOrder(t, "after modify desc", beaconKeys(t, sw, BeaconTypeUpdateTime, IndexOrderDesc), []string{"a", "d", "c", "b"})
	})

	t.Run("creation-time", func(t *testing.T) {
		sw := newBeaconOrderTestSwamp(t, "creation-time")
		save(sw, "a", "x", 1, 0)
		save(sw, "b", "x", 2, 0)
		save(sw, "c", "x", 3, 0)
		assertOrder(t, "built", beaconKeys(t, sw, BeaconTypeCreationTime, IndexOrderAsc), []string{"a", "b", "c"})
		save(sw, "a", "x", 10, 0)
		assertOrder(t, "after modify asc", beaconKeys(t, sw, BeaconTypeCreationTime, IndexOrderAsc), []string{"b", "c", "a"})
		assertOrder(t, "after modify desc", beaconKeys(t, sw, BeaconTypeCreationTime, IndexOrderDesc), []string{"a", "c", "b"})
	})
}
