package chronicler

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/hydraide/hydraide/app/core/hydra/swamp/beacon"
	v2 "github.com/hydraide/hydraide/app/core/hydra/swamp/chronicler/v2"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure"
)

// Damage of stored data that appears after a successful Load (bit rot on a
// block the walk now skips) must not be dropped by a compaction: the rewrite
// is refused, the file kept, and the chronicler's writes still reach the disk.

// loadedFragmentedSwamp builds a file of three blocks that each rewrite the
// same 10 keys (fragmentation 2/3), loads it into a chronicler with inline
// compaction on, and then damages the checksum of the middle block on disk.
// Returns the chronicler, its live-key tracker, the file path, the damaged
// offset and the file bytes right after the damage.
func loadedFragmentedSwamp(t *testing.T) (*chroniclerV2, *liveTracker, string, int64, []byte) {
	t.Helper()
	swampPath := filepath.Join(t.TempDir(), "compact-damage")
	hydPath := swampPath + ".hyd"
	keys := make([]string, 10)
	for i := range keys {
		keys[i] = fmt.Sprintf("key-%02d", i)
	}
	for cycle := 0; cycle < 3; cycle++ {
		chron := NewV2WithName(swampPath, 10, "test/compact/damage")
		chron.CreateDirectoryIfNotExists()
		chron.(*chroniclerV2).compactionOnSave = false
		_ = chron.Load(beacon.New())
		batch := make([]treasure.Treasure, 0, len(keys))
		for _, k := range keys {
			batch = append(batch, makeTreasure(k, fmt.Sprintf("v-%d", cycle)))
		}
		chron.Write(batch)
		if err := chron.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
	}
	offsets := blockOffsets(t, hydPath)
	if len(offsets) != 3 {
		t.Fatalf("expected 3 blocks, got %d", len(offsets))
	}

	chron := NewV2WithName(swampPath, 10, "test/compact/damage").(*chroniclerV2)
	chron.CreateDirectoryIfNotExists()
	chron.maxFileSizeForLoadCompact = 1 // no self-heal compaction in Load
	bc := beacon.New()
	if err := chron.Load(bc); err != nil {
		t.Fatalf("load: %v", err)
	}
	tracker := newLiveTracker()
	for _, k := range keys {
		tracker.insert(k)
	}
	chron.RegisterLiveCountFunction(tracker.count)
	chron.minEntriesForCompact = 1

	damaged := offsets[1] + 10 // checksum field of the middle block
	f, err := os.OpenFile(hydPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	b := make([]byte, 1)
	if _, err := f.ReadAt(b, damaged); err != nil {
		t.Fatalf("read: %v", err)
	}
	b[0] ^= 0xFF
	if _, err := f.WriteAt(b, damaged); err != nil {
		t.Fatalf("write: %v", err)
	}
	_ = f.Close()
	return chron, tracker, hydPath, damaged, mustReadFile(t, hydPath)
}

func requireNoCompactTemp(t *testing.T, hydPath string) {
	t.Helper()
	if _, err := os.Stat(hydPath + ".compact"); !os.IsNotExist(err) {
		t.Fatalf("a compaction temp file was left behind: %v", err)
	}
}

func TestForceCompaction_RefusesBitRot(t *testing.T) {
	chron, _, hydPath, _, before := loadedFragmentedSwamp(t)

	if err := chron.ForceCompaction(); !errors.Is(err, v2.ErrNonTornDamage) {
		t.Fatalf("expected ErrNonTornDamage, got %v", err)
	}
	if after := mustReadFile(t, hydPath); !bytes.Equal(before, after) {
		t.Fatalf("the damaged file changed")
	}
	requireNoCompactTemp(t, hydPath)
	if err := chron.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if after := mustReadFile(t, hydPath); !bytes.Equal(before, after) {
		t.Fatalf("the damaged file changed on close")
	}
}

// The inline compaction (Write and Close) is refused too; the Write's data
// still reaches the disk and the Close finishes without an error.
func TestInlineCompaction_RefusesBitRotKeepsWrites(t *testing.T) {
	chron, tracker, hydPath, damaged, before := loadedFragmentedSwamp(t)

	var batch []treasure.Treasure
	for i := 0; i < 5; i++ {
		k := fmt.Sprintf("new-%02d", i)
		tracker.insert(k)
		batch = append(batch, makeTreasure(k, "fresh"))
	}
	chron.Write(batch) // 20 of 35 entries dead: triggers the inline compaction
	if err := chron.Close(); err != nil {
		t.Fatalf("close must finish: %v", err)
	}
	if !chron.damageFound {
		t.Fatalf("the refused compaction must stop further inline attempts")
	}
	requireNoCompactTemp(t, hydPath)

	after := mustReadFile(t, hydPath)
	if len(after) <= len(before) {
		t.Fatalf("the new block was not appended (%d bytes before, %d after)", len(before), len(after))
	}
	// Everything after the file header is kept as it was (the header only
	// gets its counters updated), the damaged byte included.
	if !bytes.Equal(before[v2.FileHeaderSize:], after[v2.FileHeaderSize:len(before)]) || after[damaged] != before[damaged] {
		t.Fatalf("the damaged part of the file was rewritten")
	}
	n, st := readerStats(t, hydPath)
	if st.SkippedRegions != 1 {
		t.Fatalf("the damaged block must still be in the file: %+v", st)
	}
	if n != 15 {
		t.Fatalf("expected the 10 old and 5 new keys readable, got %d", n)
	}
}
