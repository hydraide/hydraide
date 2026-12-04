package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v2 "github.com/hydraide/hydraide/app/core/hydra/swamp/chronicler/v2"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure/guard"
)

// oldTime is an mtime far outside the "recently written" window.
var oldTime = time.Now().Add(-time.Hour)

func treasureBytes(t *testing.T, key string, i int) []byte {
	t.Helper()
	tr := treasure.New(nil)
	gid := tr.StartTreasureGuard(false, guard.BodyAuthID)
	defer tr.ReleaseTreasureGuard(gid)
	tr.BodySetKey(gid, key)
	tr.SetContentString(gid, fmt.Sprintf("payload-%d-%s", i, strings.Repeat("x", 40)))
	b, err := tr.ConvertToByte(gid)
	if err != nil {
		t.Fatalf("ConvertToByte: %v", err)
	}
	return b
}

func inserts(t *testing.T, from, n int) []v2.Entry {
	t.Helper()
	out := make([]v2.Entry, 0, n)
	for i := from; i < from+n; i++ {
		k := fmt.Sprintf("key-%04d", i)
		out = append(out, v2.Entry{Operation: v2.OpInsert, Key: k, Data: treasureBytes(t, k, i)})
	}
	return out
}

func deletes(from, n int) []v2.Entry {
	out := make([]v2.Entry, 0, n)
	for i := from; i < from+n; i++ {
		out = append(out, v2.Entry{Operation: v2.OpDelete, Key: fmt.Sprintf("key-%04d", i)})
	}
	return out
}

// writeSwamp writes each batch as its own block with the real V2 writer and
// sets an old mtime. It returns the start offset of every block.
func writeSwamp(t *testing.T, path, name string, batches ...[]v2.Entry) []int64 {
	t.Helper()
	fw, err := v2.NewFileWriterWithName(path, v2.DefaultMaxBlockSize, name)
	if err != nil {
		t.Fatalf("writer: %v", err)
	}
	var offsets []int64
	for _, b := range batches {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		offsets = append(offsets, fi.Size())
		if err := fw.WriteEntries(b); err != nil {
			t.Fatalf("write: %v", err)
		}
		if err := fw.Flush(); err != nil {
			t.Fatalf("flush: %v", err)
		}
	}
	if err := fw.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	setOld(t, path)
	return offsets
}

func setOld(t *testing.T, path string) {
	t.Helper()
	if err := os.Chtimes(path, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
}

func appendBytes(t *testing.T, path string, b []byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(b); err != nil {
		t.Fatal(err)
	}
	f.Close()
	setOld(t, path)
}

func flipByte(t *testing.T, path string, off int64) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[off] ^= 0xFF
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	setOld(t, path)
}

// blockHeaderAt returns the block header stored at off.
func blockHeaderAt(t *testing.T, path string, off int64) v2.BlockHeader {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var bh v2.BlockHeader
	if err := bh.Deserialize(data[off : off+v2.BlockHeaderSize]); err != nil {
		t.Fatal(err)
	}
	return bh
}

// fixture is one synthetic file with its expected outcome.
type fixture struct {
	name      string
	class     string
	tail      string
	live      int
	noteHas   string
	recent    bool // leave the mtime fresh
	crossRead bool // compare live count and skip stats with v2.FileReader
}

// buildFixtures writes one file per case into dir and returns the cases.
func buildFixtures(t *testing.T, dir string) []fixture {
	t.Helper()
	var fx []fixture
	p := func(n string) string { return filepath.Join(dir, n+".hyd") }

	// OK: three blocks, the third deletes five keys.
	writeSwamp(t, p("ok"), "test/ok/swamp", inserts(t, 0, 10), inserts(t, 10, 10), deletes(0, 5))
	fx = append(fx, fixture{name: "ok", class: ClassOK, tail: TailClean, live: 15, crossRead: true})

	// OK, empty swamp: header and name only.
	writeSwamp(t, p("ok_empty"), "test/ok/empty")
	fx = append(fx, fixture{name: "ok_empty", class: ClassOK, tail: TailClean, live: 0, crossRead: true})

	// OK, legacy V2 file: name in an OpMetadata entry.
	writeV2File(t, p("ok_v2"), "test/ok/v2", inserts(t, 0, 4))
	fx = append(fx, fixture{name: "ok_v2", class: ClassOK, tail: TailClean, live: 4, crossRead: true})

	// TORN_TAIL_ONLY, all zero bytes after the last block.
	writeSwamp(t, p("torn_zero"), "t/z", inserts(t, 0, 5))
	appendBytes(t, p("torn_zero"), make([]byte, 300))
	fx = append(fx, fixture{name: "torn_zero", class: ClassTornTailOnly, tail: TailAllZero, live: 5, crossRead: true})

	// TORN_TAIL_ONLY, fewer bytes than a block header.
	writeSwamp(t, p("torn_short"), "t/s", inserts(t, 0, 5))
	appendBytes(t, p("torn_short"), []byte{1, 2, 3, 4, 5, 6, 7})
	fx = append(fx, fixture{name: "torn_short", class: ClassTornTailOnly, tail: TailShortHeader, live: 5, crossRead: true})

	// TORN_TAIL_ONLY, a block cut short at EOF (crash leftover, old mtime).
	off := writeSwamp(t, p("torn_cut"), "t/c", inserts(t, 0, 5), inserts(t, 5, 5))
	truncateInside(t, p("torn_cut"), off[1])
	fx = append(fx, fixture{name: "torn_cut", class: ClassTornTailOnly, tail: TailPastEOF, live: 5, crossRead: true})

	// TORN_TAIL_ONLY, the same with a fresh mtime: an append in progress.
	off = writeSwamp(t, p("torn_recent"), "t/r", inserts(t, 0, 5), inserts(t, 5, 5))
	truncateInside(t, p("torn_recent"), off[1])
	fx = append(fx, fixture{name: "torn_recent", class: ClassTornTailOnly, tail: TailPastEOF, live: 5, recent: true, noteHas: "recently written", crossRead: true})

	// TORN_TAIL_ONLY, a plausible header whose body is all zero.
	off = writeSwamp(t, p("torn_zerobody"), "t/zb", inserts(t, 0, 5), inserts(t, 5, 5))
	zeroBody(t, p("torn_zerobody"), off[1])
	fx = append(fx, fixture{name: "torn_zerobody", class: ClassTornTailOnly, tail: TailZeroBody, live: 5, crossRead: true})

	// TORN_TAIL_ONLY with no live entry: a first write cut short.
	off = writeSwamp(t, p("torn_nolive"), "t/n", inserts(t, 0, 5))
	truncateInside(t, p("torn_nolive"), off[0])
	fx = append(fx, fixture{name: "torn_nolive", class: ClassTornTailOnly, tail: TailPastEOF, live: 0, noteHas: "empty swamp", crossRead: true})

	// MIDFILE_BAD_BLOCK_WITH_LIVE: the middle block fails its checksum.
	off = writeSwamp(t, p("mid_live"), "t/ml", inserts(t, 0, 5), inserts(t, 5, 5), inserts(t, 10, 5))
	flipByte(t, p("mid_live"), off[1]+v2.BlockHeaderSize+3)
	fx = append(fx, fixture{name: "mid_live", class: ClassMidfileBadBlockLive, tail: TailClean, live: 10, noteHas: "checksum mismatch", crossRead: true})

	// MIDFILE_BAD_BLOCK_NO_LIVE: damaged middle block, the last block deletes everything.
	off = writeSwamp(t, p("mid_nolive"), "t/mn", inserts(t, 0, 5), inserts(t, 5, 5), deletes(0, 5))
	flipByte(t, p("mid_nolive"), off[1]+v2.BlockHeaderSize+3)
	fx = append(fx, fixture{name: "mid_nolive", class: ClassMidfileBadBlockNoLive, tail: TailClean, live: 0, crossRead: true})

	// UNDECODABLE_ENTRY: a live entry whose data is no treasure.
	bad := []v2.Entry{{Operation: v2.OpInsert, Key: "broken", Data: []byte("this is not gob")}}
	writeSwamp(t, p("undecodable"), "t/u", inserts(t, 0, 3), bad)
	fx = append(fx, fixture{name: "undecodable", class: ClassUndecodableEntry, tail: TailClean, live: 4, crossRead: true})

	// OK although a dead entry does not decode (Load never decodes it).
	writeSwamp(t, p("undecodable_dead"), "t/ud", bad, inserts(t, 0, 3), []v2.Entry{{Operation: v2.OpDelete, Key: "broken"}})
	fx = append(fx, fixture{name: "undecodable_dead", class: ClassOK, tail: TailClean, live: 3, noteHas: "0 of them live", crossRead: true})

	// TAIL_GARBAGE: the last block is complete but fails its checksum.
	off = writeSwamp(t, p("tail_garbage"), "t/tg", inserts(t, 0, 5), inserts(t, 5, 5))
	flipByte(t, p("tail_garbage"), off[1]+v2.BlockHeaderSize+3)
	fx = append(fx, fixture{name: "tail_garbage", class: ClassTailGarbage, tail: TailGarbage, live: 5, crossRead: true})

	// FATAL_HEADER: bad magic.
	writeSwamp(t, p("hdr_magic"), "t/hm", inserts(t, 0, 2))
	flipByte(t, p("hdr_magic"), 0)
	fx = append(fx, fixture{name: "hdr_magic", class: ClassFatalHeader})

	// FATAL_HEADER: unsupported version.
	writeSwamp(t, p("hdr_version"), "t/hv", inserts(t, 0, 2))
	flipByte(t, p("hdr_version"), 4)
	fx = append(fx, fixture{name: "hdr_version", class: ClassFatalHeader})

	// FATAL_HEADER: the V3 swamp name is cut short at EOF.
	writeSwamp(t, p("hdr_name"), "a/rather/long/swamp/name", nil)
	if err := os.Truncate(p("hdr_name"), v2.FileHeaderSize+5); err != nil {
		t.Fatal(err)
	}
	setOld(t, p("hdr_name"))
	fx = append(fx, fixture{name: "hdr_name", class: ClassFatalHeader})

	// EMPTY_FILE: zero bytes, and a partial header.
	if err := os.WriteFile(p("empty0"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	setOld(t, p("empty0"))
	fx = append(fx, fixture{name: "empty0", class: ClassEmptyFile})
	if err := os.WriteFile(p("empty_partial"), []byte("HYDR\x03\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	setOld(t, p("empty_partial"))
	fx = append(fx, fixture{name: "empty_partial", class: ClassEmptyFile})

	// UNREADABLE: no read permission (skipped as root, who can read anything).
	if os.Geteuid() != 0 {
		writeSwamp(t, p("unreadable"), "t/x", inserts(t, 0, 2))
		if err := os.Chmod(p("unreadable"), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(p("unreadable"), 0o644) })
		fx = append(fx, fixture{name: "unreadable", class: ClassUnreadable})
	}

	for _, f := range fx {
		if f.recent {
			now := time.Now()
			if err := os.Chtimes(p(f.name), now, now); err != nil {
				t.Fatal(err)
			}
		}
	}
	return fx
}

// truncateInside cuts the block at blockOff in the middle of its body.
func truncateInside(t *testing.T, path string, blockOff int64) {
	t.Helper()
	bh := blockHeaderAt(t, path, blockOff)
	if err := os.Truncate(path, blockOff+v2.BlockHeaderSize+int64(bh.CompressedSize)/2); err != nil {
		t.Fatal(err)
	}
	setOld(t, path)
}

// zeroBody zeroes the body of the block at blockOff (a size-extended write
// whose data never reached the disk).
func zeroBody(t *testing.T, path string, blockOff int64) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	bh := blockHeaderAt(t, path, blockOff)
	start := blockOff + v2.BlockHeaderSize
	for i := start; i < start+int64(bh.CompressedSize); i++ {
		data[i] = 0
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	setOld(t, path)
}

// writeV2File builds a legacy V2 file by hand: no name after the header,
// the swamp name in an OpMetadata entry of the first block.
func writeV2File(t *testing.T, path, name string, entries []v2.Entry) {
	t.Helper()
	h := v2.NewFileHeader()
	h.Version = v2.Version2
	all := append([]v2.Entry{{Operation: v2.OpMetadata, Key: v2.MetadataEntryKey, Data: []byte(name)}}, entries...)
	bh, data, err := v2.CompressEntries(all)
	if err != nil {
		t.Fatal(err)
	}
	h.BlockCount = 1
	h.EntryCount = uint64(len(all))
	var buf bytes.Buffer
	buf.Write(h.Serialize())
	buf.Write(bh.Serialize())
	buf.Write(data)
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	setOld(t, path)
}

type fileState struct {
	sum   [32]byte
	mtime time.Time
	size  int64
	mode  os.FileMode
}

func stateOf(t *testing.T, path string) fileState {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	st := fileState{mtime: fi.ModTime(), size: fi.Size(), mode: fi.Mode()}
	if fi.Mode().Perm()&0o400 == 0 {
		// Unreadable fixture: read it with a temporarily granted bit is a
		// write to its mode; compare mtime, size and mode only.
		return st
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	st.sum = sha256.Sum256(data)
	return st
}

func TestScanClasses(t *testing.T) {
	dir := t.TempDir()
	fx := buildFixtures(t, dir)

	for _, f := range fx {
		t.Run(f.name, func(t *testing.T) {
			path := filepath.Join(dir, f.name+".hyd")
			rep := scanFile(path, nil, time.Now(), true)
			if rep.Class != f.class {
				t.Fatalf("class = %s, want %s (flags %v, notes %v, error %q, tail %+v, gaps %+v)",
					rep.Class, f.class, rep.Flags, rep.Notes, rep.Error, rep.Tail, rep.Gaps)
			}
			if f.class == ClassFatalHeader || f.class == ClassUnreadable || f.class == ClassEmptyFile {
				return
			}
			if rep.Tail.State != f.tail {
				t.Fatalf("tail = %s, want %s (%+v)", rep.Tail.State, f.tail, rep.Tail)
			}
			if rep.LiveEntries != f.live {
				t.Fatalf("live = %d, want %d", rep.LiveEntries, f.live)
			}
			if f.noteHas != "" && !strings.Contains(strings.Join(rep.Notes, "|"), f.noteHas) {
				t.Fatalf("notes %v lack %q", rep.Notes, f.noteHas)
			}
			if rep.RecentlyWritten != f.recent {
				t.Fatalf("recently_written = %v, want %v", rep.RecentlyWritten, f.recent)
			}
			if f.crossRead {
				crossCheck(t, path, rep)
			}
		})
	}
}

// crossCheck compares the scan with the server's own reader on the same
// file: live entries, skipped mid regions, tail bytes and valid end.
func crossCheck(t *testing.T, path string, rep FileReport) {
	t.Helper()
	r, err := v2.NewFileReader(path)
	if err != nil {
		t.Fatalf("reader: %v", err)
	}
	defer r.Close()
	index, name, err := r.LoadIndex()
	if err != nil {
		t.Fatalf("LoadIndex: %v", err)
	}
	st := r.RecoveryStats()
	if len(index) != rep.LiveEntries {
		t.Fatalf("live: scan %d, reader %d", rep.LiveEntries, len(index))
	}
	if name != rep.SwampName {
		t.Fatalf("swamp name: scan %q, reader %q", rep.SwampName, name)
	}
	var mid int
	var midBytes int64
	for _, g := range rep.Gaps {
		if g.Mid {
			mid++
			midBytes += g.Length
		}
	}
	if mid != st.SkippedRegions || midBytes != st.SkippedBytes {
		t.Fatalf("mid gaps: scan %d/%d bytes, reader %d/%d bytes", mid, midBytes, st.SkippedRegions, st.SkippedBytes)
	}
	if rep.Tail.Length != st.TailBytes || rep.Tail.Offset != st.ValidEnd {
		t.Fatalf("tail: scan %d bytes at %d, reader %d bytes at %d", rep.Tail.Length, rep.Tail.Offset, st.TailBytes, st.ValidEnd)
	}
}

func TestScanDetails(t *testing.T) {
	dir := t.TempDir()
	buildFixtures(t, dir)

	rep := scanFile(filepath.Join(dir, "mid_live.hyd"), nil, time.Now(), true)
	if len(rep.Gaps) != 1 || !rep.Gaps[0].Mid {
		t.Fatalf("gaps = %+v", rep.Gaps)
	}
	g := rep.Gaps[0].First
	if !g.HeaderPlausible || !g.Complete || g.ChecksumOK || g.Valid {
		t.Fatalf("bad block facts = %+v", g)
	}
	if rep.ValidBlocks != 2 || len(rep.Blocks) != 2 {
		t.Fatalf("valid blocks = %d, listed %d", rep.ValidBlocks, len(rep.Blocks))
	}
	for _, b := range rep.Blocks {
		if !b.ChecksumOK || !b.DecompressOK || !b.EntriesParsedOK || b.Entries != 5 || b.Undecodable != 0 {
			t.Fatalf("valid block facts = %+v", b)
		}
	}
	if rep.HeaderBlockCount != 3 || !strings.Contains(strings.Join(rep.Notes, "|"), "header counts 3 blocks, 2 are valid") {
		t.Fatalf("header count note missing: %d %v", rep.HeaderBlockCount, rep.Notes)
	}

	rep = scanFile(filepath.Join(dir, "undecodable.hyd"), nil, time.Now(), false)
	if rep.UndecodableLive != 1 || len(rep.UndecodableKeys) != 1 || rep.UndecodableKeys[0] != "broken" {
		t.Fatalf("undecodable = %d %v", rep.UndecodableLive, rep.UndecodableKeys)
	}
	if len(rep.Blocks) != 1 || rep.Blocks[0].Undecodable != 1 {
		t.Fatalf("only the block with the bad entry is listed without -json-blocks: %+v", rep.Blocks)
	}

	rep = scanFile(filepath.Join(dir, "tail_garbage.hyd"), nil, time.Now(), false)
	if !strings.Contains(rep.Tail.Detail, "checksum mismatch") {
		t.Fatalf("tail detail = %q", rep.Tail.Detail)
	}

	rep = scanFile(filepath.Join(dir, "hdr_name.hyd"), nil, time.Now(), false)
	if rep.NameComplete == nil || *rep.NameComplete {
		t.Fatalf("v3 name complete = %v", rep.NameComplete)
	}
	rep = scanFile(filepath.Join(dir, "ok.hyd"), nil, time.Now(), false)
	if rep.NameComplete == nil || !*rep.NameComplete || rep.SwampName != "test/ok/swamp" || rep.ValidBlocks != 3 || rep.TotalEntries != 25 {
		t.Fatalf("ok facts = %+v", rep)
	}
}

// TestScanNeverModifies proves the scan leaves every fixture byte-for-byte
// identical, with the same mtime, size and mode, both through scanFile and
// through a full run over the tree.
func TestScanNeverModifies(t *testing.T) {
	dir := t.TempDir()
	fx := buildFixtures(t, dir)
	// V1 leftovers and a compaction temp are counted, never touched.
	v1 := filepath.Join(dir, "v1swamp")
	if err := os.MkdirAll(v1, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(v1, "meta"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ok.hyd.compact"), []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}

	var all []string
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			all = append(all, p)
		}
		return nil
	})
	before := map[string]fileState{}
	for _, p := range all {
		before[p] = stateOf(t, p)
	}
	dirBefore := listing(t, dir)

	for _, f := range fx {
		scanFile(filepath.Join(dir, f.name+".hyd"), nil, time.Now(), true)
	}
	var jsonl bytes.Buffer
	res, err := run(options{root: dir, workers: 3, progress: time.Hour, jsonSink: json.NewEncoder(&jsonl)}, os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(jsonl.String(), "\n"); n != len(fx) || res.jsonErr != nil {
		t.Fatalf("JSON lines = %d, want one per file (%d), err %v", n, len(fx), res.jsonErr)
	}

	for _, p := range all {
		if got := stateOf(t, p); got != before[p] {
			t.Fatalf("%s changed: before %+v after %+v", p, before[p], got)
		}
	}
	if got := listing(t, dir); got != dirBefore {
		t.Fatalf("directory tree changed:\nbefore %s\nafter  %s", dirBefore, got)
	}

	if res.Files != len(fx) {
		t.Fatalf("files = %d, want %d", res.Files, len(fx))
	}
	want := map[string]int{}
	for _, f := range fx {
		want[f.class]++
	}
	for k, v := range want {
		if res.Classes[k] != v {
			t.Fatalf("class %s = %d, want %d (all %v)", k, res.Classes[k], v, res.Classes)
		}
	}
	if res.V1SwampDirs != 1 || res.CompactTemps != 1 {
		t.Fatalf("v1 dirs = %d, compact temps = %d", res.V1SwampDirs, res.CompactTemps)
	}
	var out bytes.Buffer
	printReport(&out, res)
	if !strings.Contains(out.String(), "MIDFILE_BAD_BLOCK_WITH_LIVE") || !strings.Contains(out.String(), "mid_live.hyd") {
		t.Fatalf("report lacks the mid-file file:\n%s", out.String())
	}
}

func listing(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil {
			fmt.Fprintf(&b, "%s:%d;", p, info.Size())
		}
		return nil
	})
	return b.String()
}

func TestJSONPathInsideRootRefused(t *testing.T) {
	root := t.TempDir()
	if err := checkJSONPath(root, filepath.Join(root, "sub", "out.json")); err == nil {
		t.Fatal("a JSON path inside root must be refused")
	}
	if err := checkJSONPath(root, filepath.Join(t.TempDir(), "out.json")); err != nil {
		t.Fatalf("outside path refused: %v", err)
	}
}

func TestRateLimiter(t *testing.T) {
	rl := newRateLimiter(1) // 1 MiB/s
	start := time.Now()
	for i := 0; i < 4; i++ {
		rl.wait(256 * 1024)
	}
	// 1 MiB at 1 MiB/s with a 250 ms burst allowance: at least ~0.7 s.
	if d := time.Since(start); d < 700*time.Millisecond {
		t.Fatalf("1 MiB took %s at 1 MiB/s", d)
	}
	var nilRL *rateLimiter
	nilRL.wait(1 << 30) // no limit, returns at once
}

// TestHeaderFieldLayout guards the byte offsets the fixtures flip.
func TestHeaderFieldLayout(t *testing.T) {
	h := v2.NewFileHeader()
	b := h.Serialize()
	if string(b[0:4]) != v2.MagicBytes || binary.LittleEndian.Uint16(b[4:6]) != v2.CurrentVersion {
		t.Fatal("header layout changed: magic at 0, version at 4")
	}
}
