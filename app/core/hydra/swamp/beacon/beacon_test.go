package beacon

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure/guard"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func MySaveFunction(_ treasure.Treasure, _ guard.ID) treasure.TreasureStatus {
	return treasure.StatusNew
}

func TestBeacon(t *testing.T) {

	t.Run("should base functions (Swamp, Delete, IsExists, Count, Get, SetInitialized, IsInitialized, Reset) works", func(t *testing.T) {

		testTreasureCounter := 100

		b := New()

		assert.Equal(t, false, b.IsInitialized(), "the beacon should not be initialized")

		b.SetInitialized(true)

		assert.Equal(t, true, b.IsInitialized(), "the beacon should be initialized")

		for i := 0; i < testTreasureCounter; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("key-%d", i))
			treasureInterface.SetContentString(guardID, fmt.Sprintf("content-%d", i))
			b.Add(treasureInterface)
			treasureInterface.ReleaseTreasureGuard(guardID)
		}

		assert.Equal(t, testTreasureCounter, b.Count(), "all treasures count should be equal to testTreasureCounter")

		assert.True(t, b.IsExists("key-10"), "key-10 should exists")

		b.Delete("key-10")

		assert.Equal(t, testTreasureCounter-1, b.Count(), "all treasures count should be equal to testTreasureCounter - 1")

		assert.False(t, b.IsExists("key-10"), "key-10 should not exists")

		receivedTreasureInterface := b.Get("key-20")
		contentString, err := receivedTreasureInterface.GetContentString()

		assert.Nil(t, err, "should not return error")
		assert.Equal(t, "content-20", contentString, "content should be equal to content-20")

		b.Reset()

		assert.Equal(t, 0, b.Count(), "all treasures count should be equal to 0")
		assert.False(t, b.IsExists("key-20"), "key-20 should not exists")

		b.Reset()

		assert.False(t, b.IsInitialized(), "the beacon should not be initialized")

	})

	t.Run("should get expired treasures", func(t *testing.T) {

		b := New()
		b.SetInitialized(true)
		b.SetIsOrdered(true)

		// create 10 non-expired treasures and add them to the beacon
		for i := 0; i < 10; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("key-%d", i))
			treasureInterface.SetContentString(guardID, fmt.Sprintf("content-%d", i))
			treasureInterface.SetExpirationTime(guardID, time.Now().Add(time.Hour))
			treasureInterface.ReleaseTreasureGuard(guardID)
			b.Add(treasureInterface)
		}

		err := b.SortByExpirationTimeAsc()
		assert.Nil(t, err, "should not return error")

		expiredTreasures := b.ShiftExpired(10)
		assert.Equal(t, 0, len(expiredTreasures), "expired treasures count should be equal to 0")

		for i := 10; i < 20; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("key-%d", i))
			treasureInterface.SetContentString(guardID, fmt.Sprintf("content-%d", i))
			treasureInterface.SetExpirationTime(guardID, time.Now().Add(-time.Hour).Add(time.Second*time.Duration(i)))
			treasureInterface.ReleaseTreasureGuard(guardID)
			b.Add(treasureInterface)
		}

		err = b.SortByExpirationTimeDesc()
		assert.Nil(t, err, "should not return error")

		expiredTreasures = b.ShiftExpired(5)
		assert.Equal(t, 5, len(expiredTreasures), "expired treasures count should be equal to 10")
		assert.Equal(t, 15, b.Count(), "all treasures count should be equal to 15")

		lastID := 20
		for _, treasureObj := range expiredTreasures {
			// get the number from the key
			keyFragments := strings.Split(treasureObj.GetKey(), "-")
			keyInteger, err := strconv.Atoi(keyFragments[1])
			if err != nil {
				t.Fatal(err)
			}
			assert.Less(t, keyInteger, lastID, fmt.Sprintf("expired treasures key (%d) should be less than lastID (%d)", keyInteger, lastID))
			lastID--
		}

		err = b.SortByExpirationTimeAsc()

		expiredTreasures = b.ShiftExpired(5)
		assert.Equal(t, 5, len(expiredTreasures), "expired treasures count should be equal to 10")
		assert.Equal(t, 10, b.Count(), "all treasures count should be equal to 10")

		lastID = 9
		for _, treasureObj := range expiredTreasures {
			// get the number from the key
			keyFragments := strings.Split(treasureObj.GetKey(), "-")
			keyInteger, err := strconv.Atoi(keyFragments[1])
			if err != nil {
				t.Fatal(err)
			}
			assert.Greater(t, keyInteger, lastID, fmt.Sprintf("expired treasures key (%d) should be greater than lastID (%d)", keyInteger, lastID))
			lastID++
		}

		// there should be no more expired treasures
		expiredTreasures = b.ShiftExpired(5)
		assert.Equal(t, 0, len(expiredTreasures), "expired treasures count should be equal to 0")
		assert.Equal(t, 10, b.Count(), "all treasures count should be equal to 10")

	})

	// SortByCreationTimeAsc() error
	// SortByCreationTimeDesc() error
	t.Run("should get treasures by creation time", func(t *testing.T) {

		b := New()
		b.SetInitialized(true)
		b.SetIsOrdered(true)

		// create 10 non-expired treasures and add them to the beacon
		for i := 0; i < 10; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("%d", i))
			treasureInterface.SetContentString(guardID, fmt.Sprintf("content-%d", i))
			treasureInterface.SetExpirationTime(guardID, time.Now().Add(time.Hour))
			treasureInterface.SetCreatedAt(guardID, time.Now())
			treasureInterface.ReleaseTreasureGuard(guardID)
			b.Add(treasureInterface)
			time.Sleep(time.Millisecond * 10)
		}

		err := b.SortByCreationTimeAsc()
		assert.Nil(t, err, "should not return error")

		treasures, err := b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID := 0
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID++
		}

		err = b.SortByCreationTimeDesc()
		assert.Nil(t, err, "should not return error")

		treasures, err = b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID = 9
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID--
		}

	})

	// SortByKeyAsc() error
	// SortByKeyDesc() error
	t.Run("should get treasures by key", func(t *testing.T) {

		b := New()
		b.SetInitialized(true)
		b.SetIsOrdered(true)

		// create 10 non-expired treasures and add them to the beacon
		for i := 0; i < 10; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("%d", i))
			treasureInterface.SetContentString(guardID, fmt.Sprintf("content-%d", i))
			treasureInterface.SetExpirationTime(guardID, time.Now().Add(time.Hour))
			treasureInterface.ReleaseTreasureGuard(guardID)
			b.Add(treasureInterface)
			time.Sleep(time.Millisecond * 10)
		}

		err := b.SortByKeyAsc()
		assert.Nil(t, err, "should not return error")

		treasures, err := b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID := 0
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID++
		}

		err = b.SortByKeyDesc()
		assert.Nil(t, err, "should not return error")

		treasures, err = b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID = 9
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID--
		}

	})

	// SortByUpdateTimeAsc() error
	// SortByUpdateTimeDesc() error
	t.Run("should get treasures by update time", func(t *testing.T) {

		b := New()
		b.SetInitialized(true)
		b.SetIsOrdered(true)

		// create 10 non-expired treasures and add them to the beacon
		for i := 0; i < 10; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("%d", i))
			treasureInterface.SetContentString(guardID, fmt.Sprintf("content-%d", i))
			treasureInterface.SetModifiedAt(guardID, time.Now())
			treasureInterface.ReleaseTreasureGuard(guardID)
			b.Add(treasureInterface)
			time.Sleep(time.Millisecond * 10)
		}

		err := b.SortByUpdateTimeAsc()
		assert.Nil(t, err, "should not return error")

		treasures, err := b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID := 0
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID++
		}

		err = b.SortByUpdateTimeDesc()
		assert.Nil(t, err, "should not return error")

		treasures, err = b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID = 9
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID--
		}

	})

	// SortByValueInt8ASC() error
	// SortByValueInt8DESC() error
	t.Run("should get treasures by value integer", func(t *testing.T) {

		b := New()
		b.SetInitialized(true)
		b.SetIsOrdered(true)

		// create 10 non-expired treasures and add them to the beacon
		for i := 0; i < 10; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("%d", i))
			treasureInterface.SetContentInt8(guardID, int8(i))
			treasureInterface.ReleaseTreasureGuard(guardID)
			b.Add(treasureInterface)
		}

		err := b.SortByValueInt8ASC()
		assert.Nil(t, err, "should not return error")

		treasures, err := b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID := 0
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID++
		}

		err = b.SortByValueInt8DESC()
		assert.Nil(t, err, "should not return error")

		treasures, err = b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID = 9
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID--
		}

	})

	// SortByValueInt16ASC() error
	// SortByValueInt16DESC() error
	t.Run("should get treasures by value integer", func(t *testing.T) {

		b := New()
		b.SetInitialized(true)
		b.SetIsOrdered(true)

		// create 10 non-expired treasures and add them to the beacon
		for i := 0; i < 10; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("%d", i))
			treasureInterface.SetContentInt16(guardID, int16(i))
			treasureInterface.ReleaseTreasureGuard(guardID)
			b.Add(treasureInterface)
		}

		err := b.SortByValueInt16ASC()
		assert.Nil(t, err, "should not return error")

		treasures, err := b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID := 0
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID++
		}

		err = b.SortByValueInt16DESC()
		assert.Nil(t, err, "should not return error")

		treasures, err = b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID = 9
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID--
		}

	})

	// SortByValueInt32ASC() error
	// SortByValueInt32DESC() error
	t.Run("should get treasures by value integer", func(t *testing.T) {

		b := New()
		b.SetInitialized(true)
		b.SetIsOrdered(true)

		// create 10 non-expired treasures and add them to the beacon
		for i := 0; i < 10; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("%d", i))
			treasureInterface.SetContentInt32(guardID, int32(i))
			treasureInterface.ReleaseTreasureGuard(guardID)
			b.Add(treasureInterface)
		}

		err := b.SortByValueInt32ASC()
		assert.Nil(t, err, "should not return error")

		treasures, err := b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID := 0
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID++
		}

		err = b.SortByValueInt32DESC()
		assert.Nil(t, err, "should not return error")

		treasures, err = b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID = 9
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID--
		}

	})

	// SortByValueInt64ASC() error
	// SortByValueInt64DESC() error
	t.Run("should get treasures by value integer", func(t *testing.T) {

		b := New()
		b.SetInitialized(true)
		b.SetIsOrdered(true)

		// create 10 non-expired treasures and add them to the beacon
		for i := 0; i < 10; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("%d", i))
			treasureInterface.SetContentInt64(guardID, int64(i))
			treasureInterface.ReleaseTreasureGuard(guardID)
			b.Add(treasureInterface)
		}

		err := b.SortByValueInt64ASC()
		assert.Nil(t, err, "should not return error")

		treasures, err := b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID := 0
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID++
		}

		err = b.SortByValueInt64DESC()
		assert.Nil(t, err, "should not return error")

		treasures, err = b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID = 9
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID--
		}

	})

	// SortByValueUint8ASC() error
	// SortByValueUint8DESC() error
	t.Run("should get treasures by value integer", func(t *testing.T) {

		b := New()
		b.SetInitialized(true)
		b.SetIsOrdered(true)

		// create 10 non-expired treasures and add them to the beacon
		for i := 0; i < 10; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("%d", i))
			treasureInterface.SetContentUint8(guardID, uint8(i))
			treasureInterface.ReleaseTreasureGuard(guardID)
			b.Add(treasureInterface)
		}

		err := b.SortByValueUint8ASC()
		assert.Nil(t, err, "should not return error")

		treasures, err := b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID := 0
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID++
		}

		err = b.SortByValueUint8DESC()
		assert.Nil(t, err, "should not return error")

		treasures, err = b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID = 9
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID--
		}

	})

	// SortByValueUint16ASC() error
	// SortByValueUint16DESC() error
	t.Run("should get treasures by value integer", func(t *testing.T) {

		b := New()
		b.SetInitialized(true)
		b.SetIsOrdered(true)

		// create 10 non-expired treasures and add them to the beacon
		for i := 0; i < 10; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("%d", i))
			treasureInterface.SetContentUint16(guardID, uint16(i))
			treasureInterface.ReleaseTreasureGuard(guardID)
			b.Add(treasureInterface)
		}

		err := b.SortByValueUint16ASC()
		assert.Nil(t, err, "should not return error")

		treasures, err := b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID := 0
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID++
		}

		err = b.SortByValueUint16DESC()
		assert.Nil(t, err, "should not return error")

		treasures, err = b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID = 9
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID--
		}

	})

	// SortByValueUint32ASC() error
	// SortByValueUint32DESC() error
	t.Run("should get treasures by value integer", func(t *testing.T) {

		b := New()
		b.SetInitialized(true)
		b.SetIsOrdered(true)

		// create 10 non-expired treasures and add them to the beacon
		for i := 0; i < 10; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("%d", i))
			treasureInterface.SetContentUint32(guardID, uint32(i))
			treasureInterface.ReleaseTreasureGuard(guardID)
			b.Add(treasureInterface)
		}

		err := b.SortByValueUint32ASC()
		assert.Nil(t, err, "should not return error")

		treasures, err := b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID := 0
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID++
		}

		err = b.SortByValueUint32DESC()
		assert.Nil(t, err, "should not return error")

		treasures, err = b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID = 9
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID--
		}

	})

	// SortByValueUint64ASC() error
	// SortByValueUint64DESC() error
	t.Run("should get treasures by value integer", func(t *testing.T) {

		b := New()
		b.SetInitialized(true)
		b.SetIsOrdered(true)

		// create 10 non-expired treasures and add them to the beacon
		for i := 0; i < 10; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("%d", i))
			treasureInterface.SetContentUint64(guardID, uint64(i))
			treasureInterface.ReleaseTreasureGuard(guardID)
			b.Add(treasureInterface)
		}

		err := b.SortByValueUint64ASC()
		assert.Nil(t, err, "should not return error")

		treasures, err := b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID := 0
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID++
		}

		err = b.SortByValueUint64DESC()
		assert.Nil(t, err, "should not return error")

		treasures, err = b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID = 9
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID--
		}

	})

	// SortByValueFloat64ASC() error
	// SortByValueFloat64DESC() error
	t.Run("should get treasures by value float", func(t *testing.T) {

		b := New()
		b.SetInitialized(true)
		b.SetIsOrdered(true)

		// create 10 non-expired treasures and add them to the beacon
		for i := 0; i < 10; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("%d", i))
			treasureInterface.SetContentFloat64(guardID, 1.12+float64(i))
			treasureInterface.ReleaseTreasureGuard(guardID)
			b.Add(treasureInterface)
		}

		err := b.SortByValueFloat64ASC()
		assert.Nil(t, err, "should not return error")

		treasures, err := b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID := 0
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID++
		}

		err = b.SortByValueFloat64DESC()
		assert.Nil(t, err, "should not return error")

		treasures, err = b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID = 9
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID--
		}

	})

	// SortByValueFloat32ASC() error
	// SortByValueFloat32DESC() error
	t.Run("should get treasures by value float", func(t *testing.T) {

		b := New()
		b.SetInitialized(true)
		b.SetIsOrdered(true)

		// create 10 non-expired treasures and add them to the beacon
		for i := 0; i < 10; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("%d", i))
			treasureInterface.SetContentFloat32(guardID, 1.12+float32(i))
			treasureInterface.ReleaseTreasureGuard(guardID)
			b.Add(treasureInterface)
		}

		err := b.SortByValueFloat32ASC()
		assert.Nil(t, err, "should not return error")

		treasures, err := b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID := 0
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID++
		}

		err = b.SortByValueFloat32DESC()
		assert.Nil(t, err, "should not return error")

		treasures, err = b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID = 9
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID--
		}

	})

	// SortByValueStringASC() error
	// SortByValueStringDESC() error
	t.Run("should get treasures by value string", func(t *testing.T) {

		b := New()
		b.SetInitialized(true)
		b.SetIsOrdered(true)

		// create 10 non-expired treasures and add them to the beacon
		for i := 0; i < 10; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("%d", i))
			treasureInterface.SetContentString(guardID, fmt.Sprintf("content-%d", i))
			treasureInterface.ReleaseTreasureGuard(guardID)
			b.Add(treasureInterface)
		}

		err := b.SortByValueStringASC()
		assert.Nil(t, err, "should not return error")

		treasures, err := b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID := 0
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID++
		}

		err = b.SortByValueStringDESC()
		assert.Nil(t, err, "should not return error")

		treasures, err = b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 10,
		})
		assert.Nil(t, err, "should not return error")

		lastID = 9
		for _, treasureObject := range treasures {
			keyInt, err := strconv.Atoi(treasureObject.GetKey())
			assert.Nil(t, err, "should not return error")
			assert.Equal(t, lastID, keyInt, fmt.Sprintf("key should be equal to %d", lastID))
			lastID--
		}

	})

	// PushManyFromMap
	// GetManyFromOrderPosition
	t.Run("should push many treasures to the beacon from map", func(t *testing.T) {

		b := New()
		b.SetInitialized(true)
		b.SetIsOrdered(true)

		treasures := make(map[string]treasure.Treasure)
		// create 10 non-expired treasures and add them to the map
		for i := 0; i < 10; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("%d", i))
			treasureInterface.SetContentString(guardID, fmt.Sprintf("content-%d", i))
			treasureInterface.ReleaseTreasureGuard(guardID)
			// add the treasure to the map
			treasures[treasureInterface.GetKey()] = treasureInterface
		}

		b.PushManyFromMap(treasures)

		assert.Equal(t, 10, b.Count(), "all treasures count should be equal to 10")

		receivedTreasures, err := b.GetManyFromOrderPosition(&OrderPosition{
			From:  0,
			Limit: 5,
		})
		assert.Nil(t, err, "should not return error")

		assert.Equal(t, 5, len(receivedTreasures), "received treasures count should be equal to 10")

	})

	// CloneUnorderedTreasures
	t.Run("should clone unordered treasures", func(t *testing.T) {

		b := New()
		b.SetInitialized(true)

		// create 10 non-expired treasures and add them to the beacon
		for i := 0; i < 10; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("%d", i))
			treasureInterface.SetContentString(guardID, fmt.Sprintf("content-%d", i))
			treasureInterface.ReleaseTreasureGuard(guardID)
			b.Add(treasureInterface)
		}

		// clone unordered treasures, then DO NOT reset the beacon
		clonedTreasures := b.CloneUnorderedTreasures(false)

		assert.Equal(t, 10, len(clonedTreasures), "cloned treasures count should be equal to 10")

		// clone unordered treasures, then reset the beacon
		clonedTreasures = b.CloneUnorderedTreasures(true)

		assert.Equal(t, 10, len(clonedTreasures), "cloned treasures count should be equal to 10")
		assert.Equal(t, 0, b.Count(), "all treasures count should be equal to 0")

		clonedTreasures = b.CloneUnorderedTreasures(true)

		assert.Equal(t, 0, len(clonedTreasures), "cloned treasures count should be equal to 0")

	})

	t.Run("should shift treasures from the unordered treasures", func(t *testing.T) {

		b := New()
		b.SetInitialized(true)
		b.SetIsOrdered(true)

		// create 10 non-expired treasures and add them to the beacon
		for i := 0; i < 10; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("key-%d", i))
			treasureInterface.SetContentString(guardID, fmt.Sprintf("content-%d", i))
			treasureInterface.ReleaseTreasureGuard(guardID)
			b.Add(treasureInterface)
		}

		shiftedTreasureObject := b.ShiftOne("key-5")

		assert.Equal(t, "key-5", shiftedTreasureObject.GetKey(), "key should be equal to key-5")

		shiftedTreasureObject = b.ShiftOne("key-5")

		assert.Nil(t, shiftedTreasureObject, "shifted treasure object should be nil")

		assert.Equal(t, 9, b.Count(), "all treasures count should be equal to 9")

	})

	t.Run("should AreExists return correct existence map for batch keys", func(t *testing.T) {

		b := New()
		b.SetInitialized(true)

		// add 10 treasures with keys "key-0" through "key-9"
		for i := 0; i < 10; i++ {
			treasureInterface := treasure.New(MySaveFunction)
			guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
			treasureInterface.BodySetKey(guardID, fmt.Sprintf("key-%d", i))
			treasureInterface.SetContentString(guardID, fmt.Sprintf("content-%d", i))
			b.Add(treasureInterface)
			treasureInterface.ReleaseTreasureGuard(guardID)
		}

		// check mixed existing and non-existing keys
		results := b.AreExists([]string{"key-0", "key-5", "key-999", "key-9", "nonexistent"})
		assert.Equal(t, 5, len(results), "results map should have 5 entries")
		assert.True(t, results["key-0"], "key-0 should exist")
		assert.True(t, results["key-5"], "key-5 should exist")
		assert.True(t, results["key-9"], "key-9 should exist")
		assert.False(t, results["key-999"], "key-999 should not exist")
		assert.False(t, results["nonexistent"], "nonexistent should not exist")

		// empty keys should return empty map
		emptyResults := b.AreExists([]string{})
		assert.Equal(t, 0, len(emptyResults), "empty keys should return empty map")

		// all keys exist
		allExist := b.AreExists([]string{"key-0", "key-1", "key-2"})
		assert.Equal(t, 3, len(allExist), "results should have 3 entries")
		for _, exists := range allExist {
			assert.True(t, exists, "all keys should exist")
		}

		// no keys exist
		noneExist := b.AreExists([]string{"missing-1", "missing-2", "missing-3"})
		assert.Equal(t, 3, len(noneExist), "results should have 3 entries")
		for _, exists := range noneExist {
			assert.False(t, exists, "no keys should exist")
		}

		// after deleting a key, it should return false
		b.Delete("key-5")
		afterDelete := b.AreExists([]string{"key-5", "key-0"})
		assert.False(t, afterDelete["key-5"], "key-5 should not exist after deletion")
		assert.True(t, afterDelete["key-0"], "key-0 should still exist")

	})

}

func TestBeacon_GetManyFromOrderPosition_TimeFiltering(t *testing.T) {

	// Create a beacon and enable ordering
	b := New()
	b.SetIsOrdered(true)

	// Create base time for testing
	baseTime := time.Now().UTC()

	// Create test treasures with different timestamps
	treasures := []struct {
		key        string
		createdAt  time.Time
		expiresAt  time.Time
		modifiedAt time.Time
	}{
		{"t1", baseTime.Add(-10 * time.Hour), baseTime.Add(10 * time.Hour), baseTime.Add(-5 * time.Hour)},
		{"t2", baseTime.Add(-8 * time.Hour), baseTime.Add(12 * time.Hour), baseTime.Add(-4 * time.Hour)},
		{"t3", baseTime.Add(-6 * time.Hour), baseTime.Add(14 * time.Hour), baseTime.Add(-3 * time.Hour)},
		{"t4", baseTime.Add(-4 * time.Hour), baseTime.Add(16 * time.Hour), baseTime.Add(-2 * time.Hour)},
		{"t5", baseTime.Add(-2 * time.Hour), baseTime.Add(18 * time.Hour), baseTime.Add(-1 * time.Hour)},
		{"t6", baseTime.Add(-1 * time.Hour), baseTime.Add(20 * time.Hour), baseTime},
	}

	// Add treasures to beacon
	for _, tr := range treasures {
		treasureInterface := treasure.New(MySaveFunction)
		guardID := treasureInterface.StartTreasureGuard(true, guard.BodyAuthID)
		treasureInterface.BodySetKey(guardID, tr.key)
		treasureInterface.SetCreatedAt(guardID, tr.createdAt)
		treasureInterface.SetExpirationTime(guardID, tr.expiresAt)
		treasureInterface.SetModifiedAt(guardID, tr.modifiedAt)
		b.Add(treasureInterface)
	}

	// Test cases for different time filter scenarios
	testCases := []struct {
		name         string
		sortOrder    SortOrder
		fromTime     *time.Time
		toTime       *time.Time
		from         int
		limit        int
		expectedKeys []string
		expectError  bool
	}{
		{
			name:         "No time filter - all treasures",
			sortOrder:    SortByCreatedAtAsc,
			fromTime:     nil,
			toTime:       nil,
			from:         0,
			limit:        0,
			expectedKeys: []string{"t1", "t2", "t3", "t4", "t5", "t6"},
		},
		{
			name:         "Filter by fromTime only (CreatedAt ASC)",
			sortOrder:    SortByCreatedAtAsc,
			fromTime:     &[]time.Time{baseTime.Add(-4 * time.Hour)}[0],
			toTime:       nil,
			from:         0,
			limit:        0,
			expectedKeys: []string{"t4", "t5", "t6"},
		},
		{
			name:         "Filter by toTime only (CreatedAt ASC)",
			sortOrder:    SortByCreatedAtAsc,
			fromTime:     nil,
			toTime:       &[]time.Time{baseTime.Add(-4 * time.Hour)}[0],
			from:         0,
			limit:        0,
			expectedKeys: []string{"t1", "t2", "t3"},
		},
		{
			name:         "Filter by both fromTime and toTime (CreatedAt ASC)",
			sortOrder:    SortByCreatedAtAsc,
			fromTime:     &[]time.Time{baseTime.Add(-6 * time.Hour)}[0],
			toTime:       &[]time.Time{baseTime.Add(-3 * time.Hour)}[0],
			from:         0,
			limit:        0,
			expectedKeys: []string{"t3", "t4"},
		},
		{
			name:         "Time filter with offset (From)",
			sortOrder:    SortByCreatedAtAsc,
			fromTime:     &[]time.Time{baseTime.Add(-6 * time.Hour)}[0],
			toTime:       &[]time.Time{baseTime.Add(-3 * time.Hour)}[0],
			from:         1,
			limit:        0,
			expectedKeys: []string{"t4"},
		},
		{
			name:         "Time filter with limit",
			sortOrder:    SortByCreatedAtAsc,
			fromTime:     &[]time.Time{baseTime.Add(-6 * time.Hour)}[0],
			toTime:       &[]time.Time{baseTime.Add(-3 * time.Hour)}[0],
			from:         0,
			limit:        2,
			expectedKeys: []string{"t3", "t4"},
		},
		{
			name:         "Time filter with both offset and limit",
			sortOrder:    SortByCreatedAtAsc,
			fromTime:     &[]time.Time{baseTime.Add(-10 * time.Hour)}[0],
			toTime:       &[]time.Time{baseTime.Add(-2 * time.Hour)}[0],
			from:         1,
			limit:        2,
			expectedKeys: []string{"t2", "t3"},
		},
		{
			name:         "Descending order with time filter",
			sortOrder:    SortByCreatedAtDesc,
			fromTime:     &[]time.Time{baseTime.Add(-7 * time.Hour)}[0],
			toTime:       &[]time.Time{baseTime.Add(-3 * time.Hour)}[0],
			from:         0,
			limit:        0,
			expectedKeys: []string{"t4", "t3"},
		},
		{
			name:         "ExpirationTime filter (ASC)",
			sortOrder:    SortByExpirationTimeAsc,
			fromTime:     &[]time.Time{baseTime.Add(11 * time.Hour)}[0],
			toTime:       &[]time.Time{baseTime.Add(17 * time.Hour)}[0],
			from:         0,
			limit:        0,
			expectedKeys: []string{"t2", "t3", "t4"},
		},
		{
			name:         "ModifiedAt filter (ASC)",
			sortOrder:    SortByModifiedAtAsc,
			fromTime:     &[]time.Time{baseTime.Add(-4 * time.Hour)}[0],
			toTime:       &[]time.Time{baseTime.Add(-1 * time.Hour)}[0],
			from:         0,
			limit:        0,
			expectedKeys: []string{"t2", "t3", "t4"},
		},
		{
			name:         "Empty result - fromTime after all treasures",
			sortOrder:    SortByCreatedAtAsc,
			fromTime:     &[]time.Time{baseTime.Add(1 * time.Hour)}[0],
			toTime:       nil,
			from:         0,
			limit:        0,
			expectedKeys: []string{},
		},
		{
			name:         "Empty result - toTime before all treasures",
			sortOrder:    SortByCreatedAtAsc,
			fromTime:     nil,
			toTime:       &[]time.Time{baseTime.Add(-15 * time.Hour)}[0],
			from:         0,
			limit:        0,
			expectedKeys: []string{},
		},
		{
			name:         "Empty result - from exceeds filtered range",
			sortOrder:    SortByCreatedAtAsc,
			fromTime:     &[]time.Time{baseTime.Add(-7 * time.Hour)}[0],
			toTime:       &[]time.Time{baseTime.Add(-3 * time.Hour)}[0],
			from:         10,
			limit:        0,
			expectedKeys: []string{},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Sort beacon according to test case
			var err error
			switch tc.sortOrder {
			case SortByCreatedAtAsc:
				err = b.SortByCreationTimeAsc()
			case SortByCreatedAtDesc:
				err = b.SortByCreationTimeDesc()
			case SortByExpirationTimeAsc:
				err = b.SortByExpirationTimeAsc()
			case SortByExpirationTimeDesc:
				err = b.SortByExpirationTimeDesc()
			case SortByModifiedAtAsc:
				err = b.SortByUpdateTimeAsc()
			case SortByModifiedAtDesc:
				err = b.SortByUpdateTimeDesc()
			}

			if err != nil {
				t.Fatalf("Failed to sort beacon: %v", err)
			}

			// Execute GetManyFromOrderPosition
			orderPos := &OrderPosition{
				From:     tc.from,
				Limit:    tc.limit,
				FromTime: tc.fromTime,
				ToTime:   tc.toTime,
			}

			result, err := b.GetManyFromOrderPosition(orderPos)

			// Check for expected error
			if tc.expectError {
				if err == nil {
					t.Errorf("Expected error but got none")
				}
				return
			}

			if err != nil {
				t.Fatalf("Unexpected error: %v", err)
			}

			// Verify result count
			if len(result) != len(tc.expectedKeys) {
				t.Errorf("Expected %d results, got %d", len(tc.expectedKeys), len(result))
			}

			// Verify result keys match expected order
			for i, expectedKey := range tc.expectedKeys {
				if i >= len(result) {
					t.Errorf("Missing treasure at index %d, expected key: %s", i, expectedKey)
					continue
				}
				if result[i].GetKey() != expectedKey {
					t.Errorf("At index %d: expected key %s, got %s", i, expectedKey, result[i].GetKey())
				}
			}
		})
	}
}

// ============================================================================
// SelectExpiredForPatch + ReindexExpiration
// ============================================================================

// makeExpirationBeaconWithEntries builds an ordered beacon and seeds it
// with `total` treasures. The first `expired` treasures get an
// already-elapsed ExpirationTime; the rest get a future ExpirationTime.
// Keys are key-0..key-(total-1) with the expired ones at the front so
// the oldest-first selection is deterministic.
func makeExpirationBeaconWithEntries(t *testing.T, total, expired int) Beacon {
	t.Helper()
	b := New()
	b.SetInitialized(true)
	b.SetIsOrdered(true)

	now := time.Now().UTC()
	for i := 0; i < total; i++ {
		tr := treasure.New(MySaveFunction)
		gID := tr.StartTreasureGuard(true, guard.BodyAuthID)
		tr.BodySetKey(gID, fmt.Sprintf("key-%05d", i))
		tr.SetContentString(gID, fmt.Sprintf("content-%d", i))
		var exp time.Time
		if i < expired {
			// stagger the expired ones so oldest-first ordering is
			// deterministic
			exp = now.Add(-time.Hour).Add(time.Duration(i) * time.Second)
		} else {
			exp = now.Add(time.Hour).Add(time.Duration(i) * time.Second)
		}
		tr.SetExpirationTime(gID, exp)
		tr.ReleaseTreasureGuard(gID)
		b.Add(tr)
	}
	if err := b.SortByExpirationTimeAsc(); err != nil {
		t.Fatalf("sort: %v", err)
	}
	return b
}

func TestSelectExpiredForPatch_OldestFirstUpToN(t *testing.T) {
	b := makeExpirationBeaconWithEntries(t, 10, 5)
	got := b.SelectExpiredForPatch(3)
	assert.Equal(t, 3, len(got))
	for i, tr := range got {
		assert.Equal(t, fmt.Sprintf("key-%05d", i), tr.GetKey(), "index %d", i)
	}
}

func TestSelectExpiredForPatch_AllExpired(t *testing.T) {
	b := makeExpirationBeaconWithEntries(t, 10, 5)
	got := b.SelectExpiredForPatch(100)
	assert.Equal(t, 5, len(got), "should return only the 5 actually-expired entries")
}

func TestSelectExpiredForPatch_KeepsKeysMap(t *testing.T) {
	b := makeExpirationBeaconWithEntries(t, 10, 5)
	got := b.SelectExpiredForPatch(5)
	require.Equal(t, 5, len(got))
	// All selected keys must still resolve via Get — that's the
	// difference between SelectExpiredForPatch and ShiftExpired.
	for _, tr := range got {
		assert.NotNil(t, b.Get(tr.GetKey()), "key %s must remain in keys map", tr.GetKey())
	}
	// Total count is unchanged (treasuresByKeys is intact).
	assert.Equal(t, 10, b.Count(), "Count() should be unchanged")
}

func TestSelectExpiredForPatch_SkipsZeroExpiration(t *testing.T) {
	b := New()
	b.SetInitialized(true)
	b.SetIsOrdered(true)

	// One expired, one with ExpirationTime == 0 (never expires).
	t1 := treasure.New(MySaveFunction)
	g1 := t1.StartTreasureGuard(true, guard.BodyAuthID)
	t1.BodySetKey(g1, "expired")
	t1.SetExpirationTime(g1, time.Now().UTC().Add(-time.Minute))
	t1.ReleaseTreasureGuard(g1)
	b.Add(t1)

	t2 := treasure.New(MySaveFunction)
	g2 := t2.StartTreasureGuard(true, guard.BodyAuthID)
	t2.BodySetKey(g2, "never-expires")
	// no ExpirationTime call → 0
	t2.ReleaseTreasureGuard(g2)
	b.Add(t2)

	require.NoError(t, b.SortByExpirationTimeAsc())

	got := b.SelectExpiredForPatch(10)
	require.Equal(t, 1, len(got))
	assert.Equal(t, "expired", got[0].GetKey())
}

func TestSelectExpiredForPatch_EmptyBeacon(t *testing.T) {
	b := New()
	b.SetInitialized(true)
	b.SetIsOrdered(true)
	got := b.SelectExpiredForPatch(10)
	assert.Empty(t, got)
}

func TestSelectExpiredForPatch_HowManyZero(t *testing.T) {
	b := makeExpirationBeaconWithEntries(t, 10, 5)
	got := b.SelectExpiredForPatch(0)
	assert.Empty(t, got, "howMany=0 must select nothing")
}

func TestSelectExpiredForPatch_ConcurrentDisjointSubsets(t *testing.T) {
	const (
		totalEntries  = 200
		totalExpired  = 200
		concurrency   = 5
		batchPerCall  = 20
		expectedTotal = 100 // 5 * 20
	)
	b := makeExpirationBeaconWithEntries(t, totalEntries, totalExpired)

	type result struct {
		keys []string
	}
	resCh := make(chan result, concurrency)

	for i := 0; i < concurrency; i++ {
		go func() {
			selected := b.SelectExpiredForPatch(batchPerCall)
			r := result{keys: make([]string, 0, len(selected))}
			for _, tr := range selected {
				r.keys = append(r.keys, tr.GetKey())
			}
			resCh <- r
		}()
	}

	seen := make(map[string]int)
	totalReturned := 0
	for i := 0; i < concurrency; i++ {
		r := <-resCh
		totalReturned += len(r.keys)
		for _, k := range r.keys {
			seen[k]++
		}
	}

	assert.Equal(t, expectedTotal, totalReturned, "total across all callers")
	for k, count := range seen {
		assert.Equal(t, 1, count, "key %s must be returned exactly once across all callers", k)
	}
}

func TestReindexExpiration_PutsBackInOrder(t *testing.T) {
	b := makeExpirationBeaconWithEntries(t, 10, 5)
	got := b.SelectExpiredForPatch(5)
	require.Equal(t, 5, len(got))

	// Slide each expired treasure's ExpirationTime forward, in shuffled
	// order, then reindex. The ascending order must reflect the new
	// values.
	now := time.Now().UTC()
	for i, tr := range got {
		gID := tr.StartTreasureGuard(true)
		// give them new TTLs increasing in the OPPOSITE order from
		// selection, so reindexing has to actually re-sort.
		tr.SetExpirationTime(gID, now.Add(time.Duration(100-i)*time.Hour))
		tr.ReleaseTreasureGuard(gID)
	}

	b.ReindexExpiration(got)

	// Walk the ordered slice via Iterate(IterationTypeOrdered) and
	// check that ExpirationTime is monotonically non-decreasing.
	var prev int64 = 0
	count := 0
	b.Iterate(func(tr treasure.Treasure) bool {
		exp := tr.GetExpirationTime()
		if exp != 0 {
			assert.GreaterOrEqual(t, exp, prev,
				"order broken at key=%s exp=%d prev=%d", tr.GetKey(), exp, prev)
			prev = exp
		}
		count++
		return true
	}, IterationTypeOrdered)
	assert.Equal(t, 10, count, "all 10 entries must be in the ordered slice")
}

func TestReindexExpiration_Idempotent(t *testing.T) {
	// Calling ReindexExpiration with treasures already present in the
	// ordered slice must not double-insert.
	b := makeExpirationBeaconWithEntries(t, 10, 5)
	got := b.SelectExpiredForPatch(5)
	b.ReindexExpiration(got)

	// Second call with the same set must be a no-op modulo a re-sort.
	b.ReindexExpiration(got)

	count := 0
	seen := make(map[string]int)
	b.Iterate(func(tr treasure.Treasure) bool {
		seen[tr.GetKey()]++
		count++
		return true
	}, IterationTypeOrdered)
	assert.Equal(t, 10, count)
	for k, n := range seen {
		assert.Equal(t, 1, n, "key %s appears %d times", k, n)
	}
}

func TestReindexExpiration_SkipsZeroExpiration(t *testing.T) {
	b := makeExpirationBeaconWithEntries(t, 10, 5)
	got := b.SelectExpiredForPatch(5)
	require.Equal(t, 5, len(got))

	// Clear ExpirationTime on the first selected entry. ReindexExpiration
	// must skip it (entries with ExpirationTime == 0 do not belong in
	// the expiration index).
	tr := got[0]
	clearedKey := tr.GetKey()
	gID := tr.StartTreasureGuard(true)
	tr.SetExpirationTime(gID, time.Time{})
	tr.ReleaseTreasureGuard(gID)

	b.ReindexExpiration(got)

	// The cleared entry must not be in the ordered slice.
	found := false
	b.Iterate(func(tr treasure.Treasure) bool {
		if tr.GetKey() == clearedKey {
			found = true
			return false
		}
		return true
	}, IterationTypeOrdered)
	assert.False(t, found, "treasure with ExpirationTime=0 must not be re-indexed")
}

func TestReindexExpiration_EmptyInput(t *testing.T) {
	b := makeExpirationBeaconWithEntries(t, 5, 0)
	// must not panic and not change the order
	b.ReindexExpiration(nil)
	assert.Equal(t, 5, b.Count())
}

// expirationReadCounter counts the reads of its expiration time.
type expirationReadCounter struct {
	treasure.Treasure
	reads *int
}

func (c expirationReadCounter) GetExpirationTime() int64 {
	*c.reads++
	return c.Treasure.GetExpirationTime()
}

// TestReindexExpiration_ReadsEachTimeOnce (6.33): ReindexExpiration re-sorted
// the whole slice with sort.Slice and a comparator reading the live
// treasures, two reads (two treasure locks) per comparison, while a writer
// may change an expiration time in place under only its treasure guard. It
// now sorts a snapshot of the times: one read per entry (plus the zero check
// of each reindexed treasure), and the time readers still see the ascending
// expiration order.
func TestReindexExpiration_ReadsEachTimeOnce(t *testing.T) {
	const n, k = 200, 20
	reads := 0
	b := New()
	b.SetInitialized(true)
	b.SetIsOrdered(true)
	now := time.Now().UTC()
	all := make([]treasure.Treasure, 0, n)
	for i := 0; i < n; i++ {
		tr := treasure.New(MySaveFunction)
		gID := tr.StartTreasureGuard(true, guard.BodyAuthID)
		tr.BodySetKey(gID, fmt.Sprintf("key-%05d", i))
		tr.SetExpirationTime(gID, now.Add(time.Duration((i*37)%n)*time.Second))
		tr.ReleaseTreasureGuard(gID)
		c := expirationReadCounter{Treasure: tr, reads: &reads}
		all = append(all, c)
		b.Add(c)
	}
	require.NoError(t, b.SortByExpirationTimeAsc())

	// move k of them to new times, then reindex them
	moved := all[:k]
	for i, tr := range moved {
		gID := tr.StartTreasureGuard(true)
		tr.SetExpirationTime(gID, now.Add(time.Duration(n+k-i)*time.Second))
		tr.ReleaseTreasureGuard(gID)
	}
	reads = 0
	b.ReindexExpiration(moved)
	if want := n + k; reads != want {
		t.Fatalf("ReindexExpiration read the expiration times %d times, want %d (each entry once, plus the zero check of each reindexed one)", reads, want)
	}

	var prev int64
	count := 0
	b.Iterate(func(tr treasure.Treasure) bool {
		exp := tr.GetExpirationTime()
		require.GreaterOrEqual(t, exp, prev, "order broken at %s", tr.GetKey())
		prev = exp
		count++
		return true
	}, IterationTypeOrdered)
	require.Equal(t, n, count)
	require.Equal(t, SortByExpirationTimeAsc, b.(*beacon).sortOrder)
}

// TestTimeSorts_RecordTheirOrder (6.33): the time sorts moved to a snapshot
// sort and still record the order the time-range readers
// (getTimestampFromTreasure, findTimeRangeBounds) depend on.
func TestTimeSorts_RecordTheirOrder(t *testing.T) {
	b := New()
	b.SetIsOrdered(true)
	for _, tc := range []struct {
		sort func() error
		want SortOrder
	}{
		{b.SortByCreationTimeAsc, SortByCreatedAtAsc},
		{b.SortByCreationTimeDesc, SortByCreatedAtDesc},
		{b.SortByUpdateTimeAsc, SortByModifiedAtAsc},
		{b.SortByUpdateTimeDesc, SortByModifiedAtDesc},
		{b.SortByExpirationTimeAsc, SortByExpirationTimeAsc},
		{b.SortByExpirationTimeDesc, SortByExpirationTimeDesc},
	} {
		require.NoError(t, tc.sort())
		require.Equal(t, tc.want, b.(*beacon).sortOrder)
	}
}
