package swamp

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hydraide/hydraide/app/core/filesystem"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/beacon"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/chronicler"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/metadata"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure/guard"
	"github.com/hydraide/hydraide/app/core/settings"
	"github.com/hydraide/hydraide/app/name"
	"github.com/stretchr/testify/assert"
)

const (
	sanctuaryForQuickTest = "quick-test"
	testAllServers        = 100
	testMaxDepth          = 3
	testMaxFolderPerLevel = 2000
)

func TestNew(t *testing.T) {

	fsInterface := filesystem.New()
	settingsInterface := settings.New(testMaxDepth, testMaxFolderPerLevel)
	// gyors filementés és bezárás a tesztekhez
	fss := &settings.FileSystemSettings{
		WriteIntervalSec: 1,
		MaxFileSizeByte:  8192,
	}
	settingsInterface.RegisterPattern(name.New().Sanctuary(sanctuaryForQuickTest).Realm("*").Swamp("*"), false, 1, fss)
	closeAfterIdle := 1 * time.Second
	writeInterval := 1 * time.Second
	maxFileSize := int64(8192)

	t.Run("should create a treasure", func(t *testing.T) {

		swampEventCallbackFunc := func(e *Event) {
			fmt.Println("event received")
		}

		closeCallbackFunc := func(n name.Name) {
			t.Log("swamp closed" + n.Get())
		}

		swampInfoCallbackFunc := func(i *Info) {
			fmt.Println("info received")
		}

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("create").Swamp("treasure")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)

		treasureInterface := swampInterface.CreateTreasure("test")
		assert.NotNil(t, treasureInterface)

		swampInterface.Destroy()

	})

	t.Run("should close a swamp by the close function", func(t *testing.T) {

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("should-close-the-swamp").Swamp("by-the-close-button")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		wg := &sync.WaitGroup{}
		wg.Add(1)

		closeCounter := 0

		swampEventCallbackFunc := func(e *Event) {
			fmt.Println("event received")
		}

		closeCallbackFunc := func(n name.Name) {
			t.Log("swamp closed " + n.Get())
			closeCounter++
			// a destroy funkció is küld egy closed eseményt, ezért itt 2 esemény is keletkezik
			if closeCounter == 1 {
				wg.Done()
			}
		}

		swampInfoCallbackFunc := func(i *Info) {
			fmt.Println("info received")
		}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)
		swampInterface.BeginVigil()

		treasureInterface := swampInterface.CreateTreasure("test")
		// treasureInterface should not be nil
		assert.NotNil(t, treasureInterface)
		guardID := treasureInterface.StartTreasureGuard(true)
		treasureInterface.Save(guardID)
		treasureInterface.ReleaseTreasureGuard(guardID)

		swampInterface.CeaseVigil()
		swampInterface.Close()

		wg.Wait()

		swampInterface.Destroy()

	})

	t.Run("should close a swamp by the idle setting", func(t *testing.T) {

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("should-close-the-swamp").Swamp("by-idle-setting")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		isClosed := int32(0)
		swampEventCallbackFunc := func(e *Event) {
			fmt.Println("event received")
		}

		closeCallbackFunc := func(n name.Name) {
			t.Log("swamp closed" + n.Get())
			atomic.StoreInt32(&isClosed, 1)
		}

		swampInfoCallbackFunc := func(i *Info) {
			fmt.Println("info received")
		}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}
		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)

		swampInterface.BeginVigil()
		treasureInterface := swampInterface.CreateTreasure("test")
		if treasureInterface == nil {
			t.Errorf("treasureInterface should not be nil")
		}
		swampInterface.CeaseVigil()

		time.Sleep(2100 * time.Millisecond)

		assert.Equal(t, int32(1), atomic.LoadInt32(&isClosed), "swamp should be closed")

		swampInterface.Destroy()

	})

}
func TestSwamp_DeleteAllTreasures(t *testing.T) {

	fsInterface := filesystem.New()
	settingsInterface := settings.New(testMaxDepth, testMaxFolderPerLevel)
	// gyors filementés és bezárás a tesztekhez
	// gyors filementés és bezárás a tesztekhez
	fss := &settings.FileSystemSettings{
		WriteIntervalSec: 1,
		MaxFileSizeByte:  8192,
	}
	settingsInterface.RegisterPattern(name.New().Sanctuary(sanctuaryForQuickTest).Realm("*").Swamp("*"), false, 1, fss)
	closeAfterIdle := 1 * time.Second
	writeInterval := 1 * time.Second
	maxFileSize := int64(8192)

	t.Run("should delete all treasures", func(t *testing.T) {

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("should-delete").Swamp("all-treasures")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {
			fmt.Println("event received")
		}

		closeCallbackFunc := func(n name.Name) {
			t.Log("swamp closed" + n.Get())
		}

		swampInfoCallbackFunc := func(i *Info) {
			fmt.Println("info received")
		}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)
		swampInterface.BeginVigil()
		for i := 0; i < 100; i++ {
			treasureInterface := swampInterface.CreateTreasure(fmt.Sprintf("test-%d", i))
			if treasureInterface == nil {
				t.Errorf("treasureInterface should not be nil")
			}
			guardID := treasureInterface.StartTreasureGuard(true)
			_ = treasureInterface.Save(guardID)
			treasureInterface.ReleaseTreasureGuard(guardID)
		}

		assert.Equal(t, 100, swampInterface.CountTreasures(), "treasures should be 100")

		// get all treasures
		treasures := swampInterface.GetAll()
		for _, treasure := range treasures {
			if err := swampInterface.DeleteTreasure(treasure.GetKey(), false); err != nil {
				t.Errorf("error should be nil")
			}
		}
		assert.Equal(t, 0, swampInterface.CountTreasures(), "treasures should be 0")

		swampInterface.CeaseVigil()

	})

}
func TestSwamp_SendingInformation(t *testing.T) {

	fsInterface := filesystem.New()
	settingsInterface := settings.New(testMaxDepth, testMaxFolderPerLevel)
	// gyors filementés és bezárás a tesztekhez
	fss := &settings.FileSystemSettings{
		WriteIntervalSec: 1,
		MaxFileSizeByte:  8192,
	}
	settingsInterface.RegisterPattern(name.New().Sanctuary(sanctuaryForQuickTest).Realm("*").Swamp("*"), false, 1, fss)
	closeAfterIdle := 1 * time.Second
	writeInterval := 1 * time.Second
	maxFileSize := int64(8192)

	t.Run("should send information after all saved treasures", func(t *testing.T) {

		allTests := 100

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("should-send").Swamp("information")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		wg := &sync.WaitGroup{}
		wg.Add(1)

		allInfoCounter := 0
		swampEventCallbackFunc := func(e *Event) {}

		closeCallbackFunc := func(n name.Name) {}

		swampInfoCallbackFunc := func(i *Info) {
			allInfoCounter++
			if allInfoCounter == allTests {
				wg.Done()
			}
		}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)

		swampInterface.StartSendingInformation()

		for i := 0; i < allTests; i++ {
			treasureInterface := swampInterface.CreateTreasure(fmt.Sprintf("test-%d-%d", time.Now().UnixNano(), i))
			if treasureInterface == nil {
				t.Errorf("treasureInterface should not be nil")
			}
			guardID := treasureInterface.StartTreasureGuard(true)
			_ = treasureInterface.Save(guardID)
			treasureInterface.ReleaseTreasureGuard(guardID)
		}

		wg.Wait()

		swampInterface.StopSendingInformation()

		swampInterface.Destroy()

	})

}
func TestSwamp_SendingEvent(t *testing.T) {

	fsInterface := filesystem.New()
	settingsInterface := settings.New(testMaxDepth, testMaxFolderPerLevel)
	// gyors filementés és bezárás a tesztekhez
	fss := &settings.FileSystemSettings{
		WriteIntervalSec: 1,
		MaxFileSizeByte:  8192,
	}
	settingsInterface.RegisterPattern(name.New().Sanctuary(sanctuaryForQuickTest).Realm("*").Swamp("*"), false, 1, fss)
	closeAfterIdle := 1 * time.Second
	writeInterval := 1 * time.Second
	maxFileSize := int64(8192)

	t.Run("should send events after all saved treasures", func(t *testing.T) {

		allTests := 100

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("should-send").Swamp("event")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		wg := &sync.WaitGroup{}
		wg.Add(allTests)
		eventCounter := 0
		swampEventCallbackFunc := func(e *Event) {
			eventCounter++
			if eventCounter == allTests {
				wg.Done()
			}
		}

		closeCallbackFunc := func(n name.Name) {}

		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)
		defer swampInterface.Destroy()

		swampInterface.BeginVigil()
		swampInterface.StartSendingEvents()

		for i := 0; i < allTests; i++ {
			treasureInterface := swampInterface.CreateTreasure(fmt.Sprintf("test-%d-%d", time.Now().Unix(), i))
			if treasureInterface == nil {
				t.Errorf("treasureInterface should not be nil")
			}
			guardID := treasureInterface.StartTreasureGuard(true)
			_ = treasureInterface.Save(guardID)
			treasureInterface.ReleaseTreasureGuard(guardID)
		}

		swampInterface.CeaseVigil()

		wg.Done()

		swampInterface.BeginVigil()
		swampInterface.StopSendingEvents()
		swampInterface.CeaseVigil()

	})

}

func TestSwamp_GetTreasuresByBeacon(t *testing.T) {

	fsInterface := filesystem.New()
	settingsInterface := settings.New(testMaxDepth, testMaxFolderPerLevel)
	// gyors filementés és bezárás a tesztekhez
	fss := &settings.FileSystemSettings{
		WriteIntervalSec: 1,
		MaxFileSizeByte:  8192,
	}
	settingsInterface.RegisterPattern(name.New().Sanctuary(sanctuaryForQuickTest).Realm("*").Swamp("*"), false, 1, fss)
	closeAfterIdle := 1 * time.Second
	writeInterval := 1 * time.Second
	maxFileSize := int64(8192)

	t.Run("Should Get treasures by the beacon", func(t *testing.T) {

		allTests := 10

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("should-get-treasure").Swamp("by-beacon")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}

		closeCallbackFunc := func(n name.Name) {}

		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)
		swampInterface.BeginVigil()

		for i := 0; i < allTests; i++ {
			treasureInterface := swampInterface.CreateTreasure(fmt.Sprintf("%d", i))
			if treasureInterface == nil {
				t.Errorf("treasureInterface should not be nil")
			}
			guardID := treasureInterface.StartTreasureGuard(true)
			treasureInterface.SetCreatedAt(guardID, time.Now())
			treasureInterface.SetModifiedAt(guardID, time.Now())
			treasureInterface.SetContentString(guardID, fmt.Sprintf("content-%d", i))
			treasureInterface.ReleaseTreasureGuard(guardID)

			guardID = treasureInterface.StartTreasureGuard(true)
			_ = treasureInterface.Save(guardID)
			treasureInterface.ReleaseTreasureGuard(guardID)

			time.Sleep(time.Millisecond * 10)
		}

		receivedTreasures, err := swampInterface.GetTreasuresByBeacon(BeaconTypeCreationTime, IndexOrderAsc, 0, 10, nil, nil)
		assert.Nil(t, err, "error should be nil")
		assert.Equal(t, allTests, len(receivedTreasures), "treasures should be 10")

		lastID := 0
		for _, tr := range receivedTreasures {
			keyInt, err := strconv.Atoi(tr.GetKey())
			assert.Nil(t, err, "error should be nil")
			assert.Equal(t, lastID, keyInt, "key should be in order")
			lastID++
		}

		receivedTreasures, err = swampInterface.GetTreasuresByBeacon(BeaconTypeCreationTime, IndexOrderDesc, 0, 10, nil, nil)
		assert.Nil(t, err, "error should be nil")
		assert.Equal(t, allTests, len(receivedTreasures), "treasures should be 10")

		lastID = 9
		for _, tr := range receivedTreasures {
			keyInt, err := strconv.Atoi(tr.GetKey())
			assert.Nil(t, err, "error should be nil")
			assert.Equal(t, lastID, keyInt, "key should be in order")
			lastID--
		}

		receivedTreasures, err = swampInterface.GetTreasuresByBeacon(BeaconTypeUpdateTime, IndexOrderAsc, 0, 5, nil, nil)
		assert.Nil(t, err, "error should be nil")
		assert.Equal(t, 5, len(receivedTreasures), "treasures should be 5")

		lastID = 0
		for _, tr := range receivedTreasures {
			keyInt, err := strconv.Atoi(tr.GetKey())
			assert.Nil(t, err, "error should be nil")
			assert.Equal(t, lastID, keyInt, "key should be in order")
			lastID++
		}

		receivedTreasures, err = swampInterface.GetTreasuresByBeacon(BeaconTypeUpdateTime, IndexOrderDesc, 0, 5, nil, nil)
		assert.Nil(t, err, "error should be nil")
		assert.Equal(t, 5, len(receivedTreasures), "treasures should be 5")

		lastID = 9
		for _, tr := range receivedTreasures {
			keyInt, err := strconv.Atoi(tr.GetKey())
			assert.Nil(t, err, "error should be nil")
			assert.Equal(t, lastID, keyInt, "key should be in order")
			lastID--
		}

		receivedTreasures, err = swampInterface.GetTreasuresByBeacon(BeaconTypeValueString, IndexOrderAsc, 0, 10, nil, nil)
		assert.Nil(t, err, "error should be nil")
		assert.Equal(t, 10, len(receivedTreasures), "treasures should be 10")

		lastID = 0
		for _, tr := range receivedTreasures {
			keyInt, err := strconv.Atoi(tr.GetKey())
			assert.Nil(t, err, "error should be nil")
			assert.Equal(t, lastID, keyInt, "key should be in order")
			lastID++
		}

		receivedTreasures, err = swampInterface.GetTreasuresByBeacon(BeaconTypeValueString, IndexOrderDesc, 0, 10, nil, nil)
		assert.Nil(t, err, "error should be nil")
		assert.Equal(t, 10, len(receivedTreasures), "treasures should be 10")

		lastID = 9
		for _, tr := range receivedTreasures {
			keyInt, err := strconv.Atoi(tr.GetKey())
			assert.Nil(t, err, "error should be nil")
			assert.Equal(t, lastID, keyInt, "key should be in order")
			lastID--
		}

		swampInterface.CeaseVigil()
		swampInterface.Destroy()

	})

	t.Run("should get treasures by the key beacon", func(t *testing.T) {

		allTests := 10

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("should-get-treasure").Swamp("by-key-beacon")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}

		closeCallbackFunc := func(n name.Name) {}

		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)
		swampInterface.BeginVigil()

		// Create treasures with keys that will be sorted alphabetically (not numerically)
		// Using keys like: "key-0", "key-1", ..., "key-9"
		for i := 0; i < allTests; i++ {
			treasureInterface := swampInterface.CreateTreasure(fmt.Sprintf("key-%d", i))
			if treasureInterface == nil {
				t.Errorf("treasureInterface should not be nil")
			}
			guardID := treasureInterface.StartTreasureGuard(true)
			treasureInterface.SetContentString(guardID, fmt.Sprintf("content-%d", i))
			treasureInterface.ReleaseTreasureGuard(guardID)

			guardID = treasureInterface.StartTreasureGuard(true)
			_ = treasureInterface.Save(guardID)
			treasureInterface.ReleaseTreasureGuard(guardID)
		}

		// Test ASC order - keys should be sorted alphabetically
		receivedTreasures, err := swampInterface.GetTreasuresByBeacon(BeaconTypeKey, IndexOrderAsc, 0, 10, nil, nil)
		assert.Nil(t, err, "error should be nil")
		assert.Equal(t, allTests, len(receivedTreasures), "treasures should be 10")

		// Verify that keys are in alphabetical ascending order
		expectedKeysAsc := []string{"key-0", "key-1", "key-2", "key-3", "key-4", "key-5", "key-6", "key-7", "key-8", "key-9"}
		for i, tr := range receivedTreasures {
			assert.Equal(t, expectedKeysAsc[i], tr.GetKey(), "key should be in ascending alphabetical order")
		}

		// Test DESC order - keys should be sorted in reverse alphabetical order
		receivedTreasures, err = swampInterface.GetTreasuresByBeacon(BeaconTypeKey, IndexOrderDesc, 0, 10, nil, nil)
		assert.Nil(t, err, "error should be nil")
		assert.Equal(t, allTests, len(receivedTreasures), "treasures should be 10")

		// Verify that keys are in alphabetical descending order
		expectedKeysDesc := []string{"key-9", "key-8", "key-7", "key-6", "key-5", "key-4", "key-3", "key-2", "key-1", "key-0"}
		for i, tr := range receivedTreasures {
			assert.Equal(t, expectedKeysDesc[i], tr.GetKey(), "key should be in descending alphabetical order")
		}

		swampInterface.CeaseVigil()
		swampInterface.Destroy()

	})

	t.Run("should get treasures by the int beacon", func(t *testing.T) {

		allTests := 10

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("should-get-treasure").Swamp("by-int-beacon")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}

		closeCallbackFunc := func(n name.Name) {}

		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)
		swampInterface.BeginVigil()

		for i := 0; i < allTests; i++ {
			treasureInterface := swampInterface.CreateTreasure(fmt.Sprintf("%d", i))
			if treasureInterface == nil {
				t.Errorf("treasureInterface should not be nil")
			}
			guardID := treasureInterface.StartTreasureGuard(true)
			treasureInterface.SetContentInt64(guardID, int64(i))
			treasureInterface.ReleaseTreasureGuard(guardID)

			guardID = treasureInterface.StartTreasureGuard(true)
			_ = treasureInterface.Save(guardID)
			treasureInterface.ReleaseTreasureGuard(guardID)

		}

		receivedTreasures, err := swampInterface.GetTreasuresByBeacon(BeaconTypeValueInt64, IndexOrderAsc, 0, 10, nil, nil)
		assert.Nil(t, err, "error should be nil")
		assert.Equal(t, allTests, len(receivedTreasures), "treasures should be 10")

		lastID := 0
		for _, tr := range receivedTreasures {
			i, _ := tr.GetContentInt64()
			assert.Nil(t, err, "error should be nil")
			assert.Equal(t, int64(lastID), i, "key should be in order")
			lastID++
		}

		receivedTreasures, err = swampInterface.GetTreasuresByBeacon(BeaconTypeValueInt64, IndexOrderDesc, 0, 10, nil, nil)
		assert.Nil(t, err, "error should be nil")
		assert.Equal(t, allTests, len(receivedTreasures), "treasures should be 10")

		lastID = 9
		for _, tr := range receivedTreasures {
			keyInt, err := strconv.Atoi(tr.GetKey())
			assert.Nil(t, err, "error should be nil")
			assert.Equal(t, lastID, keyInt, "key should be in order")
			lastID--
		}

		swampInterface.CeaseVigil()
		swampInterface.Destroy()

	})

	t.Run("should get treasures by the float beacon", func(t *testing.T) {

		allTests := 10

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("should-get-treasure").Swamp("by-float-beacon")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}

		closeCallbackFunc := func(n name.Name) {}

		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)
		swampInterface.BeginVigil()

		for i := 0; i < allTests; i++ {
			treasureInterface := swampInterface.CreateTreasure(fmt.Sprintf("%d", i))
			if treasureInterface == nil {
				t.Errorf("treasureInterface should not be nil")
			}
			guardID := treasureInterface.StartTreasureGuard(true)
			treasureInterface.SetContentFloat64(guardID, 0.12+float64(i))
			treasureInterface.ReleaseTreasureGuard(guardID)

			guardID = treasureInterface.StartTreasureGuard(true)
			_ = treasureInterface.Save(guardID)
			treasureInterface.ReleaseTreasureGuard(guardID)

		}

		receivedTreasures, err := swampInterface.GetTreasuresByBeacon(BeaconTypeValueFloat64, IndexOrderAsc, 0, 10, nil, nil)
		assert.Nil(t, err, "error should be nil")
		assert.Equal(t, allTests, len(receivedTreasures), "treasures should be 10")

		lastID := 0
		for _, tr := range receivedTreasures {
			keyInt, err := strconv.Atoi(tr.GetKey())
			assert.Nil(t, err, "error should be nil")
			assert.Equal(t, lastID, keyInt, "key should be in order")
			lastID++
		}

		receivedTreasures, err = swampInterface.GetTreasuresByBeacon(BeaconTypeValueFloat64, IndexOrderDesc, 0, 10, nil, nil)
		assert.Nil(t, err, "error should be nil")
		assert.Equal(t, allTests, len(receivedTreasures), "treasures should be 10")

		lastID = 9
		for _, tr := range receivedTreasures {
			keyInt, err := strconv.Atoi(tr.GetKey())
			assert.Nil(t, err, "error should be nil")
			assert.Equal(t, lastID, keyInt, "key should be in order")
			lastID--
		}

		swampInterface.CeaseVigil()
		swampInterface.Destroy()

	})

	t.Run("should get treasures by the expiration time beacon", func(t *testing.T) {

		allTests := 10

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("should-get-treasure").Swamp("by-expiration-time-beacon")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}

		closeCallbackFunc := func(n name.Name) {}

		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)
		swampInterface.BeginVigil()

		for i := 0; i < allTests; i++ {
			treasureInterface := swampInterface.CreateTreasure(fmt.Sprintf("%d", i))
			if treasureInterface == nil {
				t.Errorf("treasureInterface should not be nil")
			}
			guardID := treasureInterface.StartTreasureGuard(true)
			treasureInterface.SetContentFloat64(guardID, 0.12+float64(i))
			treasureInterface.SetExpirationTime(guardID, time.Now().Add(-time.Second*time.Duration(i)))
			treasureInterface.ReleaseTreasureGuard(guardID)

			guardID = treasureInterface.StartTreasureGuard(true)
			_ = treasureInterface.Save(guardID)
			treasureInterface.ReleaseTreasureGuard(guardID)

			time.Sleep(time.Millisecond * 10)
		}

		receivedTreasures, err := swampInterface.GetTreasuresByBeacon(BeaconTypeExpirationTime, IndexOrderAsc, 0, 10, nil, nil)
		assert.Nil(t, err, "error should be nil")
		assert.Equal(t, allTests, len(receivedTreasures), "treasures should be 10")

		lastID := 9
		for _, tr := range receivedTreasures {
			keyInt, err := strconv.Atoi(tr.GetKey())
			assert.Nil(t, err, "error should be nil")
			assert.Equal(t, lastID, keyInt, "key should be in order")
			lastID--
		}

		receivedTreasures, err = swampInterface.GetTreasuresByBeacon(BeaconTypeExpirationTime, IndexOrderDesc, 0, 10, nil, nil)
		assert.Nil(t, err, "error should be nil")
		assert.Equal(t, allTests, len(receivedTreasures), "treasures should be 10")

		lastID = 0
		for _, tr := range receivedTreasures {
			keyInt, err := strconv.Atoi(tr.GetKey())
			assert.Nil(t, err, "error should be nil")
			assert.Equal(t, lastID, keyInt, "key should be in order")
			lastID++
		}

		swampInterface.CeaseVigil()
		swampInterface.Destroy()

	})

	t.Run("should get treasures from the beacon after deleting some treasures", func(t *testing.T) {

		allTests := 10

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("should-get-treasure-from-beacon").Swamp("after-deleting-some-treasures")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}

		closeCallbackFunc := func(n name.Name) {}

		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)
		swampInterface.BeginVigil()
		defer swampInterface.CeaseVigil()

		defaultTime := time.Now()

		// set treasures for the swamp
		for i := 0; i < allTests; i++ {

			func() {

				treasureInterface := swampInterface.CreateTreasure(fmt.Sprintf("%d", i))
				if treasureInterface == nil {
					t.Errorf("treasureInterface should not be nil")
				}

				guardID := treasureInterface.StartTreasureGuard(true)
				defer treasureInterface.ReleaseTreasureGuard(guardID)

				treasureInterface.SetCreatedAt(guardID, defaultTime.Add(time.Duration(i)*time.Nanosecond))
				treasureInterface.SetContentString(guardID, fmt.Sprintf("content-%d", i))
				_ = treasureInterface.Save(guardID)

			}()

		}

		// try to get all treasures back from the creation time beacon
		allTreasures, err := swampInterface.GetTreasuresByBeacon(BeaconTypeCreationTime, IndexOrderAsc, 0, 100000, nil, nil)
		assert.NoError(t, err, "error should be nil")
		assert.Equal(t, allTests, len(allTreasures), "treasures should be 10")

		// delete 1 treasure from the swamp with key 3
		_ = swampInterface.DeleteTreasure("3", false)

		// try to get all treasures back from the creation time beacon
		allTreasures, err = swampInterface.GetTreasuresByBeacon(BeaconTypeCreationTime, IndexOrderAsc, 0, 100000, nil, nil)
		assert.NoError(t, err, "error should be nil")
		assert.Equal(t, allTests-1, len(allTreasures), "treasures should be 8")

	})

	t.Run("should get treasures from beacon after the swamp closed, treasure deleted then got from the beacon", func(t *testing.T) {

		allTests := 10

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("should-get-treasure-from-beacon").Swamp("after-swamp-closed")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}

		closeCallbackFunc := func(n name.Name) {}

		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)
		swampInterface.BeginVigil()
		defer swampInterface.CeaseVigil()

		defaultTime := time.Now()

		// set treasures for the swamp
		for i := 0; i < allTests; i++ {

			func() {

				treasureInterface := swampInterface.CreateTreasure(fmt.Sprintf("%d", i))
				if treasureInterface == nil {
					t.Errorf("treasureInterface should not be nil")
				}

				guardID := treasureInterface.StartTreasureGuard(true)
				defer treasureInterface.ReleaseTreasureGuard(guardID)

				treasureInterface.SetCreatedAt(guardID, defaultTime.Add(time.Duration(i)*time.Nanosecond))
				treasureInterface.SetContentString(guardID, fmt.Sprintf("content-%d", i))
				_ = treasureInterface.Save(guardID)

			}()

		}

		// wait for the swamp to close/write all treasures to the filesystem
		time.Sleep(3 * time.Second)

		fssSwamp = &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		// create a new swamp with the same name and simulate the re-summoning of the swamp
		metadataInterface = metadata.New(hashPath)
		swampInterface = New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)
		swampInterface.BeginVigil()
		defer swampInterface.CeaseVigil()

		// delete 1 treasure from the swamp with key 3
		_ = swampInterface.DeleteTreasure("3", false)

		// try to get all treasures back from the creation time beacon
		allTreasures, err := swampInterface.GetTreasuresByBeacon(BeaconTypeCreationTime, IndexOrderAsc, 0, 100000, nil, nil)
		assert.NoError(t, err, "error should be nil")
		assert.Equal(t, allTests-1, len(allTreasures), "treasures should be 9")

	})

}

// TestSwamp_CreationTimeBeacon_HotColdConsistency locks the design invariant that
// time-based indexes only contain treasures that actually carry that timestamp,
// and that the cold (on-demand) build and the hot (incremental) maintenance path
// agree on which treasures are excluded.
//
// Before the fix the cold build ingested every treasure regardless of CreatedAt,
// while the incremental path skipped CreatedAt == 0. A query whose result depended
// on whether the beacon was already initialized when the un-timestamped writes
// happened. This test exercises the hot path: initialize the beacon first, then
// write more un-timestamped records, and assert the CREATION_TIME index stays
// consistent with the documented design (un-timestamped records are absent, while
// KEY returns everything).
func TestSwamp_CreationTimeBeacon_HotColdConsistency(t *testing.T) {

	fsInterface := filesystem.New()
	settingsInterface := settings.New(testMaxDepth, testMaxFolderPerLevel)
	fss := &settings.FileSystemSettings{
		WriteIntervalSec: 1,
		MaxFileSizeByte:  8192,
	}
	settingsInterface.RegisterPattern(name.New().Sanctuary(sanctuaryForQuickTest).Realm("*").Swamp("*"), false, 1, fss)
	closeAfterIdle := 1 * time.Second
	writeInterval := 1 * time.Second
	maxFileSize := int64(8192)

	newSwamp := func(swampName name.Name) Swamp {
		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()
		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}
		metadataInterface := metadata.New(hashPath)
		s := New(swampName, closeAfterIdle, fssSwamp, func(e *Event) {}, func(i *Info) {}, func(n name.Name) {}, metadataInterface)
		s.BeginVigil()
		return s
	}

	// write helper: optionally stamps CreatedAt
	writeTreasure := func(s Swamp, key string, withCreatedAt bool) {
		treasureInterface := s.CreateTreasure(key)
		guardID := treasureInterface.StartTreasureGuard(true)
		if withCreatedAt {
			treasureInterface.SetCreatedAt(guardID, time.Now())
		}
		treasureInterface.SetContentString(guardID, "content-"+key)
		treasureInterface.ReleaseTreasureGuard(guardID)
		guardID = treasureInterface.StartTreasureGuard(true)
		_ = treasureInterface.Save(guardID)
		treasureInterface.ReleaseTreasureGuard(guardID)
	}

	t.Run("un-timestamped writes after the beacon is initialized stay consistent", func(t *testing.T) {

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("creation-time").Swamp("hot-path")
		s := newSwamp(swampName)

		// one timestamped seed record
		writeTreasure(s, "seed", true)

		// initialize the creation-time beacon (this is the "hot" precondition)
		seedRes, err := s.GetTreasuresByBeacon(BeaconTypeCreationTime, IndexOrderAsc, 0, 1000, nil, nil)
		assert.NoError(t, err)
		assert.Equal(t, 1, len(seedRes), "only the seed carries CreatedAt")

		// now write more records WITHOUT CreatedAt, beacon already initialized
		for i := 0; i < 10; i++ {
			writeTreasure(s, fmt.Sprintf("nots-%d", i), false)
		}

		// CREATION_TIME must, by design, still contain only the timestamped record
		ctRes, err := s.GetTreasuresByBeacon(BeaconTypeCreationTime, IndexOrderAsc, 0, 1000, nil, nil)
		assert.NoError(t, err)
		assert.Equal(t, 1, len(ctRes), "un-timestamped records are absent from CREATION_TIME")

		// KEY must contain everything: nothing was lost, only un-indexed by time
		keyRes, err := s.GetTreasuresByBeacon(BeaconTypeKey, IndexOrderAsc, 0, 1000, nil, nil)
		assert.NoError(t, err)
		assert.Equal(t, 11, len(keyRes), "all records are present and readable by key")

		s.CeaseVigil()
		s.Destroy()
	})

	t.Run("cold build agrees with the hot path on un-timestamped records", func(t *testing.T) {

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("creation-time").Swamp("cold-path")
		s := newSwamp(swampName)

		// one timestamped, ten un-timestamped, beacon NOT touched yet
		writeTreasure(s, "seed", true)
		for i := 0; i < 10; i++ {
			writeTreasure(s, fmt.Sprintf("nots-%d", i), false)
		}

		// first CREATION_TIME query triggers a cold build; it must exclude the
		// un-timestamped records exactly like the hot path does
		ctRes, err := s.GetTreasuresByBeacon(BeaconTypeCreationTime, IndexOrderAsc, 0, 1000, nil, nil)
		assert.NoError(t, err)
		assert.Equal(t, 1, len(ctRes), "cold build excludes un-timestamped records too")

		keyRes, err := s.GetTreasuresByBeacon(BeaconTypeKey, IndexOrderAsc, 0, 1000, nil, nil)
		assert.NoError(t, err)
		assert.Equal(t, 11, len(keyRes), "all records present by key")

		s.CeaseVigil()
		s.Destroy()
	})
}

func TestIncrementUint8_NewKey_NoMetadata(t *testing.T) {

	s := newSwampForTest(t, "NewKey", "NoMetadata")

	newVal, inc, meta, err := s.IncrementUint8(
		"counter:new:no-meta",
		5,
		nil,
		nil, // metadataIfNotExist
		nil, // metadataIfExist
	)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc {
		t.Fatalf("expected incremented=true")
	}
	if newVal != 5 {
		t.Fatalf("expected newVal=5, got %d", newVal)
	}
	if meta != nil {
		t.Fatalf("expected metadataResponse=nil for no metadata, got: %#v", meta)
	}

}
func TestIncrementUint8_NewKey_WithMetadataIfNotExist(t *testing.T) {
	s := newSwampForTest(t, "NewKey", "WithMetadataIfNotExist")

	before := time.Now().UTC()
	metaReq := &IncrementMetadataRequest{
		SetCreatedAt: true,
		CreatedBy:    "alice",
		SetUpdatedAt: true,
		UpdatedBy:    "alice",
		ExpiredAt:    before.Add(10 * time.Minute),
	}

	newVal, inc, meta, err := s.IncrementUint8(
		"counter:new:with-meta",
		1,
		nil,
		metaReq,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 1 {
		t.Fatalf("bad increment result (inc=%v, newVal=%d)", inc, newVal)
	}
	if meta == nil {
		t.Fatalf("expected metadataResponse not nil")
	}

	// laza ellenőrzés az időkre (nem pontosan now, de > before)
	if meta.CreatedAt.Before(before) {
		t.Fatalf("SetCreatedAt not set correctly: %v <= %v", meta.CreatedAt, before)
	}
	if meta.UpdatedAt.Before(before) {
		t.Fatalf("SetUpdatedAt not set correctly: %v <= %v", meta.UpdatedAt, before)
	}
	if meta.CreatedBy != "alice" || meta.UpdatedBy != "alice" {
		t.Fatalf("bad CreatedBy/UpdatedBy: %+v", meta)
	}
	if meta.ExpiredAt.IsZero() {
		t.Fatalf("ExpiredAt should be set")
	}
}
func TestIncrementUint8_ExistingKey_NoMetadata(t *testing.T) {
	s := newSwampForTest(t, "ExistingKey", "NoMetadata")

	// előkészítés: legyen létező uint8 érték
	key := "counter:exist:no-meta"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentUint8(guardID, 10)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	newVal, inc, meta, err := s.IncrementUint8(
		key,
		7,
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 17 {
		t.Fatalf("expected 10+7=17, got inc=%v newVal=%d", inc, newVal)
	}
	if meta != nil {
		t.Fatalf("expected metadataResponse=nil when no metadata provided")
	}
}
func TestIncrementUint8_ExistingKey_WithMetadataIfExist(t *testing.T) {
	s := newSwampForTest(t, "ExistingKey", "WithMetadataIfExist")

	key := "counter:exist:with-meta"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentUint8(guardID, 3)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	before := time.Now().UTC()
	metaReq := &IncrementMetadataRequest{
		SetUpdatedAt: true,
		UpdatedBy:    "bob",
		// direkt nem állítunk Created* mezőket, mert létező elemről beszélünk
	}

	newVal, inc, meta, err := s.IncrementUint8(
		key,
		2,
		nil,
		nil,     // ifNotExist
		metaReq, // ifExist
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 5 {
		t.Fatalf("expected 3+2=5, got %d", newVal)
	}
	if meta == nil {
		t.Fatalf("metadataResponse must not be nil when metadataIfExist is provided")
	}
	// BUG DETECTOR:
	// Ha a kódban rossz a hívás és ifExist helyett ifNotExist-et ad át,
	// akkor SetUpdatedAt/UpdatedBy nem frissül. Ez a teszt ilyenkor FAIL-el.
	if meta.UpdatedAt.Before(before) {
		t.Fatalf("SetUpdatedAt was not updated for existing treasure (did you pass metadataRequestIfExist to setMetaForIncrement?)")
	}
	if meta.UpdatedBy != "bob" {
		t.Fatalf("UpdatedBy not set to 'bob': %+v", meta)
	}

}
func TestIncrementUint8_ConditionBlocksIncrement(t *testing.T) {
	s := newSwampForTest(t, "ConditionBlocks", "Increment")

	key := "counter:cond:block"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentUint8(guardID, 42)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	cond := &IncrementUInt8Condition{
		RelationalOperator: RelationalOperatorGreaterThan, // csak ha > 50 növelnénk
		Value:              50,
	}

	newVal, inc, meta, err := s.IncrementUint8(
		key,
		1,
		cond,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if inc {
		t.Fatalf("expected incremented=false due to condition")
	}
	if newVal != 42 {
		t.Fatalf("value must remain 42, got %d", newVal)
	}
	if meta != nil {
		t.Fatalf("metadataResponse should be nil when nothing changed")
	}
}
func TestIncrementUint8_WrongType_Error(t *testing.T) {
	s := newSwampForTest(t, "WrongType", "Error")

	// előkészítés: hozzunk létre treasure-t, ami NEM uint8 típusú
	key := "counter:wrong:type"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	// szimuláljuk a rossz típust: pl. SetContentUint8 helyett állítsunk
	// más tartalomtípust (ezt a konkrét projekted API-ja szerint csináld).
	tr.SetContentString(guardID, "not-an-uint8")
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	_, inc, _, err := s.IncrementUint8(
		key,
		1,
		nil,
		nil,
		nil,
	)
	if err == nil {
		t.Fatalf("expected error for wrong content type")
	}
	if inc {
		t.Fatalf("should not have incremented")
	}
	if !errors.Is(err, errors.New(ErrorValueIsNotInt)) && err.Error() != ErrorValueIsNotInt {
		t.Fatalf("unexpected error, got=%v want=%s", err, ErrorValueIsNotInt)
	}
}
func TestIncrementUint8_OverflowWraps(t *testing.T) {
	s := newSwampForTest(t, "Overflow", "Wraps")

	key := "counter:overflow"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentUint8(guardID, 250)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	newVal, inc, _, err := s.IncrementUint8(
		key,
		10, // 250 + 10 = 260 -> uint8 wrap -> 4
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc {
		t.Fatalf("expected increment")
	}
	if newVal != 4 {
		t.Fatalf("expected wrap to 4, got %d", newVal)
	}
}
func TestIncrementUint16_NewKey_NoMetadata(t *testing.T) {
	s := newSwampForTest(t, "Uint16", "NewKey_NoMetadata")

	newVal, inc, meta, err := s.IncrementUint16(
		"u16:new:no-meta",
		5,
		nil,
		nil, // metadataIfNotExist
		nil, // metadataIfExist
	)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc {
		t.Fatalf("expected incremented=true")
	}
	if newVal != 5 {
		t.Fatalf("expected newVal=5, got %d", newVal)
	}
	if meta != nil {
		t.Fatalf("expected metadataResponse=nil for no metadata, got: %#v", meta)
	}
}
func TestIncrementUint16_NewKey_WithMetadataIfNotExist(t *testing.T) {
	s := newSwampForTest(t, "Uint16", "NewKey_WithMetadataIfNotExist")

	before := time.Now().UTC()
	metaReq := &IncrementMetadataRequest{
		SetCreatedAt: true,
		CreatedBy:    "alice",
		SetUpdatedAt: true,
		UpdatedBy:    "alice",
		ExpiredAt:    before.Add(10 * time.Minute),
	}

	newVal, inc, meta, err := s.IncrementUint16(
		"u16:new:with-meta",
		1,
		nil,
		metaReq, // ifNotExist
		nil,     // ifExist
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 1 {
		t.Fatalf("bad increment result (inc=%v, newVal=%d)", inc, newVal)
	}
	if meta == nil {
		t.Fatalf("expected metadataResponse not nil")
	}
	if meta.CreatedAt.Before(before) {
		t.Fatalf("SetCreatedAt not set correctly: %v <= %v", meta.CreatedAt, before)
	}
	if meta.UpdatedAt.Before(before) {
		t.Fatalf("SetUpdatedAt not set correctly: %v <= %v", meta.UpdatedAt, before)
	}
	if meta.CreatedBy != "alice" || meta.UpdatedBy != "alice" {
		t.Fatalf("bad CreatedBy/UpdatedBy: %+v", meta)
	}
	if meta.ExpiredAt.IsZero() {
		t.Fatalf("ExpiredAt should be set")
	}
}
func TestIncrementUint16_ExistingKey_NoMetadata(t *testing.T) {
	s := newSwampForTest(t, "Uint16", "ExistingKey_NoMetadata")

	key := "u16:exist:no-meta"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentUint16(guardID, 10)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	newVal, inc, meta, err := s.IncrementUint16(
		key,
		7,
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 17 {
		t.Fatalf("expected 10+7=17, got inc=%v newVal=%d", inc, newVal)
	}
	if meta != nil {
		t.Fatalf("expected metadataResponse=nil when no metadata provided")
	}
}
func TestIncrementUint16_ExistingKey_WithMetadataIfExist(t *testing.T) {
	s := newSwampForTest(t, "Uint16", "ExistingKey_WithMetadataIfExist")

	key := "u16:exist:with-meta"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentUint16(guardID, 3)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	before := time.Now().UTC()
	metaReq := &IncrementMetadataRequest{
		SetUpdatedAt: true,
		UpdatedBy:    "bob",
	}

	newVal, inc, meta, err := s.IncrementUint16(
		key,
		2,
		nil,
		nil,     // ifNotExist
		metaReq, // ifExist
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 5 {
		t.Fatalf("expected 3+2=5, got %d", newVal)
	}
	if meta == nil {
		t.Fatalf("metadataResponse must not be nil when metadataIfExist is provided")
	}
	if meta.UpdatedAt.Before(before) {
		t.Fatalf("SetUpdatedAt was not updated for existing treasure (did you pass metadataRequestIfExist to setMetaForIncrement?)")
	}
	if meta.UpdatedBy != "bob" {
		t.Fatalf("UpdatedBy not set to 'bob': %+v", meta)
	}
}
func TestIncrementUint16_ConditionBlocksIncrement(t *testing.T) {
	s := newSwampForTest(t, "Uint16", "ConditionBlocksIncrement")

	key := "u16:cond:block"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentUint16(guardID, 42)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	cond := &IncrementUInt16Condition{
		RelationalOperator: RelationalOperatorGreaterThan, // csak ha > 50 növelnénk
		Value:              50,
	}

	newVal, inc, meta, err := s.IncrementUint16(
		key,
		1,
		cond,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if inc {
		t.Fatalf("expected incremented=false due to condition")
	}
	if newVal != 42 {
		t.Fatalf("value must remain 42, got %d", newVal)
	}
	if meta != nil {
		t.Fatalf("metadataResponse should be nil when nothing changed")
	}
}
func TestIncrementUint16_WrongType_Error(t *testing.T) {
	s := newSwampForTest(t, "Uint16", "WrongType_Error")

	key := "u16:wrong:type"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	// állítsunk szándékosan más típusú tartalmat
	tr.SetContentString(guardID, "not-an-uint16")
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	_, inc, _, err := s.IncrementUint16(
		key,
		1,
		nil,
		nil,
		nil,
	)
	if err == nil {
		t.Fatalf("expected error for wrong content type")
	}
	if inc {
		t.Fatalf("should not have incremented")
	}
	if !errors.Is(err, errors.New(ErrorValueIsNotInt)) && err.Error() != ErrorValueIsNotInt {
		t.Fatalf("unexpected error, got=%v want=%s", err, ErrorValueIsNotInt)
	}
}
func TestIncrementUint16_OverflowWraps(t *testing.T) {
	s := newSwampForTest(t, "Uint16", "OverflowWraps")

	key := "u16:overflow"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentUint16(guardID, 65530)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	newVal, inc, _, err := s.IncrementUint16(
		key,
		10, // 65530 + 10 = 65540 -> uint16 wrap -> 4
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc {
		t.Fatalf("expected increment")
	}
	if newVal != 4 {
		t.Fatalf("expected wrap to 4, got %d", newVal)
	}
}
func TestIncrementUint32_NewKey_NoMetadata(t *testing.T) {
	s := newSwampForTest(t, "Uint32", "NewKey_NoMetadata")

	newVal, inc, meta, err := s.IncrementUint32(
		"u32:new:no-meta",
		5,
		nil,
		nil,
		nil,
	)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc {
		t.Fatalf("expected incremented=true")
	}
	if newVal != 5 {
		t.Fatalf("expected newVal=5, got %d", newVal)
	}
	if meta != nil {
		t.Fatalf("expected metadataResponse=nil for no metadata, got: %#v", meta)
	}
}
func TestIncrementUint32_NewKey_WithMetadataIfNotExist(t *testing.T) {
	s := newSwampForTest(t, "Uint32", "NewKey_WithMetadataIfNotExist")

	before := time.Now().UTC()
	metaReq := &IncrementMetadataRequest{
		SetCreatedAt: true,
		CreatedBy:    "alice",
		SetUpdatedAt: true,
		UpdatedBy:    "alice",
		ExpiredAt:    before.Add(10 * time.Minute),
	}

	newVal, inc, meta, err := s.IncrementUint32(
		"u32:new:with-meta",
		1,
		nil,
		metaReq,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 1 {
		t.Fatalf("bad increment result (inc=%v, newVal=%d)", inc, newVal)
	}
	if meta == nil {
		t.Fatalf("expected metadataResponse not nil")
	}
	if meta.CreatedAt.Before(before) {
		t.Fatalf("SetCreatedAt not set correctly: %v <= %v", meta.CreatedAt, before)
	}
	if meta.UpdatedAt.Before(before) {
		t.Fatalf("SetUpdatedAt not set correctly: %v <= %v", meta.UpdatedAt, before)
	}
	if meta.CreatedBy != "alice" || meta.UpdatedBy != "alice" {
		t.Fatalf("bad CreatedBy/UpdatedBy: %+v", meta)
	}
	if meta.ExpiredAt.IsZero() {
		t.Fatalf("ExpiredAt should be set")
	}
}
func TestIncrementUint32_ExistingKey_NoMetadata(t *testing.T) {
	s := newSwampForTest(t, "Uint32", "ExistingKey_NoMetadata")

	key := "u32:exist:no-meta"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentUint32(guardID, 10)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	newVal, inc, meta, err := s.IncrementUint32(
		key,
		7,
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 17 {
		t.Fatalf("expected 10+7=17, got inc=%v newVal=%d", inc, newVal)
	}
	if meta != nil {
		t.Fatalf("expected metadataResponse=nil when no metadata provided")
	}
}
func TestIncrementUint32_ExistingKey_WithMetadataIfExist(t *testing.T) {
	s := newSwampForTest(t, "Uint32", "ExistingKey_WithMetadataIfExist")

	key := "u32:exist:with-meta"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentUint32(guardID, 3)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	before := time.Now().UTC()
	metaReq := &IncrementMetadataRequest{
		SetUpdatedAt: true,
		UpdatedBy:    "bob",
	}

	newVal, inc, meta, err := s.IncrementUint32(
		key,
		2,
		nil,
		nil,
		metaReq,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 5 {
		t.Fatalf("expected 3+2=5, got %d", newVal)
	}
	if meta == nil {
		t.Fatalf("metadataResponse must not be nil when metadataIfExist is provided")
	}
	if meta.UpdatedAt.Before(before) {
		t.Fatalf("SetUpdatedAt was not updated for existing treasure (did you pass metadataRequestIfExist to setMetaForIncrement?)")
	}
	if meta.UpdatedBy != "bob" {
		t.Fatalf("UpdatedBy not set to 'bob': %+v", meta)
	}
}
func TestIncrementUint32_ConditionBlocksIncrement(t *testing.T) {
	s := newSwampForTest(t, "Uint32", "ConditionBlocksIncrement")

	key := "u32:cond:block"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentUint32(guardID, 42)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	cond := &IncrementUInt32Condition{
		RelationalOperator: RelationalOperatorGreaterThan,
		Value:              50,
	}

	newVal, inc, meta, err := s.IncrementUint32(
		key,
		1,
		cond,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if inc {
		t.Fatalf("expected incremented=false due to condition")
	}
	if newVal != 42 {
		t.Fatalf("value must remain 42, got %d", newVal)
	}
	if meta != nil {
		t.Fatalf("metadataResponse should be nil when nothing changed")
	}
}
func TestIncrementUint32_WrongType_Error(t *testing.T) {
	s := newSwampForTest(t, "Uint32", "WrongType_Error")

	key := "u32:wrong:type"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentString(guardID, "not-an-uint32")
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	_, inc, _, err := s.IncrementUint32(
		key,
		1,
		nil,
		nil,
		nil,
	)
	if err == nil {
		t.Fatalf("expected error for wrong content type")
	}
	if inc {
		t.Fatalf("should not have incremented")
	}
	if !errors.Is(err, errors.New(ErrorValueIsNotInt)) && err.Error() != ErrorValueIsNotInt {
		t.Fatalf("unexpected error, got=%v want=%s", err, ErrorValueIsNotInt)
	}
}
func TestIncrementUint32_OverflowWraps(t *testing.T) {
	s := newSwampForTest(t, "Uint32", "OverflowWraps")

	key := "u32:overflow"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentUint32(guardID, math.MaxUint32-5)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	newVal, inc, _, err := s.IncrementUint32(
		key,
		10,
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc {
		t.Fatalf("expected increment")
	}
	expected := (math.MaxUint32 - 5) + 10
	if newVal != uint32(expected) {
		t.Fatalf("expected wrap to %d, got %d", int32(expected), newVal)
	}

}
func TestIncrementUint64_NewKey_NoMetadata(t *testing.T) {
	s := newSwampForTest(t, "Uint64", "NewKey_NoMetadata")

	newVal, inc, meta, err := s.IncrementUint64(
		"u64:new:no-meta",
		5,
		nil,
		nil,
		nil,
	)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc {
		t.Fatalf("expected incremented=true")
	}
	if newVal != 5 {
		t.Fatalf("expected newVal=5, got %d", newVal)
	}
	if meta != nil {
		t.Fatalf("expected metadataResponse=nil for no metadata, got: %#v", meta)
	}
}
func TestIncrementUint64_NewKey_WithMetadataIfNotExist(t *testing.T) {
	s := newSwampForTest(t, "Uint64", "NewKey_WithMetadataIfNotExist")

	before := time.Now().UTC()
	metaReq := &IncrementMetadataRequest{
		SetCreatedAt: true,
		CreatedBy:    "alice",
		SetUpdatedAt: true,
		UpdatedBy:    "alice",
		ExpiredAt:    before.Add(10 * time.Minute),
	}

	newVal, inc, meta, err := s.IncrementUint64(
		"u64:new:with-meta",
		1,
		nil,
		metaReq,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 1 {
		t.Fatalf("bad increment result (inc=%v, newVal=%d)", inc, newVal)
	}
	if meta == nil {
		t.Fatalf("expected metadataResponse not nil")
	}
	if meta.CreatedAt.Before(before) {
		t.Fatalf("SetCreatedAt not set correctly: %v <= %v", meta.CreatedAt, before)
	}
	if meta.UpdatedAt.Before(before) {
		t.Fatalf("SetUpdatedAt not set correctly: %v <= %v", meta.UpdatedAt, before)
	}
	if meta.CreatedBy != "alice" || meta.UpdatedBy != "alice" {
		t.Fatalf("bad CreatedBy/UpdatedBy: %+v", meta)
	}
	if meta.ExpiredAt.IsZero() {
		t.Fatalf("ExpiredAt should be set")
	}
}
func TestIncrementUint64_ExistingKey_NoMetadata(t *testing.T) {
	s := newSwampForTest(t, "Uint64", "ExistingKey_NoMetadata")

	key := "u64:exist:no-meta"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentUint64(guardID, 10)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	newVal, inc, meta, err := s.IncrementUint64(
		key,
		7,
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 17 {
		t.Fatalf("expected 10+7=17, got inc=%v newVal=%d", inc, newVal)
	}
	if meta != nil {
		t.Fatalf("expected metadataResponse=nil when no metadata provided")
	}
}
func TestIncrementUint64_ExistingKey_WithMetadataIfExist(t *testing.T) {
	s := newSwampForTest(t, "Uint64", "ExistingKey_WithMetadataIfExist")

	key := "u64:exist:with-meta"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentUint64(guardID, 3)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	before := time.Now().UTC()
	metaReq := &IncrementMetadataRequest{
		SetUpdatedAt: true,
		UpdatedBy:    "bob",
	}

	newVal, inc, meta, err := s.IncrementUint64(
		key,
		2,
		nil,
		nil,
		metaReq,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 5 {
		t.Fatalf("expected 3+2=5, got %d", newVal)
	}
	if meta == nil {
		t.Fatalf("metadataResponse must not be nil when metadataIfExist is provided")
	}
	if meta.UpdatedAt.Before(before) {
		t.Fatalf("SetUpdatedAt was not updated for existing treasure (did you pass metadataRequestIfExist to setMetaForIncrement?)")
	}
	if meta.UpdatedBy != "bob" {
		t.Fatalf("UpdatedBy not set to 'bob': %+v", meta)
	}
}
func TestIncrementUint64_ConditionBlocksIncrement(t *testing.T) {
	s := newSwampForTest(t, "Uint64", "ConditionBlocksIncrement")

	key := "u64:cond:block"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentUint64(guardID, 42)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	cond := &IncrementUInt64Condition{
		RelationalOperator: RelationalOperatorGreaterThan,
		Value:              50,
	}

	newVal, inc, meta, err := s.IncrementUint64(
		key,
		1,
		cond,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if inc {
		t.Fatalf("expected incremented=false due to condition")
	}
	if newVal != 42 {
		t.Fatalf("value must remain 42, got %d", newVal)
	}
	if meta != nil {
		t.Fatalf("metadataResponse should be nil when nothing changed")
	}
}
func TestIncrementUint64_WrongType_Error(t *testing.T) {
	s := newSwampForTest(t, "Uint64", "WrongType_Error")

	key := "u64:wrong:type"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentString(guardID, "not-an-uint64")
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	_, inc, _, err := s.IncrementUint64(
		key,
		1,
		nil,
		nil,
		nil,
	)
	if err == nil {
		t.Fatalf("expected error for wrong content type")
	}
	if inc {
		t.Fatalf("should not have incremented")
	}
	if !errors.Is(err, errors.New(ErrorValueIsNotInt)) && err.Error() != ErrorValueIsNotInt {
		t.Fatalf("unexpected error, got=%v want=%s", err, ErrorValueIsNotInt)
	}
}
func TestIncrementUint64_OverflowWraps(t *testing.T) {
	s := newSwampForTest(t, "Uint64", "OverflowWraps")

	key := "u64:overflow"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentUint64(guardID, math.MaxUint64-5)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	newVal, inc, _, err := s.IncrementUint64(
		key,
		10,
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc {
		t.Fatalf("expected increment")
	}

	// >>> Itt a lényeg: ne konstans kifejezést használj
	start := uint64(math.MaxUint64 - 5)
	delta := uint64(10)
	expected := start + delta // futásidőben wrap-el 4-re

	if newVal != expected {
		t.Fatalf("expected wrap to %d, got %d", expected, newVal)
	}
}
func TestIncrementInt8_NewKey_NoMetadata(t *testing.T) {
	s := newSwampForTest(t, "Int8", "NewKey_NoMetadata")

	newVal, inc, meta, err := s.IncrementInt8(
		"i8:new:no-meta",
		5,
		nil,
		nil, // metadataIfNotExist
		nil, // metadataIfExist
	)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc {
		t.Fatalf("expected incremented=true")
	}
	if newVal != 5 {
		t.Fatalf("expected newVal=5, got %d", newVal)
	}
	if meta != nil {
		t.Fatalf("expected metadataResponse=nil for no metadata, got: %#v", meta)
	}
}
func TestIncrementInt8_NewKey_WithMetadataIfNotExist(t *testing.T) {
	s := newSwampForTest(t, "Int8", "NewKey_WithMetadataIfNotExist")

	before := time.Now().UTC()
	metaReq := &IncrementMetadataRequest{
		SetCreatedAt: true,
		CreatedBy:    "alice",
		SetUpdatedAt: true,
		UpdatedBy:    "alice",
		ExpiredAt:    before.Add(10 * time.Minute),
	}

	newVal, inc, meta, err := s.IncrementInt8(
		"i8:new:with-meta",
		1,
		nil,
		metaReq, // ifNotExist
		nil,     // ifExist
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 1 {
		t.Fatalf("bad increment result (inc=%v, newVal=%d)", inc, newVal)
	}
	if meta == nil {
		t.Fatalf("expected metadataResponse not nil")
	}
	if meta.CreatedAt.Before(before) {
		t.Fatalf("SetCreatedAt not set correctly: %v <= %v", meta.CreatedAt, before)
	}
	if meta.UpdatedAt.Before(before) {
		t.Fatalf("SetUpdatedAt not set correctly: %v <= %v", meta.UpdatedAt, before)
	}
	if meta.CreatedBy != "alice" || meta.UpdatedBy != "alice" {
		t.Fatalf("bad CreatedBy/UpdatedBy: %+v", meta)
	}
	if meta.ExpiredAt.IsZero() {
		t.Fatalf("ExpiredAt should be set")
	}
}
func TestIncrementInt8_ExistingKey_NoMetadata(t *testing.T) {
	s := newSwampForTest(t, "Int8", "ExistingKey_NoMetadata")

	key := "i8:exist:no-meta"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentInt8(guardID, 10)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	newVal, inc, meta, err := s.IncrementInt8(
		key,
		7,
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 17 {
		t.Fatalf("expected 10+7=17, got inc=%v newVal=%d", inc, newVal)
	}
	if meta != nil {
		t.Fatalf("expected metadataResponse=nil when no metadata provided")
	}
}
func TestIncrementInt8_ExistingKey_WithMetadataIfExist(t *testing.T) {
	s := newSwampForTest(t, "Int8", "ExistingKey_WithMetadataIfExist")

	key := "i8:exist:with-meta"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentInt8(guardID, 3)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	before := time.Now().UTC()
	metaReq := &IncrementMetadataRequest{
		SetUpdatedAt: true,
		UpdatedBy:    "bob",
	}

	newVal, inc, meta, err := s.IncrementInt8(
		key,
		2,
		nil,
		nil,     // ifNotExist
		metaReq, // ifExist
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 5 {
		t.Fatalf("expected 3+2=5, got %d", newVal)
	}
	if meta == nil {
		t.Fatalf("metadataResponse must not be nil when metadataIfExist is provided")
	}
	if meta.UpdatedAt.Before(before) {
		t.Fatalf("SetUpdatedAt was not updated for existing treasure (did you pass metadataRequestIfExist to setMetaForIncrement?)")
	}
	if meta.UpdatedBy != "bob" {
		t.Fatalf("UpdatedBy not set to 'bob': %+v", meta)
	}
}
func TestIncrementInt8_ConditionBlocksIncrement(t *testing.T) {
	s := newSwampForTest(t, "Int8", "ConditionBlocksIncrement")

	key := "i8:cond:block"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentInt8(guardID, 42)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	cond := &IncrementInt8Condition{
		RelationalOperator: RelationalOperatorGreaterThan, // csak ha > 50 növelnénk
		Value:              50,
	}

	newVal, inc, meta, err := s.IncrementInt8(
		key,
		1,
		cond,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if inc {
		t.Fatalf("expected incremented=false due to condition")
	}
	if newVal != 42 {
		t.Fatalf("value must remain 42, got %d", newVal)
	}
	if meta != nil {
		t.Fatalf("metadataResponse should be nil when nothing changed")
	}
}
func TestIncrementInt8_WrongType_Error(t *testing.T) {
	s := newSwampForTest(t, "Int8", "WrongType_Error")

	key := "i8:wrong:type"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentString(guardID, "not-an-int8")
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	_, inc, _, err := s.IncrementInt8(
		key,
		1,
		nil,
		nil,
		nil,
	)
	if err == nil {
		t.Fatalf("expected error for wrong content type")
	}
	if inc {
		t.Fatalf("should not have incremented")
	}
	if !errors.Is(err, errors.New(ErrorValueIsNotInt)) && err.Error() != ErrorValueIsNotInt {
		t.Fatalf("unexpected error, got=%v want=%s", err, ErrorValueIsNotInt)
	}
}
func TestIncrementInt8_OverflowWraps(t *testing.T) {
	s := newSwampForTest(t, "Int8", "OverflowWraps")

	key := "i8:overflow"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentInt8(guardID, 120) // közel a MaxInt8-hoz (127)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	newVal, inc, _, err := s.IncrementInt8(
		key,
		10, // 120 + 10 = 130 -> int8 wrap -> -126
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc {
		t.Fatalf("expected increment")
	}
	expected := int8(-126) // vagy: int8(int16(120) + 10)
	if newVal != expected {
		t.Fatalf("expected wrap to %d, got %d", expected, newVal)
	}
}
func TestIncrementInt16_NewKey_NoMetadata(t *testing.T) {
	s := newSwampForTest(t, "Int16", "NewKey_NoMetadata")

	newVal, inc, meta, err := s.IncrementInt16(
		"i16:new:no-meta",
		5,
		nil,
		nil, // metadataIfNotExist
		nil, // metadataIfExist
	)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc {
		t.Fatalf("expected incremented=true")
	}
	if newVal != 5 {
		t.Fatalf("expected newVal=5, got %d", newVal)
	}
	if meta != nil {
		t.Fatalf("expected metadataResponse=nil for no metadata, got: %#v", meta)
	}
}
func TestIncrementInt16_NewKey_WithMetadataIfNotExist(t *testing.T) {
	s := newSwampForTest(t, "Int16", "NewKey_WithMetadataIfNotExist")

	before := time.Now().UTC()
	metaReq := &IncrementMetadataRequest{
		SetCreatedAt: true,
		CreatedBy:    "alice",
		SetUpdatedAt: true,
		UpdatedBy:    "alice",
		ExpiredAt:    before.Add(10 * time.Minute),
	}

	newVal, inc, meta, err := s.IncrementInt16(
		"i16:new:with-meta",
		1,
		nil,
		metaReq, // ifNotExist
		nil,     // ifExist
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 1 {
		t.Fatalf("bad increment result (inc=%v, newVal=%d)", inc, newVal)
	}
	if meta == nil {
		t.Fatalf("expected metadataResponse not nil")
	}
	if meta.CreatedAt.Before(before) {
		t.Fatalf("SetCreatedAt not set correctly: %v <= %v", meta.CreatedAt, before)
	}
	if meta.UpdatedAt.Before(before) {
		t.Fatalf("SetUpdatedAt not set correctly: %v <= %v", meta.UpdatedAt, before)
	}
	if meta.CreatedBy != "alice" || meta.UpdatedBy != "alice" {
		t.Fatalf("bad CreatedBy/UpdatedBy: %+v", meta)
	}
	if meta.ExpiredAt.IsZero() {
		t.Fatalf("ExpiredAt should be set")
	}
}
func TestIncrementInt16_ExistingKey_NoMetadata(t *testing.T) {
	s := newSwampForTest(t, "Int16", "ExistingKey_NoMetadata")

	key := "i16:exist:no-meta"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentInt16(guardID, 10)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	newVal, inc, meta, err := s.IncrementInt16(
		key,
		7,
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 17 {
		t.Fatalf("expected 10+7=17, got inc=%v newVal=%d", inc, newVal)
	}
	if meta != nil {
		t.Fatalf("expected metadataResponse=nil when no metadata provided")
	}
}
func TestIncrementInt16_ExistingKey_WithMetadataIfExist(t *testing.T) {
	s := newSwampForTest(t, "Int16", "ExistingKey_WithMetadataIfExist")

	key := "i16:exist:with-meta"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentInt16(guardID, 3)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	before := time.Now().UTC()
	metaReq := &IncrementMetadataRequest{
		SetUpdatedAt: true,
		UpdatedBy:    "bob",
	}

	newVal, inc, meta, err := s.IncrementInt16(
		key,
		2,
		nil,
		nil,     // ifNotExist
		metaReq, // ifExist
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 5 {
		t.Fatalf("expected 3+2=5, got %d", newVal)
	}
	if meta == nil {
		t.Fatalf("metadataResponse must not be nil when metadataIfExist is provided")
	}
	if meta.UpdatedAt.Before(before) {
		t.Fatalf("SetUpdatedAt was not updated for existing treasure (did you pass metadataRequestIfExist to setMetaForIncrement?)")
	}
	if meta.UpdatedBy != "bob" {
		t.Fatalf("UpdatedBy not set to 'bob': %+v", meta)
	}
}
func TestIncrementInt16_ConditionBlocksIncrement(t *testing.T) {
	s := newSwampForTest(t, "Int16", "ConditionBlocksIncrement")

	key := "i16:cond:block"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentInt16(guardID, 42)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	cond := &IncrementInt16Condition{
		RelationalOperator: RelationalOperatorGreaterThan, // csak ha > 50 növelnénk
		Value:              50,
	}

	newVal, inc, meta, err := s.IncrementInt16(
		key,
		1,
		cond,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if inc {
		t.Fatalf("expected incremented=false due to condition")
	}
	if newVal != 42 {
		t.Fatalf("value must remain 42, got %d", newVal)
	}
	if meta != nil {
		t.Fatalf("metadataResponse should be nil when nothing changed")
	}
}
func TestIncrementInt16_WrongType_Error(t *testing.T) {
	s := newSwampForTest(t, "Int16", "WrongType_Error")

	key := "i16:wrong:type"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentString(guardID, "not-an-int16")
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	_, inc, _, err := s.IncrementInt16(
		key,
		1,
		nil,
		nil,
		nil,
	)
	if err == nil {
		t.Fatalf("expected error for wrong content type")
	}
	if inc {
		t.Fatalf("should not have incremented")
	}
	if !errors.Is(err, errors.New(ErrorValueIsNotInt)) && err.Error() != ErrorValueIsNotInt {
		t.Fatalf("unexpected error, got=%v want=%s", err, ErrorValueIsNotInt)
	}
}
func TestIncrementInt16_OverflowWraps(t *testing.T) {
	s := newSwampForTest(t, "Int16", "OverflowWraps")

	key := "i16:overflow"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentInt16(guardID, 32760) // közel a MaxInt16-hoz (32767)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	newVal, inc, _, err := s.IncrementInt16(
		key,
		10, // 32760 + 10 = 32770 -> int16 wrap -> -32766
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc {
		t.Fatalf("expected increment")
	}
	expected := int16(-32766)
	if newVal != expected {
		t.Fatalf("expected wrap to %d, got %d", expected, newVal)
	}
}
func TestIncrementInt32_NewKey_NoMetadata(t *testing.T) {
	s := newSwampForTest(t, "Int32", "NewKey_NoMetadata")

	newVal, inc, meta, err := s.IncrementInt32(
		"i32:new:no-meta",
		5,
		nil,
		nil,
		nil,
	)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc {
		t.Fatalf("expected incremented=true")
	}
	if newVal != 5 {
		t.Fatalf("expected newVal=5, got %d", newVal)
	}
	if meta != nil {
		t.Fatalf("expected metadataResponse=nil for no metadata, got: %#v", meta)
	}
}
func TestIncrementInt32_NewKey_WithMetadataIfNotExist(t *testing.T) {
	s := newSwampForTest(t, "Int32", "NewKey_WithMetadataIfNotExist")

	before := time.Now().UTC()
	metaReq := &IncrementMetadataRequest{
		SetCreatedAt: true,
		CreatedBy:    "alice",
		SetUpdatedAt: true,
		UpdatedBy:    "alice",
		ExpiredAt:    before.Add(10 * time.Minute),
	}

	newVal, inc, meta, err := s.IncrementInt32(
		"i32:new:with-meta",
		1,
		nil,
		metaReq,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 1 {
		t.Fatalf("bad increment result (inc=%v, newVal=%d)", inc, newVal)
	}
	if meta == nil {
		t.Fatalf("expected metadataResponse not nil")
	}
	if meta.CreatedAt.Before(before) {
		t.Fatalf("SetCreatedAt not set correctly: %v <= %v", meta.CreatedAt, before)
	}
	if meta.UpdatedAt.Before(before) {
		t.Fatalf("SetUpdatedAt not set correctly: %v <= %v", meta.UpdatedAt, before)
	}
	if meta.CreatedBy != "alice" || meta.UpdatedBy != "alice" {
		t.Fatalf("bad CreatedBy/UpdatedBy: %+v", meta)
	}
	if meta.ExpiredAt.IsZero() {
		t.Fatalf("ExpiredAt should be set")
	}
}
func TestIncrementInt32_ExistingKey_NoMetadata(t *testing.T) {
	s := newSwampForTest(t, "Int32", "ExistingKey_NoMetadata")

	key := "i32:exist:no-meta"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentInt32(guardID, 10)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	newVal, inc, meta, err := s.IncrementInt32(
		key,
		7,
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 17 {
		t.Fatalf("expected 10+7=17, got inc=%v newVal=%d", inc, newVal)
	}
	if meta != nil {
		t.Fatalf("expected metadataResponse=nil when no metadata provided")
	}
}
func TestIncrementInt32_ExistingKey_WithMetadataIfExist(t *testing.T) {
	s := newSwampForTest(t, "Int32", "ExistingKey_WithMetadataIfExist")

	key := "i32:exist:with-meta"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentInt32(guardID, 3)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	before := time.Now().UTC()
	metaReq := &IncrementMetadataRequest{
		SetUpdatedAt: true,
		UpdatedBy:    "bob",
	}

	newVal, inc, meta, err := s.IncrementInt32(
		key,
		2,
		nil,
		nil,
		metaReq,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 5 {
		t.Fatalf("expected 3+2=5, got %d", newVal)
	}
	if meta == nil {
		t.Fatalf("metadataResponse must not be nil when metadataIfExist is provided")
	}
	if meta.UpdatedAt.Before(before) {
		t.Fatalf("SetUpdatedAt was not updated for existing treasure (did you pass metadataRequestIfExist to setMetaForIncrement?)")
	}
	if meta.UpdatedBy != "bob" {
		t.Fatalf("UpdatedBy not set to 'bob': %+v", meta)
	}
}
func TestIncrementInt32_ConditionBlocksIncrement(t *testing.T) {
	s := newSwampForTest(t, "Int32", "ConditionBlocksIncrement")

	key := "i32:cond:block"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentInt32(guardID, 42)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	cond := &IncrementInt32Condition{
		RelationalOperator: RelationalOperatorGreaterThan,
		Value:              50,
	}

	newVal, inc, meta, err := s.IncrementInt32(
		key,
		1,
		cond,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if inc {
		t.Fatalf("expected incremented=false due to condition")
	}
	if newVal != 42 {
		t.Fatalf("value must remain 42, got %d", newVal)
	}
	if meta != nil {
		t.Fatalf("metadataResponse should be nil when nothing changed")
	}
}
func TestIncrementInt32_WrongType_Error(t *testing.T) {
	s := newSwampForTest(t, "Int32", "WrongType_Error")

	key := "i32:wrong:type"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentString(guardID, "not-an-int32")
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	_, inc, _, err := s.IncrementInt32(
		key,
		1,
		nil,
		nil,
		nil,
	)
	if err == nil {
		t.Fatalf("expected error for wrong content type")
	}
	if inc {
		t.Fatalf("should not have incremented")
	}
	if !errors.Is(err, errors.New(ErrorValueIsNotInt)) && err.Error() != ErrorValueIsNotInt {
		t.Fatalf("unexpected error, got=%v want=%s", err, ErrorValueIsNotInt)
	}
}
func TestIncrementInt32_OverflowWraps(t *testing.T) {
	s := newSwampForTest(t, "Int32", "OverflowWraps")

	key := "i32:overflow"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentInt32(guardID, 2147483640) // közel a MaxInt32-hoz (2147483647)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	newVal, inc, _, err := s.IncrementInt32(
		key,
		10, // wrap-elni fog
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc {
		t.Fatalf("expected increment")
	}

	// >>> ne konstans kifejezést használj
	start := int32(2147483640)
	delta := int32(10)
	expected := start + delta // runtime wrap: -2147483646

	if newVal != expected {
		t.Fatalf("expected wrap to %d, got %d", expected, newVal)
	}
}
func TestIncrementInt64_NewKey_NoMetadata(t *testing.T) {
	s := newSwampForTest(t, "Int64", "NewKey_NoMetadata")

	newVal, inc, meta, err := s.IncrementInt64(
		"i64:new:no-meta",
		5,
		nil,
		nil,
		nil,
	)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc {
		t.Fatalf("expected incremented=true")
	}
	if newVal != 5 {
		t.Fatalf("expected newVal=5, got %d", newVal)
	}
	if meta != nil {
		t.Fatalf("expected metadataResponse=nil for no metadata, got: %#v", meta)
	}
}
func TestIncrementInt64_NewKey_WithMetadataIfNotExist(t *testing.T) {
	s := newSwampForTest(t, "Int64", "NewKey_WithMetadataIfNotExist")

	before := time.Now().UTC()
	metaReq := &IncrementMetadataRequest{
		SetCreatedAt: true,
		CreatedBy:    "alice",
		SetUpdatedAt: true,
		UpdatedBy:    "alice",
		ExpiredAt:    before.Add(10 * time.Minute),
	}

	newVal, inc, meta, err := s.IncrementInt64(
		"i64:new:with-meta",
		1,
		nil,
		metaReq,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 1 {
		t.Fatalf("bad increment result (inc=%v, newVal=%d)", inc, newVal)
	}
	if meta == nil {
		t.Fatalf("expected metadataResponse not nil")
	}
	if meta.CreatedAt.Before(before) {
		t.Fatalf("SetCreatedAt not set correctly: %v <= %v", meta.CreatedAt, before)
	}
	if meta.UpdatedAt.Before(before) {
		t.Fatalf("SetUpdatedAt not set correctly: %v <= %v", meta.UpdatedAt, before)
	}
	if meta.CreatedBy != "alice" || meta.UpdatedBy != "alice" {
		t.Fatalf("bad CreatedBy/UpdatedBy: %+v", meta)
	}
	if meta.ExpiredAt.IsZero() {
		t.Fatalf("ExpiredAt should be set")
	}
}
func TestIncrementInt64_ExistingKey_NoMetadata(t *testing.T) {
	s := newSwampForTest(t, "Int64", "ExistingKey_NoMetadata")

	key := "i64:exist:no-meta"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentInt64(guardID, 10)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	newVal, inc, meta, err := s.IncrementInt64(
		key,
		7,
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 17 {
		t.Fatalf("expected 10+7=17, got inc=%v newVal=%d", inc, newVal)
	}
	if meta != nil {
		t.Fatalf("expected metadataResponse=nil when no metadata provided")
	}
}
func TestIncrementInt64_ExistingKey_WithMetadataIfExist(t *testing.T) {
	s := newSwampForTest(t, "Int64", "ExistingKey_WithMetadataIfExist")

	key := "i64:exist:with-meta"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentInt64(guardID, 3)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	before := time.Now().UTC()
	metaReq := &IncrementMetadataRequest{
		SetUpdatedAt: true,
		UpdatedBy:    "bob",
	}

	newVal, inc, meta, err := s.IncrementInt64(
		key,
		2,
		nil,
		nil,
		metaReq,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 5 {
		t.Fatalf("expected 3+2=5, got %d", newVal)
	}
	if meta == nil {
		t.Fatalf("metadataResponse must not be nil when metadataIfExist is provided")
	}
	if meta.UpdatedAt.Before(before) {
		t.Fatalf("SetUpdatedAt was not updated for existing treasure (did you pass metadataRequestIfExist to setMetaForIncrement?)")
	}
	if meta.UpdatedBy != "bob" {
		t.Fatalf("UpdatedBy not set to 'bob': %+v", meta)
	}
}
func TestIncrementInt64_ConditionBlocksIncrement(t *testing.T) {
	s := newSwampForTest(t, "Int64", "ConditionBlocksIncrement")

	key := "i64:cond:block"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentInt64(guardID, 42)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	cond := &IncrementInt64Condition{
		RelationalOperator: RelationalOperatorGreaterThan,
		Value:              50,
	}

	newVal, inc, meta, err := s.IncrementInt64(
		key,
		1,
		cond,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if inc {
		t.Fatalf("expected incremented=false due to condition")
	}
	if newVal != 42 {
		t.Fatalf("value must remain 42, got %d", newVal)
	}
	if meta != nil {
		t.Fatalf("metadataResponse should be nil when nothing changed")
	}
}
func TestIncrementInt64_WrongType_Error(t *testing.T) {
	s := newSwampForTest(t, "Int64", "WrongType_Error")

	key := "i64:wrong:type"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentString(guardID, "not-an-int64")
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	_, inc, _, err := s.IncrementInt64(
		key,
		1,
		nil,
		nil,
		nil,
	)
	if err == nil {
		t.Fatalf("expected error for wrong content type")
	}
	if inc {
		t.Fatalf("should not have incremented")
	}
	if !errors.Is(err, errors.New(ErrorValueIsNotInt)) && err.Error() != ErrorValueIsNotInt {
		t.Fatalf("unexpected error, got=%v want=%s", err, ErrorValueIsNotInt)
	}
}
func TestIncrementInt64_OverflowWraps(t *testing.T) {
	s := newSwampForTest(t, "Int64", "OverflowWraps")

	key := "i64:overflow"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentInt64(guardID, math.MaxInt64-5)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	newVal, inc, _, err := s.IncrementInt64(
		key,
		10,
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc {
		t.Fatalf("expected increment")
	}

	// → ne konstans kifejezést használj
	start := int64(math.MaxInt64 - 5)
	delta := int64(10)
	expected := start + delta // futásidőben wrap-el

	// alternatíva (explicit mod 2^64):
	// expected := int64(uint64(start) + uint64(delta))

	if newVal != expected {
		t.Fatalf("expected wrap to %d, got %d", expected, newVal)
	}
}
// TestIncrementInt64_ConcurrentSameKey reproduces the bug described in
// plan/INCREMENTINT64_RETURN_VALUE_BUG.md: under high concurrency, the engine's stored value used
// to remain correct, but a subset of IncrementInt64 calls returned a stale value (max returned <
// number of increments performed). Both the stored value and the maximum returned value must equal
// the number of increments performed.
func TestIncrementInt64_ConcurrentSameKey(t *testing.T) {
	s := newSwampForTest(t, "Int64", "ConcurrentSameKey")

	const workers = 200
	const key = "i64:concurrent"

	var wg sync.WaitGroup
	var mu sync.Mutex
	var maxV int64
	seen := make(map[int64]int, workers)

	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			v, inc, _, err := s.IncrementInt64(key, 1, nil, nil, nil)
			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}
			if !inc {
				t.Errorf("expected incremented=true")
				return
			}
			mu.Lock()
			seen[v]++
			if v > maxV {
				maxV = v
			}
			mu.Unlock()
		}()
	}
	wg.Wait()

	if maxV != int64(workers) {
		t.Fatalf("max returned value: want %d, got %d", workers, maxV)
	}

	// Each call must observe a unique post-increment value. Duplicate or missing values indicate
	// that two concurrent operations raced past each other.
	for v := int64(1); v <= int64(workers); v++ {
		if seen[v] != 1 {
			t.Fatalf("expected exactly one return of value %d, got %d", v, seen[v])
		}
	}

	// Stored value must equal the number of increments performed.
	tr, err := s.GetTreasure(key)
	if err != nil {
		t.Fatalf("GetTreasure: %v", err)
	}
	stored, err := tr.GetContentInt64()
	if err != nil {
		t.Fatalf("GetContentInt64: %v", err)
	}
	if stored != int64(workers) {
		t.Fatalf("stored value: want %d, got %d", workers, stored)
	}
}

func TestIncrementFloat32_NewKey_NoMetadata(t *testing.T) {
	s := newSwampForTest(t, "Float32", "NewKey_NoMetadata")

	newVal, inc, meta, err := s.IncrementFloat32(
		"f32:new:no-meta",
		5,
		nil,
		nil, // metadataIfNotExist
		nil, // metadataIfExist
	)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc {
		t.Fatalf("expected incremented=true")
	}
	if newVal != 5 {
		t.Fatalf("expected newVal=5, got %v", newVal)
	}
	if meta != nil {
		t.Fatalf("expected metadataResponse=nil for no metadata, got: %#v", meta)
	}
}
func TestIncrementFloat32_NewKey_WithMetadataIfNotExist(t *testing.T) {
	s := newSwampForTest(t, "Float32", "NewKey_WithMetadataIfNotExist")

	before := time.Now().UTC()
	metaReq := &IncrementMetadataRequest{
		SetCreatedAt: true,
		CreatedBy:    "alice",
		SetUpdatedAt: true,
		UpdatedBy:    "alice",
		ExpiredAt:    before.Add(10 * time.Minute),
	}

	newVal, inc, meta, err := s.IncrementFloat32(
		"f32:new:with-meta",
		1,
		nil,
		metaReq, // ifNotExist
		nil,     // ifExist
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 1 {
		t.Fatalf("bad increment result (inc=%v, newVal=%v)", inc, newVal)
	}
	if meta == nil {
		t.Fatalf("expected metadataResponse not nil")
	}
	if meta.CreatedAt.Before(before) {
		t.Fatalf("SetCreatedAt not set correctly: %v <= %v", meta.CreatedAt, before)
	}
	if meta.UpdatedAt.Before(before) {
		t.Fatalf("SetUpdatedAt not set correctly: %v <= %v", meta.UpdatedAt, before)
	}
	if meta.CreatedBy != "alice" || meta.UpdatedBy != "alice" {
		t.Fatalf("bad CreatedBy/UpdatedBy: %+v", meta)
	}
	if meta.ExpiredAt.IsZero() {
		t.Fatalf("ExpiredAt should be set")
	}
}
func TestIncrementFloat32_ExistingKey_NoMetadata(t *testing.T) {
	s := newSwampForTest(t, "Float32", "ExistingKey_NoMetadata")

	key := "f32:exist:no-meta"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentFloat32(guardID, 10)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	newVal, inc, meta, err := s.IncrementFloat32(
		key,
		7,
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 17 {
		t.Fatalf("expected 10+7=17, got inc=%v newVal=%v", inc, newVal)
	}
	if meta != nil {
		t.Fatalf("expected metadataResponse=nil when no metadata provided")
	}
}
func TestIncrementFloat32_ExistingKey_WithMetadataIfExist(t *testing.T) {
	s := newSwampForTest(t, "Float32", "ExistingKey_WithMetadataIfExist")

	key := "f32:exist:with-meta"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentFloat32(guardID, 3)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	before := time.Now().UTC()
	metaReq := &IncrementMetadataRequest{
		SetUpdatedAt: true,
		UpdatedBy:    "bob",
	}

	newVal, inc, meta, err := s.IncrementFloat32(
		key,
		2,
		nil,
		nil,     // ifNotExist
		metaReq, // ifExist
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 5 {
		t.Fatalf("expected 3+2=5, got %v", newVal)
	}
	if meta == nil {
		t.Fatalf("metadataResponse must not be nil when metadataIfExist is provided")
	}
	if meta.UpdatedAt.Before(before) {
		t.Fatalf("SetUpdatedAt was not updated for existing treasure (did you pass metadataRequestIfExist to setMetaForIncrement?)")
	}
	if meta.UpdatedBy != "bob" {
		t.Fatalf("UpdatedBy not set to 'bob': %+v", meta)
	}
}
func TestIncrementFloat32_ConditionBlocksIncrement(t *testing.T) {
	s := newSwampForTest(t, "Float32", "ConditionBlocksIncrement")

	key := "f32:cond:block"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentFloat32(guardID, 42)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	cond := &IncrementFloat32Condition{
		RelationalOperator: RelationalOperatorGreaterThan,
		Value:              50,
	}

	newVal, inc, meta, err := s.IncrementFloat32(
		key,
		1,
		cond,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if inc {
		t.Fatalf("expected incremented=false due to condition")
	}
	if newVal != 42 {
		t.Fatalf("value must remain 42, got %v", newVal)
	}
	if meta != nil {
		t.Fatalf("metadataResponse should be nil when nothing changed")
	}
}
func TestIncrementFloat32_WrongType_Error(t *testing.T) {
	s := newSwampForTest(t, "Float32", "WrongType_Error")

	key := "f32:wrong:type"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentString(guardID, "not-a-float32")
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	_, inc, _, err := s.IncrementFloat32(
		key,
		1,
		nil,
		nil,
		nil,
	)
	if err == nil {
		t.Fatalf("expected error for wrong content type")
	}
	if inc {
		t.Fatalf("should not have incremented")
	}
}
func TestIncrementFloat32_OverflowToInf(t *testing.T) {
	s := newSwampForTest(t, "Float32", "OverflowToInf")

	key := "f32:overflow"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentFloat32(guardID, float32(math.MaxFloat32))
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	// nagy delta, hogy túlcsorduljon +Inf-re
	delta := float32(math.MaxFloat32)

	newVal, inc, _, err := s.IncrementFloat32(
		key,
		delta,
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc {
		t.Fatalf("expected increment")
	}

	expected := float32(math.Inf(1))
	if !float32IsInf(newVal) {
		t.Fatalf("expected +Inf, got %v", newVal)
	}
	if math.IsNaN(float64(newVal)) || newVal != expected {
		// float32(+Inf) összevethető expected-del
		t.Fatalf("expected %v, got %v", expected, newVal)
	}
}
func TestIncrementFloat64_NewKey_NoMetadata(t *testing.T) {
	s := newSwampForTest(t, "Float64", "NewKey_NoMetadata")

	newVal, inc, meta, err := s.IncrementFloat64(
		"f64:new:no-meta",
		5,
		nil,
		nil, // metadataIfNotExist
		nil, // metadataIfExist
	)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc {
		t.Fatalf("expected incremented=true")
	}
	if newVal != 5 {
		t.Fatalf("expected newVal=5, got %v", newVal)
	}
	if meta != nil {
		t.Fatalf("expected metadataResponse=nil for no metadata, got: %#v", meta)
	}
}
func TestIncrementFloat64_NewKey_WithMetadataIfNotExist(t *testing.T) {
	s := newSwampForTest(t, "Float64", "NewKey_WithMetadataIfNotExist")

	before := time.Now().UTC()
	metaReq := &IncrementMetadataRequest{
		SetCreatedAt: true,
		CreatedBy:    "alice",
		SetUpdatedAt: true,
		UpdatedBy:    "alice",
		ExpiredAt:    before.Add(10 * time.Minute),
	}

	newVal, inc, meta, err := s.IncrementFloat64(
		"f64:new:with-meta",
		1,
		nil,
		metaReq, // ifNotExist
		nil,     // ifExist
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 1 {
		t.Fatalf("bad increment result (inc=%v, newVal=%v)", inc, newVal)
	}
	if meta == nil {
		t.Fatalf("expected metadataResponse not nil")
	}
	if meta.CreatedAt.Before(before) {
		t.Fatalf("SetCreatedAt not set correctly: %v <= %v", meta.CreatedAt, before)
	}
	if meta.UpdatedAt.Before(before) {
		t.Fatalf("SetUpdatedAt not set correctly: %v <= %v", meta.UpdatedAt, before)
	}
	if meta.CreatedBy != "alice" || meta.UpdatedBy != "alice" {
		t.Fatalf("bad CreatedBy/UpdatedBy: %+v", meta)
	}
	if meta.ExpiredAt.IsZero() {
		t.Fatalf("ExpiredAt should be set")
	}
}
func TestIncrementFloat64_ExistingKey_NoMetadata(t *testing.T) {
	s := newSwampForTest(t, "Float64", "ExistingKey_NoMetadata")

	key := "f64:exist:no-meta"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentFloat64(guardID, 10)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	newVal, inc, meta, err := s.IncrementFloat64(
		key,
		7,
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 17 {
		t.Fatalf("expected 10+7=17, got inc=%v newVal=%v", inc, newVal)
	}
	if meta != nil {
		t.Fatalf("expected metadataResponse=nil when no metadata provided")
	}
}
func TestIncrementFloat64_ExistingKey_WithMetadataIfExist(t *testing.T) {
	s := newSwampForTest(t, "Float64", "ExistingKey_WithMetadataIfExist")

	key := "f64:exist:with-meta"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentFloat64(guardID, 3)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	before := time.Now().UTC()
	metaReq := &IncrementMetadataRequest{
		SetUpdatedAt: true,
		UpdatedBy:    "bob",
	}

	newVal, inc, meta, err := s.IncrementFloat64(
		key,
		2,
		nil,
		nil,     // ifNotExist
		metaReq, // ifExist
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc || newVal != 5 {
		t.Fatalf("expected 3+2=5, got %v", newVal)
	}
	if meta == nil {
		t.Fatalf("metadataResponse must not be nil when metadataIfExist is provided")
	}
	if meta.UpdatedAt.Before(before) {
		t.Fatalf("SetUpdatedAt was not updated for existing treasure (did you pass metadataRequestIfExist to setMetaForIncrement?)")
	}
	if meta.UpdatedBy != "bob" {
		t.Fatalf("UpdatedBy not set to 'bob': %+v", meta)
	}
}
func TestIncrementFloat64_ConditionBlocksIncrement(t *testing.T) {
	s := newSwampForTest(t, "Float64", "ConditionBlocksIncrement")

	key := "f64:cond:block"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentFloat64(guardID, 42)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	cond := &IncrementFloat64Condition{
		RelationalOperator: RelationalOperatorGreaterThan,
		Value:              50,
	}

	newVal, inc, meta, err := s.IncrementFloat64(
		key,
		1,
		cond,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if inc {
		t.Fatalf("expected incremented=false due to condition")
	}
	if newVal != 42 {
		t.Fatalf("value must remain 42, got %v", newVal)
	}
	if meta != nil {
		t.Fatalf("metadataResponse should be nil when nothing changed")
	}
}
func TestIncrementFloat64_WrongType_Error(t *testing.T) {
	s := newSwampForTest(t, "Float64", "WrongType_Error")

	key := "f64:wrong:type"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentString(guardID, "not-a-float64")
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	_, inc, _, err := s.IncrementFloat64(
		key,
		1,
		nil,
		nil,
		nil,
	)
	if err == nil {
		t.Fatalf("expected error for wrong content type")
	}
	if inc {
		t.Fatalf("should not have incremented")
	}
}
func TestIncrementFloat64_OverflowToInf(t *testing.T) {
	s := newSwampForTest(t, "Float64", "OverflowToInf")

	key := "f64:overflow"
	tr := s.CreateTreasure(key)
	guardID := tr.StartTreasureGuard(true)
	tr.SetContentFloat64(guardID, math.MaxFloat64)
	tr.Save(guardID)
	tr.ReleaseTreasureGuard(guardID)

	delta := math.MaxFloat64

	newVal, inc, _, err := s.IncrementFloat64(
		key,
		delta,
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !inc {
		t.Fatalf("expected increment")
	}

	expected := math.Inf(1)
	if !math.IsInf(newVal, 1) {
		t.Fatalf("expected +Inf, got %v", newVal)
	}
	if math.IsNaN(newVal) || newVal != expected {
		t.Fatalf("expected %v, got %v", expected, newVal)
	}
}

// Test for GetChronicler
// Test for GetName
// Test for GetTreasure
// Test for GetManyTreasures
// Test for TreasureExists
func TestSwamp_GetTreasuresByBeaconWithVariousMethod(t *testing.T) {

	fsInterface := filesystem.New()
	settingsInterface := settings.New(testMaxDepth, testMaxFolderPerLevel)
	// gyors filementés és bezárás a tesztekhez

	fss := &settings.FileSystemSettings{
		WriteIntervalSec: 1,
		MaxFileSizeByte:  8192,
	}

	settingsInterface.RegisterPattern(name.New().Sanctuary(sanctuaryForQuickTest).Realm("*").Swamp("*"), false, 1, fss)
	closeAfterIdle := 1 * time.Second
	writeInterval := 1 * time.Second
	maxFileSize := int64(8192)

	t.Run("should get treasures by the beacon with various method", func(t *testing.T) {

		allTests := 10

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("should-get-treasure-from-beacon").Swamp("wit-various-method")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}

		closeCallbackFunc := func(n name.Name) {}

		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)
		swampInterface.BeginVigil()

		for i := 0; i < allTests; i++ {
			treasureInterface := swampInterface.CreateTreasure(fmt.Sprintf("%d", i))
			if treasureInterface == nil {
				t.Errorf("treasureInterface should not be nil")
			}
			guardID := treasureInterface.StartTreasureGuard(true)
			treasureInterface.SetContentFloat64(guardID, 0.12+float64(i))
			treasureInterface.SetCreatedAt(guardID, time.Now())
			treasureInterface.SetExpirationTime(guardID, time.Now().Add(-time.Second*time.Duration(i)))
			treasureInterface.ReleaseTreasureGuard(guardID)

			guardID = treasureInterface.StartTreasureGuard(true)
			_ = treasureInterface.Save(guardID)
			treasureInterface.ReleaseTreasureGuard(guardID)

			time.Sleep(time.Millisecond * 10)
		}

		receivedChroniclerInterface := swampInterface.GetChronicler()
		assert.NotNil(t, receivedChroniclerInterface, "chroniclerInterface should not be nil")
		assert.True(t, receivedChroniclerInterface.IsFilesystemInitiated(), "chroniclerInterface should be initiated")

		receivedName := swampInterface.GetName()
		assert.Equal(t, swampName, receivedName, "name should be equal")

		treasureObject, err := swampInterface.GetTreasure("0")
		assert.Nil(t, err, "error should be nil")
		assert.NotNil(t, treasureObject, "treasureObject should not be nil")
		assert.Equal(t, "0", treasureObject.GetKey(), "key should be equal")
		assert.True(t, swampInterface.TreasureExists("0"), "treasure should exist")

		// get and delete the treasure 0
		treasureObject, err = swampInterface.GetTreasure("0")
		_ = swampInterface.DeleteTreasure(treasureObject.GetKey(), false)

		assert.Nil(t, err, "error should be nil")
		assert.NotNil(t, treasureObject, "treasureObject should not be nil")
		assert.Equal(t, "0", treasureObject.GetKey(), "key should be equal")
		assert.False(t, swampInterface.TreasureExists("0"), "treasure should NOT exist anymore")

		treasureObject, err = swampInterface.GetTreasure("0")
		assert.NotNil(t, err, fmt.Sprintf("error should be nil err: %s", err))
		assert.Nil(t, treasureObject, "treasureObject should be nil")

		swampInterface.CeaseVigil()
		swampInterface.Destroy()

	})

	t.Run("should TreasuresExistByKeys return correct existence map", func(t *testing.T) {

		allTests := 10

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("treasures-exist-by-keys").Swamp("batch-check")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}
		closeCallbackFunc := func(n name.Name) {}
		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)
		swampInterface.BeginVigil()

		// create treasures with keys "0" through "9"
		for i := 0; i < allTests; i++ {
			treasureInterface := swampInterface.CreateTreasure(fmt.Sprintf("%d", i))
			assert.NotNil(t, treasureInterface, "treasureInterface should not be nil")
			guardID := treasureInterface.StartTreasureGuard(true)
			treasureInterface.SetContentFloat64(guardID, float64(i))
			treasureInterface.ReleaseTreasureGuard(guardID)
			guardID = treasureInterface.StartTreasureGuard(true)
			_ = treasureInterface.Save(guardID)
			treasureInterface.ReleaseTreasureGuard(guardID)
		}

		// mixed existing and non-existing keys
		results := swampInterface.TreasuresExistByKeys([]string{"0", "5", "999", "9", "nonexistent"})
		assert.Equal(t, 5, len(results), "results should have 5 entries")
		assert.True(t, results["0"], "key 0 should exist")
		assert.True(t, results["5"], "key 5 should exist")
		assert.True(t, results["9"], "key 9 should exist")
		assert.False(t, results["999"], "key 999 should not exist")
		assert.False(t, results["nonexistent"], "nonexistent should not exist")

		// empty keys
		emptyResults := swampInterface.TreasuresExistByKeys([]string{})
		assert.Equal(t, 0, len(emptyResults), "empty keys should return empty map")

		// after deleting a key, it should return false
		_ = swampInterface.DeleteTreasure("5", false)
		afterDelete := swampInterface.TreasuresExistByKeys([]string{"5", "0"})
		assert.False(t, afterDelete["5"], "key 5 should not exist after deletion")
		assert.True(t, afterDelete["0"], "key 0 should still exist")

		swampInterface.CeaseVigil()
		swampInterface.Destroy()

	})

}

// Test for GetAndDeleteRandomTreasures
// Test for GetAndDeleteExpiredTreasures
func TestSwamp_GetAndDelete(t *testing.T) {

	fsInterface := filesystem.New()
	settingsInterface := settings.New(testMaxDepth, testMaxFolderPerLevel)
	// gyors filementés és bezárás a tesztekhez

	fss := &settings.FileSystemSettings{
		WriteIntervalSec: 1,
		MaxFileSizeByte:  8192,
	}

	settingsInterface.RegisterPattern(name.New().Sanctuary(sanctuaryForQuickTest).Realm("*").Swamp("*"), false, 1, fss)
	closeAfterIdle := 1 * time.Second
	writeInterval := 1 * time.Second
	maxFileSize := int64(8192)

	t.Run("should get and delete treasures", func(t *testing.T) {

		allTests := 10

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("should-get").Swamp("and-delete-treasures")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}

		closeCallbackFunc := func(n name.Name) {}

		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)
		swampInterface.BeginVigil()

		for i := 0; i < allTests; i++ {
			treasureInterface := swampInterface.CreateTreasure(fmt.Sprintf("%d", i))
			if treasureInterface == nil {
				t.Errorf("treasureInterface should not be nil")
			}
			guardID := treasureInterface.StartTreasureGuard(true)
			treasureInterface.SetContentFloat64(guardID, 0.12+float64(i))
			treasureInterface.SetCreatedAt(guardID, time.Now())
			treasureInterface.SetExpirationTime(guardID, time.Now().Add(-time.Second*time.Duration(i)))
			treasureInterface.ReleaseTreasureGuard(guardID)

			guardID = treasureInterface.StartTreasureGuard(true)
			_ = treasureInterface.Save(guardID)
			treasureInterface.ReleaseTreasureGuard(guardID)

			time.Sleep(time.Millisecond * 10)
		}

		assert.Equal(t, allTests, swampInterface.CountTreasures())

		swampInterface.CeaseVigil()
		swampInterface.Destroy()

	})

}

func TestSwamp_GetAllTreasures(t *testing.T) {

	fsInterface := filesystem.New()
	settingsInterface := settings.New(testMaxDepth, testMaxFolderPerLevel)
	// gyors filementés és bezárás a tesztekhez

	fss := &settings.FileSystemSettings{
		WriteIntervalSec: 1,
		MaxFileSizeByte:  8192,
	}

	settingsInterface.RegisterPattern(name.New().Sanctuary(sanctuaryForQuickTest).Realm("*").Swamp("*"), false, 1, fss)
	closeAfterIdle := 1 * time.Second
	writeInterval := 1 * time.Second
	maxFileSize := int64(8192)

	t.Run("should get all treasures", func(t *testing.T) {

		allTests := 10

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("should-get").Swamp("all-treasures")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)

		// Clean up any leftover data from previous test runs
		chroniclerCleanup := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerCleanup.Destroy()

		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}

		closeCallbackFunc := func(n name.Name) {}

		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)
		swampInterface.BeginVigil()

		receivedTreasures := swampInterface.GetAll()
		assert.Nil(t, receivedTreasures, "treasures should be nil")

		for i := 0; i < allTests; i++ {
			treasureInterface := swampInterface.CreateTreasure(fmt.Sprintf("%d", i))
			if treasureInterface == nil {
				t.Errorf("treasureInterface should not be nil")
			}
			guardID := treasureInterface.StartTreasureGuard(true)
			treasureInterface.SetContentString(guardID, fmt.Sprintf("content-%d", i))
			treasureInterface.ReleaseTreasureGuard(guardID)

			guardID = treasureInterface.StartTreasureGuard(true)
			_ = treasureInterface.Save(guardID)
			treasureInterface.ReleaseTreasureGuard(guardID)

		}

		treasures := swampInterface.GetAll()
		assert.Equal(t, allTests, len(treasures), "treasures should be 10")

		swampInterface.CeaseVigil()

	})
}

// elapsed time in seconds: 0.000312
// all elements int the swamp after end: 8066
// elements per second: 320362.907101
func TestSaveSpeed(t *testing.T) {

	allTest := 100

	fsInterface := filesystem.New()
	settingsInterface := settings.New(testMaxDepth, testMaxFolderPerLevel)
	// gyors filementés és bezárás a tesztekhez

	fss := &settings.FileSystemSettings{
		WriteIntervalSec: 1,
		MaxFileSizeByte:  8192,
	}

	settingsInterface.RegisterPattern(name.New().Sanctuary(sanctuaryForQuickTest).Realm("*").Swamp("*"), false, 1, fss)
	closeAfterIdle := 1 * time.Second
	writeInterval := 0 * time.Second
	maxFileSize := int64(8192)

	swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("testing").Swamp("save-speed")

	hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
	chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
	chroniclerInterface.CreateDirectoryIfNotExists()

	swampEventCallbackFunc := func(e *Event) {}
	closeCallbackFunc := func(n name.Name) {}
	swampInfoCallbackFunc := func(i *Info) {}

	fssSwamp := &FilesystemSettings{
		ChroniclerInterface: chroniclerInterface,
		WriteInterval:       writeInterval,
	}

	metadataInterface := metadata.New(hashPath)
	swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)

	swampInterface.BeginVigil()

	fmt.Printf("all elements int the swamp before starting: %d \n", swampInterface.CountTreasures())

	begin := time.Now()

	finishedChannel := make(chan bool)
	waiter := make(chan bool)
	go func() {
		finishedCount := 0
		for {
			<-finishedChannel
			finishedCount++
			if finishedCount == allTest {
				fmt.Println("all done")
				waiter <- true
			}
		}
	}()

	for i := 0; i < allTest; i++ {
		go func(counter int, fc chan<- bool) {

			newTreasure := swampInterface.CreateTreasure(fmt.Sprintf("test-%d", counter))
			guardID := newTreasure.StartTreasureGuard(true)

			newTreasure.SetContentString(guardID, "lorem ipsum dolor sit")
			defer newTreasure.ReleaseTreasureGuard(guardID)

			_ = newTreasure.Save(guardID)

			fc <- true
		}(i, finishedChannel)
	}

	<-waiter

	end := time.Now()
	elapsed := end.Sub(begin)

	fmt.Printf("elapsed time in seconds: %f \n", elapsed.Seconds())
	fmt.Printf("all elements int the swamp after end: %d \n", swampInterface.CountTreasures())

	// calculate how many elements per second
	fmt.Printf("elements per second: %f \n", float64(allTest)/elapsed.Seconds())

	swampInterface.CeaseVigil()

}

// newSwampForTest create a new Swamp instance for testing purposes.
func newSwampForTest(t *testing.T, realmName, swampName string) Swamp {

	t.Helper()

	fsInterface := filesystem.New()
	settingsInterface := settings.New(testMaxDepth, testMaxFolderPerLevel)

	// gyors filementés és bezárás a tesztekhez
	fss := &settings.FileSystemSettings{
		WriteIntervalSec: 1,
		MaxFileSizeByte:  8192,
	}

	settingsInterface.RegisterPattern(name.New().Sanctuary(sanctuaryForQuickTest).Realm(realmName).Swamp("*"), false, 1, fss)
	closeAfterIdle := 1 * time.Second
	writeInterval := 1 * time.Second
	maxFileSize := int64(8192)

	swampNameObj := name.New().Sanctuary(sanctuaryForQuickTest).Realm(realmName).Swamp(swampName)

	hashPath := swampNameObj.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)

	// Clean up any leftover data from previous test runs to ensure test isolation
	chroniclerCleanup := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
	chroniclerCleanup.Destroy()

	chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
	chroniclerInterface.CreateDirectoryIfNotExists()

	swampEventCallbackFunc := func(e *Event) {}

	closeCallbackFunc := func(n name.Name) {}

	swampInfoCallbackFunc := func(i *Info) {}

	fssSwamp := &FilesystemSettings{
		ChroniclerInterface: chroniclerInterface,
		WriteInterval:       writeInterval,
	}

	metadataInterface := metadata.New(hashPath)
	sw := New(swampNameObj, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)

	t.Cleanup(func() {
		sw.CeaseVigil()
		sw.Close()
		chroniclerInterface.Destroy()
	})

	return sw

}

func float32IsInf(f float32) bool {
	return math.IsInf(float64(f), 1)
}

func TestSwamp_GetTreasuresByKeys(t *testing.T) {
	fsInterface := filesystem.New()
	settingsInterface := settings.New(testMaxDepth, testMaxFolderPerLevel)
	fss := &settings.FileSystemSettings{
		WriteIntervalSec: 1,
		MaxFileSizeByte:  8192,
	}
	settingsInterface.RegisterPattern(name.New().Sanctuary(sanctuaryForQuickTest).Realm("*").Swamp("*"), false, 1, fss)
	closeAfterIdle := 1 * time.Second
	writeInterval := 1 * time.Second
	maxFileSize := int64(8192)

	t.Run("should retrieve multiple treasures by keys", func(t *testing.T) {
		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("get-by-keys").Swamp("test1")
		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}
		closeCallbackFunc := func(n name.Name) {}
		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}
		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)

		swampInterface.BeginVigil()

		// Create multiple treasures
		treasure1 := swampInterface.CreateTreasure("key1")
		guardID1 := treasure1.StartTreasureGuard(true)
		treasure1.SetContentString(guardID1, "value1")
		_ = treasure1.Save(guardID1)
		treasure1.ReleaseTreasureGuard(guardID1)

		treasure2 := swampInterface.CreateTreasure("key2")
		guardID2 := treasure2.StartTreasureGuard(true)
		treasure2.SetContentString(guardID2, "value2")
		_ = treasure2.Save(guardID2)
		treasure2.ReleaseTreasureGuard(guardID2)

		treasure3 := swampInterface.CreateTreasure("key3")
		guardID3 := treasure3.StartTreasureGuard(true)
		treasure3.SetContentString(guardID3, "value3")
		_ = treasure3.Save(guardID3)
		treasure3.ReleaseTreasureGuard(guardID3)

		// Test: Get multiple existing keys
		keys := []string{"key1", "key2", "key3"}
		treasures := swampInterface.GetTreasuresByKeys(keys)

		assert.Equal(t, 3, len(treasures), "Should return 3 treasures")

		// Verify all treasures are present (order doesn't matter)
		foundKeys := make(map[string]bool)
		for _, tr := range treasures {
			foundKeys[tr.GetKey()] = true
		}
		assert.True(t, foundKeys["key1"], "Should contain key1")
		assert.True(t, foundKeys["key2"], "Should contain key2")
		assert.True(t, foundKeys["key3"], "Should contain key3")

		swampInterface.CeaseVigil()
		swampInterface.Destroy()
	})

	t.Run("should handle missing keys gracefully", func(t *testing.T) {
		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("get-by-keys").Swamp("test2")
		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}
		closeCallbackFunc := func(n name.Name) {}
		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}
		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)

		swampInterface.BeginVigil()

		// Create only 2 treasures
		treasure1 := swampInterface.CreateTreasure("existing1")
		guardID1 := treasure1.StartTreasureGuard(true)
		treasure1.SetContentString(guardID1, "value1")
		_ = treasure1.Save(guardID1)
		treasure1.ReleaseTreasureGuard(guardID1)

		treasure2 := swampInterface.CreateTreasure("existing2")
		guardID2 := treasure2.StartTreasureGuard(true)
		treasure2.SetContentString(guardID2, "value2")
		_ = treasure2.Save(guardID2)
		treasure2.ReleaseTreasureGuard(guardID2)

		// Request some existing and some non-existing keys
		keys := []string{"existing1", "nonexistent1", "existing2", "nonexistent2"}
		treasures := swampInterface.GetTreasuresByKeys(keys)

		assert.Equal(t, 2, len(treasures), "Should return only 2 existing treasures")

		foundKeys := make(map[string]bool)
		for _, tr := range treasures {
			foundKeys[tr.GetKey()] = true
		}
		assert.True(t, foundKeys["existing1"], "Should contain existing1")
		assert.True(t, foundKeys["existing2"], "Should contain existing2")

		swampInterface.CeaseVigil()
		swampInterface.Destroy()
	})

	t.Run("should return empty slice for empty keys", func(t *testing.T) {
		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("get-by-keys").Swamp("test3")
		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}
		closeCallbackFunc := func(n name.Name) {}
		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}
		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)

		swampInterface.BeginVigil()

		// Request with empty keys array
		keys := []string{}
		treasures := swampInterface.GetTreasuresByKeys(keys)

		assert.Equal(t, 0, len(treasures), "Should return empty slice for empty keys")

		swampInterface.CeaseVigil()
		swampInterface.Destroy()
	})

	t.Run("should return empty slice when no keys exist", func(t *testing.T) {
		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("get-by-keys").Swamp("test4")
		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}
		closeCallbackFunc := func(n name.Name) {}
		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}
		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)

		swampInterface.BeginVigil()

		// Request non-existing keys
		keys := []string{"nonexistent1", "nonexistent2", "nonexistent3"}
		treasures := swampInterface.GetTreasuresByKeys(keys)

		assert.Equal(t, 0, len(treasures), "Should return empty slice when no keys exist")

		swampInterface.CeaseVigil()
		swampInterface.Destroy()
	})

	t.Run("should work with large number of keys", func(t *testing.T) {
		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("get-by-keys").Swamp("test5")
		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}
		closeCallbackFunc := func(n name.Name) {}
		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}
		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)

		swampInterface.BeginVigil()

		// Create 100 treasures
		numTreasures := 100
		keys := make([]string, numTreasures)
		for i := 0; i < numTreasures; i++ {
			key := fmt.Sprintf("key_%d", i)
			keys[i] = key
			treasure := swampInterface.CreateTreasure(key)
			guardID := treasure.StartTreasureGuard(true)
			treasure.SetContentInt32(guardID, int32(i))
			_ = treasure.Save(guardID)
			treasure.ReleaseTreasureGuard(guardID)
		}

		// Retrieve all treasures
		treasures := swampInterface.GetTreasuresByKeys(keys)

		assert.Equal(t, numTreasures, len(treasures), "Should return all 100 treasures")

		swampInterface.CeaseVigil()
		swampInterface.Destroy()
	})
}

func TestSwamp_CloneAndDeleteTreasuresByKeys(t *testing.T) {

	fsInterface := filesystem.New()
	settingsInterface := settings.New(testMaxDepth, testMaxFolderPerLevel)
	fss := &settings.FileSystemSettings{
		WriteIntervalSec: 1,
		MaxFileSizeByte:  8192,
	}
	settingsInterface.RegisterPattern(name.New().Sanctuary(sanctuaryForQuickTest).Realm("*").Swamp("*"), false, 1, fss)
	closeAfterIdle := 10 * time.Second
	writeInterval := 1 * time.Second
	maxFileSize := int64(8192)

	t.Run("should clone and delete existing treasures by keys", func(t *testing.T) {

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("clone-delete").Swamp("basic-test")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}
		closeCallbackFunc := func(n name.Name) {
			t.Log("swamp closed" + n.Get())
		}
		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)

		swampInterface.BeginVigil()

		// Create 10 treasures
		for i := 0; i < 10; i++ {
			treasureInterface := swampInterface.CreateTreasure(fmt.Sprintf("treasure-%d", i))
			assert.NotNil(t, treasureInterface)
			guardID := treasureInterface.StartTreasureGuard(true)
			treasureInterface.SetContentString(guardID, fmt.Sprintf("value-%d", i))
			_ = treasureInterface.Save(guardID)
			treasureInterface.ReleaseTreasureGuard(guardID)
		}

		// Verify all treasures exist
		assert.Equal(t, 10, swampInterface.CountTreasures(), "Should have 10 treasures initially")

		// Clone and delete specific keys
		keysToShift := []string{"treasure-1", "treasure-3", "treasure-5", "treasure-7"}
		shiftedTreasures, err := swampInterface.CloneAndDeleteTreasuresByKeys(keysToShift)

		assert.NoError(t, err)
		assert.Equal(t, 4, len(shiftedTreasures), "Should return 4 shifted treasures")

		// Verify the shifted treasures have correct values
		for i, treasure := range shiftedTreasures {
			assert.NotNil(t, treasure)
			t.Logf("Shifted treasure %d: key=%s", i, treasure.GetKey())
		}

		// Verify treasures were deleted from swamp
		assert.Equal(t, 6, swampInterface.CountTreasures(), "Should have 6 treasures remaining")

		// Verify specific treasures were deleted
		_, err = swampInterface.GetTreasure("treasure-1")
		assert.Error(t, err, "treasure-1 should be deleted")

		_, err = swampInterface.GetTreasure("treasure-3")
		assert.Error(t, err, "treasure-3 should be deleted")

		// Verify other treasures still exist
		treasure0, err := swampInterface.GetTreasure("treasure-0")
		assert.NoError(t, err)
		assert.NotNil(t, treasure0)

		treasure2, err := swampInterface.GetTreasure("treasure-2")
		assert.NoError(t, err)
		assert.NotNil(t, treasure2)

		swampInterface.CeaseVigil()
		swampInterface.Destroy()
	})

	t.Run("should handle non-existent keys gracefully", func(t *testing.T) {

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("clone-delete").Swamp("missing-keys")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}
		closeCallbackFunc := func(n name.Name) {}
		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)

		swampInterface.BeginVigil()

		// Create only 3 treasures
		for i := 0; i < 3; i++ {
			treasureInterface := swampInterface.CreateTreasure(fmt.Sprintf("treasure-%d", i))
			guardID := treasureInterface.StartTreasureGuard(true)
			_ = treasureInterface.Save(guardID)
			treasureInterface.ReleaseTreasureGuard(guardID)
		}

		// Try to shift keys that partially exist
		keysToShift := []string{"treasure-0", "treasure-99", "treasure-1", "treasure-88", "treasure-2"}
		shiftedTreasures, err := swampInterface.CloneAndDeleteTreasuresByKeys(keysToShift)

		assert.NoError(t, err)
		assert.Equal(t, 3, len(shiftedTreasures), "Should only return 3 existing treasures")

		// Verify all original treasures were deleted
		assert.Equal(t, 0, swampInterface.CountTreasures(), "All treasures should be deleted")

		swampInterface.CeaseVigil()
		swampInterface.Destroy()
	})

	t.Run("should return empty slice for empty keys", func(t *testing.T) {

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("clone-delete").Swamp("empty-keys")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}
		closeCallbackFunc := func(n name.Name) {}
		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)

		swampInterface.BeginVigil()

		// Call with empty keys
		shiftedTreasures, err := swampInterface.CloneAndDeleteTreasuresByKeys([]string{})

		assert.NoError(t, err)
		assert.NotNil(t, shiftedTreasures)
		assert.Equal(t, 0, len(shiftedTreasures), "Should return empty slice")

		swampInterface.CeaseVigil()
		swampInterface.Destroy()
	})

	t.Run("should properly clone treasure data before deletion", func(t *testing.T) {

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("clone-delete").Swamp("data-integrity")

		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}
		closeCallbackFunc := func(n name.Name) {}
		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)

		swampInterface.BeginVigil()

		// Create a treasure with specific data
		treasureInterface := swampInterface.CreateTreasure("data-treasure")
		guardID := treasureInterface.StartTreasureGuard(true)
		treasureInterface.SetContentString(guardID, "important-data-12345")
		treasureInterface.SetCreatedBy(guardID, "test-user")
		treasureInterface.SetModifiedBy(guardID, "test-user")
		_ = treasureInterface.Save(guardID)
		treasureInterface.ReleaseTreasureGuard(guardID)

		// Clone and delete the treasure
		shiftedTreasures, err := swampInterface.CloneAndDeleteTreasuresByKeys([]string{"data-treasure"})

		assert.NoError(t, err)
		assert.Equal(t, 1, len(shiftedTreasures), "Should return 1 treasure")

		// Verify the cloned data is correct
		clonedTreasure := shiftedTreasures[0]
		assert.Equal(t, "data-treasure", clonedTreasure.GetKey())
		contentStr, contentErr := clonedTreasure.GetContentString()
		assert.NoError(t, contentErr)
		assert.Equal(t, "important-data-12345", contentStr)
		assert.Equal(t, "test-user", clonedTreasure.GetCreatedBy())
		assert.Equal(t, "test-user", clonedTreasure.GetModifiedBy())

		// Verify the original treasure is deleted
		_, errGet := swampInterface.GetTreasure("data-treasure")
		assert.Error(t, errGet, "Original treasure should be deleted")

		swampInterface.CeaseVigil()
		swampInterface.Destroy()
	})
}

// --- Auto-Destroy on Empty Swamp Tests ---
// These tests verify that swamps automatically destroy themselves when all treasures
// are removed, ensuring no empty swamps remain in memory or on disk.

func TestSwamp_AutoDestroy_DeleteTreasure(t *testing.T) {

	fsInterface := filesystem.New()
	settingsInterface := settings.New(testMaxDepth, testMaxFolderPerLevel)
	fss := &settings.FileSystemSettings{
		WriteIntervalSec: 1,
		MaxFileSizeByte:  8192,
	}
	settingsInterface.RegisterPattern(name.New().Sanctuary(sanctuaryForQuickTest).Realm("*").Swamp("*"), false, 1, fss)
	closeAfterIdle := 10 * time.Second
	writeInterval := 1 * time.Second
	maxFileSize := int64(8192)

	t.Run("should auto-destroy when last treasure is deleted via DeleteTreasure", func(t *testing.T) {

		destroyed := int32(0)

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("auto-destroy").Swamp("delete-treasure")
		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}
		closeCallbackFunc := func(n name.Name) {
			atomic.StoreInt32(&destroyed, 1)
		}
		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)

		swampInterface.BeginVigil()

		// Create 3 treasures
		for i := 0; i < 3; i++ {
			tr := swampInterface.CreateTreasure(fmt.Sprintf("t-%d", i))
			guardID := tr.StartTreasureGuard(true)
			tr.SetContentString(guardID, fmt.Sprintf("value-%d", i))
			_ = tr.Save(guardID)
			tr.ReleaseTreasureGuard(guardID)
		}
		assert.Equal(t, 3, swampInterface.CountTreasures())

		// Delete first two — swamp should still be alive
		_ = swampInterface.DeleteTreasure("t-0", false)
		assert.Equal(t, 2, swampInterface.CountTreasures())
		assert.False(t, swampInterface.IsClosing(), "swamp should still be alive with 2 treasures")

		_ = swampInterface.DeleteTreasure("t-1", false)
		assert.Equal(t, 1, swampInterface.CountTreasures())
		assert.False(t, swampInterface.IsClosing(), "swamp should still be alive with 1 treasure")

		// Delete last treasure — swamp should auto-destroy
		_ = swampInterface.DeleteTreasure("t-2", false)
		// the caller releases its vigil, then destroys the emptied swamp (the
		// swamp never releases the caller's vigil; the gateway does the same)
		swampInterface.CeaseVigil()
		swampInterface.DestroyIfEmpty()
		assert.True(t, swampInterface.IsClosing(), "swamp should auto-destroy when last treasure is deleted")

		// Wait for close callback
		time.Sleep(100 * time.Millisecond)
		assert.Equal(t, int32(1), atomic.LoadInt32(&destroyed), "close callback should have been called")
	})
}

func TestSwamp_AutoDestroy_CloneAndDeleteExpiredTreasures(t *testing.T) {

	fsInterface := filesystem.New()
	settingsInterface := settings.New(testMaxDepth, testMaxFolderPerLevel)
	fss := &settings.FileSystemSettings{
		WriteIntervalSec: 1,
		MaxFileSizeByte:  8192,
	}
	settingsInterface.RegisterPattern(name.New().Sanctuary(sanctuaryForQuickTest).Realm("*").Swamp("*"), false, 1, fss)
	closeAfterIdle := 10 * time.Second
	writeInterval := 1 * time.Second
	maxFileSize := int64(8192)

	t.Run("should auto-destroy when all expired treasures are removed", func(t *testing.T) {

		destroyed := int32(0)

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("auto-destroy").Swamp("expired-all")
		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}
		closeCallbackFunc := func(n name.Name) {
			atomic.StoreInt32(&destroyed, 1)
		}
		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)

		swampInterface.BeginVigil()

		// Create 3 treasures, all already expired
		for i := 0; i < 3; i++ {
			tr := swampInterface.CreateTreasure(fmt.Sprintf("expired-%d", i))
			guardID := tr.StartTreasureGuard(true)
			tr.SetContentString(guardID, fmt.Sprintf("data-%d", i))
			tr.SetExpirationTime(guardID, time.Now().Add(-time.Second*time.Duration(i+1)))
			_ = tr.Save(guardID)
			tr.ReleaseTreasureGuard(guardID)
		}
		assert.Equal(t, 3, swampInterface.CountTreasures())
		assert.False(t, swampInterface.IsClosing(), "swamp should be alive with 3 treasures")

		// Delete all expired treasures at once
		shifted, err := swampInterface.CloneAndDeleteExpiredTreasures(100)
		assert.NoError(t, err)
		assert.Equal(t, 3, len(shifted), "all 3 expired treasures should be shifted")
		// the caller releases its vigil, then destroys the emptied swamp (the
		// swamp never releases the caller's vigil; the gateway does the same)
		swampInterface.CeaseVigil()
		swampInterface.DestroyIfEmpty()

		// Swamp should auto-destroy
		assert.True(t, swampInterface.IsClosing(), "swamp should auto-destroy when all expired treasures are removed")

		time.Sleep(100 * time.Millisecond)
		assert.Equal(t, int32(1), atomic.LoadInt32(&destroyed), "close callback should have been called")
	})

	t.Run("should NOT auto-destroy when some treasures remain after expired removal", func(t *testing.T) {

		destroyed := int32(0)

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("auto-destroy").Swamp("expired-partial")
		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}
		closeCallbackFunc := func(n name.Name) {
			atomic.StoreInt32(&destroyed, 1)
		}
		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)

		swampInterface.BeginVigil()

		// Create 2 expired treasures
		for i := 0; i < 2; i++ {
			tr := swampInterface.CreateTreasure(fmt.Sprintf("expired-%d", i))
			guardID := tr.StartTreasureGuard(true)
			tr.SetContentString(guardID, fmt.Sprintf("expired-data-%d", i))
			tr.SetExpirationTime(guardID, time.Now().Add(-time.Second*time.Duration(i+1)))
			_ = tr.Save(guardID)
			tr.ReleaseTreasureGuard(guardID)
		}

		// Create 1 non-expired treasure
		alive := swampInterface.CreateTreasure("alive")
		guardID := alive.StartTreasureGuard(true)
		alive.SetContentString(guardID, "still-here")
		alive.SetExpirationTime(guardID, time.Now().Add(time.Hour))
		_ = alive.Save(guardID)
		alive.ReleaseTreasureGuard(guardID)

		assert.Equal(t, 3, swampInterface.CountTreasures())

		// Delete only expired treasures
		shifted, err := swampInterface.CloneAndDeleteExpiredTreasures(100)
		assert.NoError(t, err)
		assert.Equal(t, 2, len(shifted), "2 expired treasures should be shifted")

		// Swamp should NOT auto-destroy — 1 treasure remains
		assert.Equal(t, 1, swampInterface.CountTreasures())
		assert.False(t, swampInterface.IsClosing(), "swamp should stay alive when non-expired treasures remain")
		assert.Equal(t, int32(0), atomic.LoadInt32(&destroyed), "close callback should NOT have been called")

		swampInterface.CeaseVigil()
		swampInterface.Destroy()
	})
}

func TestSwamp_AutoDestroy_CloneAndDeleteTreasuresByKeys(t *testing.T) {

	fsInterface := filesystem.New()
	settingsInterface := settings.New(testMaxDepth, testMaxFolderPerLevel)
	fss := &settings.FileSystemSettings{
		WriteIntervalSec: 1,
		MaxFileSizeByte:  8192,
	}
	settingsInterface.RegisterPattern(name.New().Sanctuary(sanctuaryForQuickTest).Realm("*").Swamp("*"), false, 1, fss)
	closeAfterIdle := 10 * time.Second
	writeInterval := 1 * time.Second
	maxFileSize := int64(8192)

	t.Run("should auto-destroy when all treasures are deleted by keys", func(t *testing.T) {

		destroyed := int32(0)

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("auto-destroy").Swamp("by-keys-all")
		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}
		closeCallbackFunc := func(n name.Name) {
			atomic.StoreInt32(&destroyed, 1)
		}
		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)

		swampInterface.BeginVigil()

		// Create 4 treasures
		keys := []string{"a", "b", "c", "d"}
		for _, key := range keys {
			tr := swampInterface.CreateTreasure(key)
			guardID := tr.StartTreasureGuard(true)
			tr.SetContentString(guardID, "val-"+key)
			_ = tr.Save(guardID)
			tr.ReleaseTreasureGuard(guardID)
		}
		assert.Equal(t, 4, swampInterface.CountTreasures())

		// Delete all by keys
		shifted, err := swampInterface.CloneAndDeleteTreasuresByKeys(keys)
		assert.NoError(t, err)
		assert.Equal(t, 4, len(shifted))

		// the caller releases its vigil, then destroys the emptied swamp (the
		// swamp never releases the caller's vigil; the gateway does the same)
		swampInterface.CeaseVigil()
		swampInterface.DestroyIfEmpty()

		// Swamp should auto-destroy
		assert.True(t, swampInterface.IsClosing(), "swamp should auto-destroy when all treasures are deleted by keys")

		time.Sleep(100 * time.Millisecond)
		assert.Equal(t, int32(1), atomic.LoadInt32(&destroyed), "close callback should have been called")
	})

	t.Run("should NOT auto-destroy when some treasures remain after key deletion", func(t *testing.T) {

		destroyed := int32(0)

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("auto-destroy").Swamp("by-keys-partial")
		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)
		chroniclerInterface := chronicler.New(hashPath, maxFileSize, testMaxDepth, fsInterface, metadata.New(hashPath))
		chroniclerInterface.CreateDirectoryIfNotExists()

		swampEventCallbackFunc := func(e *Event) {}
		closeCallbackFunc := func(n name.Name) {
			atomic.StoreInt32(&destroyed, 1)
		}
		swampInfoCallbackFunc := func(i *Info) {}

		fssSwamp := &FilesystemSettings{
			ChroniclerInterface: chroniclerInterface,
			WriteInterval:       writeInterval,
		}

		metadataInterface := metadata.New(hashPath)
		swampInterface := New(swampName, closeAfterIdle, fssSwamp, swampEventCallbackFunc, swampInfoCallbackFunc, closeCallbackFunc, metadataInterface)

		swampInterface.BeginVigil()

		// Create 4 treasures
		for _, key := range []string{"a", "b", "c", "d"} {
			tr := swampInterface.CreateTreasure(key)
			guardID := tr.StartTreasureGuard(true)
			tr.SetContentString(guardID, "val-"+key)
			_ = tr.Save(guardID)
			tr.ReleaseTreasureGuard(guardID)
		}
		assert.Equal(t, 4, swampInterface.CountTreasures())

		// Delete only 2 of 4
		shifted, err := swampInterface.CloneAndDeleteTreasuresByKeys([]string{"a", "c"})
		assert.NoError(t, err)
		assert.Equal(t, 2, len(shifted))

		// Swamp should NOT auto-destroy — 2 treasures remain
		assert.Equal(t, 2, swampInterface.CountTreasures())
		assert.False(t, swampInterface.IsClosing(), "swamp should stay alive when treasures remain")
		assert.Equal(t, int32(0), atomic.LoadInt32(&destroyed), "close callback should NOT have been called")

		swampInterface.CeaseVigil()
		swampInterface.Destroy()
	})
}

// TestShiftExpiredThenSaveSameKey_Persistence verifies that when a key is removed via
// CloneAndDeleteExpiredTreasures and then re-saved with the same key, the data persists
// after swamp close and reload from disk.
//
// Bug reproduction: the delete-marked treasure was left in treasuresWaitingForWriter,
// and beacon.Add() silently dropped the new treasure (same key already existed),
// so only OpDelete was flushed — causing data loss on reopen.
func TestShiftExpiredThenSaveSameKey_Persistence(t *testing.T) {

	settingsInterface := settings.New(testMaxDepth, testMaxFolderPerLevel)
	settingsInterface.RegisterPattern(name.New().Sanctuary(sanctuaryForQuickTest).Realm("*").Swamp("*"), false, 1, &settings.FileSystemSettings{
		WriteIntervalSec: 0,
		MaxFileSizeByte:  8192,
	})
	closeAfterIdle := 30 * time.Second

	t.Run("should persist re-saved key after ShiftExpired removes it", func(t *testing.T) {

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("shift-resave").Swamp("same-key")
		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)

		chron := chronicler.NewV2(hashPath, testMaxDepth)
		chron.CreateDirectoryIfNotExists()

		sw := New(swampName, closeAfterIdle, &FilesystemSettings{ChroniclerInterface: chron, WriteInterval: 0},
			func(e *Event) {}, func(i *Info) {}, func(n name.Name) {}, metadata.New(hashPath))
		sw.BeginVigil()

		// Keep-alive treasure so the swamp doesn't auto-destroy after shift
		ka := sw.CreateTreasure("keepalive")
		gka := ka.StartTreasureGuard(true)
		ka.SetContentString(gka, "alive")
		ka.SetExpirationTime(gka, time.Now().Add(24*time.Hour))
		_ = ka.Save(gka)
		ka.ReleaseTreasureGuard(gka)

		// Step 1: Save a treasure with an EXPIRED expiration time
		tr := sw.CreateTreasure("test-domain.hu")
		g := tr.StartTreasureGuard(true)
		tr.SetContentString(g, "template-001")
		tr.SetExpirationTime(g, time.Now().Add(-1*time.Minute))
		_ = tr.Save(g)
		tr.ReleaseTreasureGuard(g)

		// Step 2: ShiftExpired — removes the key from the swamp
		shifted, err := sw.CloneAndDeleteExpiredTreasures(10)
		assert.NoError(t, err)
		assert.Equal(t, 1, len(shifted))
		assert.Equal(t, "test-domain.hu", shifted[0].GetKey())

		// Step 3: Re-save the SAME key with a FUTURE expiration
		tr2 := sw.CreateTreasure("test-domain.hu")
		g2 := tr2.StartTreasureGuard(true)
		tr2.SetContentString(g2, "template-002-updated")
		tr2.SetExpirationTime(g2, time.Now().Add(24*time.Hour))
		_ = tr2.Save(g2)
		tr2.ReleaseTreasureGuard(g2)

		// Step 4: Verify in-memory read works
		readTr, err := sw.GetTreasure("test-domain.hu")
		assert.NoError(t, err)
		assert.NotNil(t, readTr, "immediate read should find the key")
		g3 := readTr.StartTreasureGuard(true)
		content := readTr.CloneContent(g3)
		readTr.ReleaseTreasureGuard(g3)
		assert.NotNil(t, content.String)
		assert.Equal(t, "template-002-updated", *content.String)

		// Step 5: Close the swamp — triggers final flush + chronicler close
		sw.CeaseVigil()
		sw.Close()

		// --- Phase 2: Reload from disk and verify data survived ---
		chron2 := chronicler.NewV2(hashPath, testMaxDepth)
		loadBeacon := beacon.New()
		chron2.Load(loadBeacon)

		assert.Equal(t, 2, loadBeacon.Count(), "after close+reopen keepalive + test-domain.hu should exist on disk")
		assert.True(t, loadBeacon.IsExists("test-domain.hu"), "test-domain.hu should exist after reload")

		if reloaded := loadBeacon.Get("test-domain.hu"); reloaded != nil {
			g4 := reloaded.StartTreasureGuard(true, guard.BodyAuthID)
			c := reloaded.CloneContent(g4)
			reloaded.ReleaseTreasureGuard(g4)
			assert.NotNil(t, c.String)
			assert.Equal(t, "template-002-updated", *c.String, "reloaded content should match")
		}

		chron2.Destroy()
	})

	t.Run("should persist re-saved key with WriteInterval", func(t *testing.T) {

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("shift-resave").Swamp("write-interval")
		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)

		chron := chronicler.NewV2(hashPath, testMaxDepth)
		chron.CreateDirectoryIfNotExists()

		sw := New(swampName, closeAfterIdle, &FilesystemSettings{ChroniclerInterface: chron, WriteInterval: 1 * time.Second},
			func(e *Event) {}, func(i *Info) {}, func(n name.Name) {}, metadata.New(hashPath))
		sw.BeginVigil()

		// Keep-alive treasure so the swamp doesn't auto-destroy after shift
		ka := sw.CreateTreasure("keepalive")
		gka := ka.StartTreasureGuard(true)
		ka.SetContentString(gka, "alive")
		ka.SetExpirationTime(gka, time.Now().Add(24*time.Hour))
		_ = ka.Save(gka)
		ka.ReleaseTreasureGuard(gka)

		tr := sw.CreateTreasure("hunyadirt.hu")
		g := tr.StartTreasureGuard(true)
		tr.SetContentString(g, "c286cd3e")
		tr.SetExpirationTime(g, time.Now().Add(-1*time.Minute))
		_ = tr.Save(g)
		tr.ReleaseTreasureGuard(g)

		// Wait for the WriteInterval to flush to disk
		time.Sleep(2 * time.Second)

		shifted, err := sw.CloneAndDeleteExpiredTreasures(10)
		assert.NoError(t, err)
		assert.Equal(t, 1, len(shifted))

		tr2 := sw.CreateTreasure("hunyadirt.hu")
		g2 := tr2.StartTreasureGuard(true)
		tr2.SetContentString(g2, "c286cd3e")
		tr2.SetExpirationTime(g2, time.Now().Add(7*24*time.Hour))
		_ = tr2.Save(g2)
		tr2.ReleaseTreasureGuard(g2)

		sw.CeaseVigil()
		sw.Close()

		chron2 := chronicler.NewV2(hashPath, testMaxDepth)
		loadBeacon := beacon.New()
		chron2.Load(loadBeacon)

		assert.Equal(t, 2, loadBeacon.Count(), "key should survive close+reopen with WriteInterval")
		assert.True(t, loadBeacon.IsExists("hunyadirt.hu"))

		chron2.Destroy()
	})

	t.Run("should handle multiple shift-and-resave cycles", func(t *testing.T) {

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("shift-resave").Swamp("multi-cycle")
		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)

		chron := chronicler.NewV2(hashPath, testMaxDepth)
		chron.CreateDirectoryIfNotExists()

		sw := New(swampName, closeAfterIdle, &FilesystemSettings{ChroniclerInterface: chron, WriteInterval: 0},
			func(e *Event) {}, func(i *Info) {}, func(n name.Name) {}, metadata.New(hashPath))
		sw.BeginVigil()

		// Keep-alive treasure so the swamp doesn't auto-destroy after shift
		ka := sw.CreateTreasure("keepalive")
		gka := ka.StartTreasureGuard(true)
		ka.SetContentString(gka, "alive")
		ka.SetExpirationTime(gka, time.Now().Add(24*time.Hour))
		_ = ka.Save(gka)
		ka.ReleaseTreasureGuard(gka)

		for cycle := 0; cycle < 3; cycle++ {
			tr := sw.CreateTreasure("recurring-key")
			g := tr.StartTreasureGuard(true)
			tr.SetContentString(g, fmt.Sprintf("value-cycle-%d-expired", cycle))
			tr.SetExpirationTime(g, time.Now().Add(-1*time.Minute))
			_ = tr.Save(g)
			tr.ReleaseTreasureGuard(g)

			shifted, err := sw.CloneAndDeleteExpiredTreasures(10)
			assert.NoError(t, err)
			assert.Equal(t, 1, len(shifted), "cycle %d: should shift 1 treasure", cycle)

			tr2 := sw.CreateTreasure("recurring-key")
			g2 := tr2.StartTreasureGuard(true)
			tr2.SetContentString(g2, fmt.Sprintf("value-cycle-%d-fresh", cycle))
			tr2.SetExpirationTime(g2, time.Now().Add(24*time.Hour))
			_ = tr2.Save(g2)
			tr2.ReleaseTreasureGuard(g2)

			if cycle < 2 {
				sw.CloneAndDeleteTreasuresByKeys([]string{"recurring-key"})
			}
		}

		readTr, err := sw.GetTreasure("recurring-key")
		assert.NoError(t, err)
		assert.NotNil(t, readTr)

		sw.CeaseVigil()
		sw.Close()

		chron2 := chronicler.NewV2(hashPath, testMaxDepth)
		loadBeacon := beacon.New()
		chron2.Load(loadBeacon)

		assert.Equal(t, 2, loadBeacon.Count(), "after 3 cycles, keepalive + recurring-key should survive")
		assert.True(t, loadBeacon.IsExists("recurring-key"))

		if reloaded := loadBeacon.Get("recurring-key"); reloaded != nil {
			g := reloaded.StartTreasureGuard(true, guard.BodyAuthID)
			c := reloaded.CloneContent(g)
			reloaded.ReleaseTreasureGuard(g)
			assert.NotNil(t, c.String)
			assert.Equal(t, "value-cycle-2-fresh", *c.String)
		}

		chron2.Destroy()
	})

	t.Run("normal saves unaffected by fix", func(t *testing.T) {

		swampName := name.New().Sanctuary(sanctuaryForQuickTest).Realm("shift-resave").Swamp("no-conflict")
		hashPath := swampName.GetFullHashPath(settingsInterface.GetHydraAbsDataFolderPath(), testAllServers, testMaxDepth, testMaxFolderPerLevel)

		chron := chronicler.NewV2(hashPath, testMaxDepth)
		chron.CreateDirectoryIfNotExists()

		sw := New(swampName, closeAfterIdle, &FilesystemSettings{ChroniclerInterface: chron, WriteInterval: 0},
			func(e *Event) {}, func(i *Info) {}, func(n name.Name) {}, metadata.New(hashPath))
		sw.BeginVigil()

		for i := 0; i < 5; i++ {
			tr := sw.CreateTreasure(fmt.Sprintf("normal-key-%d", i))
			g := tr.StartTreasureGuard(true)
			tr.SetContentString(g, fmt.Sprintf("normal-value-%d", i))
			tr.SetExpirationTime(g, time.Now().Add(1*time.Hour))
			_ = tr.Save(g)
			tr.ReleaseTreasureGuard(g)
		}

		sw.CeaseVigil()
		sw.Close()

		chron2 := chronicler.NewV2(hashPath, testMaxDepth)
		loadBeacon := beacon.New()
		chron2.Load(loadBeacon)

		assert.Equal(t, 5, loadBeacon.Count(), "all 5 normal keys should persist")
		for i := 0; i < 5; i++ {
			assert.True(t, loadBeacon.IsExists(fmt.Sprintf("normal-key-%d", i)))
		}

		chron2.Destroy()
	})
}
