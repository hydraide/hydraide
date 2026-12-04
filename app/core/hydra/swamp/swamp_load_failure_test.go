package swamp

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hydraide/hydraide/app/core/hydra/swamp/beacon"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/chronicler"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/metadata"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure/guard"
	"github.com/hydraide/hydraide/app/name"
	"github.com/stretchr/testify/require"
)

// TestLoadFailure_WriteAndEmptyingDeleteKeepFile covers a swamp built on a
// .hyd file that cannot be read (its only block fails its checksum). Load
// used to log the error and leave the swamp empty; a write followed by a
// delete of that key then emptied the swamp, and its auto-destroy deleted the
// file with all the data it could not read. The file must stay, byte for
// byte, for both write intervals.
func TestLoadFailure_WriteAndEmptyingDeleteKeepFile(t *testing.T) {
	for _, writeInterval := range []time.Duration{0, time.Second} {
		t.Run(writeInterval.String(), func(t *testing.T) {
			dataRoot := filepath.Join(t.TempDir(), "hydraide-data")
			require.NoError(t, os.MkdirAll(dataRoot, 0o755))
			swampName := name.New().Sanctuary("load-failure").Realm("r").Swamp("s")
			hashPath := swampName.GetFullHashPath(dataRoot, dataLossIslandID, dataLossMaxDepth, dataLossMaxFolders)
			hydPath := hashPath + ".hyd"

			// A file with one block of real data.
			seed := chronicler.NewV2WithName(hashPath, dataLossMaxDepth, swampName.Get())
			seed.CreateDirectoryIfNotExists()
			bc := beacon.New()
			seed.RegisterLiveCountFunction(bc.Count)
			tr := treasure.New(nil)
			g := tr.StartTreasureGuard(true, guard.BodyAuthID)
			tr.BodySetKey(g, "stored")
			tr.SetContentString(g, "data that must survive")
			tr.ReleaseTreasureGuard(g)
			bc.Add(tr)
			seed.Write([]treasure.Treasure{tr})
			require.NoError(t, seed.Close())

			// Bit rot in the only block: the file cannot be read.
			data, err := os.ReadFile(hydPath)
			require.NoError(t, err)
			data[len(data)-1] ^= 0xFF
			require.NoError(t, os.WriteFile(hydPath, data, 0o644))

			chron := chronicler.NewV2WithName(hashPath, dataLossMaxDepth, swampName.Get())
			chron.CreateDirectoryIfNotExists()
			meta := metadata.NewNoop()
			meta.SetSwampName(swampName)
			fss := &FilesystemSettings{ChroniclerInterface: chron, WriteInterval: writeInterval}
			sw := New(swampName, time.Hour, fss, func(*Event) {}, func(*Info) {}, func(name.Name) {}, meta)

			sw.BeginVigil()
			nt := sw.CreateTreasure("new")
			ng := nt.StartTreasureGuard(true)
			nt.SetContentString(ng, "v")
			nt.Save(ng)
			nt.ReleaseTreasureGuard(ng)
			sw.CeaseVigil()

			sw.BeginVigil()
			_ = sw.DeleteTreasure("new", false)
			sw.CeaseVigil()

			if !sw.IsClosing() {
				sw.Close()
			}
			waitCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = sw.WaitForGracefulClose(waitCtx)

			after, err := os.ReadFile(hydPath)
			require.NoError(t, err, "the unreadable swamp file must not be deleted")
			require.True(t, bytes.Equal(data, after), "the unreadable swamp file must stay unchanged")
		})
	}
}
