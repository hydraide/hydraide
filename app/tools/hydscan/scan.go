package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"
	"unicode/utf8"

	v2 "github.com/hydraide/hydraide/app/core/hydra/swamp/chronicler/v2"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure/guard"
)

// Classes. The first block is the set the scan was asked for; the two after
// it cover damage the requested set has no name for.
const (
	ClassOK                    = "OK"
	ClassTornTailOnly          = "TORN_TAIL_ONLY"
	ClassMidfileBadBlockLive   = "MIDFILE_BAD_BLOCK_WITH_LIVE"
	ClassUndecodableEntry      = "UNDECODABLE_ENTRY"
	ClassFatalHeader           = "FATAL_HEADER"
	ClassUnreadable            = "UNREADABLE"
	ClassEmptyFile             = "EMPTY_FILE"
	ClassMidfileBadBlockNoLive = "MIDFILE_BAD_BLOCK_NO_LIVE"
	ClassTailGarbage           = "TAIL_GARBAGE"
)

// ClassOrder is the order classes are printed in the summary.
var ClassOrder = []string{
	ClassOK, ClassTornTailOnly, ClassMidfileBadBlockLive, ClassMidfileBadBlockNoLive,
	ClassUndecodableEntry, ClassTailGarbage, ClassFatalHeader, ClassUnreadable, ClassEmptyFile,
}

// ClassLegend says what the server's chronicler Load does with a file of the
// class on the code this tool was written against (fix/load-close-vigil-hardening).
var ClassLegend = map[string]string{
	ClassOK:                    "loads as is",
	ClassTornTailOnly:          "loads; the file is rewritten without the torn tail (zero-filled body with no live entry: refused)",
	ClassMidfileBadBlockLive:   "loads today and is rewritten without the skipped bytes (their data is lost); refused after the hardening",
	ClassMidfileBadBlockNoLive: "refused already today",
	ClassUndecodableEntry:      "refused already today (a live entry does not decode)",
	ClassTailGarbage:           "with live entries: loads, tail truncated (data lost if it was a stored block); without: refused",
	ClassFatalHeader:           "refused already today",
	ClassUnreadable:            "refused already today (or the scan itself failed, see error)",
	ClassEmptyFile:             "loads as an empty swamp, the writer recreates the file",
}

// Tail states (bytes from the end of the last valid block to EOF).
const (
	TailClean       = "clean"
	TailAllZero     = "all_zero"
	TailShortHeader = "short_header"
	TailPastEOF     = "header_block_past_eof"
	TailZeroBody    = "zero_filled_body"
	TailGarbage     = "garbage"
)

// recentWindow is how fresh an mtime must be for a block cut short at EOF
// to count as an append in progress.
const recentWindow = 2 * time.Minute

// BlockInfo describes one block position the walk examined: every valid
// block, and the first position of every invalid region.
type BlockInfo struct {
	Offset           int64  `json:"offset"`
	CompressedSize   uint32 `json:"compressed_size"`
	UncompressedSize uint32 `json:"uncompressed_size"`
	HeaderEntryCount uint16 `json:"header_entry_count"`
	Flags            uint16 `json:"flags"`
	HeaderPlausible  bool   `json:"header_plausible"`
	Complete         bool   `json:"complete"` // the block ends at or before EOF
	ChecksumOK       bool   `json:"checksum_ok"`
	DecompressOK     bool   `json:"decompress_ok"`
	SizeMatch        bool   `json:"uncompressed_size_match"`
	EntriesParsedOK  bool   `json:"entries_parsed_ok"`
	Entries          int    `json:"entries"`
	Undecodable      int    `json:"undecodable_entries"`
	Valid            bool   `json:"valid"`
}

// Gap is an invalid region the walk skipped.
type Gap struct {
	Offset int64     `json:"offset"`
	Length int64     `json:"length"`
	Mid    bool      `json:"mid"` // followed by a valid block
	First  BlockInfo `json:"first"`
}

// TailInfo describes the bytes after the last valid block.
type TailInfo struct {
	State  string `json:"state"`
	Offset int64  `json:"offset"`
	Length int64  `json:"length"`
	Detail string `json:"detail,omitempty"`
}

// FileReport is the per-file result.
type FileReport struct {
	Path             string      `json:"path"`
	Size             int64       `json:"size"`
	ModTime          time.Time   `json:"mtime"`
	RecentlyWritten  bool        `json:"recently_written"`
	Class            string      `json:"class"`
	Flags            []string    `json:"flags,omitempty"` // every class condition that holds, primary first
	Notes            []string    `json:"notes,omitempty"`
	Error            string      `json:"error,omitempty"`
	HeaderValid      bool        `json:"header_valid"`
	Version          uint16      `json:"version"`
	HeaderBlockCount uint64      `json:"header_block_count"`
	HeaderEntryCount uint64      `json:"header_entry_count"`
	NameLength       uint16      `json:"name_length"`
	NameComplete     *bool       `json:"v3_name_complete,omitempty"`
	SwampName        string      `json:"swamp_name,omitempty"`
	DataStart        int64       `json:"data_start"`
	ValidBlocks      int         `json:"valid_blocks"`
	TotalEntries     int         `json:"total_entries"`
	LiveEntries      int         `json:"live_entries"`
	Undecodable      int         `json:"undecodable_entries"`
	UndecodableLive  int         `json:"undecodable_live_entries"`
	UndecodableKeys  []string    `json:"undecodable_live_samples,omitempty"`
	Gaps             []Gap       `json:"gaps,omitempty"`
	Tail             TailInfo    `json:"tail"`
	Blocks           []BlockInfo `json:"blocks,omitempty"`
}

// readerAt is what the scan reads through: the file, wrapped by the rate limiter.
type readerAt interface {
	ReadAt(p []byte, off int64) (int, error)
}

type limitedReader struct {
	f  *os.File
	rl *rateLimiter
}

func (l limitedReader) ReadAt(p []byte, off int64) (int, error) {
	l.rl.wait(len(p))
	return l.f.ReadAt(p, off)
}

// errShrunk marks a file that got shorter while it was scanned (the live
// server rewrote or truncated it). The facts read are not consistent.
var errShrunk = errors.New("file shrank during the scan")

// scanFile inspects one .hyd file. It opens the file read-only, never locks
// it and never writes anything.
func scanFile(path string, rl *rateLimiter, now time.Time, allBlocks bool) (rep FileReport) {
	rep.Path = path
	defer func() {
		if r := recover(); r != nil {
			rep.Class = ClassUnreadable
			rep.Flags = []string{ClassUnreadable}
			rep.Error = fmt.Sprintf("scan panic: %v", r)
		}
	}()

	f, err := openReadOnly(path)
	if err != nil {
		return unreadable(rep, "open", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return unreadable(rep, "stat", err)
	}
	rep.Size = info.Size()
	rep.ModTime = info.ModTime()
	rep.RecentlyWritten = now.Sub(rep.ModTime) < recentWindow

	if rep.Size == 0 {
		rep.Class = ClassEmptyFile
		rep.Flags = []string{ClassEmptyFile}
		return rep
	}
	if rep.Size < v2.FileHeaderSize {
		rep.Class = ClassEmptyFile
		rep.Flags = []string{ClassEmptyFile}
		rep.Notes = append(rep.Notes, fmt.Sprintf("%d bytes, shorter than the %d byte file header", rep.Size, v2.FileHeaderSize))
		return rep
	}

	r := limitedReader{f: f, rl: rl}
	s := &scanner{r: r, size: rep.Size, rep: &rep, live: map[string]bool{}, keepAllBlocks: allBlocks}
	if err := s.run(); err != nil {
		if errors.Is(err, errHeader) {
			rep.Class = ClassFatalHeader
			rep.Flags = []string{ClassFatalHeader}
			rep.Error = err.Error()
			return rep
		}
		return unreadable(rep, "read", err)
	}
	// A file that got shorter while it was read gives inconsistent facts.
	if fi, err := f.Stat(); err == nil && fi.Size() < rep.Size {
		return unreadable(rep, "read", fmt.Errorf("%w (%d -> %d bytes), rescan it", errShrunk, rep.Size, fi.Size()))
	}
	s.classify()
	return rep
}

func unreadable(rep FileReport, step string, err error) FileReport {
	rep.Class = ClassUnreadable
	rep.Flags = []string{ClassUnreadable}
	rep.Error = fmt.Sprintf("%s: %v", step, err)
	return rep
}

var errHeader = errors.New("invalid file header")

type scanner struct {
	r    readerAt
	size int64
	rep  *FileReport

	mem     []byte // file content from memBase to size, loaded at the first gap
	memBase int64

	live          map[string]bool // live key -> its latest value decodes
	unknownOps    int
	keepAllBlocks bool
}

// readFull reads len(p) bytes at off. A short read inside the size seen at
// open means the file shrank.
func (s *scanner) readFull(p []byte, off int64) error {
	n, err := s.r.ReadAt(p, off)
	if n == len(p) {
		return nil
	}
	if err == nil || errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: short read at offset %d", errShrunk, off)
	}
	return err
}

func (s *scanner) run() error {
	rep := s.rep
	hb := make([]byte, v2.FileHeaderSize)
	if err := s.readFull(hb, 0); err != nil {
		return err
	}
	h := &v2.FileHeader{}
	if err := h.Deserialize(hb); err != nil {
		return fmt.Errorf("%w: %v", errHeader, err)
	}
	rep.HeaderValid = true
	rep.Version = h.Version
	rep.HeaderBlockCount = h.BlockCount
	rep.HeaderEntryCount = h.EntryCount
	rep.NameLength = h.NameLength
	rep.DataStart = h.DataStartOffset()
	if h.IsV3() {
		complete := rep.Size >= rep.DataStart
		rep.NameComplete = &complete
		if !complete {
			return fmt.Errorf("%w: V3 swamp name of %d bytes cut short at EOF (file %d bytes)", errHeader, h.NameLength, rep.Size)
		}
		if h.NameLength > 0 {
			nb := make([]byte, h.NameLength)
			if err := s.readFull(nb, v2.FileHeaderSize); err != nil {
				return err
			}
			rep.SwampName = string(nb)
			if !utf8.Valid(nb) {
				rep.Notes = append(rep.Notes, "V3 swamp name is not valid UTF-8")
			}
		}
	}

	if err := s.walk(); err != nil {
		return err
	}
	rep.LiveEntries = len(s.live)
	for k, ok := range s.live {
		if !ok {
			rep.UndecodableLive++
			if len(rep.UndecodableKeys) < 5 {
				rep.UndecodableKeys = append(rep.UndecodableKeys, k)
			}
		}
	}
	if s.unknownOps > 0 {
		rep.Notes = append(rep.Notes, fmt.Sprintf("%d entries with an unknown operation code (ignored by Load)", s.unknownOps))
	}
	return nil
}

// walk mirrors v2.FileReader's block walk (reader.go blockWalker): at the
// expected offset a block is validated as is; after an invalid block it
// resyncs byte by byte, accepting a position only when its header is
// plausible and the whole block validates. The rest of the file is loaded
// into memory at the first invalid block, as the reader does.
func (s *scanner) walk() error {
	rep := s.rep
	offset := rep.DataStart
	validEnd := offset
	for offset < s.size {
		if s.mem == nil {
			bi, entries, end, err := s.blockFromFile(offset)
			if err != nil {
				return err
			}
			if bi.Valid {
				s.accept(bi, entries)
				offset, validEnd = end, end
				continue
			}
			s.mem = make([]byte, s.size-offset)
			if err := s.readFull(s.mem, offset); err != nil {
				return err
			}
			s.memBase = offset
		}

		// In memory mode the block at the expected offset is validated with
		// the non-strict rules first, as the reader does.
		gapStart := offset
		first, entries, end := s.blockFromMem(gapStart)
		if first.Valid {
			s.accept(first, entries)
			offset, validEnd = end, end
			continue
		}
		found := false
		for pos := gapStart + 1; pos+v2.BlockHeaderSize <= s.size; pos++ {
			bi, entries, end := s.blockFromMemStrict(pos)
			if bi == nil {
				continue
			}
			rep.Gaps = append(rep.Gaps, Gap{Offset: gapStart, Length: pos - gapStart, Mid: true, First: first})
			s.accept(*bi, entries)
			offset, validEnd = end, end
			found = true
			break
		}
		if !found {
			break
		}
	}
	rep.Tail = s.tail(validEnd)
	if rep.Tail.State != TailClean {
		rep.Gaps = append(rep.Gaps, Gap{Offset: validEnd, Length: s.size - validEnd, Mid: false, First: s.firstAtTail(validEnd)})
	}
	return nil
}

// accept records a valid block and replays its entries like LoadIndex.
func (s *scanner) accept(bi BlockInfo, entries []v2.Entry) {
	rep := s.rep
	for _, e := range entries {
		rep.TotalEntries++
		switch e.Operation {
		case v2.OpDelete:
			delete(s.live, e.Key)
		case v2.OpInsert, v2.OpUpdate:
			ok := decodeOK(e.Data)
			if !ok {
				bi.Undecodable++
				rep.Undecodable++
			}
			s.live[e.Key] = ok
		case v2.OpMetadata:
			if rep.SwampName == "" && e.Key == v2.MetadataEntryKey && len(e.Data) > 0 {
				rep.SwampName = string(e.Data)
			}
		default:
			s.unknownOps++
		}
	}
	rep.ValidBlocks++
	if s.keepAllBlocks || bi.Undecodable > 0 {
		rep.Blocks = append(rep.Blocks, bi)
	}
}

// decodeOK decodes entry data into a treasure the way chronicler_v2
// decodeTreasure does, in memory only.
func decodeOK(data []byte) (ok bool) {
	if len(data) == 0 {
		return false
	}
	defer func() {
		if r := recover(); r != nil {
			ok = false
		}
	}()
	t := treasure.New(nil)
	gid := t.StartTreasureGuard(true, guard.BodyAuthID)
	defer t.ReleaseTreasureGuard(gid)
	return t.LoadFromByte(gid, data, "") == nil
}

// blockFromFile examines the block at offset with positional reads (the
// reader's happy path). end is the offset after the block when it is valid.
func (s *scanner) blockFromFile(offset int64) (BlockInfo, []v2.Entry, int64, error) {
	bi := BlockInfo{Offset: offset}
	if offset+v2.BlockHeaderSize > s.size {
		return bi, nil, 0, nil
	}
	hb := make([]byte, v2.BlockHeaderSize)
	if err := s.readFull(hb, offset); err != nil {
		return bi, nil, 0, err
	}
	bh := s.fillHeader(&bi, hb)
	end := offset + v2.BlockHeaderSize + int64(bh.CompressedSize)
	bi.Complete = end <= s.size
	if bh.CompressedSize == 0 || !bi.Complete {
		return bi, nil, 0, nil
	}
	data := make([]byte, bh.CompressedSize)
	if err := s.readFull(data, offset+v2.BlockHeaderSize); err != nil {
		return bi, nil, 0, err
	}
	entries := inspectBody(&bi, bh, data)
	return bi, entries, end, nil
}

// blockFromMem examines the block at pos from the in-memory tail, with the
// reader's non-strict rules (used at the expected offset).
func (s *scanner) blockFromMem(pos int64) (BlockInfo, []v2.Entry, int64) {
	bi := BlockInfo{Offset: pos}
	rel := pos - s.memBase
	if pos+v2.BlockHeaderSize > s.size {
		return bi, nil, 0
	}
	bh := s.fillHeader(&bi, s.mem[rel:rel+v2.BlockHeaderSize])
	end := pos + v2.BlockHeaderSize + int64(bh.CompressedSize)
	bi.Complete = end <= s.size
	if bh.CompressedSize == 0 || !bi.Complete {
		return bi, nil, 0
	}
	entries := inspectBody(&bi, bh, s.mem[rel+v2.BlockHeaderSize:end-s.memBase])
	return bi, entries, end
}

// blockFromMemStrict is the resync check: plausibility first, then the full
// validation. It returns nil unless the block at pos is valid.
func (s *scanner) blockFromMemStrict(pos int64) (*BlockInfo, []v2.Entry, int64) {
	rel := pos - s.memBase
	bh := &v2.BlockHeader{}
	if err := bh.Deserialize(s.mem[rel : rel+v2.BlockHeaderSize]); err != nil {
		return nil, nil, 0
	}
	if bh.CompressedSize == 0 || bh.Flags != 0 || bh.EntryCount == 0 || bh.UncompressedSize == 0 {
		return nil, nil, 0
	}
	end := pos + v2.BlockHeaderSize + int64(bh.CompressedSize)
	if end > s.size {
		return nil, nil, 0
	}
	data := s.mem[rel+v2.BlockHeaderSize : end-s.memBase]
	if !v2.ValidateChecksum(data, bh.Checksum) {
		return nil, nil, 0
	}
	bi, entries, _ := s.blockFromMem(pos)
	if !bi.Valid {
		return nil, nil, 0
	}
	return &bi, entries, end
}

func (s *scanner) fillHeader(bi *BlockInfo, hb []byte) *v2.BlockHeader {
	bh := &v2.BlockHeader{}
	_ = bh.Deserialize(hb) // cannot fail on a full-size buffer
	bi.CompressedSize = bh.CompressedSize
	bi.UncompressedSize = bh.UncompressedSize
	bi.HeaderEntryCount = bh.EntryCount
	bi.Flags = bh.Flags
	bi.HeaderPlausible = plausible(bh)
	return bh
}

// plausible is the header check chronicler_v2 tornTailLocked and the
// reader's resync use.
func plausible(bh *v2.BlockHeader) bool {
	return bh.CompressedSize > 0 && bh.UncompressedSize > 0 && bh.EntryCount > 0 && bh.Flags == 0
}

// inspectBody runs v2.ParseBlock's steps one by one so each can be reported:
// checksum, decompression, uncompressed size, entry parsing.
func inspectBody(bi *BlockInfo, bh *v2.BlockHeader, data []byte) []v2.Entry {
	bi.ChecksumOK = v2.ValidateChecksum(data, bh.Checksum)
	if !bi.ChecksumOK {
		return nil
	}
	raw, err := v2.DecompressBlock(data)
	bi.DecompressOK = err == nil
	if err != nil {
		return nil
	}
	bi.SizeMatch = uint32(len(raw)) == bh.UncompressedSize
	if !bi.SizeMatch {
		return nil
	}
	entries := make([]v2.Entry, 0, bh.EntryCount)
	off := 0
	for i := uint16(0); i < bh.EntryCount; i++ {
		var e v2.Entry
		n, err := e.Deserialize(raw[off:])
		if err != nil {
			bi.Entries = len(entries)
			return nil
		}
		entries = append(entries, e)
		off += n
	}
	bi.EntriesParsedOK = true
	bi.Entries = len(entries)
	bi.Valid = true
	return entries
}

// firstAtTail describes the block position at the start of the tail.
func (s *scanner) firstAtTail(validEnd int64) BlockInfo {
	if s.mem != nil && validEnd >= s.memBase {
		bi, _, _ := s.blockFromMem(validEnd)
		return bi
	}
	// Not reached: every invalid block position loads the rest into memory.
	return BlockInfo{Offset: validEnd}
}

// tail classifies the bytes from validEnd to EOF. The order of the checks
// follows chronicler_v2 tornTailLocked; zero_filled_body splits "garbage".
func (s *scanner) tail(validEnd int64) TailInfo {
	t := TailInfo{Offset: validEnd, Length: s.size - validEnd}
	if t.Length <= 0 {
		t.State = TailClean
		t.Length = 0
		return t
	}
	var data []byte
	if s.mem != nil && validEnd >= s.memBase {
		data = s.mem[validEnd-s.memBase:]
	} else {
		data = make([]byte, t.Length)
		if err := s.readFull(data, validEnd); err != nil {
			t.State = TailGarbage
			t.Detail = "tail read failed: " + err.Error()
			return t
		}
	}
	if allZero(data) {
		t.State = TailAllZero
		return t
	}
	if len(data) < v2.BlockHeaderSize {
		t.State = TailShortHeader
		return t
	}
	bh := &v2.BlockHeader{}
	_ = bh.Deserialize(data[:v2.BlockHeaderSize])
	end := int64(v2.BlockHeaderSize) + int64(bh.CompressedSize)
	if plausible(bh) && end > int64(len(data)) {
		t.State = TailPastEOF
		t.Detail = fmt.Sprintf("block of %d bytes, %d present", end, len(data))
		return t
	}
	if plausible(bh) && allZero(data[v2.BlockHeaderSize:end]) {
		t.State = TailZeroBody
		t.Detail = fmt.Sprintf("plausible header, %d body bytes all zero", bh.CompressedSize)
		return t
	}
	t.State = TailGarbage
	bi := BlockInfo{Offset: validEnd}
	s.fillHeader(&bi, data[:v2.BlockHeaderSize])
	bi.Complete = end <= int64(len(data))
	switch {
	case !bi.HeaderPlausible:
		t.Detail = "no plausible block header"
	default:
		inspectBody(&bi, bh, data[v2.BlockHeaderSize:end])
		t.Detail = describeBad(bi)
		if end < int64(len(data)) {
			t.Detail += fmt.Sprintf(", %d more bytes after it", int64(len(data))-end)
		}
	}
	return t
}

// describeBad names the first failing step of an invalid block.
func describeBad(bi BlockInfo) string {
	switch {
	case bi.CompressedSize == 0:
		return "block header with zero compressed size"
	case !bi.Complete:
		return "block ends past EOF"
	case !bi.HeaderPlausible && !bi.ChecksumOK:
		return "no plausible block header"
	case !bi.ChecksumOK:
		return "complete block, checksum mismatch"
	case !bi.DecompressOK:
		return "complete block, checksum ok, decompression failed"
	case !bi.SizeMatch:
		return "complete block, uncompressed size mismatch"
	case !bi.EntriesParsedOK:
		return fmt.Sprintf("complete block, entry %d of %d does not parse", bi.Entries+1, bi.HeaderEntryCount)
	}
	return "valid block"
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// classify sets the primary class and every flag that holds.
func (s *scanner) classify() {
	rep := s.rep
	var flags []string
	mid := 0
	for _, g := range rep.Gaps {
		if g.Mid {
			mid++
			rep.Notes = append(rep.Notes, fmt.Sprintf("mid-file damage at %d (%d bytes): %s", g.Offset, g.Length, describeBad(g.First)))
		}
	}
	if mid > 0 {
		if rep.LiveEntries > 0 {
			flags = append(flags, ClassMidfileBadBlockLive)
		} else {
			flags = append(flags, ClassMidfileBadBlockNoLive)
		}
	}
	if rep.UndecodableLive > 0 {
		flags = append(flags, ClassUndecodableEntry)
	}
	if rep.Undecodable > rep.UndecodableLive {
		rep.Notes = append(rep.Notes, fmt.Sprintf("%d undecodable entries in total, %d of them live (dead ones are not decoded by Load)", rep.Undecodable, rep.UndecodableLive))
	}
	switch rep.Tail.State {
	case TailClean:
	case TailGarbage:
		flags = append(flags, ClassTailGarbage)
	default:
		flags = append(flags, ClassTornTailOnly)
		if rep.Tail.State == TailPastEOF && rep.RecentlyWritten {
			rep.Notes = append(rep.Notes, "recently written: the last block may be an append in progress")
		}
		if rep.Tail.State == TailZeroBody && rep.LiveEntries == 0 {
			rep.Notes = append(rep.Notes, "zero-filled body and no live entry: Load refuses this today (tornTailLocked does not count it as torn)")
		}
	}
	if rep.Tail.State != TailClean && rep.LiveEntries == 0 && rep.Tail.State != TailGarbage && rep.Tail.State != TailZeroBody && mid == 0 {
		rep.Notes = append(rep.Notes, "no live entry: Load brings it up as an empty swamp")
	}
	if rep.HeaderBlockCount > uint64(rep.ValidBlocks) {
		rep.Notes = append(rep.Notes, fmt.Sprintf("file header counts %d blocks, %d are valid", rep.HeaderBlockCount, rep.ValidBlocks))
	}
	if len(flags) == 0 {
		flags = []string{ClassOK}
	}
	// flags are appended in precedence order: mid-file, undecodable, tail.
	rep.Class = flags[0]
	rep.Flags = flags
}
