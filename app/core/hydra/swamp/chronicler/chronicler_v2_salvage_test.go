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
)

// SalvageFile is the operator's explicit way back for a swamp that Load
// refuses because a stored block is damaged: it backs the file up, rewrites
// it from the valid blocks and reports what it dropped.
func TestSalvageFile_RecoversRefusedSwamp(t *testing.T) {
	swampPath := filepath.Join(t.TempDir(), "salvage")
	swampName := "test/salvage/swamp"
	hydPath := swampPath + ".hyd"
	writeRecoveryBatches(t, swampPath, swampName, 0, 3, 10)
	offsets := blockOffsets(t, hydPath)
	data := mustReadFile(t, hydPath)
	// Bit rot in the checksum field of the middle block (keys 10..19): the
	// block is complete and its data still decodes, the checksum fails.
	data[offsets[1]+10] ^= 0xFF
	if err := os.WriteFile(hydPath, data, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	chron := NewV2WithName(swampPath, 10, swampName)
	if err := chron.Load(beacon.New()); !errors.Is(err, ErrSwampLoadFailed) {
		t.Fatalf("precondition: the damaged swamp must be refused, got %v", err)
	}

	report, err := v2.SalvageFile(hydPath, 0)
	if err != nil {
		t.Fatalf("salvage: %v", err)
	}
	if !report.Rewritten || report.BackupPath == "" {
		t.Fatalf("expected a rewrite with a backup, got %+v", report)
	}
	if backup := mustReadFile(t, report.BackupPath); !bytes.Equal(backup, data) {
		t.Fatalf("the backup must be the damaged file byte for byte")
	}
	if report.SwampName != swampName || report.LiveEntries != 20 {
		t.Fatalf("unexpected report: %+v", report)
	}
	if len(report.Dropped) != 1 {
		t.Fatalf("expected one dropped region, got %+v", report.Dropped)
	}
	d := report.Dropped[0]
	if d.Tail || d.TornWrite || d.Offset != offsets[1] || d.Length != offsets[2]-offsets[1] || d.DeclaredEntries != 10 || report.DroppedEntries != 10 {
		t.Fatalf("unexpected dropped region: %+v", d)
	}
	if len(d.Entries) != 10 {
		t.Fatalf("expected the 10 keys of the damaged block in the report, got %d", len(d.Entries))
	}
	for i, e := range d.Entries {
		if want := fmt.Sprintf("rec%05d.hu", 10+i); e.Key != want {
			t.Fatalf("dropped entry %d: key %q, want %q", i, e.Key, want)
		}
	}

	// The salvaged file loads with the keys of the intact blocks.
	chron = NewV2WithName(swampPath, 10, swampName)
	bc := beacon.New()
	if err := chron.Load(bc); err != nil {
		t.Fatalf("load after salvage: %v", err)
	}
	if bc.Count() != 20 {
		t.Fatalf("expected 20 keys after salvage, got %d", bc.Count())
	}
	for _, i := range []int{0, 9, 20, 29} {
		if bc.Get(fmt.Sprintf("rec%05d.hu", i)) == nil {
			t.Fatalf("key %d missing after salvage", i)
		}
	}
	_ = chron.Close()
	if _, st := readerStats(t, hydPath); st.Recovered() {
		t.Fatalf("salvaged file is not clean: %+v", st)
	}
}

// A clean file is left untouched and no backup is written.
func TestSalvageFile_CleanFileUntouched(t *testing.T) {
	swampPath := filepath.Join(t.TempDir(), "salvage-clean")
	swampName := "test/salvage/clean"
	hydPath := swampPath + ".hyd"
	writeRecoveryBatches(t, swampPath, swampName, 0, 2, 10)
	before := mustReadFile(t, hydPath)

	report, err := v2.SalvageFile(hydPath, 0)
	if err != nil {
		t.Fatalf("salvage: %v", err)
	}
	if report.Rewritten || report.BackupPath != "" || len(report.Dropped) != 0 || report.LiveEntries != 20 {
		t.Fatalf("a clean file must stay untouched: %+v", report)
	}
	if after := mustReadFile(t, hydPath); !bytes.Equal(before, after) {
		t.Fatalf("a clean file changed")
	}
	entries, err := os.ReadDir(filepath.Dir(hydPath))
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected only the swamp file in its folder, got %d entries", len(entries))
	}
}
