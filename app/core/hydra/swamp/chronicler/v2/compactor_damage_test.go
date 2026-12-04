package v2

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// A rewrite from the skipping block walk must never drop damage of stored
// data: a torn write may go, a complete block that fails its checksum (bit
// rot) aborts the rewrite and leaves the file byte for byte as it was.

// writeDamageTestFile writes three blocks: inserts of k00..k09, updates of
// the same keys (fragmentation 1/3, above the 0.3 default threshold) and
// inserts of k10..k19. Returns the block offsets.
func writeDamageTestFile(t *testing.T, path string) []int64 {
	t.Helper()
	w, err := NewFileWriterWithName(path, DefaultMaxBlockSize, "test/compact/damage")
	if err != nil {
		t.Fatalf("writer: %v", err)
	}
	batch := func(from, to int, val string) {
		for i := from; i < to; i++ {
			if err := w.WriteEntry(Entry{Operation: OpInsert, Key: fmt.Sprintf("k%02d", i), Data: []byte(val)}); err != nil {
				t.Fatalf("write: %v", err)
			}
		}
		if err := w.Flush(); err != nil {
			t.Fatalf("flush: %v", err)
		}
	}
	batch(0, 10, "old")
	batch(0, 10, "new")
	batch(10, 20, "new")
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	r, err := NewFileReader(path)
	if err != nil {
		t.Fatalf("reader: %v", err)
	}
	defer r.Close()
	blocks, err := r.ReadAllBlocks()
	if err != nil {
		t.Fatalf("blocks: %v", err)
	}
	if len(blocks) != 3 {
		t.Fatalf("expected 3 blocks, got %d", len(blocks))
	}
	return []int64{blocks[0].Offset, blocks[1].Offset, blocks[2].Offset}
}

// flipMiddleChecksum damages the checksum field of the middle block (the
// updates): a complete block with a bad checksum. Dropping it would bring
// back the old values of k00..k09.
func flipMiddleChecksum(t *testing.T, path string, offsets []int64) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	data[offsets[1]+10] ^= 0xFF
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	return data
}

func requireUnchangedNoTemp(t *testing.T, path string, before []byte) {
	t.Helper()
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("the damaged file changed (%d bytes before, %d after)", len(before), len(after))
	}
	if _, err := os.Stat(path + ".compact"); !os.IsNotExist(err) {
		t.Fatalf("a compaction temp file was left behind: %v", err)
	}
}

func TestCompact_RefusesBitRot(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(c *Compactor) (*CompactionResult, error)
	}{
		{"Compact", func(c *Compactor) (*CompactionResult, error) { return c.Compact() }},
		{"ForceCompact", func(c *Compactor) (*CompactionResult, error) { return c.ForceCompact() }},
		{"CompactIfNeeded", func(c *Compactor) (*CompactionResult, error) { return c.CompactIfNeeded() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "damaged.hyd")
			before := flipMiddleChecksum(t, path, writeDamageTestFile(t, path))

			result, err := tc.run(NewCompactor(path, DefaultMaxBlockSize, 0))
			if !errors.Is(err, ErrNonTornDamage) {
				t.Fatalf("expected ErrNonTornDamage, got %v", err)
			}
			var de *DamageError
			if !errors.As(err, &de) || de.Tail {
				t.Fatalf("expected a middle region in the error, got %v", err)
			}
			if result != nil && result.Compacted {
				t.Fatalf("a refused rewrite must not report a compaction: %+v", result)
			}
			requireUnchangedNoTemp(t, path, before)
		})
	}
}

func TestCompact_TornTailStillCompacts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "torn.hyd")
	writeDamageTestFile(t, path)
	h, d, err := CompressEntries([]Entry{{Operation: OpInsert, Key: "lost", Data: []byte("lost")}})
	if err != nil {
		t.Fatalf("compress: %v", err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	_, _ = f.Write(append(h.Serialize(), d[:len(d)/2]...))
	_ = f.Close()

	result, err := NewCompactor(path, DefaultMaxBlockSize, 0).Compact()
	if err != nil {
		t.Fatalf("a torn tail must not stop the compaction: %v", err)
	}
	if !result.Compacted {
		t.Fatalf("expected a compaction, got %+v", result)
	}
	r, err := NewFileReader(path)
	if err != nil {
		t.Fatalf("reader: %v", err)
	}
	defer r.Close()
	index, _, err := r.LoadIndex()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(index) != 20 || string(index["k00"]) != "new" || r.RecoveryStats().Recovered() {
		t.Fatalf("unexpected result: %d keys, k00=%q, stats %+v", len(index), index["k00"], r.RecoveryStats())
	}
}

// CompactDirectory reports the damaged file and still compacts the others.
func TestCompactDirectory_DamagedFileReportedOthersCompacted(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.hyd")
	good := filepath.Join(dir, "good.hyd")
	before := flipMiddleChecksum(t, bad, writeDamageTestFile(t, bad))
	writeDamageTestFile(t, good)

	results, err := CompactDirectory(dir, DefaultMaxBlockSize, 0.3)
	if err != nil {
		t.Fatalf("CompactDirectory: %v", err)
	}
	if r := results[bad]; r == nil || !errors.Is(r.Error, ErrNonTornDamage) {
		t.Fatalf("expected the damaged file reported with ErrNonTornDamage, got %+v", r)
	}
	if r := results[good]; r == nil || r.Error != nil || !r.Compacted {
		t.Fatalf("expected the healthy file compacted, got %+v", r)
	}
	requireUnchangedNoTemp(t, bad, before)
}
