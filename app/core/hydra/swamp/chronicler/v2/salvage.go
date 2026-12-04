package v2

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// SalvageDroppedRegion describes one run of invalid bytes that SalvageFile
// dropped: a damaged region between valid blocks or the tail after the last
// valid block.
type SalvageDroppedRegion struct {
	// Offset and Length locate the bytes in the original file (the backup).
	Offset int64
	Length int64
	// Tail is true for the bytes after the last valid block.
	Tail bool
	// TornWrite is true when the bytes are what a crash during an append
	// leaves behind (IsTornWrite): they never held stored data, and the
	// server's own Load would have dropped them too.
	TornWrite bool
	// DeclaredEntries is the entry count of the block header at the start of
	// the region when that header is plausible, 0 otherwise. It is the number
	// of stored entries the dropped block held.
	DeclaredEntries int
	// Entries lists what the dropped block still decodes to when its data
	// decompresses although the checksum fails (best effort, nil otherwise).
	// The values are not trusted; the keys and operations tell the operator
	// which keys may now show an older value or come back after a delete.
	Entries []SalvageDroppedEntry
}

// SalvageDroppedEntry is one entry decoded from a dropped block.
type SalvageDroppedEntry struct {
	Operation uint8
	Key       string
}

// SalvageReport is the result of SalvageFile.
type SalvageReport struct {
	FilePath   string
	BackupPath string // empty when the file was clean and left untouched
	SwampName  string
	// LiveEntries is the number of live keys the rewritten file holds.
	LiveEntries int
	// Dropped lists every region the rewrite dropped, in file order.
	Dropped []SalvageDroppedRegion
	// DroppedEntries is the sum of DeclaredEntries over Dropped.
	DroppedEntries int
	// Rewritten is true when the file was rewritten from its valid blocks.
	Rewritten bool
}

// SalvageFile recovers a .hyd file that the server refuses to load because a
// stored block is damaged (for example a complete block that fails its
// checksum). It is an operator tool and must only run on a file that no
// server has open (server stopped, or the swamp refused to load and is not
// in use).
//
// It first copies the file next to itself (filePath + ".salvage-backup-" +
// a timestamp, never overwriting an existing file) and syncs the copy; only
// then it rewrites the file from every valid block, dropping the damaged
// bytes. Dropping a stored block can bring back an older value of a key or
// a key that block deleted; the report lists what was dropped so the
// operator can check those keys. A file without damage is left untouched.
//
// Nothing calls this automatically: the server's Load only drops torn writes.
func SalvageFile(filePath string, maxBlockSize int) (*SalvageReport, error) {
	if filePath == "" {
		return nil, errors.New("file path cannot be empty")
	}
	if maxBlockSize <= 0 {
		maxBlockSize = DefaultMaxBlockSize
	}

	reader, err := NewFileReader(filePath)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", filePath, err)
	}
	index, swampName, err := reader.LoadIndex()
	if err != nil {
		reader.Close()
		return nil, fmt.Errorf("read blocks of %s: %w", filePath, err)
	}
	totalEntries := int(reader.GetHeader().EntryCount)
	recovery := reader.RecoveryStats()
	reader.Close()

	report := &SalvageReport{
		FilePath:    filePath,
		SwampName:   swampName,
		LiveEntries: len(index),
	}
	if !recovery.Recovered() {
		return report, nil
	}

	dropped, err := describeDroppedRegions(filePath, recovery)
	if err != nil {
		return nil, err
	}
	report.Dropped = dropped
	for _, d := range dropped {
		report.DroppedEntries += d.DeclaredEntries
	}

	backupPath, err := backupFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("back up %s before the salvage: %w", filePath, err)
	}
	report.BackupPath = backupPath

	if totalEntries < len(index) {
		totalEntries = len(index)
	}
	result, err := CompactFromIndex(filePath, maxBlockSize, swampName, index, totalEntries)
	if err != nil {
		return report, fmt.Errorf("rewrite %s (backup kept at %s): %w", filePath, backupPath, err)
	}
	report.Rewritten = result != nil && result.Compacted
	return report, nil
}

// describeDroppedRegions reads every damaged region and the tail named by
// recovery and describes what each one held.
func describeDroppedRegions(filePath string, recovery RecoveryStats) ([]SalvageDroppedRegion, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	regions := make([]SalvageDroppedRegion, 0, len(recovery.Regions)+1)
	for _, r := range recovery.Regions {
		regions = append(regions, SalvageDroppedRegion{Offset: r.Offset, Length: r.Length})
	}
	if recovery.TailBytes > 0 {
		regions = append(regions, SalvageDroppedRegion{Offset: recovery.ValidEnd, Length: recovery.TailBytes, Tail: true})
	}
	for i := range regions {
		data := make([]byte, regions[i].Length)
		if _, err := f.ReadAt(data, regions[i].Offset); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		regions[i].TornWrite = IsTornWrite(data)
		regions[i].DeclaredEntries, regions[i].Entries = decodeDamagedBlock(data)
	}
	return regions, nil
}

// decodeDamagedBlock reads the block header at the start of data and, when
// the block lies within data, tries to decode its entries without checking
// the checksum. Best effort: it returns what it can.
func decodeDamagedBlock(data []byte) (int, []SalvageDroppedEntry) {
	if len(data) < BlockHeaderSize {
		return 0, nil
	}
	bh := &BlockHeader{}
	if err := bh.Deserialize(data[:BlockHeaderSize]); err != nil {
		return 0, nil
	}
	if bh.CompressedSize == 0 || bh.UncompressedSize == 0 || bh.EntryCount == 0 || bh.Flags != 0 {
		return 0, nil
	}
	declared := int(bh.EntryCount)
	end := int64(BlockHeaderSize) + int64(bh.CompressedSize)
	if end > int64(len(data)) {
		return declared, nil
	}
	uncompressed, err := DecompressBlock(data[BlockHeaderSize:end])
	if err != nil {
		return declared, nil
	}
	var entries []SalvageDroppedEntry
	offset := 0
	for i := uint16(0); i < bh.EntryCount && offset < len(uncompressed); i++ {
		e := &Entry{}
		consumed, err := e.Deserialize(uncompressed[offset:])
		if err != nil || consumed <= 0 {
			break
		}
		entries = append(entries, SalvageDroppedEntry{Operation: e.Operation, Key: e.Key})
		offset += consumed
	}
	return declared, entries
}

// backupFile copies filePath to a new file next to it and syncs the copy.
// It never overwrites an existing file.
func backupFile(filePath string) (string, error) {
	src, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer src.Close()

	backupPath := fmt.Sprintf("%s.salvage-backup-%d", filePath, time.Now().UnixNano())
	dst, err := os.OpenFile(backupPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		os.Remove(backupPath)
		return "", err
	}
	if err := dst.Sync(); err != nil {
		dst.Close()
		os.Remove(backupPath)
		return "", err
	}
	if err := dst.Close(); err != nil {
		os.Remove(backupPath)
		return "", err
	}
	return backupPath, nil
}
