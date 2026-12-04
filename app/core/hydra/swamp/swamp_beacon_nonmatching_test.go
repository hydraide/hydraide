package swamp

import (
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/hydraide/hydraide/app/core/hydra/swamp/beacon"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure"
)

// saveVoid saves key as a void treasure (a void Set, or a zero lost by a
// record written before the zero-value fix).
func saveVoid(t *testing.T, sw Swamp, key string) {
	t.Helper()
	tr, g, err := GuardLiveTreasure(sw, key)
	if err != nil {
		t.Fatalf("guard %s: %v", key, err)
	}
	tr.SetContentVoid(g)
	_ = tr.Save(g)
	tr.ReleaseTreasureGuard(g)
}

// saveOtherType saves key with a value that is not of the index type.
func saveOtherType(t *testing.T, sw Swamp, tc valueTypeCase, key string) {
	t.Helper()
	tr, g, err := GuardLiveTreasure(sw, key)
	if err != nil {
		t.Fatalf("guard %s: %v", key, err)
	}
	if tc.bc == BeaconTypeValueString {
		tr.SetContentInt64(g, 7)
	} else {
		tr.SetContentString(g, "other type")
	}
	_ = tr.Save(g)
	tr.ReleaseTreasureGuard(g)
}

// assertNonMatchingOrder checks the agreed rule: a treasure whose content is
// not of the index type is smaller than every value, so all of them come
// first in ascending order and last in descending order; the typed keys
// follow their value order. Among themselves the non-matching keys have no
// defined order.
func assertNonMatchingOrder(t *testing.T, step string, got []string, nonMatching map[string]bool, values map[string]int, order BeaconOrder) {
	t.Helper()
	if len(got) != len(nonMatching)+len(values) {
		t.Fatalf("%s: got %d keys %v, want %d", step, len(got), got, len(nonMatching)+len(values))
	}
	var head, tail []string
	if order == IndexOrderAsc {
		head, tail = got[:len(nonMatching)], got[len(nonMatching):]
	} else {
		tail, head = got[:len(values)], got[len(values):]
	}
	gotSet := append([]string(nil), head...)
	sort.Strings(gotSet)
	wantSet := make([]string, 0, len(nonMatching))
	for k := range nonMatching {
		wantSet = append(wantSet, k)
	}
	sort.Strings(wantSet)
	if fmt.Sprint(gotSet) != fmt.Sprint(wantSet) {
		t.Fatalf("%s: non-matching keys %v not where expected in %v (want %v %s)", step, wantSet, got, wantSet,
			map[BeaconOrder]string{IndexOrderAsc: "first", IndexOrderDesc: "last"}[order])
	}
	assertOrder(t, step+" typed part", tail, expectedOrder(values, order))
}

func orderName(order BeaconOrder) string {
	if order == IndexOrderDesc {
		return "desc"
	}
	return "asc"
}

// orderedLen returns the length of the ordered slice of a value beacon (the
// slice a failed build used to grow on every read).
func orderedLen(sw Swamp, order BeaconOrder) int {
	s := sw.(*swamp)
	if order == IndexOrderDesc {
		return len(s.valueBeaconDESC.CloneOrderedTreasures(false))
	}
	return len(s.valueBeaconASC.CloneOrderedTreasures(false))
}

// TestValueBeacon_NonMatchingValuesHaveOneOrder (6.20): a value index over
// treasures whose content is not the index type (void, another type). The
// int64 sort refused the whole index: the build never finished, every read
// pushed all treasures again (the ordered slice grew) and returned them
// unsorted. The other comparators returned false both ways for such a
// treasure, not a strict weak ordering, so the whole order could break. Now
// such a treasure is smaller than every value: first ascending, last
// descending, the same in the build and in the incremental path.
func TestValueBeacon_NonMatchingValuesHaveOneOrder(t *testing.T) {
	for _, tc := range valueTypeCases() {
		t.Run(tc.name, func(t *testing.T) {
			sw := newBeaconOrderTestSwamp(t, tc.name)
			values := map[string]int{}
			nonMatching := map[string]bool{}
			put := func(key string, v int) {
				saveValue(t, sw, tc, key, v)
				values[key] = v
				delete(nonMatching, key)
			}

			put("k0", 50)
			saveVoid(t, sw, "void0")
			nonMatching["void0"] = true
			put("k1", 10)
			saveOtherType(t, sw, tc, "other0")
			nonMatching["other0"] = true
			put("k2", 30)
			put("k3", 45)
			put("k4", 15)
			n := len(values) + len(nonMatching)

			// build, read three times: the index must not grow
			for i := 0; i < 3; i++ {
				for _, order := range []BeaconOrder{IndexOrderAsc, IndexOrderDesc} {
					_ = beaconKeys(t, sw, tc.bc, order)
					if l := orderedLen(sw, order); l != n {
						t.Fatalf("read %d %s: ordered beacon holds %d rows, want %d", i, orderName(order), l, n)
					}
				}
			}
			for _, order := range []BeaconOrder{IndexOrderAsc, IndexOrderDesc} {
				assertNonMatchingOrder(t, "build "+orderName(order), beaconKeys(t, sw, tc.bc, order), nonMatching, values, order)
			}

			// incremental: inserts of every kind, a typed key turned into
			// another type, a non-matching key turned typed
			put("k5", 5)
			saveVoid(t, sw, "void1")
			nonMatching["void1"] = true
			saveOtherType(t, sw, tc, "k2")
			delete(values, "k2")
			nonMatching["k2"] = true
			put("other0", 60)
			put("k6", 35)
			n = len(values) + len(nonMatching)
			for _, order := range []BeaconOrder{IndexOrderAsc, IndexOrderDesc} {
				step := "incremental " + orderName(order)
				assertNonMatchingOrder(t, step, beaconKeys(t, sw, tc.bc, order), nonMatching, values, order)
				if l := orderedLen(sw, order); l != n {
					t.Fatalf("%s: ordered beacon holds %d rows, want %d", step, l, n)
				}
			}

			// a fresh build over the same final data agrees
			fresh := newBeaconOrderTestSwamp(t, tc.name+"-fresh")
			for k, v := range values {
				saveValue(t, fresh, tc, k, v)
			}
			for k := range nonMatching {
				if k == "void0" || k == "void1" {
					saveVoid(t, fresh, k)
				} else {
					saveOtherType(t, fresh, tc, k)
				}
			}
			for _, order := range []BeaconOrder{IndexOrderAsc, IndexOrderDesc} {
				assertNonMatchingOrder(t, "fresh build "+orderName(order), beaconKeys(t, fresh, tc.bc, order), nonMatching, values, order)
			}
		})
	}
}

// TestValueBeacon_VoidWriteIsRefiled (6.21): SetContentVoid over a held value
// kept the value, so the index kept the key at its old position. A void write
// clears the value and the index re-files the key with the non-matching ones.
func TestValueBeacon_VoidWriteIsRefiled(t *testing.T) {
	tc := valueTypeCases()[7] // int64
	sw := newBeaconOrderTestSwamp(t, "void-write")
	values := map[string]int{"a": 50, "b": 10, "c": 30}
	for k, v := range values {
		saveValue(t, sw, tc, k, v)
	}
	assertOrder(t, "built", beaconKeys(t, sw, tc.bc, IndexOrderAsc), expectedOrder(values, IndexOrderAsc))

	saveVoid(t, sw, "a")
	delete(values, "a")
	nonMatching := map[string]bool{"a": true}
	tr, err := sw.GetTreasure("a")
	if err != nil {
		t.Fatalf("GetTreasure: %v", err)
	}
	if ct := tr.GetContentType(); ct != treasure.ContentTypeVoid {
		t.Fatalf("void write: content type %v, want void", ct)
	}
	if v, err := tr.GetContentInt64(); err == nil {
		t.Fatalf("void write kept the value %d", v)
	}
	for _, order := range []BeaconOrder{IndexOrderAsc, IndexOrderDesc} {
		assertNonMatchingOrder(t, "after void write "+orderName(order), beaconKeys(t, sw, tc.bc, order), nonMatching, values, order)
	}
}

// inTheMiddleOfABuild replays buildBeacon for one beacon pair, but stops after
// the ASC half is published and the DESC half's rows are taken, runs op there
// (in its own goroutine, given a moment to finish), and only then publishes
// the DESC half. It holds beaconBuildMu throughout, as buildBeacon does, so an
// op that keeps the lock discipline waits for the whole build.
func inTheMiddleOfABuild(t *testing.T, s *swamp, asc, desc beacon.Beacon, bc BeaconType, op func()) {
	t.Helper()
	s.beaconBuildMu.Lock()
	asc.Reset()
	asc.PushManyFromMap(s.treasuresForBeacon(bc))
	if err := sortBeaconBy(asc, bc, IndexOrderAsc); err != nil {
		t.Fatalf("sort asc: %v", err)
	}
	asc.SetInitialized(true)
	descRows := s.treasuresForBeacon(bc)

	done := make(chan struct{})
	go func() {
		defer close(done)
		op()
	}()
	select {
	case <-done:
	case <-time.After(300 * time.Millisecond):
	}

	if !desc.IsInitialized() {
		desc.Reset()
		desc.PushManyFromMap(descRows)
		if err := sortBeaconBy(desc, bc, IndexOrderDesc); err != nil {
			t.Fatalf("sort desc: %v", err)
		}
		desc.SetInitialized(true)
	}
	s.beaconBuildMu.Unlock()
	<-done
}

func beaconOrderKeys(b beacon.Beacon) []string {
	trs := b.CloneOrderedTreasures(false)
	keys := make([]string, 0, len(trs))
	for _, tr := range trs {
		keys = append(keys, tr.GetKey())
	}
	return keys
}

// TestExpirationBeacon_RefileWaitsForABuild (6.22): SaveFunction's
// ExpirationTime re-file ran outside beaconBuildMu. Landing between the ASC
// and DESC halves of a build, its Add into the unbuilt DESC half marked it
// initialized with one row, the build skipped it, and every descending read by
// expiration time returned that one treasure.
func TestExpirationBeacon_RefileWaitsForABuild(t *testing.T) {
	sw := newBeaconOrderTestSwamp(t, "expiration-refile")
	s := sw.(*swamp)
	base := time.Now().Add(time.Hour)
	setExp := func(key string, sec int) treasure.Treasure {
		tr, g, err := GuardLiveTreasure(sw, key)
		if err != nil {
			t.Fatalf("guard %s: %v", key, err)
		}
		tr.SetContentString(g, key)
		tr.SetExpirationTime(g, base.Add(time.Duration(sec)*time.Second))
		_ = tr.Save(g)
		tr.ReleaseTreasureGuard(g)
		return tr
	}
	setExp("a", 10)
	setExp("b", 20)
	setExp("c", 30)
	setExp("d", 40)

	inTheMiddleOfABuild(t, s, s.expirationTimeBeaconASC, s.expirationTimeBeaconDESC, BeaconTypeExpirationTime, func() {
		setExp("b", 50) // an existing key's ExpirationTime moves
	})

	assertOrder(t, "asc", beaconOrderKeys(s.expirationTimeBeaconASC), []string{"a", "c", "d", "b"})
	assertOrder(t, "desc", beaconOrderKeys(s.expirationTimeBeaconDESC), []string{"b", "d", "c", "a"})
}

// TestBeacons_DeleteWaitsForABuild (6.22, same race class): a delete between
// the ASC and DESC halves of a build skipped the unbuilt DESC half, whose
// build then filed the deleted key from rows it took before the delete.
func TestBeacons_DeleteWaitsForABuild(t *testing.T) {
	tc := valueTypeCases()[0] // uint8
	sw := newBeaconOrderTestSwamp(t, "delete-during-build")
	s := sw.(*swamp)
	values := map[string]int{"a": 50, "b": 10, "c": 30, "d": 20}
	for k, v := range values {
		saveValue(t, sw, tc, k, v)
	}
	s.valueBeaconType.Store(int32(tc.bc))

	inTheMiddleOfABuild(t, s, s.valueBeaconASC, s.valueBeaconDESC, tc.bc, func() {
		if err := sw.DeleteTreasure("c", false); err != nil {
			t.Errorf("DeleteTreasure: %v", err)
		}
	})
	delete(values, "c")

	assertOrder(t, "asc", beaconOrderKeys(s.valueBeaconASC), expectedOrder(values, IndexOrderAsc))
	assertOrder(t, "desc", beaconOrderKeys(s.valueBeaconDESC), expectedOrder(values, IndexOrderDesc))
}
