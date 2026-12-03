package hydra

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hydraide/hydraide/app/core/filesystem"
	"github.com/hydraide/hydraide/app/core/settings"
	"github.com/hydraide/hydraide/app/name"
)

// dataFolderSettings serves only the three getters IsExistSwamp uses; the
// embedded interface is nil.
type dataFolderSettings struct {
	settings.Settings
	dataFolder string
}

func (s *dataFolderSettings) GetHydraAbsDataFolderPath() string { return s.dataFolder }
func (s *dataFolderSettings) GetHashFolderDepth() int           { return 2 }
func (s *dataFolderSettings) GetMaxFoldersPerLevel() int        { return 2000 }

// A stat error on the .hyd file other than "not exist" (permission denied,
// I/O) means the answer is unknown. It must come back as an error, never as
// "does not exist": clients read "does not exist" as an empty swamp.
func TestIsExistSwamp_StatErrorIsNotNotExist(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}

	dataFolder := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dataFolder, 0o755); err != nil {
		t.Fatal(err)
	}
	// An unreadable data folder makes os.Stat on any path under it fail with
	// EACCES instead of ENOENT.
	if err := os.Chmod(dataFolder, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dataFolder, 0o755) })

	h := &hydra{
		settingsInterface:   &dataFolderSettings{dataFolder: dataFolder},
		filesystemInterface: filesystem.New(),
	}
	swampName := name.New().Sanctuary("test").Realm("isexist").Swamp("unreadable")

	exists, err := h.IsExistSwamp(1, swampName)
	if err == nil {
		t.Fatalf("IsExistSwamp = (%v, nil), want an error for an unreadable path", exists)
	}
	if exists {
		t.Fatalf("IsExistSwamp reported true together with an error")
	}
}

// A .hyd file that is simply missing still falls through to the V1 folder
// check and reads as "does not exist" without an error.
func TestIsExistSwamp_MissingIsNotAnError(t *testing.T) {
	dataFolder := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dataFolder, 0o755); err != nil {
		t.Fatal(err)
	}
	h := &hydra{
		settingsInterface:   &dataFolderSettings{dataFolder: dataFolder},
		filesystemInterface: filesystem.New(),
	}
	swampName := name.New().Sanctuary("test").Realm("isexist").Swamp("missing")

	exists, err := h.IsExistSwamp(1, swampName)
	if err != nil || exists {
		t.Fatalf("IsExistSwamp = (%v, %v), want (false, nil)", exists, err)
	}
}
