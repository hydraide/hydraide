package chronicler

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/hydraide/hydraide/app/core/filesystem"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/beacon"
	v2 "github.com/hydraide/hydraide/app/core/hydra/swamp/chronicler/v2"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/metadata"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure"
)

// A .hyd file that cannot be read completely and correctly must never load as
// an empty swamp: Load reports the error, and the chronicler then refuses to
// write to or delete the file, so a write plus an emptying delete (the swamp's
// auto-destroy) cannot remove the data it could not read.

// writeSingleBlockSwamp writes n treasures in one Write and closes the
// chronicler, so the file holds exactly one block.
func writeSingleBlockSwamp(t *testing.T, swampPath, swampName string, n int) {
	t.Helper()
	writeRecoveryBatches(t, swampPath, swampName, 0, 1, n)
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

// requireLoadFails loads the swamp, expects ErrSwampLoadFailed and an empty
// beacon, then writes a treasure and destroys the chronicler (what a write
// followed by an emptying delete does) and checks the file is byte for byte
// unchanged.
func requireLoadFails(t *testing.T, swampPath, swampName string) {
	t.Helper()
	hydPath := swampPath + ".hyd"
	before := mustReadFile(t, hydPath)

	chron := NewV2WithName(swampPath, 10, swampName)
	chron.CreateDirectoryIfNotExists()
	bc := beacon.New()
	err := chron.Load(bc)
	if !errors.Is(err, ErrSwampLoadFailed) {
		t.Fatalf("expected ErrSwampLoadFailed, got %v", err)
	}
	if bc.Count() != 0 {
		t.Fatalf("a failed load must load nothing, got %d treasures", bc.Count())
	}
	requireFileUntouchedByWriteAndDestroy(t, chron, bc, hydPath, before)
}

func requireFileUntouchedByWriteAndDestroy(t *testing.T, chron Chronicler, bc beacon.Beacon, hydPath string, before []byte) {
	t.Helper()
	chron.RegisterLiveCountFunction(bc.Count)
	tr := makeTrendizzLikeTreasure("new-key.hu", 1)
	bc.Add(tr)
	chron.Write([]treasure.Treasure{tr})
	_ = chron.ForceCompaction()
	_ = chron.Close()
	chron.Destroy()

	after, err := os.ReadFile(hydPath)
	if err != nil {
		t.Fatalf("the swamp file must survive a write and a destroy after a failed load: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("the swamp file changed after a failed load (%d bytes before, %d after)", len(before), len(after))
	}
}

func TestLoadFailure_V2_UnreadableFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads files regardless of their permission bits")
	}
	swampPath := filepath.Join(t.TempDir(), "unreadable")
	swampName := "test/loadfail/unreadable"
	hydPath := swampPath + ".hyd"
	writeSingleBlockSwamp(t, swampPath, swampName, 10)
	before := mustReadFile(t, hydPath)

	if err := os.Chmod(hydPath, 0o000); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	chron := NewV2WithName(swampPath, 10, swampName)
	chron.CreateDirectoryIfNotExists()
	bc := beacon.New()
	err := chron.Load(bc)
	if !errors.Is(err, ErrSwampLoadFailed) {
		t.Fatalf("expected ErrSwampLoadFailed, got %v", err)
	}
	if bc.Count() != 0 {
		t.Fatalf("a failed load must load nothing, got %d", bc.Count())
	}
	chron.RegisterLiveCountFunction(bc.Count)
	tr := makeTrendizzLikeTreasure("new-key.hu", 1)
	bc.Add(tr)
	chron.Write([]treasure.Treasure{tr})
	_ = chron.Close()
	chron.Destroy()

	if err := os.Chmod(hydPath, 0o644); err != nil {
		t.Fatalf("the swamp file must survive a destroy after a failed load: %v", err)
	}
	if after := mustReadFile(t, hydPath); !bytes.Equal(before, after) {
		t.Fatalf("the swamp file changed after a failed load")
	}
	// Once readable again, every key is still there.
	loadAndCheck(t, swampPath, swampName, 10)
}

func TestLoadFailure_V2_CorruptFile(t *testing.T) {
	t.Run("only block fails its checksum", func(t *testing.T) {
		swampPath := filepath.Join(t.TempDir(), "corrupt-block")
		swampName := "test/loadfail/corrupt-block"
		writeSingleBlockSwamp(t, swampPath, swampName, 10)
		data := mustReadFile(t, swampPath+".hyd")
		data[len(data)-1] ^= 0xFF // complete block, wrong checksum: bit rot, not a torn write
		if err := os.WriteFile(swampPath+".hyd", data, 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		requireLoadFails(t, swampPath, swampName)
	})

	t.Run("invalid file header", func(t *testing.T) {
		swampPath := filepath.Join(t.TempDir(), "corrupt-header")
		swampName := "test/loadfail/corrupt-header"
		writeSingleBlockSwamp(t, swampPath, swampName, 10)
		data := mustReadFile(t, swampPath+".hyd")
		copy(data[0:4], "XXXX")
		if err := os.WriteFile(swampPath+".hyd", data, 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		requireLoadFails(t, swampPath, swampName)
	})

	t.Run("damage in the middle leaves no live entry", func(t *testing.T) {
		swampPath := filepath.Join(t.TempDir(), "corrupt-middle")
		swampName := "test/loadfail/corrupt-middle"
		hydPath := swampPath + ".hyd"
		writeSingleBlockSwamp(t, swampPath, swampName, 10)
		// A valid block after the damaged one that deletes nothing live: the
		// only data block is lost, so the swamp would come up empty.
		data := mustReadFile(t, hydPath)
		data[len(data)-1] ^= 0xFF
		h, d, err := v2.CompressEntries([]v2.Entry{{Operation: v2.OpDelete, Key: "absent"}})
		if err != nil {
			t.Fatalf("compress: %v", err)
		}
		data = append(append(data, h.Serialize()...), d...)
		if err := os.WriteFile(hydPath, data, 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		requireLoadFails(t, swampPath, swampName)
	})

	t.Run("valid block with an undecodable entry", func(t *testing.T) {
		swampPath := filepath.Join(t.TempDir(), "corrupt-entry")
		swampName := "test/loadfail/corrupt-entry"
		hydPath := swampPath + ".hyd"
		w, err := v2.NewFileWriterWithName(hydPath, v2.DefaultMaxBlockSize, swampName)
		if err != nil {
			t.Fatalf("writer: %v", err)
		}
		if err := w.WriteEntry(v2.Entry{Operation: v2.OpInsert, Key: "bad", Data: []byte("not a treasure")}); err != nil {
			t.Fatalf("write entry: %v", err)
		}
		if err := w.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		requireLoadFails(t, swampPath, swampName)
	})
}

func TestLoadFailure_V2_TruncatedFile(t *testing.T) {
	t.Run("fatal: cut inside the swamp name", func(t *testing.T) {
		swampPath := filepath.Join(t.TempDir(), "trunc-name")
		swampName := "test/loadfail/truncated-name"
		hydPath := swampPath + ".hyd"
		writeSingleBlockSwamp(t, swampPath, swampName, 10)
		if err := os.Truncate(hydPath, v2.FileHeaderSize+3); err != nil {
			t.Fatalf("truncate: %v", err)
		}
		requireLoadFails(t, swampPath, swampName)
	})

	// Recoverable variants: intentional crash recovery, unchanged. A torn last
	// block costs only that block; the other blocks load and the file is
	// rewritten clean.
	t.Run("recoverable: last block cut short", func(t *testing.T) {
		swampPath := filepath.Join(t.TempDir(), "trunc-tail")
		swampName := "test/loadfail/truncated-tail"
		hydPath := swampPath + ".hyd"
		writeRecoveryBatches(t, swampPath, swampName, 0, 3, 10)
		info, err := os.Stat(hydPath)
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		// Cut a few bytes off the last block: a block write cut short.
		if err := os.Truncate(hydPath, info.Size()-5); err != nil {
			t.Fatalf("truncate: %v", err)
		}
		chron := NewV2WithName(swampPath, 10, swampName)
		chron.CreateDirectoryIfNotExists()
		bc := beacon.New()
		if err := chron.Load(bc); err != nil {
			t.Fatalf("a torn last block must stay recoverable: %v", err)
		}
		if bc.Count() != 20 {
			t.Fatalf("expected the 20 keys of the two intact blocks, got %d", bc.Count())
		}
		_ = chron.Close()
		if _, st := readerStats(t, hydPath); st.Recovered() {
			t.Fatalf("file not rewritten clean: %+v", st)
		}
	})

	t.Run("recoverable: first block write cut short", func(t *testing.T) {
		for _, tail := range []string{"cut", "zeros"} {
			t.Run(tail, func(t *testing.T) {
				swampPath := filepath.Join(t.TempDir(), "trunc-first")
				swampName := "test/loadfail/truncated-first"
				hydPath := swampPath + ".hyd"
				writeSingleBlockSwamp(t, swampPath, swampName, 10)
				reader, err := v2.NewFileReader(hydPath)
				if err != nil {
					t.Fatalf("reader: %v", err)
				}
				start := reader.GetHeader().DataStartOffset()
				_ = reader.Close()
				data := mustReadFile(t, hydPath)
				if tail == "cut" {
					data = data[:len(data)-5]
				} else {
					for i := start; i < int64(len(data)); i++ {
						data[i] = 0
					}
				}
				if err := os.WriteFile(hydPath, data, 0o644); err != nil {
					t.Fatalf("write: %v", err)
				}
				chron := NewV2WithName(swampPath, 10, swampName)
				chron.CreateDirectoryIfNotExists()
				bc := beacon.New()
				if err := chron.Load(bc); err != nil {
					t.Fatalf("a torn first block write must load as an empty swamp: %v", err)
				}
				if bc.Count() != 0 {
					t.Fatalf("expected an empty swamp, got %d", bc.Count())
				}
				_ = chron.Close()
			})
		}
	})
}

func TestLoadFailure_V1_UnreadableChunk(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads files regardless of their permission bits")
	}
	swampPath := filepath.Join(t.TempDir(), "v1-swamp")
	newV1 := func() Chronicler {
		c := New(swampPath, 250*1024, 10, filesystem.New(), metadata.New(swampPath))
		c.CreateDirectoryIfNotExists()
		return c
	}
	chron := newV1()
	var batch []treasure.Treasure
	for i := 0; i < 10; i++ {
		batch = append(batch, makeTrendizzLikeTreasure(fmt.Sprintf("v1-%02d.hu", i), i))
	}
	chron.Write(batch)

	entries, err := os.ReadDir(swampPath)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	var chunks []string
	for _, e := range entries {
		if e.Name() != metadata.MetaFile && !e.IsDir() {
			chunks = append(chunks, filepath.Join(swampPath, e.Name()))
		}
	}
	if len(chunks) == 0 {
		t.Fatal("precondition: V1 wrote no chunk file")
	}
	for _, c := range chunks {
		if err := os.Chmod(c, 0o000); err != nil {
			t.Fatalf("chmod: %v", err)
		}
	}
	t.Cleanup(func() {
		for _, c := range chunks {
			_ = os.Chmod(c, 0o644)
		}
	})

	chron = newV1()
	bc := beacon.New()
	if err := chron.Load(bc); !errors.Is(err, ErrSwampLoadFailed) {
		t.Fatalf("expected ErrSwampLoadFailed, got %v", err)
	}
	if bc.Count() != 0 {
		t.Fatalf("a failed load must load nothing, got %d", bc.Count())
	}
	chron.Write([]treasure.Treasure{makeTrendizzLikeTreasure("new.hu", 1)})
	chron.Destroy()
	for _, c := range chunks {
		if _, err := os.Stat(c); err != nil {
			t.Fatalf("a V1 chunk file must survive a destroy after a failed load: %v", err)
		}
	}
}

// A chunk file that cannot be opened because it does not exist (a dangling
// symlink, a file removed between the folder listing and the open) wraps
// fs.ErrNotExist like a missing folder does. Only the missing folder is an
// empty swamp: this swamp folder holds data, so the load must fail and a
// destroy must keep every file.
func TestLoadFailure_V1_DanglingChunkLink(t *testing.T) {
	swampPath := filepath.Join(t.TempDir(), "v1-dangling")
	newV1 := func() Chronicler {
		c := New(swampPath, 250*1024, 10, filesystem.New(), metadata.New(swampPath))
		c.CreateDirectoryIfNotExists()
		return c
	}
	chron := newV1()
	var batch []treasure.Treasure
	for i := 0; i < 10; i++ {
		batch = append(batch, makeTrendizzLikeTreasure(fmt.Sprintf("v1-%02d.hu", i), i))
	}
	chron.Write(batch)

	dangling := filepath.Join(swampPath, "zz-dangling-chunk")
	if err := os.Symlink(filepath.Join(swampPath, "does-not-exist"), dangling); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	entries, err := os.ReadDir(swampPath)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() {
			files = append(files, filepath.Join(swampPath, e.Name()))
		}
	}
	if len(files) < 2 {
		t.Fatalf("precondition: expected a chunk file and the link, got %v", files)
	}

	chron = newV1()
	bc := beacon.New()
	if err := chron.Load(bc); !errors.Is(err, ErrSwampLoadFailed) {
		t.Fatalf("expected ErrSwampLoadFailed, got %v", err)
	}
	if bc.Count() != 0 {
		t.Fatalf("a failed load must load nothing, got %d", bc.Count())
	}
	chron.Write([]treasure.Treasure{makeTrendizzLikeTreasure("new.hu", 1)})
	chron.Destroy()
	for _, f := range files {
		if _, err := os.Lstat(f); err != nil {
			t.Fatalf("a V1 swamp file must survive a destroy after a failed load: %v", err)
		}
	}

	// Without the dangling link every key loads again.
	if err := os.Remove(dangling); err != nil {
		t.Fatalf("remove link: %v", err)
	}
	chron = newV1()
	bc = beacon.New()
	if err := chron.Load(bc); err != nil {
		t.Fatalf("load after removing the link: %v", err)
	}
	if bc.Count() != 10 {
		t.Fatalf("expected the 10 keys back, got %d", bc.Count())
	}
}

// A swamp folder that does not exist is still an empty swamp, not an error.
func TestLoad_V1_MissingFolderIsEmpty(t *testing.T) {
	swampPath := filepath.Join(t.TempDir(), "v1-never-written")
	c := New(swampPath, 250*1024, 10, filesystem.New(), metadata.New(swampPath))
	bc := beacon.New()
	if err := c.Load(bc); err != nil {
		t.Fatalf("a missing folder must load as an empty swamp: %v", err)
	}
	if bc.Count() != 0 {
		t.Fatalf("expected an empty swamp, got %d", bc.Count())
	}
}
