package chronicler

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hydraide/hydraide/app/core/hydra/swamp/beacon"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure/guard"
)

// TestV2Write_RecreatesAMissingFolder covers the hardening of PLAN 6.18. The
// folder of a swamp is created when the swamp is summoned, but the writer
// opens lazily, up to a write interval later. When the folder was gone by
// then, creating the file failed with "no such file or directory" and the
// whole flush was dropped. The writer now creates the folder first, and the
// written value loads back.
func TestV2Write_RecreatesAMissingFolder(t *testing.T) {
	hashFolder := filepath.Join(t.TempDir(), "1", "aaa", "bbb", "ccc")
	swampPath := filepath.Join(hashFolder, "swampfile")
	chron := NewV2WithName(swampPath, 3, "test/missing-folder/swamp")
	chron.CreateDirectoryIfNotExists()
	b := beacon.New()
	if err := chron.Load(b); err != nil {
		t.Fatalf("load: %v", err)
	}
	chron.RegisterLiveCountFunction(b.Count)

	// the folder disappears before the first write opens the file
	if err := os.RemoveAll(filepath.Dir(filepath.Dir(hashFolder))); err != nil {
		t.Fatalf("remove folder: %v", err)
	}

	tr := treasure.New(func(treasure.Treasure, guard.ID) treasure.TreasureStatus { return treasure.StatusNew })
	gid := tr.StartTreasureGuard(true, guard.BodyAuthID)
	tr.BodySetKey(gid, "k")
	tr.SetContentString(gid, "v")
	tr.ReleaseTreasureGuard(gid)
	b.Add(tr)

	chron.Write([]treasure.Treasure{tr})
	if err := chron.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	reloaded := NewV2WithName(swampPath, 3, "test/missing-folder/swamp")
	rb := beacon.New()
	if err := reloaded.Load(rb); err != nil {
		t.Fatalf("reload: %v", err)
	}
	got := rb.Get("k")
	if got == nil {
		t.Fatal("the flush into a missing folder was dropped")
	}
	if v, _ := got.GetContentString(); v != "v" {
		t.Fatalf("reloaded value %q, want %q", v, "v")
	}
}
