package swamp

import (
	"cmp"
	"fmt"
	"math/rand"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hydraide/hydraide/app/core/hydra/swamp/beacon"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure/guard"
	"github.com/stretchr/testify/require"
)

// countIndexReorders counts full index re-sorts and refile moves until the
// test ends.
func countIndexReorders(t *testing.T) *atomic.Int64 {
	t.Helper()
	var n atomic.Int64
	hook := func() { n.Add(1) }
	indexReorderTestHook.Store(&hook)
	t.Cleanup(func() { indexReorderTestHook.Store(nil) })
	return &n
}

// saveInt64 writes key's int64 value and the given ModifiedAt.
func saveInt64(t *testing.T, sw Swamp, key string, v int64, modified time.Time) {
	t.Helper()
	tr, g, err := GuardLiveTreasure(sw, key)
	if err != nil {
		t.Fatalf("guard %s: %v", key, err)
	}
	tr.SetContentInt64(g, v)
	tr.SetModifiedAt(g, modified)
	_ = tr.Save(g)
	tr.ReleaseTreasureGuard(g)
}

// TestIndexRefile_UnchangedSortKeySaveDoesNotReorder (6.23): the change flags
// of a treasure stay set after its first change, so every later save of it
// (here: only ModifiedAt moves, the value stays) deleted it from the built
// value index, added it back and re-sorted the whole index. A save that keeps
// the sort key must leave the index alone; a real change still moves it.
func TestIndexRefile_UnchangedSortKeySaveDoesNotReorder(t *testing.T) {
	sw := newBeaconOrderTestSwamp(t, "unchanged-key")
	base := time.Now().Add(-time.Hour)
	values := map[string]int{}
	for i := 0; i < 20; i++ {
		key := fmt.Sprintf("k%02d", i)
		values[key] = (i * 7) % 20
		saveInt64(t, sw, key, int64(values[key]), base)
	}
	_ = beaconKeys(t, sw, BeaconTypeValueInt64, IndexOrderAsc)
	_ = beaconKeys(t, sw, BeaconTypeValueInt64, IndexOrderDesc)

	reorders := countIndexReorders(t)
	for i := 0; i < 5; i++ {
		saveInt64(t, sw, "k03", int64(values["k03"]), base.Add(time.Duration(i+1)*time.Second))
	}
	if n := reorders.Load(); n != 0 {
		t.Fatalf("saves that kept the value reordered the value index %d times, want 0", n)
	}

	values["k03"] = 100
	saveInt64(t, sw, "k03", 100, base.Add(time.Minute))
	if reorders.Load() == 0 {
		t.Fatalf("a changed value did not move its entry")
	}
	assertOrder(t, "asc", beaconKeys(t, sw, BeaconTypeValueInt64, IndexOrderAsc), expectedOrder(values, IndexOrderAsc))
	assertOrder(t, "desc", beaconKeys(t, sw, BeaconTypeValueInt64, IndexOrderDesc), expectedOrder(values, IndexOrderDesc))
}

// TestIndexes_RandomWritesMatchASort (6.23): random inserts, value and time
// changes (with many ties) and deletes against built value, creation-time and
// update-time indexes. After every round each index holds exactly the live
// treasures, ordered by its sort key. Ties are compared by sort key only: the
// order of equal keys is not part of the contract (a build pushes from a map).
func TestIndexes_RandomWritesMatchASort(t *testing.T) {
	sw := newBeaconOrderTestSwamp(t, "random-writes")
	rng := rand.New(rand.NewSource(42))
	base := time.Now().Add(-time.Hour)
	live := map[string]bool{}

	write := func(key string) {
		tr, g, err := GuardLiveTreasure(sw, key)
		if err != nil {
			t.Fatalf("guard %s: %v", key, err)
		}
		switch rng.Intn(4) {
		case 0:
			tr.SetContentInt64(g, int64(rng.Intn(10)))
		case 1:
			tr.SetModifiedAt(g, base.Add(time.Duration(rng.Intn(10))*time.Second))
		case 2:
			tr.SetCreatedAt(g, base.Add(time.Duration(rng.Intn(10))*time.Second))
		default:
			tr.SetContentInt64(g, int64(rng.Intn(10)))
			tr.SetModifiedAt(g, base.Add(time.Duration(rng.Intn(10))*time.Second))
		}
		if tr.GetCreatedAt() == 0 {
			tr.SetCreatedAt(g, base)
		}
		_ = tr.Save(g)
		tr.ReleaseTreasureGuard(g)
		live[key] = true
	}

	check := func(round int) {
		t.Helper()
		for _, tc := range []struct {
			bc  BeaconType
			key func(treasure.Treasure) int64
		}{
			{BeaconTypeValueInt64, func(tr treasure.Treasure) int64 { v, _ := tr.GetContentInt64(); return v }},
			{BeaconTypeCreationTime, treasure.Treasure.GetCreatedAt},
			{BeaconTypeUpdateTime, treasure.Treasure.GetModifiedAt},
		} {
			for _, order := range []BeaconOrder{IndexOrderAsc, IndexOrderDesc} {
				trs, err := sw.GetTreasuresByBeacon(tc.bc, order, 0, 0, nil, nil)
				if err != nil {
					t.Fatalf("round %d: GetTreasuresByBeacon: %v", round, err)
				}
				want := 0
				for k := range live {
					tr, err := sw.GetTreasure(k)
					if err != nil {
						t.Fatalf("GetTreasure %s: %v", k, err)
					}
					if tc.bc != BeaconTypeUpdateTime || tr.GetModifiedAt() != 0 {
						want++
					}
				}
				if len(trs) != want {
					t.Fatalf("round %d type %d %s: %d entries, want %d", round, tc.bc, orderName(order), len(trs), want)
				}
				got := make([]int64, len(trs))
				for i, tr := range trs {
					got[i] = tc.key(tr)
				}
				sorted := sort.SliceIsSorted(got, func(i, j int) bool {
					if order == IndexOrderDesc {
						return got[i] > got[j]
					}
					return got[i] < got[j]
				})
				if !sorted {
					t.Fatalf("round %d type %d %s: keys out of order: %v", round, tc.bc, orderName(order), got)
				}
			}
		}
	}

	for i := 0; i < 30; i++ {
		write(fmt.Sprintf("k%02d", i))
	}
	check(-1) // builds every index
	for round := 0; round < 40; round++ {
		for op := 0; op < 15; op++ {
			key := fmt.Sprintf("k%02d", rng.Intn(45))
			if live[key] && rng.Intn(5) == 0 {
				if err := sw.DeleteTreasure(key, false); err != nil {
					t.Fatalf("DeleteTreasure: %v", err)
				}
				delete(live, key)
				continue
			}
			write(key)
		}
		check(round)
	}
}

// saveMixed writes an int64 value for keys starting with "i" and a string
// value for the others.
func saveMixed(t *testing.T, sw Swamp, key string, v int) {
	t.Helper()
	tr, g, err := GuardLiveTreasure(sw, key)
	if err != nil {
		t.Fatalf("guard %s: %v", key, err)
	}
	if key[0] == 'i' {
		tr.SetContentInt64(g, int64(v))
	} else {
		tr.SetContentString(g, fmt.Sprintf("s%04d", v))
	}
	_ = tr.Save(g)
	tr.ReleaseTreasureGuard(g)
}

// orderedByType reports whether trs is in the order of the int64 or the string
// value index (ascending): the treasures of the other type first, then the
// values ascending.
func orderedByType(trs []treasure.Treasure, bc BeaconType) error {
	type sortKey struct {
		isValue bool
		i       int64
		s       string
	}
	keyOf := func(tr treasure.Treasure) sortKey {
		if bc == BeaconTypeValueInt64 {
			v, err := tr.GetContentInt64()
			return sortKey{isValue: err == nil, i: v}
		}
		v, err := tr.GetContentString()
		return sortKey{isValue: err == nil, s: v}
	}
	for i := 1; i < len(trs); i++ {
		a, b := keyOf(trs[i-1]), keyOf(trs[i])
		c := 0
		switch {
		case a.isValue != b.isValue:
			if a.isValue {
				c = 1
			} else {
				c = -1
			}
		case a.isValue:
			c = cmp.Or(cmp.Compare(a.i, b.i), cmp.Compare(a.s, b.s))
		}
		if c > 0 {
			return fmt.Errorf("type %d: %s before %s out of order", bc, trs[i-1].GetKey(), trs[i].GetKey())
		}
	}
	return nil
}

// TestValueIndexes_EachTypeKeepsItsOrder (6.27): every value type shared one
// index pair, re-sorted by a read with another type. An index a reader (or a
// shift) already held got the other type's order under it, and inserts were
// sorted by the type read last. Each type now has its own pair.
func TestValueIndexes_EachTypeKeepsItsOrder(t *testing.T) {
	sw := newBeaconOrderTestSwamp(t, "two-types")
	for i, v := range []int{50, 10, 30, 20, 40} {
		saveMixed(t, sw, fmt.Sprintf("i%d", i), v)
		saveMixed(t, sw, fmt.Sprintf("s%d", i), 100-v)
	}

	held := sw.GetBeacon(BeaconTypeValueInt64, IndexOrderAsc)
	if err := orderedByType(held.CloneOrderedTreasures(false), BeaconTypeValueInt64); err != nil {
		t.Fatalf("int64 index after its build: %v", err)
	}
	_ = sw.GetBeacon(BeaconTypeValueString, IndexOrderAsc)
	if err := orderedByType(held.CloneOrderedTreasures(false), BeaconTypeValueInt64); err != nil {
		t.Fatalf("held int64 index after a string read: %v", err)
	}

	// writes interleaved with reads of both types
	for i := 0; i < 20; i++ {
		saveMixed(t, sw, fmt.Sprintf("i%d", i%7), (i*13)%40)
		saveMixed(t, sw, fmt.Sprintf("s%d", i%9), (i*17)%40)
		for _, bc := range []BeaconType{BeaconTypeValueInt64, BeaconTypeValueString} {
			trs, err := sw.GetTreasuresByBeacon(bc, IndexOrderAsc, 0, 0, nil, nil)
			if err != nil {
				t.Fatalf("GetTreasuresByBeacon: %v", err)
			}
			if err := orderedByType(trs, bc); err != nil {
				t.Fatalf("write %d: %v", i, err)
			}
		}
	}
}

// TestValueIndexes_ConcurrentReadersOfTwoTypes (6.27): readers of the int64
// and the string index run while new keys of both types are inserted; every
// read must be in its own type's order. With the shared pair a read could be
// served from a pair the other reader had just re-sorted. (The writes are
// inserts only: an in-place update is visible to a reader before its save
// re-files it, so a read can never be checked against it.) Run with -race.
func TestValueIndexes_ConcurrentReadersOfTwoTypes(t *testing.T) {
	sw := newBeaconOrderTestSwamp(t, "two-types-concurrent")
	for i := 0; i < 40; i++ {
		saveMixed(t, sw, fmt.Sprintf("i%03d", i), (i*7)%40)
		saveMixed(t, sw, fmt.Sprintf("s%03d", i), (i*11)%40)
	}

	var wg sync.WaitGroup
	var failed atomic.Value
	stop := make(chan struct{})
	for _, bc := range []BeaconType{BeaconTypeValueInt64, BeaconTypeValueString} {
		wg.Add(1)
		go func(bc BeaconType) {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				trs, err := sw.GetTreasuresByBeacon(bc, IndexOrderAsc, 0, 0, nil, nil)
				if err == nil {
					err = orderedByType(trs, bc)
				}
				if err != nil {
					failed.CompareAndSwap(nil, err)
					return
				}
			}
		}(bc)
	}
	rng := rand.New(rand.NewSource(7))
	for i := 40; i < 340; i++ {
		prefix := "i"
		if rng.Intn(2) == 0 {
			prefix = "s"
		}
		saveMixed(t, sw, fmt.Sprintf("%s%03d", prefix, i), rng.Intn(40))
	}
	close(stop)
	wg.Wait()
	if err, _ := failed.Load().(error); err != nil {
		t.Fatal(err)
	}
}

// TestValueIndexes_ConcurrentUpdatesLeaveIndexesSorted (6.23): writers change
// existing values in place concurrently (each object changes before its save
// re-files it, so other re-files see a slice that is briefly out of order).
// Once they are done, both indexes must hold every key in order: no re-file
// may leave an entry in the wrong place for good. Run with -race.
func TestValueIndexes_ConcurrentUpdatesLeaveIndexesSorted(t *testing.T) {
	sw := newBeaconOrderTestSwamp(t, "concurrent-updates")
	const keys = 60
	for i := 0; i < keys; i++ {
		saveMixed(t, sw, fmt.Sprintf("i%02d", i), i)
		saveMixed(t, sw, fmt.Sprintf("s%02d", i), i)
	}
	for _, bc := range []BeaconType{BeaconTypeValueInt64, BeaconTypeValueString} {
		_, _ = sw.GetTreasuresByBeacon(bc, IndexOrderAsc, 0, 0, nil, nil)
		_, _ = sw.GetTreasuresByBeacon(bc, IndexOrderDesc, 0, 0, nil, nil)
	}

	var wg sync.WaitGroup
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(seed))
			for i := 0; i < 400; i++ {
				prefix := "i"
				if rng.Intn(2) == 0 {
					prefix = "s"
				}
				key := fmt.Sprintf("%s%02d", prefix, rng.Intn(keys))
				tr, g, err := GuardLiveTreasure(sw, key)
				if err != nil {
					t.Errorf("guard %s: %v", key, err)
					return
				}
				v := rng.Intn(1000)
				if prefix == "i" {
					tr.SetContentInt64(g, int64(v))
				} else {
					tr.SetContentString(g, fmt.Sprintf("s%04d", v))
				}
				_ = tr.Save(g)
				tr.ReleaseTreasureGuard(g)
			}
		}(int64(w + 1))
	}
	wg.Wait()

	for _, bc := range []BeaconType{BeaconTypeValueInt64, BeaconTypeValueString} {
		for _, order := range []BeaconOrder{IndexOrderAsc, IndexOrderDesc} {
			trs, err := sw.GetTreasuresByBeacon(bc, order, 0, 0, nil, nil)
			if err != nil {
				t.Fatalf("GetTreasuresByBeacon: %v", err)
			}
			if len(trs) != 2*keys {
				t.Fatalf("type %d %s: %d entries, want %d", bc, orderName(order), len(trs), 2*keys)
			}
			if order == IndexOrderDesc {
				slices.Reverse(trs)
			}
			if err := orderedByType(trs, bc); err != nil {
				t.Fatalf("%s: %v", orderName(order), err)
			}
		}
	}
}

// BenchmarkSaveUnchangedSortKey: saves of an existing treasure whose value
// stays (its change flags are set) with a built value index of 50k entries.
// Each one used to re-sort the whole index.
func BenchmarkSaveUnchangedSortKey(b *testing.B) {
	sw := newBeaconOrderTestSwamp(b, "bench-unchanged")
	base := time.Now().Add(-time.Hour)
	for i := 0; i < 50000; i++ {
		tr, g, err := GuardLiveTreasure(sw, fmt.Sprintf("k%06d", i))
		if err != nil {
			b.Fatal(err)
		}
		tr.SetContentInt64(g, int64(i%1000))
		_ = tr.Save(g)
		tr.ReleaseTreasureGuard(g)
	}
	if _, err := sw.GetTreasuresByBeacon(BeaconTypeValueInt64, IndexOrderAsc, 0, 1, nil, nil); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tr, g, err := GuardLiveTreasure(sw, "k012345")
		if err != nil {
			b.Fatal(err)
		}
		tr.SetModifiedAt(g, base.Add(time.Duration(i)*time.Millisecond))
		_ = tr.Save(g)
		tr.ReleaseTreasureGuard(g)
	}
}

// countingTreasure counts the reads of its int64 content.
type countingTreasure struct {
	treasure.Treasure
	reads *atomic.Int64
}

func (c countingTreasure) GetContentInt64() (int64, error) {
	c.reads.Add(1)
	return c.Treasure.GetContentInt64()
}

// TestInsertIntoIndex_ReadsEachSortKeyOnce (6.29): an insert sorts each built
// half whole (beacon.AddAndSort). It sorted with a comparator that read the
// live treasures, two content reads (two treasure locks) per comparison,
// while a writer may change an entry's content in place under only its
// treasure guard; a value that changes between comparisons makes the
// comparator inconsistent and the sort can misplace other entries. The sort
// now reads each entry's value once and sorts that snapshot, as sortByValue
// does: one read per entry and half.
func TestInsertIntoIndex_ReadsEachSortKeyOnce(t *testing.T) {
	var reads atomic.Int64
	newEntry := func(key string, v int64) treasure.Treasure {
		tr := treasure.New(nil)
		g := tr.StartTreasureGuard(true, guard.BodyAuthID)
		tr.BodySetKey(g, key)
		tr.SetContentInt64(g, v)
		tr.ReleaseTreasureGuard(g)
		return countingTreasure{Treasure: tr, reads: &reads}
	}
	const n = 200
	entries := map[string]treasure.Treasure{}
	for i := 0; i < n; i++ {
		key := fmt.Sprintf("k%03d", i)
		entries[key] = newEntry(key, int64((i*37)%n))
	}
	asc, desc := beacon.New(), beacon.New()
	for _, half := range indexHalves(asc, desc) {
		half.b.SetIsOrdered(true)
		half.b.PushManyFromMap(entries)
		require.NoError(t, sortBeaconBy(half.b, BeaconTypeValueInt64, half.order))
		half.b.SetInitialized(true)
	}

	reads.Store(0)
	insertIntoIndex(asc, desc, BeaconTypeValueInt64, newEntry("new", n/2))
	if got, want := reads.Load(), int64(2*(n+1)); got != want {
		t.Fatalf("the insert read the sort values %d times, want %d (each entry once per half)", got, want)
	}
	for _, half := range indexHalves(asc, desc) {
		var got []int64
		half.b.Iterate(func(tr treasure.Treasure) bool {
			v, err := tr.GetContentInt64()
			require.NoError(t, err)
			got = append(got, v)
			return true
		}, beacon.IterationTypeOrdered)
		require.Len(t, got, n+1)
		want := slices.Clone(got)
		slices.Sort(want)
		if half.order == IndexOrderDesc {
			slices.Reverse(want)
		}
		require.Equal(t, want, got, "order %v", half.order)
	}
}

// TestIndexRefile_ContentTypeChangeRefilesOnce (6.30): a ResetContent* setter
// sets the content type change flag, which nothing cleared, so every later
// save of that treasure deleted it from every index and added it back with a
// full sort of each built index. Only the save after the change re-files it.
func TestIndexRefile_ContentTypeChangeRefilesOnce(t *testing.T) {
	sw := newBeaconOrderTestSwamp(t, "type-change")
	base := time.Now().Add(-time.Hour)
	values := map[string]int{}
	for i := 0; i < 10; i++ {
		key := fmt.Sprintf("k%02d", i)
		values[key] = (i * 3) % 10
		saveInt64(t, sw, key, int64(values[key]), base)
	}
	_ = beaconKeys(t, sw, BeaconTypeValueInt64, IndexOrderAsc)
	_ = beaconKeys(t, sw, BeaconTypeValueInt64, IndexOrderDesc)

	saveString := func(v string) {
		tr, g, err := GuardLiveTreasure(sw, "k04")
		require.NoError(t, err)
		tr.ResetContentInt64(g)
		tr.SetContentString(g, v)
		tr.SetModifiedAt(g, base)
		_ = tr.Save(g)
		tr.ReleaseTreasureGuard(g)
	}

	reorders := countIndexReorders(t)
	saveString("now a string")
	if reorders.Load() == 0 {
		t.Fatalf("the save after the type change did not re-file the treasure")
	}
	reorders.Store(0)
	for i := 0; i < 5; i++ {
		saveString("now a string")
	}
	if n := reorders.Load(); n != 0 {
		t.Fatalf("saves after the type change was filed re-sorted the indexes %d times, want 0", n)
	}

	// the int64 index holds the string treasure first ascending, last descending
	delete(values, "k04")
	asc := beaconKeys(t, sw, BeaconTypeValueInt64, IndexOrderAsc)
	desc := beaconKeys(t, sw, BeaconTypeValueInt64, IndexOrderDesc)
	assertOrder(t, "asc", asc, append([]string{"k04"}, expectedOrder(values, IndexOrderAsc)...))
	assertOrder(t, "desc", desc, append(expectedOrder(values, IndexOrderDesc), "k04"))
}

// countingKeyTreasure counts the reads of its key and times.
type countingKeyTreasure struct {
	treasure.Treasure
	reads *atomic.Int64
}

func (c countingKeyTreasure) GetKey() string {
	c.reads.Add(1)
	return c.Treasure.GetKey()
}

func (c countingKeyTreasure) GetCreatedAt() int64 {
	c.reads.Add(1)
	return c.Treasure.GetCreatedAt()
}

func (c countingKeyTreasure) GetModifiedAt() int64 {
	c.reads.Add(1)
	return c.Treasure.GetModifiedAt()
}

func (c countingKeyTreasure) GetExpirationTime() int64 {
	c.reads.Add(1)
	return c.Treasure.GetExpirationTime()
}

// TestBuildBeacon_ReadsEachSortKeyOnce (6.33): the build of a key or time
// index (buildBeacon -> sortBeaconBy -> SortByKey*/CreationTime*/UpdateTime*/
// ExpirationTime*) sorted with sort.Slice and a comparator that read the live
// treasures, two reads (two treasure locks) per comparison, on keys a writer
// changes in place under only its treasure guard (6.29 fixed the same in
// AddAndSort). The build now sorts a snapshot: one read per entry.
func TestBuildBeacon_ReadsEachSortKeyOnce(t *testing.T) {
	const n = 200
	base := time.Now().Add(-time.Hour)
	types := []struct {
		bc  BeaconType
		get func(treasure.Treasure) int64
	}{
		{BeaconTypeKey, nil},
		{BeaconTypeCreationTime, treasure.Treasure.GetCreatedAt},
		{BeaconTypeUpdateTime, treasure.Treasure.GetModifiedAt},
		{BeaconTypeExpirationTime, treasure.Treasure.GetExpirationTime},
	}
	for _, tc := range types {
		for _, order := range []BeaconOrder{IndexOrderAsc, IndexOrderDesc} {
			var reads atomic.Int64
			entries := map[string]treasure.Treasure{}
			for i := 0; i < n; i++ {
				tr := treasure.New(nil)
				g := tr.StartTreasureGuard(true, guard.BodyAuthID)
				tr.BodySetKey(g, fmt.Sprintf("k%03d", (i*37)%n))
				at := base.Add(time.Duration((i*53)%n) * time.Second)
				tr.SetCreatedAt(g, at)
				tr.SetModifiedAt(g, at)
				tr.SetExpirationTime(g, at)
				tr.ReleaseTreasureGuard(g)
				entries[tr.GetKey()] = countingKeyTreasure{Treasure: tr, reads: &reads}
			}
			b := beacon.New()
			b.SetIsOrdered(true)
			b.PushManyFromMap(entries)

			reads.Store(0)
			require.NoError(t, sortBeaconBy(b, tc.bc, order))
			if got := reads.Load(); got != n {
				t.Fatalf("type %v %s: the build read the sort keys %d times, want %d (each entry once)", tc.bc, orderName(order), got, n)
			}

			var keys []string
			var times []int64
			b.Iterate(func(tr treasure.Treasure) bool {
				keys = append(keys, tr.GetKey())
				if tc.get != nil {
					times = append(times, tc.get(tr))
				}
				return true
			}, beacon.IterationTypeOrdered)
			require.Len(t, keys, n)
			check := func(less func(i int) bool) {
				for i := 1; i < n; i++ {
					require.True(t, less(i), "type %v %s: out of order at %d", tc.bc, orderName(order), i)
				}
			}
			switch {
			case tc.get == nil && order == IndexOrderAsc:
				check(func(i int) bool { return keys[i-1] < keys[i] })
			case tc.get == nil:
				check(func(i int) bool { return keys[i-1] > keys[i] })
			case order == IndexOrderAsc:
				check(func(i int) bool { return times[i-1] <= times[i] })
			default:
				check(func(i int) bool { return times[i-1] >= times[i] })
			}
		}
	}
}
