package beacon

import (
	"cmp"
	"slices"
	"sort"

	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure"
)

// Compare orders two treasures of an index: negative when a sorts before b,
// zero when they tie, positive when a sorts after b. It must be the order the
// matching SortBy* method gives (InOrder checks an entry with it).
type Compare func(a, b treasure.Treasure) int

// CompareKey orders by key.
func CompareKey(desc bool) Compare {
	return orderBy(treasure.Treasure.GetKey, desc)
}

// CompareCreatedAt orders by CreatedAt.
func CompareCreatedAt(desc bool) Compare {
	return orderBy(treasure.Treasure.GetCreatedAt, desc)
}

// CompareModifiedAt orders by ModifiedAt.
func CompareModifiedAt(desc bool) Compare {
	return orderBy(treasure.Treasure.GetModifiedAt, desc)
}

// CompareExpirationTime orders by ExpirationTime.
func CompareExpirationTime(desc bool) Compare {
	return orderBy(treasure.Treasure.GetExpirationTime, desc)
}

func orderBy[T cmp.Ordered](get func(treasure.Treasure) T, desc bool) Compare {
	if desc {
		return func(a, b treasure.Treasure) int { return cmp.Compare(get(b), get(a)) }
	}
	return func(a, b treasure.Treasure) int { return cmp.Compare(get(a), get(b)) }
}

// CompareValue orders by the content value get returns, with the rules of
// sortByValue: a treasure whose content is not of the type (get fails) is
// smaller than every value and ties with every other such treasure, so it
// comes first ascending and last descending; cmp.Compare puts a float NaN
// before every other value.
func CompareValue[T cmp.Ordered](get func(treasure.Treasure) (T, error), desc bool) Compare {
	asc := func(a, b treasure.Treasure) int {
		av, aErr := get(a)
		bv, bErr := get(b)
		switch {
		case aErr != nil && bErr != nil:
			return 0
		case aErr != nil:
			return -1
		case bErr != nil:
			return 1
		}
		return cmp.Compare(av, bv)
	}
	if desc {
		return func(a, b treasure.Treasure) int { return asc(b, a) }
	}
	return asc
}

// InOrder reports whether the beacon holds the object d for its key (filed)
// and, if so, whether that entry is in order with its neighbours by compare,
// for a beacon sorted by compare. The beacon holds the treasure object, so a
// sort key changed in place is already visible here; an entry still in order
// needs no re-sort. Cost: O(log n) comparisons when d did not move (a binary
// search for its tie range), one O(n) pointer scan otherwise, no allocation.
//
// It only reads. Repairing an entry that is out of order is left to a full
// sort on purpose: callers change the live object before they save it, so
// while one writer re-files its entry another entry may already hold a new,
// not yet re-filed key. A binary-searched insert into such a slice can land
// in the wrong place for good; a full sort orders every entry by its current
// key and so also repairs what such a race left behind.
func (b *beacon) InOrder(d treasure.Treasure, compare Compare) (filed bool, inOrder bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if cur, ok := b.treasuresByKeys[d.GetKey()]; !ok || cur != d {
		return false, false
	}
	if !b.isOrdered {
		return true, true
	}
	i := b.locate(d, compare)
	if i < 0 {
		return false, false
	}
	return true, b.inOrderAt(i, compare)
}

// locate returns the index of the object d in the ordered slice, or -1. It
// first looks among the entries that tie with d's current sort key (found by
// binary search, valid when d did not move), then scans the whole slice.
func (b *beacon) locate(d treasure.Treasure, compare Compare) int {
	ordered := b.treasuresByOrder
	lo := sort.Search(len(ordered), func(i int) bool { return compare(ordered[i], d) >= 0 })
	for i := lo; i < len(ordered) && compare(ordered[i], d) == 0; i++ {
		if ordered[i] == d {
			return i
		}
	}
	return slices.IndexFunc(ordered, func(t treasure.Treasure) bool { return t == d })
}

// inOrderAt reports whether the entry at i is in order with its neighbours.
func (b *beacon) inOrderAt(i int, compare Compare) bool {
	ordered := b.treasuresByOrder
	d := ordered[i]
	if i > 0 && compare(ordered[i-1], d) > 0 {
		return false
	}
	if i < len(ordered)-1 && compare(d, ordered[i+1]) > 0 {
		return false
	}
	return true
}

// SortFunc sorts an ordered slice in place in one index order. The sorts
// made by SnapshotSort and SnapshotSortValue read each entry's sort key once
// (one treasure lock each) and sort that snapshot, stable. A comparator that
// reads the live treasures (two locks per comparison) is not used for a whole
// slice: a writer may change an entry's content in place under only its
// treasure guard while the sort runs, and a key that changes between
// comparisons makes the comparator inconsistent, so the sort can misplace
// entries whose keys did not change. With a snapshot the slice is ordered by
// the keys as read; an entry changed during the sort is re-filed by its own
// save.
type SortFunc func(ordered []treasure.Treasure)

// SnapshotSort sorts by the key get returns, the order CompareKey,
// CompareCreatedAt, CompareModifiedAt and CompareExpirationTime check with.
func SnapshotSort[T cmp.Ordered](get func(treasure.Treasure) T, desc bool) SortFunc {
	return func(ordered []treasure.Treasure) {
		type item struct {
			key T
			t   treasure.Treasure
		}
		items := make([]item, len(ordered))
		for i, t := range ordered {
			items[i] = item{key: get(t), t: t}
		}
		slices.SortStableFunc(items, func(a, b item) int {
			if desc {
				return cmp.Compare(b.key, a.key)
			}
			return cmp.Compare(a.key, b.key)
		})
		for i, it := range items {
			ordered[i] = it.t
		}
	}
}

// SnapshotSortValue sorts by the content value get returns, with the rules of
// CompareValue: a treasure whose content is not of the type is smaller than
// every value and ties with every other such treasure; cmp.Compare puts a
// float NaN before every other value.
func SnapshotSortValue[T cmp.Ordered](get func(treasure.Treasure) (T, error), desc bool) SortFunc {
	return func(ordered []treasure.Treasure) {
		type item struct {
			value   T
			isValue bool
			t       treasure.Treasure
		}
		items := make([]item, len(ordered))
		for i, t := range ordered {
			v, err := get(t)
			items[i] = item{value: v, isValue: err == nil, t: t}
		}
		asc := func(a, b item) int {
			switch {
			case !a.isValue && !b.isValue:
				return 0
			case !a.isValue:
				return -1
			case !b.isValue:
				return 1
			}
			return cmp.Compare(a.value, b.value)
		}
		slices.SortStableFunc(items, func(a, b item) int {
			if desc {
				return asc(b, a)
			}
			return asc(a, b)
		})
		for i, it := range items {
			ordered[i] = it.t
		}
	}
}

// AddAndSort adds d (a key already in the beacon keeps its object, like Add)
// and sorts the ordered slice with sortSlice, under one write lock. With Add
// followed by a separate sort a concurrent reader could get the entry
// appended at the end, out of order. Unlike Add it does not mark the beacon
// initialized.
func (b *beacon) AddAndSort(d treasure.Treasure, sortSlice SortFunc) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := d.GetKey()
	if _, ok := b.treasuresByKeys[key]; !ok {
		b.treasuresByKeys[key] = d
		if b.isOrdered {
			b.treasuresByOrder = append(b.treasuresByOrder, d)
		}
	}
	if b.isOrdered {
		sortSlice(b.treasuresByOrder)
	}
}

// SortWith sorts the ordered slice with sortSlice under the write lock; a
// beacon that keeps no order is left alone.
func (b *beacon) SortWith(sortSlice SortFunc) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.isOrdered {
		sortSlice(b.treasuresByOrder)
	}
}
