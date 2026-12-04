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

// blockOffsets returns the offset of every block of a clean file.
func blockOffsets(t *testing.T, hydPath string) []int64 {
	t.Helper()
	reader, err := v2.NewFileReader(hydPath)
	if err != nil {
		t.Fatalf("reader: %v", err)
	}
	defer reader.Close()
	blocks, err := reader.ReadAllBlocks()
	if err != nil {
		t.Fatalf("read blocks: %v", err)
	}
	offsets := make([]int64, 0, len(blocks))
	for _, b := range blocks {
		offsets = append(offsets, b.Offset)
	}
	return offsets
}

// requireWritableAfterRecovery writes n new keys into a swamp that loaded
// empty after a crash leftover and checks they load back from a clean file
// that carries the swamp name.
func requireWritableAfterRecovery(t *testing.T, swampPath, swampName string, n int) {
	t.Helper()
	hydPath := swampPath + ".hyd"
	writeRecoveryBatches(t, swampPath, swampName, 0, 1, n)
	loadAndCheck(t, swampPath, swampName, n)
	if got, st := readerStats(t, hydPath); st.Recovered() || got != n {
		t.Fatalf("file not clean after the first write: keys=%d stats=%+v", got, st)
	}
	reader, err := v2.NewFileReader(hydPath)
	if err != nil {
		t.Fatalf("reader: %v", err)
	}
	defer reader.Close()
	if got := reader.GetSwampName(); got != swampName {
		t.Fatalf("expected V3 swamp name %q, got %q", swampName, got)
	}
}

// F3 (i): a power loss after the block header reached the disk but before
// its body did can leave the body as zeros at its full length (XFS/ext4
// writeback). That is a torn write: nothing stored is lost with it.
func TestLoadFailure_V2_ZeroBodyBlock(t *testing.T) {
	zeroBody := func(t *testing.T, hydPath string, blockStart int64, end int) {
		t.Helper()
		data := mustReadFile(t, hydPath)
		if end <= 0 {
			end = len(data)
		}
		for i := blockStart + v2.BlockHeaderSize; i < int64(end); i++ {
			data[i] = 0
		}
		if err := os.WriteFile(hydPath, data, 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	t.Run("recoverable: first block body zero at full length", func(t *testing.T) {
		swampPath := filepath.Join(t.TempDir(), "zero-body-first")
		swampName := "test/loadfail/zero-body-first"
		hydPath := swampPath + ".hyd"
		writeSingleBlockSwamp(t, swampPath, swampName, 10)
		offsets := blockOffsets(t, hydPath)
		zeroBody(t, hydPath, offsets[0], 0)

		chron := NewV2WithName(swampPath, 10, swampName)
		chron.CreateDirectoryIfNotExists()
		bc := beacon.New()
		if err := chron.Load(bc); err != nil {
			t.Fatalf("a block whose body never reached the disk must load as an empty swamp: %v", err)
		}
		if bc.Count() != 0 {
			t.Fatalf("expected an empty swamp, got %d", bc.Count())
		}
		_ = chron.Close()
		requireWritableAfterRecovery(t, swampPath, swampName, 10)
	})

	t.Run("recoverable: last block body zero while other blocks are intact", func(t *testing.T) {
		swampPath := filepath.Join(t.TempDir(), "zero-body-last")
		swampName := "test/loadfail/zero-body-last"
		hydPath := swampPath + ".hyd"
		writeRecoveryBatches(t, swampPath, swampName, 0, 3, 10)
		offsets := blockOffsets(t, hydPath)
		zeroBody(t, hydPath, offsets[2], 0)
		loadAndCheck(t, swampPath, swampName, 20)
		if _, st := readerStats(t, hydPath); st.Recovered() {
			t.Fatalf("file not rewritten clean: %+v", st)
		}
	})

	t.Run("fatal: body only partly zero", func(t *testing.T) {
		swampPath := filepath.Join(t.TempDir(), "zero-body-partial")
		swampName := "test/loadfail/zero-body-partial"
		hydPath := swampPath + ".hyd"
		writeSingleBlockSwamp(t, swampPath, swampName, 10)
		offsets := blockOffsets(t, hydPath)
		// Every body byte but the last is zeroed: the body did reach the
		// disk in part, so this is no unwritten range.
		size := len(mustReadFile(t, hydPath))
		zeroBody(t, hydPath, offsets[0], size-1)
		data := mustReadFile(t, hydPath)
		if data[size-1] == 0 {
			data[size-1] = 0x5A
			if err := os.WriteFile(hydPath, data, 0o644); err != nil {
				t.Fatalf("write: %v", err)
			}
		}
		requireLoadFails(t, swampPath, swampName)
	})
}

// writeCutNameFile writes what createNewFile leaves when the process dies
// between the header write and the swamp name write: a fresh V3 header and
// the first nameBytes bytes of the name (zeros when zeroName).
func writeCutNameFile(t *testing.T, hydPath, swampName string, nameBytes int, zeroName bool) {
	t.Helper()
	h := v2.NewFileHeader()
	h.NameLength = uint16(len(swampName))
	data := h.Serialize()
	part := []byte(swampName[:nameBytes])
	if zeroName {
		part = make([]byte, nameBytes)
	}
	data = append(data, part...)
	if err := os.MkdirAll(filepath.Dir(hydPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(hydPath, data, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// F3 (ii): a crash between the header write and the swamp name write of a
// new file leaves a header and part of the name with nothing after it. It
// holds no data: the swamp loads empty and the first write recreates the
// file instead of appending after the cut name.
func TestLoadFailure_V2_CutSwampNameOfNewFile(t *testing.T) {
	const swampName = "test/loadfail/cut-name-new"
	for _, tc := range []struct {
		name      string
		nameBytes int
		zero      bool
	}{
		{"no name byte", 0, false},
		{"part of the name", 5, false},
		{"all but one name byte", len(swampName) - 1, false},
		{"zero name bytes", 7, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			swampPath := filepath.Join(t.TempDir(), "cut-name-new")
			hydPath := swampPath + ".hyd"
			writeCutNameFile(t, hydPath, swampName, tc.nameBytes, tc.zero)

			chron := NewV2WithName(swampPath, 10, swampName)
			chron.CreateDirectoryIfNotExists()
			bc := beacon.New()
			if err := chron.Load(bc); err != nil {
				t.Fatalf("a new file cut inside its swamp name must load as an empty swamp: %v", err)
			}
			if bc.Count() != 0 {
				t.Fatalf("expected an empty swamp, got %d", bc.Count())
			}
			chron.RegisterLiveCountFunction(bc.Count)
			var batch []treasure.Treasure
			for i := 0; i < 10; i++ {
				tr := makeTrendizzLikeTreasure(fmt.Sprintf("rec%05d.hu", i), i)
				batch = append(batch, tr)
				bc.Add(tr)
			}
			chron.Write(batch)
			if err := chron.Close(); err != nil {
				t.Fatalf("close: %v", err)
			}
			loadAndCheck(t, swampPath, swampName, 10)
			if got, st := readerStats(t, hydPath); st.Recovered() || got != 10 {
				t.Fatalf("file not clean: keys=%d stats=%+v", got, st)
			}
			reader, err := v2.NewFileReader(hydPath)
			if err != nil {
				t.Fatalf("reader: %v", err)
			}
			defer reader.Close()
			if got := reader.GetSwampName(); got != swampName {
				t.Fatalf("expected V3 swamp name %q, got %q", swampName, got)
			}
		})
	}

	t.Run("fatal: partial name of another swamp", func(t *testing.T) {
		swampPath := filepath.Join(t.TempDir(), "cut-name-other")
		hydPath := swampPath + ".hyd"
		writeCutNameFile(t, hydPath, swampName, len(swampName)-2, false)
		data := mustReadFile(t, hydPath)
		copy(data[v2.FileHeaderSize:], "xest")
		if err := os.WriteFile(hydPath, data, 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		requireLoadFails(t, swampPath, swampName)
	})
}

// F5: a complete block that fails its checksum is bit rot of stored data, not
// a torn write. Dropping it could bring back an older value or a deleted key,
// so the load fails even when the other blocks still hold live entries.
func TestLoadFailure_V2_BitRotWithLiveEntries(t *testing.T) {
	for _, tc := range []struct {
		name  string
		block int
	}{
		{"middle block", 1},
		{"last block", 2},
		{"first block", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			swampPath := filepath.Join(t.TempDir(), "bitrot")
			swampName := "test/loadfail/bitrot"
			hydPath := swampPath + ".hyd"
			writeRecoveryBatches(t, swampPath, swampName, 0, 3, 10)
			offsets := blockOffsets(t, hydPath)
			data := mustReadFile(t, hydPath)
			end := int64(len(data))
			if tc.block+1 < len(offsets) {
				end = offsets[tc.block+1]
			}
			data[end-1] ^= 0xFF
			if err := os.WriteFile(hydPath, data, 0o644); err != nil {
				t.Fatalf("write: %v", err)
			}
			requireLoadFails(t, swampPath, swampName)
		})
	}

	t.Run("recoverable: torn zero region in the middle", func(t *testing.T) {
		// A crash left zeros where a block was going to be, and a later
		// session appended after them: nothing stored is lost.
		swampPath := filepath.Join(t.TempDir(), "zero-middle")
		swampName := "test/loadfail/zero-middle"
		hydPath := swampPath + ".hyd"
		writeRecoveryBatches(t, swampPath, swampName, 0, 3, 10)
		offsets := blockOffsets(t, hydPath)
		spliceFile(t, hydPath, offsets[2], make([]byte, 300))
		loadAndCheck(t, swampPath, swampName, 30)
		if _, st := readerStats(t, hydPath); st.Recovered() {
			t.Fatalf("file not rewritten clean: %+v", st)
		}
	})
}
