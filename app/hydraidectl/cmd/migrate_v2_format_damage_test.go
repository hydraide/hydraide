package cmd

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	v2 "github.com/hydraide/hydraide/app/core/hydra/swamp/chronicler/v2"
)

// writeOldV2File writes a V2-format file (name in an OpMetadata entry) with
// three blocks: k00..k09, updates of the same keys, k10..k19. Returns the
// block offsets.
func writeOldV2File(t *testing.T, path string) []int64 {
	t.Helper()
	h := v2.NewFileHeader()
	h.Version = v2.Version2
	h.NameLength = 0
	hb := h.Serialize()
	binary.LittleEndian.PutUint16(hb[4:6], v2.Version2)
	if err := os.WriteFile(path, hb, 0o644); err != nil {
		t.Fatalf("write header: %v", err)
	}
	w, err := v2.NewFileWriter(path, v2.DefaultMaxBlockSize)
	if err != nil {
		t.Fatalf("writer: %v", err)
	}
	if err := w.WriteEntry(v2.Entry{Operation: v2.OpMetadata, Key: v2.MetadataEntryKey, Data: []byte("test/fmt/damage")}); err != nil {
		t.Fatalf("meta: %v", err)
	}
	batch := func(from, to int, val string) {
		for i := from; i < to; i++ {
			if err := w.WriteEntry(v2.Entry{Operation: v2.OpInsert, Key: fmt.Sprintf("k%02d", i), Data: []byte(val)}); err != nil {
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
	r, err := v2.NewFileReader(path)
	if err != nil {
		t.Fatalf("reader: %v", err)
	}
	defer r.Close()
	blocks, err := r.ReadAllBlocks()
	if err != nil || len(blocks) != 3 {
		t.Fatalf("expected 3 blocks, got %d (%v)", len(blocks), err)
	}
	return []int64{blocks[0].Offset, blocks[1].Offset, blocks[2].Offset}
}

// The V2 format migration rewrites the file from the skipping walk: a
// damaged stored block must fail the file and leave it as it was.
func TestMigrateFileV2Format_RefusesBitRot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.hyd")
	offsets := writeOldV2File(t, path)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	data[offsets[1]+10] ^= 0xFF // checksum of the updates block
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	_, _, _, err = migrateFileV2Format(path)
	if !errors.Is(err, v2.ErrNonTornDamage) {
		t.Fatalf("expected ErrNonTornDamage, got %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(data, after) {
		t.Fatalf("the damaged file changed")
	}
	if _, err := os.Stat(path + ".fmtmigrate"); !os.IsNotExist(err) {
		t.Fatalf("a temp file was left behind: %v", err)
	}
}

func TestMigrateFileV2Format_TornTailStillMigrates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.hyd")
	writeOldV2File(t, path)
	h, d, err := v2.CompressEntries([]v2.Entry{{Operation: v2.OpInsert, Key: "lost", Data: []byte("lost")}})
	if err != nil {
		t.Fatalf("compress: %v", err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	_, _ = f.Write(append(h.Serialize(), d[:len(d)/2]...))
	_ = f.Close()

	if _, _, upgraded, err := migrateFileV2Format(path); err != nil || !upgraded {
		t.Fatalf("a torn tail must not stop the migration: upgraded=%v err=%v", upgraded, err)
	}
	r, err := v2.NewFileReader(path)
	if err != nil {
		t.Fatalf("reader: %v", err)
	}
	defer r.Close()
	index, name, err := r.LoadIndex()
	if err != nil || !r.GetHeader().IsV3() || name != "test/fmt/damage" || len(index) != 20 || string(index["k00"]) != "new" {
		t.Fatalf("unexpected result: v3=%v name=%q keys=%d k00=%q err=%v", r.GetHeader().IsV3(), name, len(index), index["k00"], err)
	}
}

// hydraidectl compact reports a damaged file as failed and leaves it as it
// was (the run goes on with the other files, see runCompaction).
func TestCompactSwamp_RefusesBitRot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.hyd")
	offsets := writeOldV2File(t, path)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	data[offsets[1]+10] ^= 0xFF
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	result := compactSwamp(path, 0.01)
	if !errors.Is(result.Error, v2.ErrNonTornDamage) {
		t.Fatalf("expected ErrNonTornDamage, got %+v", result)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(data, after) {
		t.Fatalf("the damaged file changed")
	}
	if _, err := os.Stat(path + ".compact"); !os.IsNotExist(err) {
		t.Fatalf("a temp file was left behind: %v", err)
	}
}
