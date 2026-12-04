// Package chronicler provides the V2 append-only chronicler implementation.
// This adapter implements the same Chronicler interface as V1 but uses
// the new single-file, append-only storage format for significantly
// improved performance (32-112x faster) and reduced storage (50% smaller).
package chronicler

import (
	"bytes"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"github.com/hydraide/hydraide/app/core/hydra/swamp/beacon"
	v2 "github.com/hydraide/hydraide/app/core/hydra/swamp/chronicler/v2"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure/guard"
)

const (
	// defaultMinEntriesForCompact is the smallest total-entry count for which
	// inline compaction is worth running. Below this, the wasted-bytes savings
	// are negligible and not worth the rewrite cost.
	defaultMinEntriesForCompact = 100

	// defaultMaxFileSizeForLoadCompact caps the file size eligible for inline
	// self-heal during Load(). Anything above this is left to Write() / Close()
	// triggers (or a manual sweep) so summon latency stays bounded.
	// 256 MiB is large enough to cover almost all real swamps while still
	// finishing in well under a second on commodity disks.
	defaultMaxFileSizeForLoadCompact = int64(256 * 1024 * 1024)
)

// chroniclerV2 implements the Chronicler interface using the V2 append-only format.
// It stores all data in a single .hyd file instead of multiple chunk files.
//
// Key design decisions:
// - Persistent writer: The file writer stays open while the swamp is active
// - Lazy initialization: Writer is created on first write, not on chronicler creation
// - Proper cleanup: Close() flushes all pending data and closes the file handle
// - This approach minimizes file open/close overhead for frequently written swamps
type chroniclerV2 struct {
	mu sync.RWMutex

	// Path configuration
	swampDataFolderPath string // Parent folder path
	hydFilePath         string // Full path to .hyd file

	// Configuration
	maxBlockSize        int     // Block size for compression (default: 64KB)
	compactionThreshold float64 // Fragmentation threshold for compaction (default: 0.5)
	maxDepth            int     // Max depth for folder cleanup
	filesystemInitiated bool
	dontSendFilePointer bool
	compactionOnSave    bool // Whether to check and run compaction on save

	// minEntriesForCompact is the minimum total entry count below which inline
	// compaction is skipped. Avoids needless rewrites of tiny files even if
	// their fragmentation ratio is technically above the threshold.
	minEntriesForCompact int

	// maxFileSizeForLoadCompact caps the file size eligible for inline
	// self-heal during Load(). Larger files are left to the Write()/Close()
	// triggers (or a manual sweep) to avoid producing latency spikes on
	// summon. 0 = no cap.
	maxFileSizeForLoadCompact int64

	// Swamp metadata (stored in .hyd file, replaces separate meta file)
	swampName string // Full swamp name for reverse lookup

	// Callbacks
	swampSaveFunction           func(t treasure.Treasure, guardID guard.ID) treasure.TreasureStatus
	filePointerCallbackFunction func(event []*FileNameEvent) error

	// Runtime state
	lastFragmentation float64 // Last calculated fragmentation ratio

	// totalEntriesInFile tracks the total number of entries currently
	// persisted in the .hyd file (live + dead, every INSERT/UPDATE/DELETE
	// ever written and not yet compacted away). Initialized from the file
	// header on Load(), incremented on each successful Write(), and reset
	// to the live-count after a successful compaction.
	// Always accessed under c.mu.
	totalEntriesInFile int64

	// liveCountFunc returns the current number of live keys in the swamp.
	// Wired by the swamp via RegisterLiveCountFunction (typically backed by
	// beacon.Count). Used for O(1) fragmentation estimation during Write()
	// to decide whether inline compaction should run.
	// Always accessed under c.mu.
	liveCountFunc func() int

	// Persistent writer - stays open while swamp is active
	// This avoids repeated file open/close for each Write() call
	writer       *v2.FileWriter
	writerClosed bool

	// destroyed is set to true by Destroy() to prevent Write() from
	// recreating the .hyd file after it has been deleted.
	// Protected by mu.
	destroyed bool

	// loadErr is set when Load failed: the file exists but could not be read
	// completely and correctly. The chronicler then never writes, compacts or
	// deletes the file, so whatever built a swamp on top of it anyway cannot
	// damage or remove data it could not read. Protected by mu.
	loadErr error
}

// NewV2 creates a new V2 chronicler that uses append-only storage.
// The swampDataFolderPath is used as the parent folder, and data is stored
// in a single .hyd file (swampDataFolderPath + ".hyd").
//
// Configuration:
//   - maxBlockSize: Size of compressed blocks (default: 64KB)
//   - compactionThreshold: Fragmentation ratio to trigger compaction (default: 30%)
func NewV2(swampDataFolderPath string, maxDepth int) Chronicler {
	// The .hyd file is placed at the same level as the folder would be
	// e.g., /data/words/ap/apple -> /data/words/ap/apple.hyd
	hydFilePath := swampDataFolderPath + ".hyd"

	return &chroniclerV2{
		swampDataFolderPath:       swampDataFolderPath,
		hydFilePath:               hydFilePath,
		maxBlockSize:              v2.DefaultMaxBlockSize,
		compactionThreshold:       0.3,
		maxDepth:                  maxDepth,
		compactionOnSave:          true,
		minEntriesForCompact:      defaultMinEntriesForCompact,
		maxFileSizeForLoadCompact: defaultMaxFileSizeForLoadCompact,
	}
}

// NewV2WithName creates a new V2 chronicler with the swamp name for metadata storage.
// The swamp name is stored in the .hyd file and can be used for reverse lookup
// when iterating over hashed folder names.
func NewV2WithName(swampDataFolderPath string, maxDepth int, swampName string) Chronicler {
	hydFilePath := swampDataFolderPath + ".hyd"

	return &chroniclerV2{
		swampDataFolderPath:       swampDataFolderPath,
		hydFilePath:               hydFilePath,
		maxBlockSize:              v2.DefaultMaxBlockSize,
		compactionThreshold:       0.3,
		maxDepth:                  maxDepth,
		compactionOnSave:          true,
		swampName:                 swampName,
		minEntriesForCompact:      defaultMinEntriesForCompact,
		maxFileSizeForLoadCompact: defaultMaxFileSizeForLoadCompact,
	}
}

// NewV2WithConfig creates a V2 chronicler with custom configuration.
func NewV2WithConfig(swampDataFolderPath string, maxDepth int, maxBlockSize int, compactionThreshold float64) Chronicler {
	hydFilePath := swampDataFolderPath + ".hyd"

	return &chroniclerV2{
		swampDataFolderPath:       swampDataFolderPath,
		hydFilePath:               hydFilePath,
		maxBlockSize:              maxBlockSize,
		compactionThreshold:       compactionThreshold,
		maxDepth:                  maxDepth,
		compactionOnSave:          true,
		minEntriesForCompact:      defaultMinEntriesForCompact,
		maxFileSizeForLoadCompact: defaultMaxFileSizeForLoadCompact,
	}
}

func (c *chroniclerV2) DontSendFilePointer() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dontSendFilePointer = true
}

func (c *chroniclerV2) RegisterFilePointerFunction(filePointerFunction func(event []*FileNameEvent) error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.filePointerCallbackFunction = filePointerFunction
}

func (c *chroniclerV2) RegisterSaveFunction(swampSaveFunction func(t treasure.Treasure, guardID guard.ID) treasure.TreasureStatus) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.swampSaveFunction = swampSaveFunction
}

// RegisterLiveCountFunction wires a callback (typically beacon.Count) used by
// the Write()/Close()/Load() paths to estimate fragmentation in O(1) and
// decide whether inline compaction should run.
func (c *chroniclerV2) RegisterLiveCountFunction(liveCountFunction func() int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.liveCountFunc = liveCountFunction
}

func (c *chroniclerV2) GetSwampAbsPath() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.swampDataFolderPath
}

func (c *chroniclerV2) IsFilesystemInitiated() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.filesystemInitiated
}

// CreateDirectoryIfNotExists ensures the parent folder exists for the .hyd file.
// Note: In V2, we don't create the swamp folder itself, only the parent folders.
func (c *chroniclerV2) CreateDirectoryIfNotExists() {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Ensure parent directory exists
	parentDir := filepath.Dir(c.hydFilePath)
	if err := os.MkdirAll(parentDir, os.ModePerm); err != nil {
		slog.Error("cannot create parent directory for swamp",
			"path", parentDir,
			"error", err)
		return
	}

	c.filesystemInitiated = true
}

// Destroy removes the .hyd file and cleans up empty parent folders.
// After Destroy, Write() will be a no-op to prevent file recreation.
func (c *chroniclerV2) Destroy() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.destroyed = true

	if c.loadErr != nil {
		slog.Error("refusing to delete a swamp file that failed to load",
			"path", c.hydFilePath,
			"swamp_name", c.swampName,
			"load_error", c.loadErr)
		return
	}

	// Remove the .hyd file
	if err := os.Remove(c.hydFilePath); err != nil && !os.IsNotExist(err) {
		slog.Error("cannot delete swamp file",
			"path", c.hydFilePath,
			"error", err)
		return
	}

	// Clean up empty parent folders
	c.cleanupEmptyFolders(filepath.Dir(c.hydFilePath), c.maxDepth)
}

// Load reads all treasures from the .hyd file and populates the beacon index.
// It automatically handles the replay of INSERT/UPDATE/DELETE entries to
// build the final state with only live entries.
//
// Crash recovery: any leftover ".hyd.compact" temp file from a previous
// interrupted compaction is removed before reading. The atomic-rename
// guarantee in Compactor.Compact ensures the .hyd file is always either
// the full pre- or full post-compaction state, never mid-flight.
//
// Self-heal: after a successful index load, if the file is large enough,
// fragmented above the threshold, and not larger than maxFileSizeForLoadCompact,
// an inline compaction runs immediately so the swamp starts its session
// with a clean file. The lock is held the entire time, so this can never
// race with concurrent Write()/Close() on the same chronicler.
//
// Load fails (returns an error wrapping ErrSwampLoadFailed, loads nothing and
// leaves the file untouched) when the file exists but cannot be read
// completely and correctly. A swamp that came up empty instead would answer
// reads with "no data", and a write plus a delete would empty it and delete
// the file with all its data. Fatal:
//   - the file cannot be stat-ed, opened or read (permission, I/O error);
//   - the file header is invalid, or the V3 swamp name is cut short in a file
//     that is not the crash leftover below;
//   - the block walk hits an I/O error;
//   - the reader had to skip damaged bytes that are no torn block write
//     (v2.IsTornWrite), typically a complete block that fails its checksum
//     (bit rot), whether or not live entries remain: dropping a stored block
//     could bring back old values or deleted keys. SalvageFile recovers such
//     a file on an operator's explicit decision;
//   - an entry of a valid block does not decode into a treasure.
//
// Recoverable (intentional crash recovery):
//   - no file, or a file shorter than its header (created right before a
//     crash; holds no data, the writer recreates it): empty swamp;
//   - a fresh V3 header (no block, no entry recorded) and a file that ends
//     inside the swamp name (the process died between the header and the
//     name write): empty swamp, the writer recreates the file;
//   - invalid bytes between or after valid blocks when every damaged region
//     and the tail are torn block writes (all zero bytes, a cut block
//     header, a block cut short, or a block header whose body is all zero):
//     the reader skips them and the file is rewritten from the valid blocks
//     (repairDamagedFileLocked), an empty swamp when no live entry is left.
//     A crash during a block append leaves this.
//
// After a failed Load the chronicler refuses Write, ForceCompaction, the
// Close compaction and Destroy, so nothing can change or delete the file.
func (c *chroniclerV2) Load(indexObj beacon.Beacon) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Crash recovery — drop any leftover temp from a previously crashed
	// compaction. The .hyd file itself is always intact thanks to atomic
	// rename, but the temp file would otherwise sit around forever.
	if err := v2.CleanupCompactionTemp(c.hydFilePath); err != nil {
		slog.Warn("could not remove leftover compaction temp",
			"path", c.hydFilePath,
			"error", err)
	}

	// Check if file exists
	fileInfo, err := os.Stat(c.hydFilePath)
	if os.IsNotExist(err) {
		// No data file yet - empty swamp
		return nil
	}
	if err != nil {
		return c.failLoadLocked("stat", err)
	}

	// A file shorter than the file header never got its header written (the
	// process died right after creating it). It holds no data; the writer
	// recreates it on the first Write.
	if fileInfo.Size() < v2.FileHeaderSize {
		slog.Warn("swamp file shorter than its header, treating it as empty",
			"path", c.hydFilePath,
			"swamp_name", c.swampName,
			"file_size", fileInfo.Size())
		return nil
	}

	// A crash between the header write and the swamp name write of a new
	// file leaves a header and part of the name, nothing after it. It holds
	// no data; ensureWriter recreates the file on the first Write.
	cutName, err := v2.IsCutSwampNameLeftover(c.hydFilePath, c.swampName)
	if err != nil {
		return c.failLoadLocked("open", err)
	}
	if cutName {
		slog.Warn("swamp file ends inside its swamp name, treating it as empty",
			"path", c.hydFilePath,
			"swamp_name", c.swampName,
			"file_size", fileInfo.Size())
		return nil
	}

	// Open the reader
	reader, err := v2.NewFileReader(c.hydFilePath)
	if err != nil {
		return c.failLoadLocked("open", err)
	}

	// Load index and get swamp metadata
	index, swampNameFromFile, err := reader.LoadIndex()
	if err != nil {
		reader.Close()
		return c.failLoadLocked("read blocks", err)
	}

	// Capture header stats while the reader is still open. The header's
	// EntryCount reflects the total entries persisted across all writes
	// (live + dead) — exactly the value we need for inline-compaction
	// fragmentation estimates.
	header := reader.GetHeader()
	totalFromHeader := int64(0)
	if header != nil {
		totalFromHeader = int64(header.EntryCount)
	}
	recovery := reader.RecoveryStats()
	reader.Close()

	// The reader skipped damage. Dropping it is right only when every damaged
	// region and the tail are what a crash during a block append leaves
	// behind (v2.IsTornWrite): those bytes never held stored data. A complete
	// block that fails its checksum (bit rot) or bytes that are no block at
	// all are damage of stored data: dropping that block could bring back
	// old values or deleted keys, so the load fails whether or not live
	// entries remain. SalvageFile recovers such a file on an operator's
	// explicit decision.
	if recovery.Recovered() {
		torn, detail, terr := c.damageIsTornWriteLocked(recovery)
		if terr != nil {
			return c.failLoadLocked("read damaged bytes", terr)
		}
		if !torn {
			return c.failLoadLocked("read blocks", fmt.Errorf("%s is no torn block write (%d live entries readable, %d damaged regions, %d tail bytes)",
				detail, len(index), recovery.SkippedRegions, recovery.TailBytes))
		}
	}

	// Decode every entry before anything rewrites the file: an entry that
	// does not decode fails the load, and the file must stay as it was.
	treasures := make(map[string]treasure.Treasure, len(index))
	for key, entryData := range index {
		treasureObj, err := c.decodeTreasure(entryData)
		if err != nil {
			return c.failLoadLocked("decode treasure", fmt.Errorf("key %q: %w", key, err))
		}
		treasures[key] = treasureObj
	}

	// Update swamp name from file if not set
	if swampNameFromFile != "" && c.swampName == "" {
		c.swampName = swampNameFromFile
	}

	// Calculate fragmentation for later compaction decision
	liveEntries := len(index)

	// Initialize the persistent total-entries counter from the header.
	// If the header is stale (e.g., crash before final close updated it),
	// fall back to live count — Write() will append from there.
	c.totalEntriesInFile = totalFromHeader
	if c.totalEntriesInFile < int64(liveEntries) {
		c.totalEntriesInFile = int64(liveEntries)
	}

	// Damage repair: the reader skipped invalid bytes (torn block writes).
	// Rewrite the file from the recovered index so it is clean from now on
	// and no later writer appends after garbage.
	repaired := false
	if recovery.Recovered() {
		repaired = c.repairDamagedFileLocked(index, recovery)
	}

	// Self-heal: rewrite the file in place if it is heavily fragmented and
	// small enough that the rewrite cost is bounded. Skipping the size check
	// for very large files keeps summon latency predictable; those will be
	// compacted incrementally by the Write() trigger or a manual sweep.
	if !repaired && c.compactionOnSave && totalFromHeader >= int64(c.minEntriesForCompact) && liveEntries < int(totalFromHeader) {
		dead := totalFromHeader - int64(liveEntries)
		frag := float64(dead) / float64(totalFromHeader)
		c.lastFragmentation = frag
		if frag > c.compactionThreshold {
			fileSize := int64(0)
			if fi, err := os.Stat(c.hydFilePath); err == nil {
				fileSize = fi.Size()
			}
			if c.maxFileSizeForLoadCompact <= 0 || fileSize <= c.maxFileSizeForLoadCompact {
				slog.Info("load self-heal compaction triggered",
					"path", c.hydFilePath,
					"fragmentation", frag,
					"live_entries", liveEntries,
					"total_entries", totalFromHeader,
					"file_size", fileSize)
				result, cerr := v2.CompactFromIndex(c.hydFilePath, c.maxBlockSize, c.swampName, index, int(totalFromHeader))
				if cerr != nil {
					slog.Error("load self-heal compaction failed",
						"path", c.hydFilePath,
						"error", cerr)
					// Original file is intact; counters keep header-derived value.
				} else if result != nil && result.Compacted {
					c.totalEntriesInFile = int64(result.LiveEntries)
					c.lastFragmentation = 0
					slog.Info("load self-heal compaction completed",
						"path", c.hydFilePath,
						"old_size", result.OldFileSize,
						"new_size", result.NewFileSize,
						"saved_bytes", result.OldFileSize-result.NewFileSize)
				}
			} else {
				slog.Debug("load self-heal skipped due to file size cap",
					"path", c.hydFilePath,
					"file_size", fileSize,
					"cap", c.maxFileSizeForLoadCompact)
			}
		}
	}

	// Push all treasures to the beacon index
	indexObj.PushManyFromMap(treasures)

	slog.Debug("loaded swamp from V2 file",
		"path", c.hydFilePath,
		"live_entries", liveEntries,
		"fragmentation", c.lastFragmentation)
	return nil
}

// failLoadLocked records a fatal load error and returns it. From then on the
// chronicler leaves the file alone (see loadErr). Must be called with c.mu held.
func (c *chroniclerV2) failLoadLocked(step string, err error) error {
	c.loadErr = fmt.Errorf("%w: %s: %s: %v", ErrSwampLoadFailed, c.hydFilePath, step, err)
	return c.loadErr
}

// damageIsTornWriteLocked reports whether every damaged region the block
// walk skipped and the tail after the last valid block are torn block writes
// (v2.IsTornWrite). When not, detail names the first damage that is not.
// Must be called with c.mu held.
func (c *chroniclerV2) damageIsTornWriteLocked(recovery v2.RecoveryStats) (bool, string, error) {
	f, err := os.Open(c.hydFilePath)
	if err != nil {
		return false, "", err
	}
	defer f.Close()
	for _, r := range recovery.Regions {
		data := make([]byte, r.Length)
		if _, err := f.ReadAt(data, r.Offset); err != nil && !errors.Is(err, io.EOF) {
			return false, "", err
		}
		if !v2.IsTornWrite(data) {
			return false, fmt.Sprintf("damaged region of %d bytes at offset %d", r.Length, r.Offset), nil
		}
	}
	torn, err := c.tornTailLocked(f, recovery.ValidEnd)
	if err != nil {
		return false, "", err
	}
	if !torn {
		return false, fmt.Sprintf("damaged tail at offset %d", recovery.ValidEnd), nil
	}
	return true, "", nil
}

// tornTailLocked reports whether the bytes from validEnd (the end of the last
// valid block, or the data start when there is none) to EOF are a torn block
// write (v2.IsTornWrite), so no stored data is lost with them. Must be called
// with c.mu held.
func (c *chroniclerV2) tornTailLocked(f *os.File, validEnd int64) (bool, error) {
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	if info.Size() <= validEnd {
		return true, nil
	}
	data := make([]byte, info.Size()-validEnd)
	if _, err := f.ReadAt(data, validEnd); err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	return v2.IsTornWrite(data), nil
}

// repairDamagedFileLocked rewrites a .hyd file whose block walk had to skip
// invalid bytes, using the index recovered from the valid blocks. It runs
// regardless of the compaction settings and the Load size cap, because a
// damaged file must never keep growing. Returns true when the file was
// rewritten. Must be called with c.mu held and no writer open.
//
// Load calls it only when every skipped region is a torn block write, so the
// rewrite drops no stored data. If the rewrite fails, a torn tail is
// truncated to the end of the last valid block so the next writer does not
// append after it. A torn region in the middle of the file stays; the reader
// keeps skipping it on every load.
func (c *chroniclerV2) repairDamagedFileLocked(index map[string][]byte, recovery v2.RecoveryStats) bool {
	slog.Warn("swamp file damaged, recovered past invalid blocks",
		"path", c.hydFilePath,
		"swamp_name", c.swampName,
		"skipped_regions", recovery.SkippedRegions,
		"skipped_bytes", recovery.SkippedBytes,
		"tail_bytes", recovery.TailBytes,
		"valid_end", recovery.ValidEnd,
		"live_entries", len(index))

	total := c.totalEntriesInFile
	if total < int64(len(index)) {
		total = int64(len(index))
	}
	result, err := v2.CompactFromIndex(c.hydFilePath, c.maxBlockSize, c.swampName, index, int(total))
	if err == nil && result != nil && result.Compacted {
		c.totalEntriesInFile = int64(result.LiveEntries)
		c.lastFragmentation = 0
		slog.Info("damaged swamp file rewritten",
			"path", c.hydFilePath,
			"swamp_name", c.swampName,
			"old_size", result.OldFileSize,
			"new_size", result.NewFileSize,
			"live_entries", result.LiveEntries)
		return true
	}

	slog.Error("cannot rewrite damaged swamp file",
		"path", c.hydFilePath,
		"swamp_name", c.swampName,
		"error", err)
	if recovery.TailBytes > 0 {
		if terr := os.Truncate(c.hydFilePath, recovery.ValidEnd); terr != nil {
			slog.Error("cannot truncate torn tail of swamp file",
				"path", c.hydFilePath,
				"valid_end", recovery.ValidEnd,
				"error", terr)
		}
	}
	return false
}

// Write saves treasures to the .hyd file using append-only operations.
// Deleted treasures are written as DELETE entries.
// Modified/new treasures are written as UPDATE/INSERT entries.
//
// Performance optimization: Uses a persistent writer that stays open
// while the swamp is active. The writer is lazily initialized on first
// write and closed only when Close() is called on the chronicler.
func (c *chroniclerV2) Write(treasures []treasure.Treasure) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.destroyed {
		return
	}

	if len(treasures) == 0 {
		return
	}

	if c.loadErr != nil {
		slog.Error("refusing to write to a swamp file that failed to load",
			"path", c.hydFilePath,
			"swamp_name", c.swampName,
			"treasures", len(treasures),
			"load_error", c.loadErr)
		return
	}

	// Ensure we have a writer (lazy initialization)
	if err := c.ensureWriter(); err != nil {
		slog.Error("cannot initialize swamp file writer",
			"path", c.hydFilePath,
			"error", err)
		return
	}

	// Track file pointer events for callback
	var filePointerEvents []*FileNameEvent
	// Count successfully written entries so the in-memory total counter stays
	// in lockstep with what is actually persisted to the .hyd file.
	writtenCount := 0

	// Write each treasure as an entry
	for _, t := range treasures {
		guardID := t.StartTreasureGuard(true, guard.BodyAuthID)

		key := t.GetKey()
		// Check if treasure is deleted (DeletedAt > 0 means it's marked for deletion)
		// This works for both shadow delete and real delete
		isDeleted := t.GetDeletedAt() > 0

		var entry v2.Entry

		if isDeleted {
			// Write DELETE entry
			entry = v2.Entry{
				Operation: v2.OpDelete,
				Key:       key,
				Data:      nil,
			}
		} else {
			// Encode treasure to bytes
			data, err := c.encodeTreasure(t, guardID)
			if err != nil {
				slog.Error("cannot encode treasure",
					"key", key,
					"error", err)
				t.ReleaseTreasureGuard(guardID)
				continue
			}

			// Determine operation type
			op := v2.OpUpdate
			if t.GetFileName() == nil {
				op = v2.OpInsert
			}

			entry = v2.Entry{
				Operation: op,
				Key:       key,
				Data:      data,
			}
		}

		// Write the entry to persistent writer
		if err := c.writer.WriteEntry(entry); err != nil {
			slog.Error("cannot write entry to swamp file",
				"key", key,
				"error", err)
			t.ReleaseTreasureGuard(guardID)
			continue
		}
		writtenCount++

		// Mark the treasure as on disk while we still hold its guard. The
		// file pointer callback below runs after the whole batch; a delete
		// that landed in between used to see FileName == nil, skip the delete
		// entry, and the row came back on the next load.
		if !isDeleted && t.GetFileName() == nil {
			t.BodySetFileName(guardID, c.hydFilePath)
		}

		// Track for file pointer callback
		if !c.dontSendFilePointer {
			filePointerEvents = append(filePointerEvents, &FileNameEvent{
				TreasureKey: key,
				FileName:    c.hydFilePath,
			})
		}

		t.ReleaseTreasureGuard(guardID)
	}

	// Send file pointer callback if registered
	if len(filePointerEvents) > 0 && c.filePointerCallbackFunction != nil && !c.dontSendFilePointer {
		if err := c.filePointerCallbackFunction(filePointerEvents); err != nil {
			slog.Error("file pointer callback failed",
				"error", err)
		}
	}

	// Update the persistent total-entries counter with however many entries
	// actually made it into the writer's buffer (errored entries are skipped
	// above with `continue`).
	c.totalEntriesInFile += int64(writtenCount)

	// Note: We don't close the writer here.
	// The writer stays open and is closed when Close() is called.
	//
	// Inline compaction trigger: now that the counters are up to date, do an
	// O(1) fragmentation check against the live-count callback. If the file
	// is heavily fragmented we run compaction synchronously, still under
	// c.mu.Lock(), so no concurrent Write() can race us.
	c.maybeCompactInline()
}

// ensureWriter creates the persistent writer if it doesn't exist.
// For new files, uses V3 format (swamp name stored in header area).
// For existing files, preserves the existing format.
// Must be called with lock held.
func (c *chroniclerV2) ensureWriter() error {
	if c.writer != nil && !c.writerClosed {
		return nil
	}

	// Check if this is a new file (doesn't exist yet)
	isNewFile := false
	if fi, err := os.Stat(c.hydFilePath); os.IsNotExist(err) {
		isNewFile = true
	} else if err == nil && fi.Size() < v2.FileHeaderSize {
		// Headerless leftover of a crash (see Load): opening it for append
		// fails on the header read and every write would be dropped. It holds
		// no data, so replace it with a fresh file.
		slog.Warn("recreating swamp file shorter than its header",
			"path", c.hydFilePath,
			"swamp_name", c.swampName,
			"file_size", fi.Size())
		if rerr := os.Remove(c.hydFilePath); rerr != nil && !os.IsNotExist(rerr) {
			return rerr
		}
		isNewFile = true
	} else if err == nil {
		// Header written, swamp name cut short by a crash (see Load):
		// appending after it would put blocks at the wrong offset. It holds
		// no data, so replace it with a fresh file.
		cutName, cerr := v2.IsCutSwampNameLeftover(c.hydFilePath, c.swampName)
		if cerr != nil {
			return cerr
		}
		if cutName {
			slog.Warn("recreating swamp file whose swamp name was cut short",
				"path", c.hydFilePath,
				"swamp_name", c.swampName,
				"file_size", fi.Size())
			if rerr := os.Remove(c.hydFilePath); rerr != nil && !os.IsNotExist(rerr) {
				return rerr
			}
			isNewFile = true
		}
	}

	var writer *v2.FileWriter
	var err error

	if isNewFile && c.swampName != "" {
		// New file: use V3 format with name in header area
		writer, err = v2.NewFileWriterWithName(c.hydFilePath, c.maxBlockSize, c.swampName)
	} else {
		// Existing file: preserve format (V2 or V3)
		writer, err = v2.NewFileWriter(c.hydFilePath, c.maxBlockSize)
	}
	if err != nil {
		return err
	}

	c.writer = writer
	c.writerClosed = false

	return nil
}

// maybeCompactInline checks the in-memory counters and triggers an inline
// compaction if fragmentation exceeds the threshold.
//
// Must be called with c.mu held. The compaction itself runs synchronously
// under the same lock — this is what guarantees no concurrent Write() can
// race with the temp-file build and atomic rename.
//
// Hysteresis: compaction is only considered when total >= 2 × live. This
// prevents an oscillating workload (rewrite the same N keys repeatedly)
// from compacting on every batch — it amortizes the rewrite cost so that
// each compaction does at least live× useful work, bounding the total
// rewrite cost to O(N log N) for N writes.
func (c *chroniclerV2) maybeCompactInline() {
	if !c.compactionOnSave {
		return
	}
	if c.liveCountFunc == nil {
		return
	}
	total := c.totalEntriesInFile
	if total < int64(c.minEntriesForCompact) {
		return
	}

	live := int64(c.liveCountFunc())
	if live < 0 {
		live = 0
	}
	if live > total {
		// Should not happen, but guard against counter drift.
		return
	}
	// Hysteresis guard — refuse to compact unless the file has roughly
	// doubled in size since the last compaction (or initial load).
	if total < 2*live {
		dead := total - live
		if dead <= 0 {
			c.lastFragmentation = 0
		} else {
			c.lastFragmentation = float64(dead) / float64(total)
		}
		return
	}
	dead := total - live
	if dead <= 0 {
		c.lastFragmentation = 0
		return
	}

	frag := float64(dead) / float64(total)
	c.lastFragmentation = frag
	if frag <= c.compactionThreshold {
		return
	}

	if err := c.runCompactionLocked(); err != nil {
		slog.Error("inline compaction failed",
			"path", c.hydFilePath,
			"error", err)
		// Counters left as-is — next trigger will retry.
	}
}

// runCompactionLocked closes the open writer, runs a full file compaction,
// and updates counters. Must be called with c.mu held.
//
// Safety invariants:
//   - All writes go through c.mu, so no concurrent appender can race the
//     compaction's read/temp-write/rename sequence.
//   - The Compactor uses atomic os.Rename, so the .hyd file is always either
//     the full pre-compaction or the full post-compaction state — never mid.
//   - On any error path inside Compactor.Compact, the original file is left
//     intact and the temp file is removed.
func (c *chroniclerV2) runCompactionLocked() error {
	// Close the writer so its file handle is released and all buffered data
	// is flushed before the compactor reads the file.
	if c.writer != nil && !c.writerClosed {
		if err := c.writer.Close(); err != nil {
			return err
		}
		c.writerClosed = true
		c.writer = nil
	}

	// Defensively wipe any leftover temp from a previously crashed run before
	// the compactor creates a fresh one (it would also overwrite, but explicit
	// cleanup keeps logs honest).
	_ = v2.CleanupCompactionTemp(c.hydFilePath)

	compactor := v2.NewCompactor(c.hydFilePath, c.maxBlockSize, 0)
	result, err := compactor.Compact()
	if err != nil {
		return err
	}
	if result == nil || !result.Compacted {
		return nil
	}

	// After compaction the file contains exactly the live entries.
	c.totalEntriesInFile = int64(result.LiveEntries)
	c.lastFragmentation = 0

	slog.Info("compaction completed",
		"path", c.hydFilePath,
		"old_size", result.OldFileSize,
		"new_size", result.NewFileSize,
		"live_entries", result.LiveEntries,
		"removed_entries", result.RemovedEntries,
		"saved_bytes", result.OldFileSize-result.NewFileSize)
	return nil
}

// encodeTreasure serializes a treasure to bytes using GOB encoding.
func (c *chroniclerV2) encodeTreasure(t treasure.Treasure, guardID guard.ID) ([]byte, error) {
	// Get the raw bytes from treasure
	data, err := t.ConvertToByte(guardID)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// decodeTreasure deserializes bytes back to a treasure object.
func (c *chroniclerV2) decodeTreasure(data []byte) (treasure.Treasure, error) {
	if len(data) == 0 {
		return nil, errors.New("empty treasure data")
	}

	t := treasure.New(c.swampSaveFunction)
	guardID := t.StartTreasureGuard(true, guard.BodyAuthID)
	defer t.ReleaseTreasureGuard(guardID)

	// Load from bytes - note: fileName is the .hyd file for V2
	if err := t.LoadFromByte(guardID, data, c.hydFilePath); err != nil {
		return nil, err
	}

	return t, nil
}

// cleanupEmptyFolders removes empty parent folders up to maxDepth levels.
func (c *chroniclerV2) cleanupEmptyFolders(folderPath string, maxDepth int) {
	for i := 0; i < maxDepth; i++ {
		// Try to remove the folder
		err := os.Remove(folderPath)
		if err != nil {
			// Folder is not empty or doesn't exist
			break
		}

		// Move to parent
		folderPath = filepath.Dir(folderPath)
	}
}

// GetFragmentation returns the last calculated fragmentation ratio.
func (c *chroniclerV2) GetFragmentation() float64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.lastFragmentation
}

// ForceCompaction runs compaction regardless of fragmentation threshold.
// Shares the locked critical-section pattern with the inline trigger so it
// is safe to call concurrently with normal swamp activity.
func (c *chroniclerV2) ForceCompaction() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loadErr != nil {
		return c.loadErr
	}
	return c.runCompactionLocked()
}

// Close flushes all pending writes and closes the file handle.
// This method MUST be called when the swamp is closing to ensure
// all data is written to disk. After Close(), the chronicler
// can be reopened by calling Write() again (lazy reinitialization).
//
// The Close() method also checks if compaction is needed and runs it
// if the fragmentation threshold is exceeded — this runs even when no
// writer was opened in this session, so a swamp that was only loaded
// (read-only) can still self-heal a previously-fragmented file.
func (c *chroniclerV2) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Close the writer if currently open. Skip cleanly if already closed
	// or never opened — we still want the compaction check below to run.
	if c.writer != nil && !c.writerClosed {
		if err := c.writer.Close(); err != nil {
			slog.Error("failed to close V2 chronicler writer",
				"path", c.hydFilePath,
				"error", err)
			return err
		}
		c.writerClosed = true
		c.writer = nil
		slog.Debug("V2 chronicler closed",
			"path", c.hydFilePath)
	}

	// Compaction check runs unconditionally on Close — this is the safety net
	// for swamps that idle out without enough writes to hit the inline trigger,
	// or that were only ever loaded in this session. Never on a file that
	// failed to load: the compactor would rewrite it from what it can read.
	if c.loadErr == nil {
		c.maybeCompactInline()
	}
	return nil
}

// Sync forces a sync of pending data to disk without closing the writer.
// Use this for periodic syncs when you want to ensure data durability
// but keep the writer open for more writes.
func (c *chroniclerV2) Sync() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.writer == nil || c.writerClosed {
		return nil
	}

	return c.writer.Sync()
}

// gobEncode is a helper for GOB encoding
func gobEncode(v interface{}) ([]byte, error) {
	var buf bytes.Buffer
	enc := gob.NewEncoder(&buf)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// gobDecode is a helper for GOB decoding
func gobDecode(data []byte, v interface{}) error {
	buf := bytes.NewReader(data)
	dec := gob.NewDecoder(buf)
	return dec.Decode(v)
}
