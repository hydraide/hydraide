// Command hyd-scan is a read-only integrity scanner for HydrAIDE V2/V3 swamp
// files (.hyd).
//
// It walks a data directory, reads every .hyd file with O_RDONLY (no lock, no
// write, no rename, no truncate, no repair) and reports per file what the
// server's chronicler Load would find: the header, every block (checksum,
// decompression, entry parsing, treasure decoding), the state of the bytes
// after the last valid block and the live entry count after replaying sets
// and deletes. Each file gets one class; see ClassLegend.
//
// Usage:
//
//	hyd-scan -root <dir> [-workers N] [-json out.json] [-json-blocks] [-max-mb-per-sec M]
//
// Progress goes to stderr every 30 seconds; the class summary and the
// non-OK files go to stdout. -json streams one JSON object per line (JSON
// Lines): one {"file": ...} line per scanned file as it finishes, then one
// {"summary": ...} line, so memory stays flat on millions of swamps. The exit code is 0 when the scan finished
// (whatever it found) and 2 on a usage or walk error.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hydraide/hydraide/app/core/hydra/swamp/metadata"
	"github.com/hydraide/hydraide/app/panichandler"
)

type options struct {
	root       string
	workers    int
	jsonOut    string
	jsonBlocks bool
	maxMBps    float64
	progress   time.Duration
	jsonSink   *json.Encoder // per-file JSON Lines output, nil without -json
}

// scanResult is everything one run produced.
type scanResult struct {
	Root         string         `json:"root"`
	StartedAt    time.Time      `json:"started_at"`
	FinishedAt   time.Time      `json:"finished_at"`
	Files        int            `json:"files"`
	Bytes        int64          `json:"bytes"`
	Classes      map[string]int `json:"classes"`
	V1SwampDirs  int            `json:"v1_swamp_dirs"`
	CompactTemps int            `json:"compaction_temp_files"`
	WalkErrors   []string       `json:"walk_errors,omitempty"`
	jsonErr      error
	NonOK        []FileReport `json:"non_ok"`
}

func main() {
	var o options
	flag.StringVar(&o.root, "root", "", "data directory to scan (required)")
	flag.IntVar(&o.workers, "workers", 4, "number of files scanned in parallel")
	flag.StringVar(&o.jsonOut, "json", "", "stream every file's report as JSON Lines to this path (must be outside -root)")
	flag.BoolVar(&o.jsonBlocks, "json-blocks", false, "include every block of every file in the JSON (large); by default only blocks of interest are listed")
	flag.Float64Var(&o.maxMBps, "max-mb-per-sec", 0, "read rate limit in MiB/s shared by all workers (0 = unlimited)")
	flag.Parse()
	o.progress = 30 * time.Second

	if o.root == "" || o.workers < 1 {
		flag.Usage()
		os.Exit(2)
	}
	if err := checkJSONPath(o.root, o.jsonOut); err != nil {
		fmt.Fprintln(os.Stderr, "hyd-scan:", err)
		os.Exit(2)
	}

	var jsonFile *os.File
	if o.jsonOut != "" {
		f, err := os.Create(o.jsonOut)
		if err != nil {
			fmt.Fprintln(os.Stderr, "hyd-scan:", err)
			os.Exit(2)
		}
		jsonFile = f
		o.jsonSink = json.NewEncoder(f)
	}

	res, err := run(o, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "hyd-scan:", err)
		os.Exit(2)
	}
	printReport(os.Stdout, res)
	if jsonFile != nil {
		err := o.jsonSink.Encode(map[string]any{"summary": res})
		if cerr := jsonFile.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = res.jsonErr
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "hyd-scan: write json:", err)
			os.Exit(2)
		}
		fmt.Fprintf(os.Stdout, "\nJSON report: %s\n", o.jsonOut)
	}
}

// checkJSONPath refuses a JSON output inside the scanned tree: the scan
// must not create files among the data.
func checkJSONPath(root, out string) error {
	if out == "" {
		return nil
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	absOut, err := filepath.Abs(out)
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(absRoot, absOut); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("-json %s is inside -root %s; write it elsewhere", out, root)
	}
	return nil
}

// run walks the tree and scans every .hyd file with o.workers workers.
func run(o options, progressOut io.Writer) (*scanResult, error) {
	info, err := os.Stat(o.root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", o.root)
	}

	res := &scanResult{Root: o.root, StartedAt: time.Now(), Classes: map[string]int{}}
	rl := newRateLimiter(o.maxMBps)

	paths := make(chan string, 1024)
	reports := make(chan FileReport, 1024)
	var found, done, bytesDone atomic.Int64
	var walkDone atomic.Bool

	// Walker.
	v1Dirs := map[string]bool{}
	var walkWG sync.WaitGroup
	walkWG.Add(1)
	panichandler.SafeGo("hyd-scan walk", func() {
		defer walkWG.Done()
		defer close(paths)
		defer walkDone.Store(true)
		_ = filepath.WalkDir(o.root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				res.WalkErrors = append(res.WalkErrors, err.Error())
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			name := d.Name()
			switch {
			case strings.HasSuffix(name, ".hyd") && d.Type().IsRegular():
				found.Add(1)
				paths <- path
			case strings.HasSuffix(name, ".hyd.compact"):
				res.CompactTemps++
			case name == metadata.MetaFile || (filepath.Ext(name) == "" && isV1DataFileName(name)):
				v1Dirs[filepath.Dir(path)] = true
			}
			return nil
		})
	})

	// Workers.
	var wg sync.WaitGroup
	for i := 0; i < o.workers; i++ {
		wg.Add(1)
		panichandler.SafeGo("hyd-scan worker", func() {
			defer wg.Done()
			for p := range paths {
				rep := scanFile(p, rl, time.Now(), o.jsonBlocks)
				done.Add(1)
				bytesDone.Add(rep.Size)
				reports <- rep
			}
		})
	}
	var closeWG sync.WaitGroup
	closeWG.Add(1)
	panichandler.SafeGo("hyd-scan closer", func() {
		defer closeWG.Done()
		wg.Wait()
		close(reports)
	})

	ticker := time.NewTicker(o.progress)
	defer ticker.Stop()
	for {
		select {
		case rep, ok := <-reports:
			if !ok {
				walkWG.Wait()
				closeWG.Wait()
				res.V1SwampDirs = len(v1Dirs)
				res.FinishedAt = time.Now()
				sort.Slice(res.NonOK, func(i, j int) bool { return res.NonOK[i].Path < res.NonOK[j].Path })
				return res, nil
			}
			res.Files++
			res.Bytes += rep.Size
			res.Classes[rep.Class]++
			if o.jsonSink != nil && res.jsonErr == nil {
				res.jsonErr = o.jsonSink.Encode(map[string]any{"file": rep})
			}
			if rep.Class != ClassOK {
				res.NonOK = append(res.NonOK, rep)
			}
		case <-ticker.C:
			walking := ""
			if !walkDone.Load() {
				walking = " (still walking)"
			}
			fmt.Fprintf(progressOut, "%s progress: %d/%d files%s, %.1f MiB, %s\n",
				time.Now().Format(time.RFC3339), done.Load(), found.Load(), walking,
				float64(bytesDone.Load())/(1024*1024), classLine(res.Classes))
		}
	}
}

func classLine(c map[string]int) string {
	var parts []string
	for _, k := range ClassOrder {
		if c[k] > 0 {
			parts = append(parts, fmt.Sprintf("%s=%d", k, c[k]))
		}
	}
	if len(parts) == 0 {
		return "no file scanned yet"
	}
	return strings.Join(parts, " ")
}

func printReport(w io.Writer, res *scanResult) {
	fmt.Fprintf(w, "hyd-scan %s\n", res.Root)
	fmt.Fprintf(w, "scanned %d .hyd files, %.1f MiB, in %s\n", res.Files, float64(res.Bytes)/(1024*1024), res.FinishedAt.Sub(res.StartedAt).Round(time.Second))
	fmt.Fprintf(w, "V1 swamp folders: %d\n", res.V1SwampDirs)
	fmt.Fprintf(w, "leftover compaction temp files (*.hyd.compact): %d\n", res.CompactTemps)
	if len(res.WalkErrors) > 0 {
		fmt.Fprintf(w, "walk errors: %d\n", len(res.WalkErrors))
		for i, e := range res.WalkErrors {
			if i == 20 {
				fmt.Fprintf(w, "  ... %d more\n", len(res.WalkErrors)-20)
				break
			}
			fmt.Fprintf(w, "  %s\n", e)
		}
	}

	fmt.Fprintf(w, "\n%-28s %10s  %s\n", "CLASS", "FILES", "WHAT LOAD DOES")
	for _, k := range ClassOrder {
		fmt.Fprintf(w, "%-28s %10d  %s\n", k, res.Classes[k], ClassLegend[k])
	}

	if len(res.NonOK) == 0 {
		fmt.Fprintf(w, "\nno non-OK file\n")
		return
	}
	fmt.Fprintf(w, "\nnon-OK files (%d):\n", len(res.NonOK))
	for _, r := range res.NonOK {
		fmt.Fprintf(w, "\n%s %s\n", r.Class, r.Path)
		if len(r.Flags) > 1 {
			fmt.Fprintf(w, "  also: %s\n", strings.Join(r.Flags[1:], ", "))
		}
		fmt.Fprintf(w, "  size=%d mtime=%s recently_written=%v\n", r.Size, r.ModTime.Format(time.RFC3339), r.RecentlyWritten)
		if r.Error != "" {
			fmt.Fprintf(w, "  error: %s\n", r.Error)
		}
		if r.HeaderValid {
			name := r.SwampName
			if name == "" {
				name = "-"
			}
			fmt.Fprintf(w, "  version=%d swamp=%s valid_blocks=%d (header says %d) entries=%d live=%d undecodable=%d (live %d)\n",
				r.Version, name, r.ValidBlocks, r.HeaderBlockCount, r.TotalEntries, r.LiveEntries, r.Undecodable, r.UndecodableLive)
			fmt.Fprintf(w, "  tail: %s at %d, %d bytes", r.Tail.State, r.Tail.Offset, r.Tail.Length)
			if r.Tail.Detail != "" {
				fmt.Fprintf(w, " (%s)", r.Tail.Detail)
			}
			fmt.Fprintln(w)
		}
		for _, g := range r.Gaps {
			if g.Mid {
				fmt.Fprintf(w, "  gap at %d, %d bytes, then a valid block: %s\n", g.Offset, g.Length, describeBad(g.First))
			}
		}
		if len(r.UndecodableKeys) > 0 {
			fmt.Fprintf(w, "  undecodable live keys (sample): %q\n", r.UndecodableKeys)
		}
		for _, n := range r.Notes {
			fmt.Fprintf(w, "  note: %s\n", n)
		}
	}
}

// isV1DataFileName mirrors the V1 migrator's check: V1 data files are
// UUID-like names of hex digits and dashes, without an extension.
func isV1DataFileName(name string) bool {
	if name == "" {
		return false
	}
	for _, c := range name {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') || c == '-') {
			return false
		}
	}
	return true
}
