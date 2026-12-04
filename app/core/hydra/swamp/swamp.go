package swamp

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hydraide/hydraide/app/core/hydra/swamp/beacon"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/bucket"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/chronicler"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/flushlimit"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/metadata"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure/guard"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure/msgpackpatch"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/vigil"
	"github.com/hydraide/hydraide/app/name"
)

const (
	ErrorValueIsNotInt   = "the value is not an integer"
	ErrorValueIsNotFloat = "the value is not a float"
)

type Swamp interface {

	// Vigil handler for the swamp
	vigil.Vigil

	// GetMetadata visszaadja a Metaadat objektumát a swampnak
	GetMetadata() metadata.Metadata

	// WaitForGracefulClose Wait for the swamp to close gracefully and writes the treasures to the filesystem
	// this is a blocker function and any threads can be subscribed to this function
	WaitForGracefulClose(ctx context.Context) error

	// CountTreasuresWaitingForWriter returns the number of treasures waiting for the writer to write them to the filesystem.
	CountTreasuresWaitingForWriter() int

	// CreateTreasure creates a single "Treasure" object that can be populated with data.
	//
	// This function takes a key string as a parameter to uniquely identify the treasure once it's stored in the Swamp.
	// You can create a new Treasure object using this function, populate it with data using the methods provided by the
	// `treasure.Treasure` interface, and then save it in the Swamp using the `SaveTreasure` function.
	//
	// The function creates a Treasure object and sets only its key. If necessary, all other parameter settings depend
	// on the developer and business logic.
	//
	// The function does not save the Treasure to any swamp, it simply creates it as a standalone object that exists
	// only in memory. Saving to a swamp is left to the developer and the business logic to decide.
	//
	// Example:
	//     // Start a Vigil to prevent the Swamp from shutting down
	//     swamp.BeginVigil()
	//
	//     // Create a Treasure object with a unique key
	//     myTreasure := swamp.CreateTreasure("someKey")
	//	   // Populate the treasure with data
	//		...
	//
	//     // Check the status of the treasure if you want
	//
	//     // Release the Vigil. This is important to unlock the Swamp and allow it to shut down.
	//     swamp.CeaseVigil()
	//
	// Returns:
	// - A `treasure.Treasure` interface representing a treasure that can be populated with data and stored in the Swamp.
	//
	// Use-cases:
	// 1. Creating a new Treasure object with a unique key.
	// 2. Populating the treasure with data before storing it in the Swamp.
	CreateTreasure(key string) treasure.Treasure

	// GetTreasure retrieves a single "Treasure" from a "Swamp" by its unique key.
	//
	// This function takes a key string as a parameter, which uniquely identifies the desired treasure within the Swamp.
	// It returns a `treasure.Treasure` object representing the retrieved treasure and an error if the retrieval fails,
	// or the treasure doesn't exist.
	//
	// Real-world use-case:
	//    Fetching specific user details for profile display.
	//
	// Example:
	//     key := "user123"
	//
	// 	   swamp.BeginVigil()
	//     retrievedTreasure, err := swamp.GetTreasure(key)
	//	   swamp.CeaseVigil()
	//
	//     if err != nil {
	//         log.Println("Failed to retrieve the treasure:", err)
	//     } else {
	//         log.Printf("treasure: %+v\n", retrievedTreasure)
	//     }
	//
	// Returns:
	// - A `treasure.Treasure` object representing the retrieved treasure.
	// - An error if the retrieval fails, because the treasure does not exist, which can be checked with `err != nil`.
	//
	// Use-cases:
	// 1. Fetching specific data or resources from the Swamp using a unique key.
	// 2. Real-world scenarios such as retrieving user details for profile display.
	GetTreasure(key string) (treasure treasure.Treasure, err error)

	// GetTreasuresByKeys retrieves multiple "Treasures" from a "Swamp" by their unique keys in a single operation.
	//
	// This function takes a slice of key strings as a parameter, which uniquely identify the desired treasures within the Swamp.
	// It returns a slice of `treasure.Treasure` objects representing the retrieved treasures. Only existing treasures are returned;
	// missing keys are silently ignored and will not appear in the result.
	//
	// The order of returned treasures is not guaranteed to match the order of input keys. The response is unordered for
	// performance optimization.
	//
	// Real-world use-case:
	//    Fetching multiple user profiles at once for a batch operation, or retrieving multiple product details
	//    after a secondary index lookup that returned a list of IDs.
	//
	// Example:
	//     keys := []string{"user123", "user456", "user789"}
	//
	//     swamp.BeginVigil()
	//     retrievedTreasures := swamp.GetTreasuresByKeys(keys)
	//     swamp.CeaseVigil()
	//
	//     for _, treasure := range retrievedTreasures {
	//         log.Printf("Retrieved treasure: %+v\n", treasure)
	//     }
	//
	// Returns:
	// - A slice of `treasure.Treasure` objects representing all found treasures.
	//   If a key does not exist, it simply won't be included in the result.
	//   If none of the keys exist, an empty slice is returned (not an error).
	//
	// Use-cases:
	// 1. Batch fetching of multiple treasures by their keys in a single operation.
	// 2. Efficient multi-key reads after secondary index lookups.
	// 3. Reducing network roundtrips by fetching many records at once.
	// 4. Real-world scenarios such as loading multiple user profiles, product details, or cached objects.
	GetTreasuresByKeys(keys []string) []treasure.Treasure

	// GetAll retrieves all "Treasures" from a "Swamp."
	//
	// This function fetches all treasures from the Swamp and returns them as a map of key-value pairs, where the key is the
	// unique key of the treasure and the value is the treasure itself.
	//
	// Real-world use-case:
	// Fetching all products for a product listing page.
	//
	// Example:
	//     swamp.BeginVigil()
	//     retrievedTreasures := swamp.GetAll()
	//     swamp.CeaseVigil()
	//
	//     if err != nil {
	//         log.Println("Failed to retrieve treasures:", err)
	//     } else {
	//         for _, treasure := range retrievedTreasures {
	//             ... // Do something with the treasure
	//         }
	//     }
	//
	// Returns:
	// - A map of key-value pairs representing the retrieved treasures.
	GetAll() map[string]treasure.Treasure

	// GetTreasuresByBeacon retrieves one or more "Treasures" from a "Swamp" based on a selected Beacon (index).
	//
	// This function allows you to query treasures from a Swamp using a Beacon, which is an index that helps in efficient retrieval.
	// If the specified Beacon doesn't exist, the method will dynamically create it during the first call. Beacons are designed
	// to be memory-efficient and exist in memory only when they are actively used, providing immediate access after the initial
	// "cold-start."
	//
	// Important Note: When working with a large dataset and using Beacons, it's advisable to keep the Swamp open for as long as
	// possible. Closing the Swamp will remove the Beacon from memory, necessitating a new "cold-start" during the next query.
	//
	// Parameters:
	// - beaconType (BeaconType): The type of Beacon to use for sorting treasures. It can be CreationTime, ExpirationTime, UpdateTime,
	//   ValueInt, or ValueFloat, depending on your requirements.
	// - beaconOrderType (BeaconOrder): The sorting order for the Beacon, which can be ascending (IndexOrderAsc) or descending (IndexOrderDesc).
	// - from (int): The starting position to begin retrieving treasures based on the Beacon.
	// - limit (int32): The maximum number of treasures to retrieve.
	// - delete (bool): If true, the retrieved treasures will be deleted from the Swamp after retrieval. If false,
	//   the treasures will remain in the Swamp.
	//
	// Real-world Examples:
	// - Example 1: In a stock trading application, you could use the `ValueFloat` Beacon to quickly retrieve stocks that have
	//   reached a certain price for immediate buying or selling actions.
	//
	//     swampName := name.Name("stock_swamp")
	//     beaconType := BeaconTypeValueFloat64
	//     beaconOrderType := IndexOrderDesc
	//     startingPosition := 0
	//     maxTreasuresToRetrieve := 10
	//     deleteRetrievedTreasures := false
	//
	//	   swampName.BeginVigil()
	//     retrievedStocks, err := swampName.GetTreasuresByBeacon(beaconType, beaconOrderType, startingPosition, maxTreasuresToRetrieve, deleteRetrievedTreasures)
	//     swampName.CeaseVigil()
	//
	//     if err != nil {
	//         log.Println("Error retrieving stocks:", err)
	//     }
	//
	//     // Process the retrieved stocks as needed.
	//     // ...
	//
	// - Example 2: In a content management system, you could use the `CreationTime` Beacon to fetch articles that were created
	//   within a certain time frame for auditing or analytics.
	//
	//     swampName := name.Name("content_swamp")
	//     beaconType := BeaconTypeCreationTime
	//     beaconOrderType := IndexOrderAsc
	//     startingPosition := 0
	//     maxTreasuresToRetrieve := 20
	//     deleteRetrievedTreasures := false
	//	   swampName.BeginVigil()
	//     retrievedArticles, err := swampName.GetTreasuresByBeacon(beaconType, beaconOrderType, startingPosition, maxTreasuresToRetrieve, deleteRetrievedTreasures)
	//     swampName.CeaseVigil()
	//     if err != nil {
	//         log.Println("Error retrieving articles:", err)
	//     }
	//
	//     // Process the retrieved articles as needed.
	//     // ...
	//
	// Returns:
	// ([]treasure.Treasure): A slice of retrieved treasures based on the specified Beacon and parameters.
	// (error): An error if any issues occur during the retrieval process.
	//
	// Use-cases:
	// 1. Efficient retrieval of treasures based on specific criteria using Beacons.
	// 2. Real-time data querying and processing for applications with dynamic data.
	GetTreasuresByBeacon(beaconType BeaconType, beaconOrderType BeaconOrder, from int32, limit int32, fromTime *time.Time, toTime *time.Time) ([]treasure.Treasure, error)

	// CloneAndDeleteExpiredTreasures retrieves one or more expired Treasures from the Swamp based on their expiration
	// time and removes them. , Use this function carefully as it deletes the Treasures from the Swamp.
	//
	// Parameters:
	// - howMany (int32): The maximum number of expired Treasures to retrieve and remove from the Swamp.
	//
	// Real-world Examples:
	// - Example 1: Handling Time-Sensitive Tasks
	//   -----------------------------------------
	//   This function is particularly useful for handling tasks that can only be executed after a certain amount of time has passed.
	//   For instance, you could use this function to manage a queue of tasks that are time-sensitive.
	//   Once the time condition is met, the task can be safely and efficiently retrieved from the Swamp for execution.
	//
	//     howMany := int32(5) // Retrieve and remove up to 5 expired Treasures.
	//     yourSwamp.BeginVigil()
	//     expiredTasks, err := yourSwamp.CloneAndDeleteExpiredTreasures(howMany)
	//     yourSwamp.CeaseVigil()
	//     if err != nil {
	//         log.Println("Error retrieving and removing expired tasks:", err)
	//     }
	//
	//   // Process the retrieved and removed expired tasks.
	//   // ...
	//
	// - Example 2: Scheduled Email Sending in an Email Marketing Platform
	//   ---------------------------------------------------------------
	//   Imagine you are developing an email marketing platform where users can schedule emails to be sent at a specific time.
	//   You could use GetAndDeleteExpiredTreasures to store these scheduled emails in the Swamp with an ExpirationTime set to the time they should be sent.
	//   Once the ExpirationTime is reached, the email can be retrieved and sent automatically.
	//   This ensures that emails are sent exactly when they are supposed to, keeping your database organized and your operations efficient.
	//
	//     howMany := int32(10) // Retrieve and remove up to 10 expired emails.
	//     emailSwamp.BeginVigil()
	//     expiredEmails, err := emailSwamp.CloneAndDeleteExpiredTreasures(howMany)
	//     emailSwamp.CeaseVigil()
	//     if err != nil {
	//         log.Println("Error retrieving and removing expired emails:", err)
	//     }
	//
	//   // Send the retrieved and removed expired emails.
	//   // ...
	//
	// Returns:
	// ([]treasure.Treasure): A slice of retrieved and removed expired Treasures from the Swamp.
	// (error): An error if any issues occur during the retrieval and removal process. The error will be nil, if no
	//  expired Treasures are found.
	//
	// Use-cases:
	// 1. Handling time-sensitive tasks and actions that become valid or relevant after a certain amount of time has passed.
	// 2. Automating scheduled operations, such as sending emails or notifications, based on expiration times.
	//
	// A swamp this call empties is not destroyed by it: see DeleteTreasure.
	CloneAndDeleteExpiredTreasures(howMany int32) ([]treasure.Treasure, error)

	// CloneAndDeleteMatchingTreasures is the parametric generalisation of
	// CloneAndDeleteExpiredTreasures. It selects up to howMany treasures
	// ordered by beaconType + order, narrowed by the predicate, atomically
	// removes them from all indexes, and returns the clones. The selection
	// pass runs under the chosen beacon's mu, so concurrent callers receive
	// disjoint subsets — the same atomicity guarantee as ShiftExpired.
	//
	// Cap support: when capPredicate is non-nil, the beacon counts records
	// matching capPredicate over its key map and bounds the effective
	// howMany to (capMax - currentMatching) under the same Lock as
	// selection. capReached is true when the budget — rather than the
	// requested howMany — limited the result.
	//
	// Returns the cloned, deleted treasures. A swamp this call empties is not
	// destroyed by it: see DeleteTreasure.
	CloneAndDeleteMatchingTreasures(beaconType BeaconType, order BeaconOrder, howMany int32, predicate func(treasure.Treasure) bool, capPredicate func(treasure.Treasure) bool, capMax int32) (shifted []treasure.Treasure, capReached bool, err error)

	// CountMatchingTreasures counts treasures whose predicate returns true.
	// Backed by the main key beacon under its read lock. Diagnostic use only;
	// Cap enforcement is performed inline by ShiftMatching / PatchExpired
	// under a single Lock to avoid the count + claim race.
	CountMatchingTreasures(predicate func(treasure.Treasure) bool) int32

	// LockCapMu / UnlockCapMu expose the swamp's Cap serialisation mutex
	// to gateway-level batch flows. Explicit-key PatchTreasures with Cap
	// holds capMu for the whole batch so concurrent Cap-bearing flows
	// (PatchExpired+Cap, PatchTreasures+Cap, ShiftMatching+Cap on the
	// same swamp) observe consistent budget arithmetic. Use exclusively
	// in matched Lock/Unlock pairs at the gateway layer.
	LockCapMu()
	UnlockCapMu()

	// CloneAndDeleteTreasuresByKeys retrieves and deletes multiple Treasures from the Swamp by their unique keys
	// in a single atomic operation. This function combines read, clone, and delete operations efficiently.
	//
	// Parameters:
	// - keys ([]string): A slice of unique keys identifying the Treasures to retrieve and delete.
	//
	// The function processes each key individually:
	// - If a key exists, the Treasure is cloned and then deleted from the Swamp.
	// - If a key does not exist, it is silently skipped (no error is returned for missing keys).
	// - Only successfully retrieved Treasures are returned in the result slice.
	//
	// Real-world Examples:
	// - Example 1: Processing and Removing Batch Jobs
	//   ----------------------------------------------
	//   In a job queue system, you might want to retrieve multiple jobs by their IDs, process them,
	//   and remove them from the queue in one operation to ensure consistency.
	//
	//     jobKeys := []string{"job_123", "job_456", "job_789"}
	//     jobSwamp.BeginVigil()
	//     jobs, err := jobSwamp.CloneAndDeleteTreasuresByKeys(jobKeys)
	//     jobSwamp.CeaseVigil()
	//     if err != nil {
	//         log.Println("Error retrieving and removing jobs:", err)
	//     }
	//     // Process each job...
	//     for _, job := range jobs {
	//         // Process job logic...
	//     }
	//
	// - Example 2: Shopping Cart Checkout
	//   ----------------------------------
	//   When a user completes a purchase, retrieve all cart items by their IDs and remove them
	//   from the cart Swamp atomically.
	//
	//     cartItemKeys := []string{"item_1", "item_2", "item_3"}
	//     cartSwamp.BeginVigil()
	//     items, err := cartSwamp.CloneAndDeleteTreasuresByKeys(cartItemKeys)
	//     cartSwamp.CeaseVigil()
	//     if err != nil {
	//         log.Println("Error processing checkout:", err)
	//     }
	//     // Process purchase for each item...
	//
	// Returns:
	// - ([]treasure.Treasure): A slice containing clones of all successfully retrieved and deleted Treasures.
	//                          If a key does not exist, it won't appear in the result.
	//                          Returns an empty slice if none of the keys exist.
	// - (error): An error if any issues occur during the operation (e.g., Swamp is closing).
	//
	// Use-cases:
	// 1. Batch processing of work items that need to be consumed and removed.
	// 2. Shopping cart operations where items are retrieved and removed upon checkout.
	// 3. Message queue processing where messages are read and acknowledged (deleted) atomically.
	// 4. Cleanup operations where specific items need to be extracted and archived before deletion.
	//
	// A swamp this call empties is not destroyed by it: see DeleteTreasure.
	CloneAndDeleteTreasuresByKeys(keys []string) ([]treasure.Treasure, error)

	// DeleteTreasure deletes a single "Treasure" from a "Swamp" by its unique key.
	//
	// Parameters:
	// - key (string): The unique key of the Treasure to be deleted from the Swamp.
	// - shadowDelete (bool): If true, the Treasure will be shadow-deleted, meaning it will be marked as deleted but not physically removed.
	//                        If false, the Treasure will be permanently deleted from the Swamp.
	//
	// Real-world use-case:
	// - Deleting a user account upon request. In scenarios where users request to delete their accounts, this function can be used
	//   to permanently remove the user's data (Treasure) from the Swamp.
	//
	// Example Usage:
	// ----------------
	// Suppose you have a Swamp named "user_data" where each Treasure represents user data.
	// When a user requests to delete their account, you can use DeleteTreasure to delete their data from the Swamp.
	//
	//     userKeyToDelete := "user123" // The unique key of the user to be deleted.
	//     userDataSwamp.BeginVigil()
	//     err := userDataSwamp.DeleteTreasure(userKeyToDelete, true) // the user account is shadow-deleted so that it can be recovered if needed.
	//     userDataSwamp.CeaseVigil()
	//     if err != nil {
	//         log.Println("Error deleting user data:", err)
	//     }
	//
	// Returns:
	// (error): An error if any issues occur during the deletion process.
	//
	// Use-cases:
	// 1. Securely deleting specific data entries, such as user accounts or records, from the Swamp.
	//
	// Emptied swamp: this call, like the CloneAndDelete* calls, never touches
	// the caller's vigil and never destroys the swamp. Destroying waits for
	// every vigil, so it cannot run while the caller holds its own; releasing
	// the caller's vigil inside the swamp made the caller's own release a
	// second one. To remove an emptied swamp, the caller releases its vigil
	// and then calls DestroyIfEmpty when CountTreasures is 0. A caller that
	// does not do it leaves no file behind either: the next close of an
	// instance that a delete emptied destroys it (finishClose).
	DeleteTreasure(key string, shadowDelete bool) error

	// DeleteTreasureGuarded permanently deletes treasureObj from the Swamp while
	// the caller holds its treasure guard (guardID). DeleteTreasure takes that
	// guard itself, so calling it with the guard already held never returns.
	// Use this when the decision to delete is made under the guard (for
	// example "the slice became empty"): releasing the guard first would let
	// a concurrent write land in between and be deleted with the treasure.
	// The caller keeps the guard and releases it afterwards.
	//
	// Unlike DeleteTreasure it does not destroy the Swamp when it becomes
	// empty: a destroy waits for every vigil, and a concurrent writer holding
	// a vigil may be waiting for the guard the caller still holds. A caller
	// that empties the Swamp this way destroys it afterwards itself, once it
	// holds no guard and has released its own vigil, through DestroyIfEmpty
	// (gateway Uint32SliceDelete does this).
	//
	// Returns ErrorTreasureDoesNotExists when the key no longer maps to
	// treasureObj (another goroutine deleted it before the caller got the guard).
	DeleteTreasureGuarded(treasureObj treasure.Treasure, guardID guard.ID) error

	// CloneTreasures returns a clone of the main beaconKey map.
	//
	// Real-world use-case:
	// - This function is used when we want to copy the treasures from one swamp to another.
	//   It can be particularly useful for data synchronization or migration scenarios, where you need to duplicate
	//   the treasures stored in one Swamp and transfer them to another.
	//
	// Important! When you make any modifications to the cloned Treasures, they will not be reflected in the source
	// Treasure. Cloning creates completely new Treasure objects that have separate lives from the original Treasures.
	//
	// Example Usage:
	// ----------------
	// Suppose you have two Swamps, "sourceSwamp" and "destinationSwamp," and you want to copy treasures from the source Swamp to the destination Swamp.
	// You can use CloneTreasures to clone the treasures from the source Swamp and then add them to the destination Swamp.
	//
	//	   // Start a Vigil to prevent the Swamps from shutting down
	//     sourceSwamp.BeginVigil()
	//     destinationSwamp.BeginVigil()
	//
	//     sourceTreasures := sourceSwamp.CloneTreasures()
	//     for key, treasure := range sourceTreasures {
	//         destinationSwamp.SaveTreasure(treasure)
	//     }
	//
	// 	   // Release the Vigil. This is important to unlock the Swamps and allow them to shut down.
	//	   sourceSwamp.CeaseVigil()
	//     destinationSwamp.CeaseVigil()
	//
	//   // The treasures from the source Swamp are now duplicated in the destination Swamp.
	//
	// Returns:
	// (map[string]treasure.Treasure): A cloned map containing the treasures from the main beaconKey map.
	CloneTreasures() map[string]treasure.Treasure

	// GetName returns the name of the swamp.
	//
	// Real-world use-case:
	// - This function helps in identifying the swamp, especially useful when multiple swamps exist within the system.
	//
	// Example Usage:
	// ----------------
	// When you have multiple swamps in your system with different purposes or data, you can use GetName to retrieve
	// the name of a specific swamp for identification.
	//
	//     mySwamp.BeginVigil()
	//     swampName := mySwamp.GetName()
	//	   log.Println("Swamp name:", swampName)
	//	   mySwamp.CeaseVigil()
	//
	//   // Prints the name of the swamp to the console for identification.
	//
	// Returns:
	// (name.Name): The name of the swamp.
	GetName() name.Name

	// TreasureExists checks if the given key exists in the swamp.
	//
	// Parameters:
	// - key (string): The unique key to check for existence in the swamp.
	//
	// Real-world use-case:
	// - This function can be useful before attempting to bury a new treasure or unearth an existing one. You can use it to ensure
	//   that a key is available in the swamp before performing any operations on it.
	//
	// Example Usage:
	// ----------------
	// Before adding a new treasure with a specific key, you can use TreasureExists to check if that key already exists in the swamp.
	//
	//     keyToCheck := "unique_key"
	// 	   mySwamp.BeginVigil()
	//     exists := mySwamp.TreasureExists(keyToCheck)
	//     if exists {
	//         log.Println("Treasure with key", keyToCheck, "already exists in the swamp.")
	//     } else {
	//         // Proceed to bury the new treasure with the keyToCheck.
	//         // ...
	//     }
	//     mySwamp.CeaseVigil()
	//
	// Returns:
	// (bool): True if the key exists in the swamp, false otherwise.
	TreasureExists(key string) bool

	// TreasuresExistByKeys checks multiple keys for existence in a single operation.
	// Returns a map from each key to its existence status (true/false).
	// This is the batch equivalent of TreasureExists.
	TreasuresExistByKeys(keys []string) map[string]bool

	// CountTreasures returns the number of treasures in the swamp.
	//
	// Real-world use-case:
	// - This function can be useful for capacity planning or when you want to get information about the state of the swamp.
	//   It provides the total count of treasures currently stored in the swamp.
	//
	// Example Usage:
	// ----------------
	// If you want to monitor the size of your swamp or plan for potential scaling, you can use CountTreasures to retrieve
	// the current count of treasures.
	//
	//	   mySwamp.BeginVigil()
	//     numberOfTreasures := mySwamp.CountTreasures()
	//     log.Println("Total treasures in the swamp:", numberOfTreasures)
	//     mySwamp.CeaseVigil()
	//
	// Returns:
	// (int): The number of treasures in the swamp.
	CountTreasures() int

	// IsClosing returns true if the swamp is currently in the process of closing.
	//
	// Real-world use-case:
	// - This function can be useful for preventing new operations on a swamp that is in the process of closing.
	//   By checking the return value of IsClosing, you can avoid potential data loss or inconsistencies by
	//   ensuring that no new operations are initiated during the closing phase.
	//
	// Example Usage:
	// ----------------
	// You can use IsClosing to check whether the swamp is closing before performing certain operations.
	//
	//     if mySwamp.IsClosing() {
	//         // Handle the case when the swamp is in the process of closing.
	//     } else {
	//         // Perform normal operations on the swamp.
	//     }
	IsClosing() bool

	// Destroy locks the swamp for closing, sends the closing event, and destroys the swamp in the memory and the filesystem too.
	// It also stops the goroutines running inside the swamp.
	//
	// Real-world use-case:
	// - This function is useful if you want to permanently delete a swamp and all its data from the system.
	//
	// Important Note:
	// - It's important to note that you should call CeaseVigil() before invoking this function. Destroy relies on s.Vigil.WaitForActiveVigilsClosed()
	//   to wait for the Vigils to finish before proceeding with the closing process.
	// - In this special case, the Hydra Body will not send individual deletion events to the subscribers since the
	//   entire swamp is being destroyed. However, it will send the swamp info to the subscribers with a count of 0.
	//
	// Example Usage:
	// ----------------
	// When you need to close and destroy a swamp safely, you can call Destroy to ensure that all resources are properly released,
	// events are sent, and goroutines are terminated.
	//
	//     mySwamp.Destroy()
	//
	// When a close path (Close, the idle eviction or DestroyIfEmpty) already
	// owns the teardown of this instance, Destroy waits for it and runs no
	// teardown of its own. It returns true if that close destroyed the swamp
	// (it was emptied by a delete) and false if it flushed it, so the data
	// stays on disk. On false the caller must summon the swamp again and
	// destroy the fresh instance; destroying the files from this stale
	// instance would delete them under the next one.
	Destroy() bool

	// DestroyIfEmpty is the destroy used when a delete or shift empties the
	// swamp. Like Destroy it flips the swamp into closing and waits for the
	// active vigils, but it destroys only if the swamp is still empty after
	// that wait. A writer that took its vigil before the flip may save into
	// the swamp during the wait and is told the save succeeded; destroying
	// then would delete that value with the files. When the swamp is no
	// longer empty, DestroyIfEmpty closes it like Close (flush, no file
	// deletion) instead, and the next summon loads it from disk. An
	// in-memory swamp would lose that write on close, so it is not torn down
	// at all: the teardown is aborted, the instance stays alive and keeps
	// serving (unless a Close asked for the teardown meanwhile).
	//
	// The caller must not hold a vigil (same rule as Destroy). If another
	// teardown (Close, Destroy or DestroyIfEmpty) already owns the swamp, it
	// waits for that teardown to finish and returns; a close that owns it
	// makes the same empty check, so the emptied swamp is still removed.
	DestroyIfEmpty()

	// All functions below can only be accessed by Hydra, not by Head --------------------------------------------------

	// WriteTreasuresToFilesystem prepares the swamp for removal from the Hydra's memory by writing its treasures to the filesystem.
	//
	// Real-world use-case:
	// - This function is crucial for data persistence and is typically invoked before shutting down a swamp or the Hydra itself.
	//   It ensures that the treasures stored in the swamp are safely written to the filesystem, allowing for data recovery
	//   and restoration in case of system restarts or crashes.
	//
	// Important:
	// - This function should not be used by the Hydra Head!!!
	//
	// Example Usage:
	// ----------------
	// Before shutting down the Hydra or a swamp, it's essential to call WriteTreasuresToFilesystem to save all treasures
	// to the filesystem for data persistence.
	//
	//     mySwamp.BeginVigil()
	//     mySwamp.WriteTreasuresToFilesystem()
	//     mySwamp.CeaseVigil()
	//
	//   // Treasures are now safely written to the filesystem.
	//
	// Notes:
	// - This function should be called to ensure that valuable data is not lost when the system is halted or restarted.
	WriteTreasuresToFilesystem()

	// GetChronicler returns the Chronicler interface associated with the swamp.
	//
	// Real-world use-case:
	// - The Chronicler is responsible for logging and tracking changes in the swamp, making this function essential for auditing and debugging.
	//   It also manages data persistence by writing swamp data to the filesystem and, if necessary, compressing it.
	//   Additionally, the Chronicler can retrieve data from the filesystem into memory, enabling efficient data loading.
	//
	// Example Usage:
	// ----------------
	// When you need to audit or debug the activities and changes in the swamp, you can use GetChronicler to obtain the
	// associated Chronicler interface.
	//
	//     swampChronicler := mySwamp.GetChronicler()
	//     // Now, you can use swampChronicler to write data to the filesystem, retrieve data from the filesystem, or write changes...
	//
	// Returns:
	// (chronicler.Chronicler): The Chronicler interface associated with the swamp.
	GetChronicler() chronicler.Chronicler

	// Close allows the Hydra to close the swamp safely.
	//
	// Real-world use-case:
	// - This function is crucial for the proper shutdown of a swamp. It ensures that all data is persisted to the filesystem,
	//   and resources are freed, allowing the swamp to gracefully exit.
	//   Additionally, SaveToFile waits for all Vigils to finish, indicating that any ongoing tasks or operations have completed.
	//   After closing, a closed event is sent to the Hydra Body to inform it about the swamp's closure.
	//   While the swamp's memory is released, it continues to exist in the filesystem, making it available for future use.
	//   Exception: a swamp that a delete emptied in this instance is destroyed instead (after waiting for its vigils
	//   and re-checking that it is still empty), so no empty swamp file stays on disk.
	// - Every close (Close, the idle eviction, DestroyIfEmpty) waits for the active vigils before the flush, so a
	//   writer that took its vigil before the closing flip saves into the flush instead of into a closed instance.
	//   The wait has no limit; use CloseWithVigilDeadline where the close must stay bounded.
	//
	// Important Note:
	// - Close is a critical function for optimizing memory usage in the system, allowing it to retain only the necessary data.
	// - This function should NEVER be directly called by the Hydra Head, as the closure of a swamp depends on various factors
	//   monitored by the Hydra Body. The Hydra Body is responsible for coordinating and managing swamp closures, ensuring the
	//   proper execution of the process.
	// - IMPORTANT! Never run the mySwamp.BeginVigil() function before the Close function, as the closure won't complete.
	//   This is because the SaveToFile function relies on the WaitForActiveVigilsClosed() function.
	//
	// Example Usage:
	// ----------------
	// When you need to shut down a swamp safely, you can call Close to ensure that all data is saved, resources are freed,
	// and ongoing tasks are completed.
	//
	//     mySwamp.SaveToFile()
	//
	// Notes:
	// - Close is a critical function for optimizing memory usage in the system, allowing it to retain only the necessary data.
	Close()

	// CloseWithVigilDeadline is Close for hydra's GracefulStop: the wait for the
	// active vigils ends at deadline. A vigil still held then is logged loudly
	// with the swamp name, and the swamp is flushed anyway (an emptied swamp is
	// flushed, not destroyed): everything saved so far is kept, and only a save
	// the vigil holder makes after that flush is lost. The deadline also bounds
	// a close of this swamp that is already running (an idle eviction or a
	// DestroyIfEmpty waiting for vigils).
	CloseWithVigilDeadline(deadline time.Time)

	// ForceCompaction forces a full rewrite of the swamp's storage file,
	// removing all dead (superseded) entries and reducing fragmentation to 0%.
	ForceCompaction() error

	// StartSendingInformation enables the swamp to send information and events to the Hydra if there are any clients interested in receiving them.
	// This function is typically used to initiate real-time data streaming to clients who have subscribed to updates from this swamp.
	//
	// Real-world use-case:
	// - This function allows the swamp to begin sending information and events to the Hydra when there are clients interested in receiving them.
	// - It's a mechanism to conserve resources by only sending information when there are subscribers, avoiding unnecessary channel usage when there are none.
	//
	// Important Note:
	// - This function should NEVER be directly called by the Hydra Head!
	//
	// Example Usage:
	// ----------------
	// You can use StartSendingInformation when you want the swamp to start sending real-time updates to subscribed clients.
	//
	//     mySwamp.StartSendingInformation()
	StartSendingInformation()

	// StopSendingInformation disables the swamp from sending information to the Hydra.
	// This function is used to halt real-time data streaming to clients, usually when there are no more subscribers or when the swamp is about to be closed.
	//
	// Real-world use-case:
	// - Use this function to stop sending real-time updates and information to clients.
	// - It is typically invoked when there are no more subscribers or when the swamp is being closed to conserve resources.
	//
	// Important Note:
	// - This function should NEVER be directly called by the Hydra Head!
	//
	// Example Usage:
	// ----------------
	// You can use StopSendingInformation when you want to cease real-time updates being sent from the swamp to clients.
	//
	//     mySwamp.StopSendingInformation()
	StopSendingInformation()

	// StartSendingEvents enables the swamp to send events to the Hydra if there are any clients interested in receiving them.
	// This function is used to initiate event-based notifications to clients, providing real-time updates on changes within the swamp.
	//
	// Real-world use-case:
	// - Use this function to start sending real-time event notifications to clients who have subscribed to events from this swamp.
	//
	// Important Note:
	// - This function should NEVER be directly called by the Hydra Head!
	//
	// Example Usage:
	// ----------------
	// You can use StartSendingEvents when you want to initiate event-based notifications to clients about changes within the swamp.
	//
	//     mySwamp.StartSendingEvents()
	StartSendingEvents()

	// StopSendingEvents disables the swamp from sending events to the Hydra.
	// This function is used to stop event-based notifications to clients, usually when there are no more subscribers or when the swamp is about to be closed.
	//
	// Real-world use-case:
	// - Use this function to halt event-based notifications to clients when they are no longer interested or when the swamp is about to be closed.
	//
	// Important Note:
	// - This function should NEVER be directly called by the Hydra Head!
	//
	// Example Usage:
	// ----------------
	// You can use StopSendingEvents when you want to stop sending event notifications to clients, ensuring that no more event updates are sent.
	//
	//     mySwamp.StopSendingEvents()
	StopSendingEvents()

	// GetBeacon one beacon from the swamp by the beacon type and order.
	// This function useful if we want to iterate over the beacon and get the treasures from it
	GetBeacon(beaconType BeaconType, order BeaconOrder) beacon.Beacon

	IncrementUint8(key string, i uint8, condition *IncrementUInt8Condition, metadataRequestIfNotExist *IncrementMetadataRequest, metadataRequestIfExist *IncrementMetadataRequest) (newValue uint8, incremented bool, metadataResponse *IncrementMetadataResponse, err error)
	IncrementUint16(key string, i uint16, condition *IncrementUInt16Condition, metadataRequestIfNotExist *IncrementMetadataRequest, metadataRequestIfExist *IncrementMetadataRequest) (newValue uint16, incremented bool, metadataResponse *IncrementMetadataResponse, err error)
	IncrementUint32(key string, i uint32, condition *IncrementUInt32Condition, metadataRequestIfNotExist *IncrementMetadataRequest, metadataRequestIfExist *IncrementMetadataRequest) (newValue uint32, incremented bool, metadataResponse *IncrementMetadataResponse, err error)
	IncrementUint64(key string, i uint64, condition *IncrementUInt64Condition, metadataRequestIfNotExist *IncrementMetadataRequest, metadataRequestIfExist *IncrementMetadataRequest) (newValue uint64, incremented bool, metadataResponse *IncrementMetadataResponse, err error)

	IncrementInt8(key string, i int8, condition *IncrementInt8Condition, metadataRequestIfNotExist *IncrementMetadataRequest, metadataRequestIfExist *IncrementMetadataRequest) (newValue int8, incremented bool, metadataResponse *IncrementMetadataResponse, err error)
	IncrementInt16(key string, i int16, condition *IncrementInt16Condition, metadataRequestIfNotExist *IncrementMetadataRequest, metadataRequestIfExist *IncrementMetadataRequest) (newValue int16, incremented bool, metadataResponse *IncrementMetadataResponse, err error)
	IncrementInt32(key string, i int32, condition *IncrementInt32Condition, metadataRequestIfNotExist *IncrementMetadataRequest, metadataRequestIfExist *IncrementMetadataRequest) (newValue int32, incremented bool, metadataResponse *IncrementMetadataResponse, err error)

	// IncrementInt64 increases or decreases the value associated with a given key based on a condition.
	//
	// Parameters:
	// - key: The key associated with the value to be modified.
	// - i: The value by which the current value should be incremented or decremented.
	// - condition: An optional condition that determines whether the operation can be performed.
	//              If the condition is not met, the function returns an error.
	//
	// Returns:
	// - newValue: The new value after incrementing or decrementing.
	// - incremented: A boolean indicating whether the value was incremented or not.
	// - err: An error if the condition is not met or if the existing value is not an integer.
	//
	// Operation:
	// 1. Retrieves the treasure object associated with the given key.
	// 2. Ensures that only one goroutine can access the treasure object at a time using a guard.
	// 3. Retrieves the existing value as an integer, returning an error if this fails.
	// 4. Checks the optionally provided condition:
	//    - If the condition is not met, returns an error and sets incremented to false.
	// 5. Increments or decrements the existing value by the provided amount.
	// 6. Sets the new value in the treasure object.
	// 7. Saves the treasure object.
	// 8. Returns the new value and a boolean indicating whether the value was incremented.
	//
	// Example:
	//
	// condition := &IncrementInt64Condition{
	//     RelationalOperator: RelationalOperatorEqual,
	//     Value:              100,
	// }
	// newValue, incremented, err := s.IncrementInt64("myKey", 10, condition)
	// if err != nil {
	//     log.Fatal(err)
	// }
	// fmt.Println("New Value:", newValue, "Incremented:", incremented)
	IncrementInt64(key string, i int64, condition *IncrementInt64Condition, metadataRequestIfNotExist *IncrementMetadataRequest, metadataRequestIfExist *IncrementMetadataRequest) (newValue int64, incremented bool, metadataResponse *IncrementMetadataResponse, err error)

	IncrementFloat32(key string, f float32, condition *IncrementFloat32Condition, metadataRequestIfNotExist *IncrementMetadataRequest, metadataRequestIfExist *IncrementMetadataRequest) (newValue float32, incremented bool, metadataResponse *IncrementMetadataResponse, err error)

	// IncrementFloat64 64 increases or decreases the value associated with a given key based on a condition.
	//
	// Parameters:
	// - key: The key associated with the value to be modified.
	// - f: The value by which the current value should be incremented or decremented.
	// - condition: An optional condition that determines whether the operation can be performed.
	//              If the condition is not met, the function returns an error.
	//
	// Returns:
	// - newValue: The new value after incrementing or decrementing.
	// - incremented: A boolean indicating whether the value was incremented or not.
	// - err: An error if the condition is not met or if the existing value is not a float.
	//
	// Operation:
	// 1. Retrieves the treasure object associated with the given key.
	// 2. Ensures that only one goroutine can access the treasure object at a time using a guard.
	// 3. Retrieves the existing value as a float, returning an error if this fails.
	// 4. Checks the optionally provided condition:
	//    - If the condition is not met, returns an error and sets incremented to false.
	// 5. Increments or decrements the existing value by the provided amount.
	// 6. Sets the new value in the treasure object.
	// 7. Saves the treasure object.
	// 8. Returns the new value and a boolean indicating whether the value was incremented.
	//
	// Example:
	//
	// condition := &IncrementFloat64Condition{
	//     RelationalOperator: RelationalOperatorEqual,
	//     Value:              100.0,
	// }
	// newValue, incremented, err := s.IncrementFloat64("myKey", 10.5, condition)
	// if err != nil {
	//     log.Fatal(err)
	// }
	// fmt.Println("New Value:", newValue, "Incremented:", incremented)
	IncrementFloat64(key string, f float64, condition *IncrementFloat64Condition, metadataRequestIfNotExist *IncrementMetadataRequest, metadataRequestIfExist *IncrementMetadataRequest) (newValue float64, incremented bool, metadataResponse *IncrementMetadataResponse, err error)

	// PatchFields applies field-level structural mutations to a msgpack-encoded
	// ByteArray treasure value at the given key. The mutations preserve the
	// exact wire encoding of untouched fields (e.g. int8 stays int8,
	// time.Time stays its canonical extension form) by splicing pre-encoded
	// bytes through a structural skeleton. Ops are applied in order under
	// the per-key guard, so concurrent callers serialize via the existing
	// FIFO queue.
	//
	// See app/core/hydra/swamp/treasure/msgpackpatch for op semantics.
	PatchFields(key string, ops []msgpackpatch.Op, condition *msgpackpatch.Condition, opts PatchFieldsOptions) (PatchFieldsResult, error)

	// PatchExpired atomically selects up to howMany expired treasures
	// from the swamp and applies the same op-set + meta to each one
	// in place. Selection is by ExpirationTime < server-now,
	// oldest-first, exactly like CloneAndDeleteExpiredTreasures, but
	// the treasures are not deleted; they are patched and re-indexed.
	//
	// Concurrent callers receive disjoint subsets — selection holds
	// the expirationTimeBeacon mutex and removes the chosen treasures
	// from the ordered slice before patching.
	//
	// The condition (when non-nil) is evaluated per-treasure under
	// the per-key guard. Treasures that fail the condition are
	// reported as PatchStatusConditionNotMet and re-inserted into the
	// expired index with their unchanged ExpirationTime, so a
	// subsequent call can retry them.
	//
	// Empty ops is allowed when meta is non-nil (meta-only patch,
	// typically for sliding ExpiredAt forward without changing the
	// body); both empty is a programmer error and yields an empty
	// result.
	//
	// selectionPredicate narrows the candidate set before HowMany / Cap
	// budget arithmetic is applied; a nil predicate means "every expired
	// treasure is a candidate". Use this to scope PatchExpired to a
	// sub-population sharing the same expiration index (e.g. per-ASN,
	// per-tenant claim queues). Symmetric to
	// CloneAndDeleteMatchingTreasures' predicate.
	//
	// howMany <= 0 means "no per-call limit" (still bounded by Cap when
	// set). The gateway translates the wire-level "HowMany == 0 means
	// all expired" into an explicit large sentinel before reaching this
	// layer; calling the engine directly with howMany <= 0 is valid.
	PatchExpired(howMany int32, ops []msgpackpatch.Op, condition *msgpackpatch.Condition, meta *PatchFieldsMeta, selectionPredicate func(treasure.Treasure) bool, capPredicate func(treasure.Treasure) bool, capMax int32) ([]PatchExpiredEntry, bool, error)

	// LookupByBucketEqual returns every Treasure whose body field at
	// fieldPath canonically equals value. The first call for a given
	// fieldPath triggers an inline equality-view build (cost ∝ swamp
	// size, one body pass). Subsequent calls are O(1) plus the result
	// slice. The returned slice is a copy and safe to retain.
	LookupByBucketEqual(fieldPath string, value any) []treasure.Treasure

	// LookupByBucketIn returns the union of LookupByBucketEqual over
	// values, deduplicated by treasure key. Empty values returns nil.
	LookupByBucketIn(fieldPath string, values []any) []treasure.Treasure

	// BucketCount returns the number of initialised buckets currently
	// held by this swamp. Telemetry / soft-cap warnings only.
	BucketCount() int
}

// PatchExpiredEntry carries the per-treasure outcome of a PatchExpired call.
type PatchExpiredEntry struct {
	// Key identifies the patched treasure within the swamp.
	Key string

	// Status is the outcome code (PATCHED is typical;
	// CONDITION_NOT_MET / TYPE_MISMATCH / INTERNAL_ERROR per-treasure).
	Status PatchFieldsStatus

	// Error carries a free-form description for non-success statuses.
	Error string

	// NewMsgpack is the post-patch msgpack body (no magic prefix).
	// Populated on PATCHED outcomes; nil otherwise.
	NewMsgpack []byte

	// ExpiredAt is the treasure's expiration time after the patch
	// (post PatchFieldsMeta application). Zero when the treasure has
	// no expiration (cleared via meta or never set).
	ExpiredAt time.Time
}

const (
	ErrorTreasureDoesNotExists = "treasure does not exists"
)

// BeaconType is used to define the type of the Beacon.
type BeaconType int8

const (
	// BeaconTypeKey is used to sort Treasures in the Swamp based on their keys.
	// This type is suitable for Swamps where Treasures have unique keys.
	BeaconTypeKey BeaconType = iota
	// BeaconTypeCreationTime is used to sort Treasures in the Swamp based on CreationTime.
	// CreationTime is an int64 type timestamp. It's important to note that CreationTime is not unique;
	// multiple Treasures may have the same CreationTime. This type is only suitable for Swamps where Treasures have a CreationTime field.
	BeaconTypeCreationTime
	// BeaconTypeExpirationTime is used to sort Treasures in the Swamp based on ExpirationTime.
	// ExpirationTime is an int64 type timestamp. It's important to note that ExpirationTime is not unique;
	// multiple Treasures may have the same ExpirationTime. This type is only suitable for Swamps where Treasures have an ExpirationTime field.
	BeaconTypeExpirationTime
	// BeaconTypeUpdateTime is used to sort Treasures in the Swamp based on UpdateTime.
	// UpdateTime is an int64 type timestamp. It's important to note that UpdateTime is not unique;
	// multiple Treasures may have the same UpdateTime. This type is only suitable for Swamps where Treasures have an UpdateTime field.
	BeaconTypeUpdateTime
	BeaconTypeValueUint8
	BeaconTypeValueUint16
	BeaconTypeValueUint32
	BeaconTypeValueUint64
	BeaconTypeValueInt8
	BeaconTypeValueInt16
	BeaconTypeValueInt32
	// BeaconTypeValueInt64 represents sorting Treasures in the Swamp based on the content of ValueInt, not the key.
	// ValueInt is an int64 type value. It's important to note that ValueInt is not necessarily unique;
	// multiple Treasures may have the same ValueInt. This type is only suitable for Swamps where Treasures have a ValueInt field.
	BeaconTypeValueInt64

	BeaconTypeValueFloat32
	// BeaconTypeValueFloat64 represents sorting Treasures in the Swamp based on the content of ValueFloat, not the key.
	// ValueFloat is a float64 type value. It's important to note that ValueFloat is not necessarily unique;
	// multiple Treasures may have the same ValueFloat. This type is only suitable for Swamps where Treasures have a ValueFloat field.
	BeaconTypeValueFloat64
	// BeaconTypeValueString represents sorting Treasures in the Swamp based on the content of ValueString, not the key.
	// ValueString is a string type value. It's important to note that ValueString is not necessarily unique;
	// multiple Treasures may have the same ValueString. This type is only suitable for Swamps where Treasures have a ValueString field.
	BeaconTypeValueString
)

// BeaconOrder is used to define the sorting order for Beacons.
type BeaconOrder int

const (
	// IndexOrderAsc specifies ascending order for sorting Beacons.
	// It means sorting from the smallest value to the largest.
	IndexOrderAsc BeaconOrder = 1
	// IndexOrderDesc specifies descending order for sorting Beacons.
	// It means sorting from the largest value to the smallest.
	IndexOrderDesc BeaconOrder = 2
)

// Event represents an event that occurs in the Swamp, capturing changes to treasures and other relevant information.
//
// This structure is used to record and communicate events happening in the Swamp, such as the addition of a new treasure,
// modification of an existing treasure, or its deletion. It provides details about the event, including the swamp's name,
// the involved treasures (both new and modified/deleted), the event's timestamp, and the type of event that occurred.
//
// IMPORTANT: Events are automatically sent within the system, so the Head doesn't need to worry about sending the event. However,
// the Head can also subscribe to any event of any swamp, and upon subscription, it will receive this Event object.
//
// Fields:
//   - SwampName (name.Name): The name of the Swamp where the event occurred.
//   - Treasure (treasure.Treasure): The new treasure that was added to the Swamp. This field is relevant when the event
//     is related to adding a treasure.
//   - OldTreasure (treasure.Treasure): The treasure itself that was modified or deleted. This field is relevant when
//     the event is related to modifying or deleting a treasure.
//   - EventTime (int64): The time of the event in Unix time (milliseconds).
//   - StatusType (TreasureStatus): The type of the event that occurred, which can indicate whether it was a creation,
//     modification, deletion, or no change to a treasure.
//
// Use-cases:
// 1. Create a realtime chat application where users can see when other users join or leave the chat room or send messages.
// 1. Logging and tracking events in the Swamp.
// 2. Providing detailed information about changes to treasures and their timestamps.
type Event struct {
	SwampName       name.Name               // name of the swamp
	Treasure        treasure.Treasure       // the new treasure that is added to the swamp
	OldTreasure     treasure.Treasure       // the treasure itself that is modified or deleted
	DeletedTreasure treasure.Treasure       // the treasure that is deleted
	EventTime       int64                   // the time of the event in unix time (millisecond)
	StatusType      treasure.TreasureStatus // type of the event that is happened
}

// Info is a structure used to retrieve real-time information about a Swamp, specifically the count of treasures it contains.
//
// This structure allows subscribers to obtain the number of treasures within a given Swamp. Real-time counts of treasures
// can be useful in various scenarios, such as when building a dashboard to display the number of treasures in a Swamp.
//
// Fields:
// - SwampName (name.Name): The name of the Swamp for which the treasure count is being provided.
// - AllElements (uint64): The total number of treasures present in the Swamp represented by SwampName.
//
// Use-cases:
// 1. Real-time monitoring of the number of treasures within a Swamp.
// 2. Displaying treasure counts on dashboards or user interfaces.
type Info struct {
	SwampName   name.Name
	AllElements uint64
}

type swamp struct {
	mu              sync.RWMutex
	flushMu         sync.Mutex // serialises the flushes of the write buffer (fileWriterHandler)
	closeWriteMutex sync.Mutex // mutex for the closeWrite function
	closeMutex      sync.Mutex // mutex for the close function
	beaconBuildMu   sync.Mutex // serializes lazy read-beacon builds (buildBeacon)
	destroyed       bool       // guarded by closeMutex; true once a teardown that deletes the files has begun
	// closeOwnsTeardown is guarded by closeMutex; true once a close path
	// (Close, the idle eviction or DestroyIfEmpty) won markClosing. An
	// explicit Destroy then waits for that teardown instead of running a
	// second one next to it.
	closeOwnsTeardown bool
	// closeRequested is guarded by closeMutex; set by a Close that found
	// another close path owning the teardown. DestroyIfEmpty then never
	// aborts its teardown (abortTeardownIfWritten): the Close (GracefulStop,
	// an explicit close) relies on that teardown to close the swamp.
	closeRequested bool
	// teardownAborted is guarded by closeMutex. DestroyIfEmpty closes it (and
	// puts a new channel in its place) when it aborts its teardown of an
	// in-memory swamp, so the callers waiting for that teardown wake up and
	// find the instance alive again.
	teardownAborted chan struct{}
	// emptiedByDelete is 1 once a delete removed a treasure from this
	// instance. A close that finds such a swamp empty removes its files
	// instead of flushing them (see destroyIfEmptied).
	emptiedByDelete int32
	// closeVigilDeadline (UnixNano, 0 = none) limits how long a close waits
	// for the active vigils; set by CloseWithVigilDeadline (GracefulStop).
	closeVigilDeadline int64
	createMu           sync.Mutex // serializes CreateTreasure to prevent dual-creation races

	// capMu serialises Cap-bearing state-mutating operations
	// (ShiftMatching with Cap, PatchExpired with Cap) on this swamp.
	// Without it, two concurrent Cap-bearing callers can both observe
	// the same currentMatching value under the beacon mu and each
	// claim up to (MaxMatching - currentMatching) records, breaching
	// the cap. The beacon mu alone is insufficient because Cap-bearing
	// ops release it before applying per-treasure mutations that move
	// records into the cap-filter set. Non-Cap ops do not acquire
	// capMu, so existing throughput is unaffected.
	capMu sync.Mutex

	// creatingTreasures tracks treasures that have been created via CreateTreasure but not yet
	// persisted (no Save call). Concurrent CreateTreasure calls for the same key must return the
	// same in-flight treasure object so that subsequent guarded operations serialize correctly.
	creatingTreasures sync.Map // key string -> treasure.Treasure

	vigil.Vigil

	goRoutineContext           context.Context // context for the goroutines
	goRoutineCancelFunction    context.CancelFunc
	isInformationSendingActive int32 // if the swamp is sending information to the client
	isEventSendingActive       int32 // if the swamp is sending events to the client

	// -------------------  the following fields are used for setting up the swamp -------------------
	name name.Name // unique name of the swamp
	// -------------------  the following fields are used for the ordered lists -------------------
	// beaconKey is the main index of the swamp.
	// this is an ordered index by the creation time of the Treasures
	beaconKey beacon.Beacon // this is the main index of the swamp.

	closeAfterIdle      time.Duration // the minimum time that the swamp is in the memory
	lastInteractionTime int64         // the last time that the swamp is interacted with the client
	writeInterval       time.Duration // the interval that the swamp writes the Treasures to the chroniclerInterface

	// all beaconKey are sorted by the following fields
	keyBeaconASC             beacon.Beacon // ordered list of the Treasures by the ascendant BeaconKey field
	keyBeaconDESC            beacon.Beacon // ordered list of the Treasures by the descendant BeaconKey field
	expirationTimeBeaconASC  beacon.Beacon // ordered list of the Treasures by the ascendant ExpirationTime field
	expirationTimeBeaconDESC beacon.Beacon // ordered list of the Treasures by the descendant ExpirationTime field
	creationTimeBeaconASC    beacon.Beacon // ordered list of the Treasures by the ascendant CreatedAt field
	creationTimeBeaconDESC   beacon.Beacon // ordered list of the Treasures by the descendant CreatedAt field
	updateTimeBeaconASC      beacon.Beacon // ordered list of the Treasures by the ascendant UpdatedAt field
	updateTimeBeaconDESC     beacon.Beacon // ordered list of the Treasures by the descendant UpdatedAt field

	// valueIndexes holds one ASC/DESC index pair per value type, created on
	// the first read by that type (valueIndex) and kept up by the incremental
	// maintenance once built. A slot stays nil, costing no memory, for a type
	// nobody reads by. (Every value type used to share one pair, re-sorted by
	// a read with another type: a reader of one type could get the order of
	// another, and inserts were sorted by the last type read.)
	valueIndexes [valueIndexSlots]atomic.Pointer[indexPair]

	// -------------------  the following fields are used for the unordered list -------------------
	// treasuresWaitingForWriter just the key of the treasures that are waiting for the writer to write them to the chroniclerInterface
	// because we need to check the existence of the treasure in the treasuresForWriter list
	treasuresWaitingForWriter beacon.Beacon

	chroniclerInterface chronicler.Chronicler // the chroniclerInterface that the swamp is using

	// -------------------  the following fields are used for the closing -------------------
	closing int32 // will be 1 if the swamp is closing

	isFilesystemWritingActive int32 // if the swamp is writing to the filesystem

	swampEventCallback func(event *Event) // the callback function that is called when an event is happened in the swamp
	swampInfoCallback  func(info *Info)   // the callback function that is called when the swamp info is requested
	swampCloseCallback func(n name.Name)  // the callback function that is called when the swamp is closed

	inMemorySwamp int32 // if the swamp is an in-memory swamp we don't write it to the filesystem

	metadataInterface metadata.Metadata // the metadata interface that the swamp is using

	// Auto-built field-bucket indexes. The map is nil until the first
	// LookupByBucket* call registers a bucket for some field path. Per
	// bucket lifecycle: registered with buildInFlight=1 → snapshot →
	// BuildEquality → DrainPending (which atomically clears the flag).
	// Lock order: bucketsMu → bucket.mu → bucket.pendingMu. See the
	// bucket package for the in-bucket lock contract.
	buckets   map[string]bucket.Bucket
	bucketsMu sync.RWMutex
}

type FilesystemSettings struct {
	ChroniclerInterface chronicler.Chronicler
	WriteInterval       time.Duration
}

// New creates a new swamp object.
//
// If the swamp's files cannot be loaded, New logs the error and returns the
// swamp anyway, empty, with a chronicler that refuses to write or delete the
// files. Hydra uses Open instead, which refuses such a swamp.
func New(name name.Name, closeAfterIdle time.Duration, filesystemSettings *FilesystemSettings,
	swampEventCallback func(event *Event), swampInfoCallback func(info *Info), swampCloseCallback func(n name.Name),
	metadataInterface metadata.Metadata) Swamp {

	s, _ := newSwamp(name, closeAfterIdle, filesystemSettings, swampEventCallback, swampInfoCallback, swampCloseCallback, metadataInterface, false)
	return s
}

// Open creates a new swamp object like New, but returns an error (wrapping
// chronicler.ErrSwampLoadFailed) and no swamp when the swamp's files exist but
// cannot be loaded completely and correctly. Such a swamp must never be
// served: it would look empty, and a write plus a delete would remove its
// file with all its data. Nothing is started and the files are left as they
// are.
func Open(name name.Name, closeAfterIdle time.Duration, filesystemSettings *FilesystemSettings,
	swampEventCallback func(event *Event), swampInfoCallback func(info *Info), swampCloseCallback func(n name.Name),
	metadataInterface metadata.Metadata) (Swamp, error) {

	return newSwamp(name, closeAfterIdle, filesystemSettings, swampEventCallback, swampInfoCallback, swampCloseCallback, metadataInterface, true)
}

func newSwamp(name name.Name, closeAfterIdle time.Duration, filesystemSettings *FilesystemSettings,
	swampEventCallback func(event *Event), swampInfoCallback func(info *Info), swampCloseCallback func(n name.Name),
	metadataInterface metadata.Metadata, failOnLoadError bool) (Swamp, error) {

	s := &swamp{
		name:                name,
		lastInteractionTime: time.Now().UnixNano(),
		Vigil:               vigil.New(),
		swampEventCallback:  swampEventCallback,
		swampInfoCallback:   swampInfoCallback,
		swampCloseCallback:  swampCloseCallback,
		closeAfterIdle:      closeAfterIdle,
		metadataInterface:   metadataInterface,
	}

	/// IMPORTANT the w.expirationTimeBeaconASC will be nil if orderType is unordered!!!!
	s.beaconKey = beacon.New()

	if filesystemSettings == nil {
		// the swamp is an IN-Memory swamp
		atomic.StoreInt32(&s.inMemorySwamp, 1)
	} else {
		// the swamp is permanent swamp. The data will be written to the filesystem and loaded from the filesystem
		s.writeInterval = filesystemSettings.WriteInterval
		atomic.StoreInt32(&s.inMemorySwamp, 0)
		s.chroniclerInterface = filesystemSettings.ChroniclerInterface
		// regisztráljuk a chroniclerInterface-be azt a funkciót, amit a chronicler akkor hív meg, amikor
		// filepointer eseemény történik, azaz a chronicler vissza akarja küldeni, hogy melyik Treasure-nak mi lett
		// a filepointer-e
		s.chroniclerInterface.RegisterFilePointerFunction(s.FilePointerCallbackFunction)
		// load the swamp from the chroniclerInterface while the swamp is created
		s.chroniclerInterface.RegisterSaveFunction(s.SaveFunction)
		// Wire the live-count callback so the V2 chronicler can do O(1)
		// fragmentation checks during Write()/Close() and trigger inline
		// compaction without re-scanning the file. Must be wired before
		// any Write() — Load() does not need it (it uses its own loaded index).
		s.chroniclerInterface.RegisterLiveCountFunction(s.beaconKey.Count)
		// The swamp is Permanent-Type so we need to load the data from the filesystem.
		// A failed load must never look like an empty swamp.
		if err := s.chroniclerInterface.Load(s.beaconKey); err != nil {
			slog.Error("swamp files cannot be loaded; the swamp is not served and its files are left untouched",
				"swampName", name.Get(),
				"path", s.chroniclerInterface.GetSwampAbsPath(),
				"error", err)
			if failOnLoadError {
				return nil, err
			}
		}
	}

	s.goRoutineContext, s.goRoutineCancelFunction = context.WithCancel(context.Background())
	s.teardownAborted = make(chan struct{})

	s.keyBeaconASC = beacon.New()
	s.keyBeaconASC.SetIsOrdered(true)
	s.keyBeaconDESC = beacon.New()
	s.keyBeaconDESC.SetIsOrdered(true)

	s.expirationTimeBeaconASC = beacon.New()
	s.expirationTimeBeaconASC.SetIsOrdered(true)
	s.expirationTimeBeaconDESC = beacon.New()
	s.expirationTimeBeaconDESC.SetIsOrdered(true)

	s.creationTimeBeaconASC = beacon.New()
	s.creationTimeBeaconASC.SetIsOrdered(true)
	s.creationTimeBeaconDESC = beacon.New()
	s.creationTimeBeaconDESC.SetIsOrdered(true)

	s.updateTimeBeaconASC = beacon.New()
	s.updateTimeBeaconASC.SetIsOrdered(true)
	s.updateTimeBeaconDESC = beacon.New()
	s.updateTimeBeaconDESC.SetIsOrdered(true)

	// create beacon for the treasuresWaitingForWriter
	s.treasuresWaitingForWriter = beacon.New()
	// the treasuresWaitingForWriter is not ordered, because the ordering is not important here
	s.treasuresWaitingForWriter.SetIsOrdered(false)

	// Initiates monitoring of swamp write, close, and new filename events.
	// Do not start the autow-riter if the writeInterval is 0 because it means the swamp is a simple in-memory swamp or
	// we want to flush the data to the filesystem immediately.
	if atomic.LoadInt32(&s.inMemorySwamp) == 0 && s.writeInterval > 0 {
		go s.startWriteListener()
	}

	go s.startCloseListener()

	return s, nil

}

func (s *swamp) GetMetadata() metadata.Metadata {
	return s.metadataInterface
}

type IncrementUInt8Condition struct {
	RelationalOperator RelationalOperator
	Value              uint8
}
type IncrementUInt16Condition struct {
	RelationalOperator RelationalOperator
	Value              uint16
}
type IncrementUInt32Condition struct {
	RelationalOperator RelationalOperator
	Value              uint32
}
type IncrementUInt64Condition struct {
	RelationalOperator RelationalOperator
	Value              uint64
}
type IncrementInt8Condition struct {
	RelationalOperator RelationalOperator
	Value              int8
}
type IncrementInt16Condition struct {
	RelationalOperator RelationalOperator
	Value              int16
}
type IncrementInt32Condition struct {
	RelationalOperator RelationalOperator
	Value              int32
}

type IncrementInt64Condition struct {
	RelationalOperator RelationalOperator
	Value              int64
}

type RelationalOperator int

const (
	RelationalOperatorEqual              RelationalOperator = 1
	RelationalOperatorNotEqual           RelationalOperator = 2
	RelationalOperatorGreaterThan        RelationalOperator = 3
	RelationalOperatorGreaterThanOrEqual RelationalOperator = 4
	RelationalOperatorLessThan           RelationalOperator = 5
	RelationalOperatorLessThanOrEqual    RelationalOperator = 6
)

type IncrementMetadataRequest struct {
	SetCreatedAt bool      // indicates if we need to update the SetCreatedAt field to the actual time
	CreatedBy    string    // indicates to set the CreatedBy field to this value
	SetUpdatedAt bool      // indicates if we need to update the SetUpdatedAt field to the actual time
	UpdatedBy    string    // indicates to set the UpdatedBy field to this value
	ExpiredAt    time.Time // indicates to set the ExpiredAt field to this value
}

type IncrementMetadataResponse struct {
	CreatedAt time.Time // Optional - The time when the treasure was created
	CreatedBy string    // Optional - The user who created the treasure
	UpdatedAt time.Time // Optional - The time when the treasure was last updated
	UpdatedBy string    // Optional - The user who last updated the treasure
	ExpiredAt time.Time // Optional - The time when the treasure will expire
}

func (s *swamp) setMetaForIncrement(treasureObj treasure.Treasure, guardID guard.ID, meta *IncrementMetadataRequest) {
	// ha a treasure nem létezett, akkor beállítjuk a metaadatokat, ha vannak
	if meta.SetCreatedAt {
		treasureObj.SetCreatedAt(guardID, time.Now().UTC())
	}
	if meta.CreatedBy != "" {
		treasureObj.SetCreatedBy(guardID, meta.CreatedBy)
	}
	if meta.SetUpdatedAt {
		treasureObj.SetModifiedAt(guardID, time.Now().UTC())
	}
	if meta.UpdatedBy != "" {
		treasureObj.SetModifiedBy(guardID, meta.UpdatedBy)
	}
	if !meta.ExpiredAt.IsZero() {
		treasureObj.SetExpirationTime(guardID, meta.ExpiredAt)
	}
}

func (s *swamp) createMetaForIncrementResponse(treasureObj treasure.Treasure) *IncrementMetadataResponse {

	// create a new metadata response
	metaResponse := &IncrementMetadataResponse{}

	isSet := false
	if treasureObj.GetCreatedAt() != 0 {
		isSet = true
		metaResponse.CreatedAt = time.Unix(0, treasureObj.GetCreatedAt())
	}
	if treasureObj.GetCreatedBy() != "" {
		isSet = true
		metaResponse.CreatedBy = treasureObj.GetCreatedBy()
	}
	if treasureObj.GetModifiedAt() != 0 {
		isSet = true
		metaResponse.UpdatedAt = time.Unix(0, treasureObj.GetModifiedAt())
	}
	if treasureObj.GetModifiedBy() != "" {
		isSet = true
		metaResponse.UpdatedBy = treasureObj.GetModifiedBy()
	}
	if treasureObj.GetExpirationTime() != 0 {
		isSet = true
		metaResponse.ExpiredAt = time.Unix(0, treasureObj.GetExpirationTime())
	}

	if !isSet {
		// if no metadata is set, return nil
		return nil
	}

	return metaResponse

}

func (s *swamp) IncrementUint8(key string, i uint8, condition *IncrementUInt8Condition, metadataRequestIfNotExist *IncrementMetadataRequest, metadataRequestIfExist *IncrementMetadataRequest) (newValue uint8, incremented bool, metadataResponse *IncrementMetadataResponse, err error) {

	// get-or-create the treasure for this key and acquire its guard before inspecting or
	// mutating it. The existence/type check must happen inside the guard: another goroutine
	// can publish the treasure into the beacon before the guard is taken. Without the
	// in-guard re-check, the "new treasure" branch would call SetContentXxx(0) on a treasure
	// that already holds a value, silently resetting the counter and corrupting return values.
	// GuardLiveTreasure also makes sure the guarded object is still the live one: a delete
	// plus a re-create of the key while this call waited would otherwise make the increment
	// start from the detached object and be lost.
	treasureObj, guardID, err := GuardLiveTreasure(s, key)
	if err != nil {
		return 0, false, nil, err
	}
	defer treasureObj.ReleaseTreasureGuard(guardID)

	switch treasureObj.GetContentType() {
	case treasure.ContentTypeVoid:
		treasureObj.SetContentUint8(guardID, 0)
		if metadataRequestIfNotExist != nil {
			s.setMetaForIncrement(treasureObj, guardID, metadataRequestIfNotExist)
		}
	case treasure.ContentTypeUint8:
		if metadataRequestIfExist != nil {
			s.setMetaForIncrement(treasureObj, guardID, metadataRequestIfExist)
		}
	default:
		return 0, false, nil, errors.New(ErrorValueIsNotInt)
	}

	// lekérdezzük a jelenlegi integer értékét a treasure-nek
	contentInt, err := treasureObj.GetContentUint8()
	if err != nil {
		return 0, false, nil, errors.New(ErrorValueIsNotInt)
	}

	// ellenőrizzük a feltételt, ha van megadva
	if condition != nil {
		switch condition.RelationalOperator {
		case RelationalOperatorEqual:
			if contentInt != condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorNotEqual:
			if contentInt == condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorGreaterThan:
			if contentInt <= condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorGreaterThanOrEqual:
			if contentInt < condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorLessThan:
			if contentInt >= condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorLessThanOrEqual:
			if contentInt > condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		}
	}

	// increment or decrement the value
	contentInt += i
	// create new value
	treasureObj.SetContentUint8(guardID, contentInt)
	// save the treasure
	treasureObj.Save(guardID)

	// visszaadjuk az új értéket és hogy incrementálva lett-e
	return contentInt, true, s.createMetaForIncrementResponse(treasureObj), nil

}

func (s *swamp) IncrementUint16(key string, i uint16, condition *IncrementUInt16Condition, metadataRequestIfNotExist *IncrementMetadataRequest, metadataRequestIfExist *IncrementMetadataRequest) (newValue uint16, incremented bool, metadataResponse *IncrementMetadataResponse, err error) {

	// get-or-create the treasure for this key. See IncrementUint8 for the rationale behind the
	// in-guard re-check that follows.
	treasureObj, guardID, err := GuardLiveTreasure(s, key)
	if err != nil {
		return 0, false, nil, err
	}
	defer treasureObj.ReleaseTreasureGuard(guardID)

	switch treasureObj.GetContentType() {
	case treasure.ContentTypeVoid:
		treasureObj.SetContentUint16(guardID, 0)
		if metadataRequestIfNotExist != nil {
			s.setMetaForIncrement(treasureObj, guardID, metadataRequestIfNotExist)
		}
	case treasure.ContentTypeUint16:
		if metadataRequestIfExist != nil {
			s.setMetaForIncrement(treasureObj, guardID, metadataRequestIfExist)
		}
	default:
		return 0, false, nil, errors.New(ErrorValueIsNotInt)
	}

	// lekérdezzük a jelenlegi integer értékét a treasure-nek
	contentInt, err := treasureObj.GetContentUint16()
	if err != nil {
		return 0, false, nil, errors.New(ErrorValueIsNotInt)
	}

	// ellenőrizzük a feltételt, ha van megadva
	if condition != nil {
		switch condition.RelationalOperator {
		case RelationalOperatorEqual:
			if contentInt != condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorNotEqual:
			if contentInt == condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorGreaterThan:
			if contentInt <= condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorGreaterThanOrEqual:
			if contentInt < condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorLessThan:
			if contentInt >= condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorLessThanOrEqual:
			if contentInt > condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		}
	}

	// increment or decrement the value
	contentInt += i
	// beállítjuk az új értéket
	treasureObj.SetContentUint16(guardID, contentInt)
	// elmentjük a treasure-t
	treasureObj.Save(guardID)

	// visszaadjuk az új értéket és hogy incrementálva lett-e
	return contentInt, true, s.createMetaForIncrementResponse(treasureObj), nil

}
func (s *swamp) IncrementUint32(key string, i uint32, condition *IncrementUInt32Condition, metadataRequestIfNotExist *IncrementMetadataRequest, metadataRequestIfExist *IncrementMetadataRequest) (newValue uint32, incremented bool, metadataResponse *IncrementMetadataResponse, err error) {

	// get-or-create the treasure for this key. See IncrementUint8 for the rationale behind the
	// in-guard re-check that follows.
	treasureObj, guardID, err := GuardLiveTreasure(s, key)
	if err != nil {
		return 0, false, nil, err
	}
	defer treasureObj.ReleaseTreasureGuard(guardID)

	switch treasureObj.GetContentType() {
	case treasure.ContentTypeVoid:
		treasureObj.SetContentUint32(guardID, 0)
		if metadataRequestIfNotExist != nil {
			s.setMetaForIncrement(treasureObj, guardID, metadataRequestIfNotExist)
		}
	case treasure.ContentTypeUint32:
		if metadataRequestIfExist != nil {
			s.setMetaForIncrement(treasureObj, guardID, metadataRequestIfExist)
		}
	default:
		return 0, false, nil, errors.New(ErrorValueIsNotInt)
	}

	// lekérdezzük a jelenlegi integer értékét a treasure-nek
	contentInt, err := treasureObj.GetContentUint32()
	if err != nil {
		return 0, false, nil, errors.New(ErrorValueIsNotInt)
	}

	// ellenőrizzük a feltételt, ha van megadva
	if condition != nil {
		switch condition.RelationalOperator {
		case RelationalOperatorEqual:
			if contentInt != condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorNotEqual:
			if contentInt == condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorGreaterThan:
			if contentInt <= condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorGreaterThanOrEqual:
			if contentInt < condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorLessThan:
			if contentInt >= condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorLessThanOrEqual:
			if contentInt > condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		}
	}

	// increment or decrement the value
	contentInt += i
	// beállítjuk az új értéket
	treasureObj.SetContentUint32(guardID, contentInt)
	// elmentjük a treasure-t
	treasureObj.Save(guardID)

	// visszaadjuk az új értéket és hogy incrementálva lett-e
	return contentInt, true, s.createMetaForIncrementResponse(treasureObj), nil

}
func (s *swamp) IncrementUint64(key string, i uint64, condition *IncrementUInt64Condition, metadataRequestIfNotExist *IncrementMetadataRequest, metadataRequestIfExist *IncrementMetadataRequest) (newValue uint64, incremented bool, metadataResponse *IncrementMetadataResponse, err error) {
	// get-or-create the treasure for this key. See IncrementUint8 for the rationale behind the
	// in-guard re-check that follows.
	treasureObj, guardID, err := GuardLiveTreasure(s, key)
	if err != nil {
		return 0, false, nil, err
	}
	defer treasureObj.ReleaseTreasureGuard(guardID)

	switch treasureObj.GetContentType() {
	case treasure.ContentTypeVoid:
		treasureObj.SetContentUint64(guardID, 0)
		if metadataRequestIfNotExist != nil {
			s.setMetaForIncrement(treasureObj, guardID, metadataRequestIfNotExist)
		}
	case treasure.ContentTypeUint64:
		if metadataRequestIfExist != nil {
			s.setMetaForIncrement(treasureObj, guardID, metadataRequestIfExist)
		}
	default:
		return 0, false, nil, errors.New(ErrorValueIsNotInt)
	}

	// lekérdezzük a jelenlegi integer értékét a treasure-nek
	contentInt, err := treasureObj.GetContentUint64()
	if err != nil {
		return 0, false, nil, errors.New(ErrorValueIsNotInt)
	}

	// ellenőrizzük a feltételt, ha van megadva
	if condition != nil {
		switch condition.RelationalOperator {
		case RelationalOperatorEqual:
			if contentInt != condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorNotEqual:
			if contentInt == condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorGreaterThan:
			if contentInt <= condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorGreaterThanOrEqual:
			if contentInt < condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorLessThan:
			if contentInt >= condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorLessThanOrEqual:
			if contentInt > condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		}
	}

	// increment or decrement the value
	contentInt += i
	// beállítjuk az új értéket
	treasureObj.SetContentUint64(guardID, contentInt)
	// elmentjük a treasure-t
	treasureObj.Save(guardID)

	// visszaadjuk az új értéket és hogy incrementálva lett-e
	return contentInt, true, s.createMetaForIncrementResponse(treasureObj), nil
}
func (s *swamp) IncrementInt8(key string, i int8, condition *IncrementInt8Condition, metadataRequestIfNotExist *IncrementMetadataRequest, metadataRequestIfExist *IncrementMetadataRequest) (newValue int8, incremented bool, metadataResponse *IncrementMetadataResponse, err error) {

	// get-or-create the treasure for this key. See IncrementUint8 for the rationale behind the
	// in-guard re-check that follows.
	treasureObj, guardID, err := GuardLiveTreasure(s, key)
	if err != nil {
		return 0, false, nil, err
	}
	defer treasureObj.ReleaseTreasureGuard(guardID)

	switch treasureObj.GetContentType() {
	case treasure.ContentTypeVoid:
		treasureObj.SetContentInt8(guardID, 0)
		if metadataRequestIfNotExist != nil {
			s.setMetaForIncrement(treasureObj, guardID, metadataRequestIfNotExist)
		}
	case treasure.ContentTypeInt8:
		if metadataRequestIfExist != nil {
			s.setMetaForIncrement(treasureObj, guardID, metadataRequestIfExist)
		}
	default:
		return 0, false, nil, errors.New(ErrorValueIsNotInt)
	}

	// lekérdezzük a jelenlegi integer értékét a treasure-nek
	contentInt, err := treasureObj.GetContentInt8()
	if err != nil {
		return 0, false, nil, errors.New(ErrorValueIsNotInt)
	}

	// ellenőrizzük a feltételt, ha van megadva
	if condition != nil {
		switch condition.RelationalOperator {
		case RelationalOperatorEqual:
			if contentInt != condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorNotEqual:
			if contentInt == condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorGreaterThan:
			if contentInt <= condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorGreaterThanOrEqual:
			if contentInt < condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorLessThan:
			if contentInt >= condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorLessThanOrEqual:
			if contentInt > condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		}
	}

	// increment or decrement the value
	contentInt += i
	// beállítjuk az új értéket
	treasureObj.SetContentInt8(guardID, contentInt)
	// elmentjük a treasure-t
	treasureObj.Save(guardID)

	// visszaadjuk az új értéket és hogy incrementálva lett-e
	return contentInt, true, s.createMetaForIncrementResponse(treasureObj), nil

}
func (s *swamp) IncrementInt16(key string, i int16, condition *IncrementInt16Condition, metadataRequestIfNotExist *IncrementMetadataRequest, metadataRequestIfExist *IncrementMetadataRequest) (newValue int16, incremented bool, metadataResponse *IncrementMetadataResponse, err error) {
	// get-or-create the treasure for this key. See IncrementUint8 for the rationale behind the
	// in-guard re-check that follows.
	treasureObj, guardID, err := GuardLiveTreasure(s, key)
	if err != nil {
		return 0, false, nil, err
	}
	defer treasureObj.ReleaseTreasureGuard(guardID)

	switch treasureObj.GetContentType() {
	case treasure.ContentTypeVoid:
		treasureObj.SetContentInt16(guardID, 0)
		if metadataRequestIfNotExist != nil {
			s.setMetaForIncrement(treasureObj, guardID, metadataRequestIfNotExist)
		}
	case treasure.ContentTypeInt16:
		if metadataRequestIfExist != nil {
			s.setMetaForIncrement(treasureObj, guardID, metadataRequestIfExist)
		}
	default:
		return 0, false, nil, errors.New(ErrorValueIsNotInt)
	}

	// lekérdezzük a jelenlegi integer értékét a treasure-nek
	contentInt, err := treasureObj.GetContentInt16()
	if err != nil {
		return 0, false, nil, errors.New(ErrorValueIsNotInt)
	}

	// ellenőrizzük a feltételt, ha van megadva
	if condition != nil {
		switch condition.RelationalOperator {
		case RelationalOperatorEqual:
			if contentInt != condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorNotEqual:
			if contentInt == condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorGreaterThan:
			if contentInt <= condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorGreaterThanOrEqual:
			if contentInt < condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorLessThan:
			if contentInt >= condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorLessThanOrEqual:
			if contentInt > condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		}
	}

	// increment or decrement the value
	contentInt += i
	// beállítjuk az új értéket
	treasureObj.SetContentInt16(guardID, contentInt)
	// elmentjük a treasure-t
	treasureObj.Save(guardID)

	// visszaadjuk az új értéket és hogy incrementálva lett-e
	return contentInt, true, s.createMetaForIncrementResponse(treasureObj), nil
}
func (s *swamp) IncrementInt32(key string, i int32, condition *IncrementInt32Condition, metadataRequestIfNotExist *IncrementMetadataRequest, metadataRequestIfExist *IncrementMetadataRequest) (newValue int32, incremented bool, metadataResponse *IncrementMetadataResponse, err error) {

	// get-or-create the treasure for this key. See IncrementUint8 for the rationale behind the
	// in-guard re-check that follows.
	treasureObj, guardID, err := GuardLiveTreasure(s, key)
	if err != nil {
		return 0, false, nil, err
	}
	defer treasureObj.ReleaseTreasureGuard(guardID)

	switch treasureObj.GetContentType() {
	case treasure.ContentTypeVoid:
		treasureObj.SetContentInt32(guardID, 0)
		if metadataRequestIfNotExist != nil {
			s.setMetaForIncrement(treasureObj, guardID, metadataRequestIfNotExist)
		}
	case treasure.ContentTypeInt32:
		if metadataRequestIfExist != nil {
			s.setMetaForIncrement(treasureObj, guardID, metadataRequestIfExist)
		}
	default:
		return 0, false, nil, errors.New(ErrorValueIsNotInt)
	}

	// lekérdezzük a jelenlegi integer értékét a treasure-nek
	contentInt, err := treasureObj.GetContentInt32()
	if err != nil {
		return 0, false, nil, errors.New(ErrorValueIsNotInt)
	}

	// ellenőrizzük a feltételt, ha van megadva
	if condition != nil {
		switch condition.RelationalOperator {
		case RelationalOperatorEqual:
			if contentInt != condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorNotEqual:
			if contentInt == condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorGreaterThan:
			if contentInt <= condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorGreaterThanOrEqual:
			if contentInt < condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorLessThan:
			if contentInt >= condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorLessThanOrEqual:
			if contentInt > condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		}
	}

	// increment or decrement the value
	contentInt += i
	// beállítjuk az új értéket
	treasureObj.SetContentInt32(guardID, contentInt)
	// elmentjük a treasure-t
	treasureObj.Save(guardID)

	// visszaadjuk az új értéket és hogy incrementálva lett-e
	return contentInt, true, s.createMetaForIncrementResponse(treasureObj), nil
}

func (s *swamp) IncrementInt64(key string, i int64, condition *IncrementInt64Condition, metadataRequestIfNotExist *IncrementMetadataRequest, metadataRequestIfExist *IncrementMetadataRequest) (newValue int64, incremented bool, metadataResponse *IncrementMetadataResponse, err error) {

	// get-or-create the treasure for this key. See IncrementUint8 for the rationale behind the
	// in-guard re-check that follows.
	treasureObj, guardID, err := GuardLiveTreasure(s, key)
	if err != nil {
		return 0, false, nil, err
	}
	defer treasureObj.ReleaseTreasureGuard(guardID)

	switch treasureObj.GetContentType() {
	case treasure.ContentTypeVoid:
		treasureObj.SetContentInt64(guardID, 0)
		if metadataRequestIfNotExist != nil {
			s.setMetaForIncrement(treasureObj, guardID, metadataRequestIfNotExist)
		}
	case treasure.ContentTypeInt64:
		if metadataRequestIfExist != nil {
			s.setMetaForIncrement(treasureObj, guardID, metadataRequestIfExist)
		}
	default:
		return 0, false, nil, errors.New(ErrorValueIsNotInt)
	}

	// lekérdezzük a jelenlegi integer értékét a treasure-nek
	contentInt, err := treasureObj.GetContentInt64()
	if err != nil {
		return 0, false, nil, errors.New(ErrorValueIsNotInt)
	}

	// ellenőrizzük a feltételt, ha van megadva
	if condition != nil {
		switch condition.RelationalOperator {
		case RelationalOperatorEqual:
			if contentInt != condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorNotEqual:
			if contentInt == condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorGreaterThan:
			if contentInt <= condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorGreaterThanOrEqual:
			if contentInt < condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorLessThan:
			if contentInt >= condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorLessThanOrEqual:
			if contentInt > condition.Value {
				return contentInt, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		}
	}

	// increment or decrement the value
	contentInt += i
	// beállítjuk az új értéket
	treasureObj.SetContentInt64(guardID, contentInt)
	// elmentjük a treasure-t
	treasureObj.Save(guardID)

	// visszaadjuk az új értéket és hogy incrementálva lett-e
	return contentInt, true, s.createMetaForIncrementResponse(treasureObj), nil

}

type IncrementFloat32Condition struct {
	RelationalOperator RelationalOperator
	Value              float32
}

type IncrementFloat64Condition struct {
	RelationalOperator RelationalOperator
	Value              float64
}

func (s *swamp) IncrementFloat32(key string, f float32, condition *IncrementFloat32Condition, metadataRequestIfNotExist *IncrementMetadataRequest, metadataRequestIfExist *IncrementMetadataRequest) (newValue float32, incremented bool, metadataResponse *IncrementMetadataResponse, err error) {

	// get-or-create the treasure for this key. See IncrementUint8 for the rationale behind the
	// in-guard re-check that follows.
	treasureObj, guardID, err := GuardLiveTreasure(s, key)
	if err != nil {
		return 0, false, nil, err
	}
	defer treasureObj.ReleaseTreasureGuard(guardID)

	switch treasureObj.GetContentType() {
	case treasure.ContentTypeVoid:
		treasureObj.SetContentFloat32(guardID, 0)
		if metadataRequestIfNotExist != nil {
			s.setMetaForIncrement(treasureObj, guardID, metadataRequestIfNotExist)
		}
	case treasure.ContentTypeFloat32:
		if metadataRequestIfExist != nil {
			s.setMetaForIncrement(treasureObj, guardID, metadataRequestIfExist)
		}
	default:
		return 0, false, nil, errors.New(ErrorValueIsNotFloat)
	}

	// get the float value and return an error if it fails
	contentFloat, err := treasureObj.GetContentFloat32()
	if err != nil {
		return 0, false, nil, errors.New(ErrorValueIsNotFloat)
	}

	// check the condition if provided
	if condition != nil {
		switch condition.RelationalOperator {
		case RelationalOperatorEqual:
			if contentFloat != condition.Value {
				return contentFloat, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorNotEqual:
			if contentFloat == condition.Value {
				return contentFloat, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorGreaterThan:
			if contentFloat <= condition.Value {
				return contentFloat, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorGreaterThanOrEqual:
			if contentFloat < condition.Value {
				return contentFloat, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorLessThan:
			if contentFloat >= condition.Value {
				return contentFloat, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorLessThanOrEqual:
			if contentFloat > condition.Value {
				return contentFloat, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		}
	}

	// increment or decrement the value
	contentFloat += f

	// set the new value
	treasureObj.SetContentFloat32(guardID, contentFloat)
	// save the treasure object
	treasureObj.Save(guardID)

	// return the new value and whether it was incremented
	return contentFloat, true, s.createMetaForIncrementResponse(treasureObj), nil

}

func (s *swamp) IncrementFloat64(key string, f float64, condition *IncrementFloat64Condition, metadataRequestIfNotExist *IncrementMetadataRequest, metadataRequestIfExist *IncrementMetadataRequest) (newValue float64, incremented bool, metadataResponse *IncrementMetadataResponse, err error) {

	// get-or-create the treasure for this key. See IncrementUint8 for the rationale behind the
	// in-guard re-check that follows.
	treasureObj, guardID, err := GuardLiveTreasure(s, key)
	if err != nil {
		return 0, false, nil, err
	}
	defer treasureObj.ReleaseTreasureGuard(guardID)

	switch treasureObj.GetContentType() {
	case treasure.ContentTypeVoid:
		treasureObj.SetContentFloat64(guardID, 0)
		if metadataRequestIfNotExist != nil {
			s.setMetaForIncrement(treasureObj, guardID, metadataRequestIfNotExist)
		}
	case treasure.ContentTypeFloat64:
		if metadataRequestIfExist != nil {
			s.setMetaForIncrement(treasureObj, guardID, metadataRequestIfExist)
		}
	default:
		return 0, false, nil, errors.New(ErrorValueIsNotFloat)
	}

	// get the float value and return an error if it fails
	contentFloat, err := treasureObj.GetContentFloat64()
	if err != nil {
		return 0, false, nil, errors.New(ErrorValueIsNotFloat)
	}

	// check the condition if provided
	if condition != nil {
		switch condition.RelationalOperator {
		case RelationalOperatorEqual:
			if contentFloat != condition.Value {
				return contentFloat, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorNotEqual:
			if contentFloat == condition.Value {
				return contentFloat, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorGreaterThan:
			if contentFloat <= condition.Value {
				return contentFloat, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorGreaterThanOrEqual:
			if contentFloat < condition.Value {
				return contentFloat, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorLessThan:
			if contentFloat >= condition.Value {
				return contentFloat, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		case RelationalOperatorLessThanOrEqual:
			if contentFloat > condition.Value {
				return contentFloat, false, s.createMetaForIncrementResponse(treasureObj), nil
			}
		}
	}

	// increment or decrement the value
	contentFloat += f

	// set the new value
	treasureObj.SetContentFloat64(guardID, contentFloat)
	// save the treasure object
	treasureObj.Save(guardID)

	// return the new value and whether it was incremented
	return contentFloat, true, s.createMetaForIncrementResponse(treasureObj), nil
}

func (s *swamp) GetBeacon(beaconType BeaconType, order BeaconOrder) beacon.Beacon {

	switch beaconType {
	case BeaconTypeCreationTime:
		s.buildBeacon(s.creationTimeBeaconASC, s.creationTimeBeaconDESC, BeaconTypeCreationTime)
		if order == IndexOrderAsc {
			return s.creationTimeBeaconASC
		}
		return s.creationTimeBeaconDESC
	case BeaconTypeExpirationTime:
		s.buildBeacon(s.expirationTimeBeaconASC, s.expirationTimeBeaconDESC, BeaconTypeExpirationTime)
		if order == IndexOrderAsc {
			return s.expirationTimeBeaconASC
		}
		return s.expirationTimeBeaconDESC
	case BeaconTypeUpdateTime:
		s.buildBeacon(s.updateTimeBeaconASC, s.updateTimeBeaconDESC, BeaconTypeUpdateTime)
		if order == IndexOrderAsc {
			return s.updateTimeBeaconASC
		}
		return s.updateTimeBeaconDESC
	case BeaconTypeValueUint8, BeaconTypeValueUint16, BeaconTypeValueUint32, BeaconTypeValueUint64,
		BeaconTypeValueInt8, BeaconTypeValueInt16, BeaconTypeValueInt32, BeaconTypeValueInt64,
		BeaconTypeValueFloat32, BeaconTypeValueFloat64, BeaconTypeValueString:
		p := s.valueIndex(beaconType)
		s.buildBeacon(p.asc, p.desc, beaconType)
		if order == IndexOrderAsc {
			return p.asc
		}
		return p.desc
	case BeaconTypeKey:
		s.buildBeacon(s.keyBeaconASC, s.keyBeaconDESC, BeaconTypeKey)
		if order == IndexOrderAsc {
			return s.keyBeaconASC
		}
		return s.keyBeaconDESC
	default:
		return nil
	}

}

// WaitForGracefulClose this is a blocker function. Any thread can call this function to wait for the treasure to
// be successfully closed. This function will return nil if the treasure is successfully closed. Otherwise, it will
// return an error.
//
// It also returns nil when the swamp is not closing (any more): DestroyIfEmpty
// aborts its teardown of an in-memory swamp that a racing write filled again,
// and the instance then stays alive. The caller (SummonSwamp) looks the swamp
// up again and gets the live instance.
func (s *swamp) WaitForGracefulClose(ctx context.Context) error {

	aborted, closing := s.teardownWaitChannel()
	if !closing {
		return nil
	}

	select {
	case <-ctx.Done():
		// tha main context is done, we can not wait for the swamp to be closed
		return errors.New("context is done")
	case <-s.goRoutineContext.Done():
		// the swamp is closed successfully
		return nil
	case <-aborted:
		// the teardown was aborted, the instance is alive again
		return nil
	}

}

// teardownWaitChannel returns the channel that is closed if the current
// teardown is aborted, and whether the swamp is closing at all. A caller that
// waits for the teardown selects on it next to goRoutineContext.Done().
func (s *swamp) teardownWaitChannel() (<-chan struct{}, bool) {
	s.closeMutex.Lock()
	defer s.closeMutex.Unlock()
	return s.teardownAborted, atomic.LoadInt32(&s.closing) == 1
}

// waitForTeardownLocked waits for the teardown that owns this instance. The
// caller holds closeMutex and has seen the teardown owned; the lock is
// released for the wait and NOT re-taken. It reports true when the instance
// was torn down and false when DestroyIfEmpty aborted the teardown.
func (s *swamp) waitForTeardownLocked() bool {
	aborted := s.teardownAborted
	s.closeMutex.Unlock()
	select {
	case <-s.goRoutineContext.Done():
		return true
	case <-aborted:
		return false
	}
}

// CountTreasuresWaitingForWriter returns the number of treasures that are waiting for the writer to write them to the chroniclerInterface
func (s *swamp) CountTreasuresWaitingForWriter() int {
	return s.treasuresWaitingForWriter.Count()
}

// CreateTreasure creates a new Treasure object if it is not existing in the swamp or returns with the existing one.
//
// CreateTreasure is safe to call concurrently for the same key: a swamp-level mutex serializes the
// check-and-create step, and an in-flight tracker (creatingTreasures) ensures that callers racing
// during the brief window between treasure.New() and the first Save (which adds the treasure to
// beaconKey) all receive the same treasure object. Without this, concurrent IncrementXxx calls on
// a fresh key could each see beaconKey.Get == nil, build their own independent treasures, and lose
// updates when only one of those treasures ends up in the beacon.
func (s *swamp) CreateTreasure(key string) treasure.Treasure {

	s.createMu.Lock()
	defer s.createMu.Unlock()

	// return with the original treasure if it is existing in the beacon
	if treasureObj := s.beaconKey.Get(key); treasureObj != nil {
		return treasureObj
	}

	// if another goroutine already created an in-flight treasure for this key, reuse it
	if v, ok := s.creatingTreasures.Load(key); ok {
		return v.(treasure.Treasure)
	}

	t := treasure.New(s.SaveFunction)
	guardID := t.StartTreasureGuard(true, guard.BodyAuthID)
	t.BodySetKey(guardID, key)
	t.ReleaseTreasureGuard(guardID)

	s.creatingTreasures.Store(key, t)

	return t
}

// liveTreasureMaxAttempts bounds GuardLiveTreasure. A retry happens only when
// a delete and a re-create of the same key both completed while the caller
// waited for the guard, so even a hot key needs only a few.
const liveTreasureMaxAttempts = 1000

// ErrLiveTreasureKeepsChanging is returned by GuardLiveTreasure when the key's
// treasure was replaced on every attempt. Nothing was written; the caller may
// retry the whole operation.
var ErrLiveTreasureKeepsChanging = errors.New("the treasure of the key was replaced on every attempt while waiting for its guard, nothing written")

// TreasureCreator is the part of Swamp that GuardLiveTreasure needs.
type TreasureCreator interface {
	CreateTreasure(key string) treasure.Treasure
}

// GuardLiveTreasure returns the live treasure of key (an in-flight one from
// CreateTreasure when the key does not exist yet) with its guard held. The
// caller modifies and saves it under guardID and releases the guard.
//
// Taking a treasure from CreateTreasure and then waiting for its guard is not
// enough on its own: while the caller waits, a delete can detach the object
// from the swamp and another writer can re-create the key with a new object.
// A write into the detached object is lost (its Save finds the key taken by
// the new object and never puts the value into the live treasure), and a
// read-modify-write such as a slice push or an increment would start from the
// detached object's cleared content. So once the guard is held this checks
// that CreateTreasure still returns the same object and starts over with the
// live one otherwise. A detached object never passes the check (it is neither
// in the key beacon nor in-flight), and while the guard is held the live
// object cannot be detached (every delete takes the guard), so the check stays
// true until the caller releases it.
func GuardLiveTreasure(s TreasureCreator, key string) (treasure.Treasure, guard.ID, error) {
	for attempt := 0; attempt < liveTreasureMaxAttempts; attempt++ {
		treasureObj := s.CreateTreasure(key)
		guardID := treasureObj.StartTreasureGuard(true)
		if s.CreateTreasure(key) == treasureObj {
			return treasureObj, guardID, nil
		}
		// the object was detached while this call waited: retry with the live one
		treasureObj.ReleaseTreasureGuard(guardID)
	}
	return nil, 0, ErrLiveTreasureKeepsChanging
}

func (s *swamp) SaveFunction(t treasure.Treasure, guardID guard.ID) treasure.TreasureStatus {

	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())

	existedTreasureObj := s.beaconKey.Get(t.GetKey())
	// we must add the treasure to the treasuresWaitingForWriter index if it is not exists in the swamp
	// because this is means that the treasure is not written to the chroniclerInterface yet
	// and the treasure is totally new
	if existedTreasureObj == nil {

		// The caller got this object from CreateTreasure while it was live, and
		// a delete (DeleteTreasure or a shift) ran before the caller got the
		// guard. Saving it re-creates the key, so drop the delete marker, or the
		// writer would persist the new value as a delete entry.
		if t.GetDeletedAt() != 0 {
			t.BodyClearDeletion(guardID)
		}

		// If this key was recently deleted (e.g. via ShiftExpired), the old delete-marked
		// treasure may still be sitting in the write buffer. We must remove it first,
		// otherwise beacon.Add silently drops the new treasure (key already exists)
		// and only the OpDelete gets flushed — causing data loss after swamp reopen.
		//
		// Removing it also drops its pending delete entry. When the old treasure
		// is on disk, the new one takes over its file pointer: the next flush
		// then writes it as an update over the old row, and a delete of the new
		// one before that flush still writes the delete entry. Without this the
		// old row stayed live on disk and came back on the next load.
		if pending := s.treasuresWaitingForWriter.Get(t.GetKey()); pending != nil && pending != t {
			if fileName := pending.GetFileName(); fileName != nil && t.GetFileName() == nil {
				t.BodySetFileName(guardID, *fileName)
			}
		}
		s.treasuresWaitingForWriter.Delete(t.GetKey())

		// add the treasure to the treasuresWaitingForWriter index
		s.treasuresWaitingForWriter.Add(t)

		// add treasure to the beaconKey index
		s.beaconKey.Add(t)

		// the treasure is now visible via beaconKey, so it no longer needs the in-flight tracker
		s.creatingTreasures.Delete(t.GetKey())

		// add treasure to all other beacons if needed
		s.addTreasureToBeacons(t)
		// filed in every index by its current type: a type change made
		// before this first save must not re-file it on every later save
		t.ClearContentTypeChanged(guardID)
		// auto-built field-bucket indexes: must run AFTER beaconKey.Add
		// so the snapshot-vs-pending invariant in pkg bucket holds.
		s.notifyBucketsInsert(t)
		s.sendEventToHydra(t, nil, treasure.StatusNew)
		s.sendSwampInfo()

		// immediately write the treasure to the chroniclerInterface if the write interval is 0
		s.mu.RLock()
		wi := s.writeInterval
		inMem := s.inMemorySwamp
		s.mu.RUnlock()
		if wi == 0 && inMem == 0 {
			// treasure lock feloldása hogy a kírás azonnal történjen
			t.ReleaseTreasureGuard(guardID)
			// write the treasure to the chroniclerInterface
			s.fileWriterHandler(false)
		}

		// beállítjuk az utolsó módosítás dátumát a metában
		s.metadataInterface.SetUpdatedAt()

		// return with statusNew
		return treasure.StatusNew

	}

	// if the treasure is existing in the swamp, we need to check if it is modified or not
	if t.IsContentChanged() || t.IsContentTypeChanged() || t.IsExpirationTimeChanged() ||
		t.IsCreatedAtChanged() || t.IsCreatedByChanged() || t.IsDeletedAtChanged() ||
		t.IsDeletedByChanged() || t.IsModifiedAtChanged() || t.IsModifiedByChanged() {

		// if the content type changed...
		if t.IsContentTypeChanged() {
			// delete the treasure from the beacons
			s.deleteTreasureFromBeacons(t.GetKey())
			// add the treasure back to the beacons if the content type is not void
			if t.GetContentType() != treasure.ContentTypeVoid {
				s.addTreasureToBeacons(t)
			}
			// Re-filed everywhere by its new type; the flag is never reset
			// otherwise, so every later save of the treasure repeated this
			// delete + full re-sort of every built index. Cleared under the
			// guard the caller holds, before the guard is released below.
			t.ClearContentTypeChanged(guardID)
		} else {
			if t.IsExpirationTimeChanged() {
				s.refileExpirationTime(t)
			}
			s.refileChangedSortKeys(t)
		}

		// the treasure is modified, we need to add it to the swamp and write it to the chroniclerInterface
		s.treasuresWaitingForWriter.Add(t)

		// Auto-built field-bucket indexes care about body field values.
		// We notify on every modification path (content-type swap,
		// expiration-only, content-only, meta-only) and let each bucket
		// decide whether the indexed field actually moved — the cost is
		// one body decode per initialised bucket per Save, and the
		// alternative (gating here on IsContentChanged) would silently
		// miss patches that re-encode an unchanged body, or msgpack
		// edits that leave IsContentChanged false.
		s.notifyBucketsUpdate(t)

		// send the event to the hydra
		s.sendEventToHydra(t, existedTreasureObj, treasure.StatusModified)

		// immediately write the treasure to the chroniclerInterface if the write interval is 0
		s.mu.RLock()
		wi := s.writeInterval
		inMem := s.inMemorySwamp
		s.mu.RUnlock()
		if wi == 0 && inMem == 0 {
			// treasure lock feloldása hogy a kírás azonnal történjen
			t.ReleaseTreasureGuard(guardID)
			// write the treasure to the chroniclerInterface
			s.fileWriterHandler(false)
		}

		// beállítjuk az utolsó módosítás dátumát a metában
		s.metadataInterface.SetUpdatedAt()
		// return with statusModified
		return treasure.StatusModified

	}

	// nothing changed, we don't need to send events to the hydra
	return treasure.StatusSame

}

// ForceCompaction forces a full rewrite of the swamp's storage file.
func (s *swamp) ForceCompaction() error {
	if atomic.LoadInt32(&s.inMemorySwamp) == 1 {
		return nil // in-memory swamps have no file to compact
	}
	// Compaction rewrites the whole file: it counts as a flush for the
	// process-wide disk-write cap.
	var err error
	flushlimit.Do(func() {
		err = s.chroniclerInterface.ForceCompaction()
	})
	return err
}

// Close closes the swamp (write all waiting treasures to the chroniclerInterface) and stops all goroutines inside the swamp
// Sends the stop event to the manager at the end of the function
// The manager uses this function to close the swamp only if there is a gracefulStop signal
// DO NOT ADD TRANSACTION IF YOU CALL THIS FUNCTION, because the swamp can not be closed until the last transaction is released
func (s *swamp) Close() {
	s.closeMutex.Lock()
	if !s.markClosingLocked() {
		// Somebody else already owns the teardown. If that is DestroyIfEmpty,
		// it must finish the close now instead of aborting it.
		s.closeRequested = true
		s.closeMutex.Unlock()
		return
	}
	s.closeMutex.Unlock()
	s.finishClose()
}

// CloseWithVigilDeadline is Close with a limit on the vigil wait; see the
// interface doc. The deadline also reaches a close that already runs.
func (s *swamp) CloseWithVigilDeadline(deadline time.Time) {
	s.setCloseVigilDeadline(deadline)
	s.Close()
}

// setCloseVigilDeadline stores deadline unless an earlier one is already set.
func (s *swamp) setCloseVigilDeadline(deadline time.Time) {
	if deadline.IsZero() {
		return
	}
	next := deadline.UnixNano()
	for {
		current := atomic.LoadInt64(&s.closeVigilDeadline)
		if current != 0 && current <= next {
			return
		}
		if atomic.CompareAndSwapInt64(&s.closeVigilDeadline, current, next) {
			return
		}
	}
}

// closeVigilWaitStep is how often the close's vigil wait re-reads the vigil
// deadline, so a deadline set by GracefulStop reaches a close that is already
// waiting (an idle eviction, a DestroyIfEmpty).
const closeVigilWaitStep = 500 * time.Millisecond

// closeVigilWarnAfter is how long a close waits for the active vigils before
// it logs loudly that it is still waiting.
const closeVigilWarnAfter = 10 * time.Second

// drainVigilsForClose waits for the active vigils before the teardown and
// reports whether they drained. closing is already set, so no new vigil
// sticks and the count can only drain: write paths that took a vigil after
// the flip see IsClosing and drop it, and a writer that took its vigil before
// the flip finishes its save into this instance before the flush, instead of
// saving into a closed instance (an acknowledged write lost).
//
// Without a vigil deadline the wait has no limit, like Destroy's. With one
// (GracefulStop), it gives up at the deadline and reports false; the close
// then flushes with the vigil still held, as every close did before.
//
// It runs before s.mu is taken (same lock-order reason as in Destroy) and
// before any flush slot is taken, so a vigil holder waiting for a slot or for
// s.mu cannot deadlock with it.
func (s *swamp) drainVigilsForClose() bool {
	start := time.Now()
	warned := false
	for {
		step := closeVigilWaitStep
		if deadlineNano := atomic.LoadInt64(&s.closeVigilDeadline); deadlineNano != 0 {
			remaining := time.Until(time.Unix(0, deadlineNano))
			if remaining <= 0 {
				if !s.Vigil.HasActiveVigils() {
					return true
				}
				slog.Error("shutdown: an operation still holds the swamp after the vigil deadline, "+
					"closing it anyway; a write it saves after this flush is lost",
					"swamp", s.name.Get(),
					"activeVigils", s.Vigil.ActiveVigils(),
					"waited", time.Since(start))
				return false
			}
			if remaining < step {
				step = remaining
			}
		}
		if s.Vigil.WaitForActiveVigilsClosedWithin(step) {
			if warned {
				slog.Warn("close: the active vigils drained, closing the swamp",
					"swamp", s.name.Get(),
					"waited", time.Since(start))
			}
			return true
		}
		if !warned && time.Since(start) >= closeVigilWarnAfter {
			warned = true
			slog.Error("close is waiting for an operation that still holds the swamp; "+
				"the flush waits for it, so its write is kept",
				"swamp", s.name.Get(),
				"activeVigils", s.Vigil.ActiveVigils(),
				"waited", time.Since(start))
		}
	}
}

// markClosingLocked flips the swamp into the closing state and reports whether
// THIS caller won the transition. Only the winner may run finishClose(). The
// caller holds closeMutex.
//
// The flip is the point of no return: from here on SummonSwamp hands nobody a
// usable reference to this instance. It therefore has to be mutually exclusive
// with IsClosing(), which is the summon side's "is this swamp still healthy?"
// question — see the comment on IsClosing for why that matters. The one
// exception is DestroyIfEmpty of an in-memory swamp, which can abort its
// teardown and reset the flag (abortTeardownIfWritten).
func (s *swamp) markClosingLocked() bool {
	if atomic.LoadInt32(&s.closing) == 1 {
		// the swamp is already closing
		return false
	}
	// set closing to 1 immediately to prevent other transactions to be created on the swamp
	atomic.StoreInt32(&s.closing, 1)
	s.closeOwnsTeardown = true
	return true
}

// finishClose performs the actual teardown. It must only be called by the
// caller that won markClosing(), and it must NOT hold closeMutex: the flush
// below can take a while, and blocking every incoming summon on it would be a
// needless latency cliff. Holding the flag is enough — the swamp is already
// unreachable for new callers at this point.
//
// Every close path first waits for the active vigils (drainVigilsForClose),
// so a writer that took its vigil before the closing flip lands in the flush.
//
// A swamp that a delete emptied is destroyed instead of flushed, whichever
// close path owns the teardown, so no empty swamp file stays on disk. When the
// vigils did not drain (shutdown deadline), it is flushed instead: destroying
// it under a live writer could delete that writer's value with the files.
func (s *swamp) finishClose() {

	if s.drainVigilsForClose() && s.destroyIfEmptied() {
		return
	}

	// write all treasures to the chroniclerInterface that are waiting for the writer and don't send events to the hydra
	// because we are closing the swamp and ask the chroniclerInterface to not send file pointers for new files, because,
	// we are closing the swamp and we don't need to write the file pointers to the treasures
	if atomic.LoadInt32(&s.inMemorySwamp) == 0 {
		s.chroniclerInterface.DontSendFilePointer()
		// The last flush and the chronicler close run under flushMu, so a
		// flush that started before the closing flip (the write ticker, a
		// zero write interval Save) finishes first, and none can write
		// between this flush and the chronicler close (it would reopen the
		// writer of a closed instance).
		func() {
			s.flushMu.Lock()
			defer s.flushMu.Unlock()
			// write files to the filesystem that are waiting for the writer
			// (takes and returns its own flush slot)
			s.flushLocked(true)

			// The metadata save and the chronicler close (final block flush,
			// header rewrite, fsync, optional compaction) are disk writes too, so
			// they run under a flush slot. The slot is taken only after
			// flushLocked returned its own: slots are never nested.
			flushlimit.Do(func() {
				// save metadata to the filesystem if there is any changes
				s.metadataInterface.SaveToFile()

				// Close the chronicler to flush any remaining buffered data and close file handles.
				// This is CRITICAL for V2 engine which uses a persistent writer.
				// For V1 engine, this is a no-op.
				if err := s.chroniclerInterface.Close(); err != nil {
					slog.Error("failed to close chronicler",
						"swamp", s.name.Get(),
						"error", err)
				}
			})
		}()
	}

	// megvárjuk a bezárás előtt, hogy a chronicler minden adatot kiírjon a filerendszerbe, különben lehet olyan, hogy
	// újra megnyitják a swampot és még nem tud mindent beolvasni, mert még nem írta ki a chroniclerInterface a filerendszerbe
	// az adatokat. Így fontos, hogy a chroniclerInterface minden adatot kiírjon a filerendszerbe, mielőtt a swamp bezáródik

	// close internal routines because we are closing the swamp and we don't need to listen for new events or write ticker
	s.goRoutineCancelFunction()

	// drop auto-built bucket indexes; they are derived state and a
	// re-summoned swamp rebuilds them on the first filter.
	s.dropAllBuckets()

	// send the closed event to the hydra
	s.sendClosedEvent()

	return

}

// destroyIfEmptied runs in finishClose after the vigils drained. When a
// delete emptied this instance, it destroys the swamp under s.mu if it is
// still empty and reports true. Otherwise it reports false and the close
// flushes as usual.
//
// Only a swamp emptied by a delete in this instance qualifies. A count of 0
// alone is not proof that the file is empty (a swamp that was never written
// has no file, and an older version may have left an empty one); swamps that
// had no delete keep the plain close.
func (s *swamp) destroyIfEmptied() bool {

	if atomic.LoadInt32(&s.emptiedByDelete) == 0 {
		return false
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// No writer is active any more and none can start, so the count is final.
	// Anything still in the write buffer belongs to a treasure that is either
	// counted here (a live value, which the close flushes) or deleted (a
	// pending delete marker, which the file deletion makes moot).
	if count := s.beaconKey.Count(); count != 0 {
		slog.Info("swamp is no longer empty, closing it instead of destroying",
			"swamp", s.name.Get(), "treasures", count)
		return false
	}

	s.closeMutex.Lock()
	s.destroyed = true
	s.closeMutex.Unlock()

	slog.Info("destroying the emptied swamp instead of closing it", "swamp", s.name.Get())
	s.StopSendingInformation()
	s.StopSendingEvents()
	s.destroyLocked()
	return true

}

// sendClosedEvent sends a signal to the Manager because the swamp is successfully closed itself
func (s *swamp) sendClosedEvent() {
	s.swampCloseCallback(s.name)
}

// Destroy destroys all treasures in the chroniclerInterface, and all its treasures and stops all goroutines inside the swamp
// DO NOT ADD TRANSACTION IF YOU CALL THIS FUNCTION, because the swamp can not be closed until the last transaction is released
// !!!!!!!! IMPORTANT: YOU NEED TO RELEASE THE TRANSACTION BEFORE CALLING THIS FUNCTION, BECAUSE THIS FUNCTION
// WAITS FOR ALL TRANSACTIONS TO BE RELEASED
func (s *swamp) Destroy() bool {

	swampName := s.name.Get()
	slog.Info("Destroy: starting", "swamp", swampName)

	// Set closing=1 before anything else. This is the documented mechanism
	// that stops the inflow of new transactions: SummonSwamp() observes
	// IsClosing() and routes callers to WaitForGracefulClose() instead of
	// handing the swamp out, so no new vigils can be started for this swamp
	// once this store is visible to summoners.
	atomic.StoreInt32(&s.closing, 1)

	// Idempotency guard for concurrent Destroy() (and Close()-then-Destroy())
	// on the same swamp. Only the first caller performs the teardown; later
	// callers return immediately. This is required because the vigil drain
	// below now happens BEFORE s.mu.Lock() (see comment there), so concurrent
	// Destroy() goroutines no longer serialize on s.mu.Lock() and would
	// otherwise all run goRoutineCancelFunction()/chronicler.Destroy()/
	// sendClosedEvent() multiple times. Callers that need to wait for the
	// swamp to be gone block on goRoutineContext via WaitForGracefulClose(),
	// not on this function returning, so an early return here is safe.
	s.closeMutex.Lock()
	if s.closeOwnsTeardown {
		// Close, the idle eviction or DestroyIfEmpty owns the teardown. A
		// second teardown here would run next to it (a second closed event
		// can drop the next instance from hydra's map) and could delete the
		// files under the next instance. Wait for it and report whether it
		// destroyed the swamp; if it flushed instead, the caller destroys a
		// fresh instance.
		//
		// An aborted DestroyIfEmpty (an in-memory swamp a racing write
		// filled again) leaves the instance alive: report false, and the
		// caller's next summon gets this instance and destroys it.
		if !s.waitForTeardownLocked() {
			slog.Debug("Destroy: the teardown was aborted, destroy again", "swamp", swampName)
			return false
		}
		s.closeMutex.Lock()
		destroyed := s.destroyed
		s.closeMutex.Unlock()
		if !destroyed {
			slog.Debug("Destroy: the swamp was closed instead, destroy again on a fresh instance", "swamp", swampName)
		}
		return destroyed
	}
	if s.destroyed {
		s.closeMutex.Unlock()
		slog.Debug("Destroy: already destroyed by a concurrent caller", "swamp", swampName)
		return true
	}
	s.destroyed = true
	// Set closing again under the lock: an aborted DestroyIfEmpty may have
	// reset the store above before this caller took closeMutex.
	atomic.StoreInt32(&s.closing, 1)
	s.closeMutex.Unlock()

	// StopSendingInformation/StopSendingEvents are pure atomic stores; they
	// do not touch the treasure map, so they are safe to call without s.mu.
	s.StopSendingInformation()
	s.StopSendingEvents()

	// Wait for all active vigils to drain BEFORE acquiring s.mu.
	//
	// The write path holds a vigil across an s.mu.RLock():
	//   BeginVigil() -> treasure.Save() -> swamp.SaveFunction() ->
	//   s.mu.RLock() -> ... -> CeaseVigil()
	//
	// If we acquired s.mu.Lock() here and then waited for vigils to reach
	// zero, an in-flight writer could never reach CeaseVigil (it would be
	// blocked on s.mu.RLock() behind our write-lock) while we waited forever
	// for the vigil count to drain: a classic AB/BA lock-order deadlock.
	// Draining vigils first keeps s.mu free, so in-flight Saves complete and
	// release their vigils, and (because closing=1 already gates SummonSwamp)
	// no new vigils can be started in the meantime.
	s.Vigil.WaitForActiveVigilsClosed()

	slog.Debug("Destroy: vigils closed", "swamp", swampName)

	s.mu.Lock()
	defer s.mu.Unlock()

	slog.Debug("Destroy: acquired mutex", "swamp", swampName)

	s.destroyLocked()

	return true

}

// DestroyIfEmpty destroys the swamp only if it is still empty once every
// active vigil is gone; otherwise it closes it with a flush. See the interface
// doc for why the auto-destroy-on-empty paths need this instead of Destroy.
func (s *swamp) DestroyIfEmpty() {

	// Take the teardown the same way Close does: closing 0 -> 1 under
	// closeMutex. From here on no summoner gets this instance and no new
	// write vigil can stick (summonSwampForWrite re-checks IsClosing after
	// its BeginVigil), so the vigils can only drain.
	s.closeMutex.Lock()
	if !s.markClosingLocked() {
		// Close, Destroy or another DestroyIfEmpty owns the teardown. Wait
		// for it instead of returning at once, so the caller (a handler that
		// emptied the swamp) returns only once this instance is gone and a
		// following call sees the outcome. A close that owns it destroys the
		// swamp if it is still empty (finishClose). An aborted teardown
		// leaves the instance alive and not empty, nothing to destroy.
		s.waitForTeardownLocked()
		return
	}
	s.closeMutex.Unlock()

	// An in-memory swamp loses its content on close, so a write that landed
	// while the vigils drained would be lost by the close below. Such a
	// swamp is kept alive instead (abortTeardownIfWritten).
	if atomic.LoadInt32(&s.inMemorySwamp) == 1 && s.drainVigilsForClose() && s.abortTeardownIfWritten() {
		return
	}

	// finishClose waits for the vigils, re-checks the count under s.mu and
	// destroys the swamp if a delete emptied it and it is still empty; a
	// write that landed meanwhile makes it flush instead.
	s.finishClose()

}

// abortTeardownIfWritten runs in DestroyIfEmpty of an in-memory swamp after
// the vigils drained. When a racing write made the swamp non-empty again, it
// aborts the teardown and reports true: closing goes back to 0, the instance
// stays in hydra's map and keeps serving (no closed event is sent), and the
// callers waiting for the teardown (summoners, Destroy, another
// DestroyIfEmpty) wake up through teardownAborted. A persisted swamp does not
// need this: its close flushes the write and the next summon loads it.
//
// It does not abort when a Close asked for this teardown meanwhile
// (GracefulStop, an explicit close) or the swamp is still empty; the teardown
// then goes on in finishClose.
func (s *swamp) abortTeardownIfWritten() bool {

	// same lock order as destroyIfEmptied: s.mu, then closeMutex
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.beaconKey.Count() == 0 {
		return false
	}

	s.closeMutex.Lock()
	defer s.closeMutex.Unlock()

	if s.closeRequested || s.destroyed {
		return false
	}

	s.closeOwnsTeardown = false
	atomic.StoreInt32(&s.closing, 0)
	close(s.teardownAborted)
	s.teardownAborted = make(chan struct{})

	slog.Info("in-memory swamp is no longer empty, keeping it alive instead of destroying it",
		"swamp", s.name.Get(), "treasures", s.beaconKey.Count())
	return true

}

// destroyLocked is the destroy teardown shared by Destroy and the close paths
// that destroy an emptied swamp. The caller has won the teardown (s.destroyed
// set by it), drained the vigils, and holds s.mu.
func (s *swamp) destroyLocked() {

	swampName := s.name.Get()

	// stops all goroutines inside the swamp
	s.goRoutineCancelFunction()

	// destroy the chroniclerInterface
	if atomic.LoadInt32(&s.inMemorySwamp) == 0 {
		// ez a filesystem-en keresztül törli a swampot és a meta filet is egyben
		// File removal blocks in syscalls like a flush does, so it shares the
		// process-wide disk-write cap. Flush slot holders never take s.mu, so
		// waiting for a slot while holding s.mu cannot deadlock.
		flushlimit.Do(s.chroniclerInterface.Destroy)
		slog.Debug("Destroy: chronicler destroyed", "swamp", swampName)
	}

	// drop auto-built bucket indexes; they are derived state.
	s.dropAllBuckets()

	// send the closed event to the ManagerInterface that will delete the swamp from the map
	s.sendClosedEvent()

	slog.Info("Destroy: completed", "swamp", swampName)

	return

}

// IsClosing returns true if the swamp is closing
// using atomic function, because the atomic functions is much faster than the mutex
// Ez a funkció egyben meg is hosszabbítja a swamp lastInteractionTime mezőjét is, ami miatt a swamp nem fog bezáródni
// azonnal, így biztonsággal kiadható még a BeginVigil() utasítás is, valamint a swampot lekérdező funkciók is
// biztonsággal használhatóak
func (s *swamp) IsClosing() bool {
	// The bump and the closing read happen under closeMutex, the same lock the
	// idle evictor takes to decide. Without that mutual exclusion the evictor
	// could sample the idle clock, this bump could land, and the evictor could
	// then close the swamp anyway using its pre-bump sample — handing the
	// caller a swamp that reports closing==0 and dies a moment later. The
	// caller's subsequent write would land in an orphaned instance and be lost
	// silently. See TestLostWriteOnCloseListenerRace.
	s.closeMutex.Lock()
	defer s.closeMutex.Unlock()
	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())
	return atomic.LoadInt32(&s.closing) == 1
}

// GetName get the name of the swamp
func (s *swamp) GetName() name.Name {
	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.name
}

// GetChronicler returns the chroniclerInterface of the swamp
func (s *swamp) GetChronicler() chronicler.Chronicler {
	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())
	return s.chroniclerInterface
}

// StartSendingInformation is a function that starts sending information about the swamp to the client if the client is subscribed to it
func (s *swamp) StartSendingInformation() {
	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())
	atomic.StoreInt32(&s.isInformationSendingActive, 1)
}

// StopSendingInformation is a function that stops sending information about the swamp to the client if the client is unsubscribed from it
func (s *swamp) StopSendingInformation() {
	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())
	atomic.StoreInt32(&s.isInformationSendingActive, 0)
}

// StartSendingEvents is a function that starts sending events about the swamp to the client if the client is subscribed to it
func (s *swamp) StartSendingEvents() {
	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())
	atomic.StoreInt32(&s.isEventSendingActive, 1)
}

// StopSendingEvents is a function that stops sending events about the swamp to the client if the client is unsubscribed from it
func (s *swamp) StopSendingEvents() {
	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())
	atomic.StoreInt32(&s.isEventSendingActive, 0)
}

// GetTreasuresByBeacon can get and delete treasures from indexes
func (s *swamp) GetTreasuresByBeacon(beaconType BeaconType, beaconOrderType BeaconOrder, from int32, limit int32, fromTime *time.Time, toTime *time.Time) ([]treasure.Treasure, error) {

	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())

	// if the limit 0 its means that we need to get all treasures from the beacon from, the "from" parameter
	if limit == 0 {
		// get the element count of the beacon
		limit = int32(s.beaconKey.Count())
	}

	var selectedTreasures []treasure.Treasure
	var err error
	switch beaconType {
	case BeaconTypeKey:
		selectedTreasures, err = s.findInKeyBeacon(beaconOrderType, from, limit)
	case BeaconTypeExpirationTime:
		selectedTreasures, err = s.findInExpirationTimeBeacon(beaconOrderType, from, limit, fromTime, toTime)
	case BeaconTypeCreationTime:
		selectedTreasures, err = s.findInCreationTimeBeacon(beaconOrderType, from, limit, fromTime, toTime)
	case BeaconTypeUpdateTime:
		selectedTreasures, err = s.findInUpdateTimeBeacon(beaconOrderType, from, limit, fromTime, toTime)
	default:
		// find in value-based beacons
		selectedTreasures, err = s.findInValueBeacon(beaconOrderType, beaconType, from, limit)
	}

	if err != nil {
		return nil, err
	}

	var returningTreasures []treasure.Treasure
	for _, d := range selectedTreasures {
		returningTreasures = append(returningTreasures, d)
	}

	return returningTreasures, nil

}

// CloneTreasures returns a clone of the swamp object with all beacons and treasures
func (s *swamp) CloneTreasures() map[string]treasure.Treasure {
	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())
	return s.beaconKey.CloneUnorderedTreasures(false)
}

// GetTreasure Retrieves a single "Treasure" from a "Swamp" by its unique key.
// Real-world use-case: Fetching a specific user's details for profile display.
func (s *swamp) GetTreasure(key string) (treasure treasure.Treasure, err error) {
	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())
	if treasureObj := s.beaconKey.Get(key); treasureObj != nil {
		// return with the original treasure
		return treasureObj, nil
	}
	return nil, errors.New(ErrorTreasureDoesNotExists)
}

// GetTreasuresByKeys retrieves multiple "Treasures" from a "Swamp" by their unique keys in a single operation.
// Real-world use-case: Batch fetching multiple user profiles or product details after a secondary index lookup.
func (s *swamp) GetTreasuresByKeys(keys []string) []treasure.Treasure {
	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())

	// If no keys provided, return empty slice
	if len(keys) == 0 {
		return []treasure.Treasure{}
	}

	// Pre-allocate slice with capacity (though actual size may be smaller if some keys don't exist)
	result := make([]treasure.Treasure, 0, len(keys))

	// Iterate through all keys and fetch existing treasures
	for _, key := range keys {
		if treasureObj := s.beaconKey.Get(key); treasureObj != nil {
			result = append(result, treasureObj)
		}
		// Missing keys are silently ignored (as per specification)
	}

	return result
}

// GetAll Retrieves all "Treasures" from a "Swamp".
func (s *swamp) GetAll() map[string]treasure.Treasure {
	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())
	if s.beaconKey.Count() == 0 {
		return nil
	}
	return s.beaconKey.GetAll()
}

// CountTreasures Returns the number of treasures in the swamp.
// This function can be useful for capacity planning or when you want to get information about the state of the swamp.
func (s *swamp) CountTreasures() int {
	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())
	return s.beaconKey.Count()
}

// DeleteTreasure Deletes a single "Treasure" from a "Swamp" by its unique key.
// Real-world use-case: Deleting a user account upon request.
// shadowDelete is a flag that indicates whether the treasure should be deleted from the chroniclerInterface too
// if the shadowDelete is true, then the treasure will be flagged as deleted and it will not be deleted from the chroniclerInterface
// if the shadowDelete is false, then the treasure will be deleted from the chroniclerInterface too
func (s *swamp) DeleteTreasure(key string, shadowDelete bool) error {

	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())
	if !s.beaconKey.IsExists(key) {
		return errors.New(ErrorTreasureDoesNotExists)
	}

	// delete the treasure from the beaconKey
	// delete the treasure from the swamp and from the chroniclerInterface too
	s.deleteHandler(key, shadowDelete)

	// An emptied swamp is not destroyed here: that has to wait for every
	// vigil, and the caller still holds its own. The caller destroys it with
	// DestroyIfEmpty after its release (see the interface doc).

	return nil

}

// DeleteTreasureGuarded permanently deletes treasureObj while the caller holds
// its guard. See the interface doc for why it never destroys the swamp.
func (s *swamp) DeleteTreasureGuarded(treasureObj treasure.Treasure, guardID guard.ID) error {

	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())

	if s.deleteGuardedTreasure(treasureObj, guardID, false) == nil {
		return errors.New(ErrorTreasureDoesNotExists)
	}

	return nil

}

// CloneAndDeleteExpiredTreasures retrieves one or more expired Treasures from the Swamp based on their expiration time and removes them.
// Use this function carefully as it deletes the Treasures from the Swamp.
func (s *swamp) CloneAndDeleteExpiredTreasures(howMany int32) ([]treasure.Treasure, error) {

	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())

	// build the expirationTimeIndex if it is not built yet
	s.buildBeacon(s.expirationTimeBeaconASC, s.expirationTimeBeaconDESC, BeaconTypeExpirationTime)

	// shift the expired treasures from the swamp, then delete them from every
	// other index under the guards the shift selected them with
	shiftedTreasures := s.deleteShiftedTreasures(s.expirationTimeBeaconASC.ShiftExpired(int(howMany)))

	// An emptied swamp is destroyed by the caller after its vigil release
	// (DestroyIfEmpty), not here: see DeleteTreasure.

	// return with the shifted treasures
	return shiftedTreasures, nil
}

// CloneAndDeleteMatchingTreasures is the parametric generalisation of
// CloneAndDeleteExpiredTreasures. It builds the requested index beacon
// (if not yet built), shifts up to howMany treasures from it that match
// the predicate, drops them from all sibling indexes (permanent delete),
// and auto-destroys the swamp if it becomes empty — identical lifecycle
// semantics to CloneAndDeleteExpiredTreasures.
//
// The predicate is evaluated under the beacon mu (selection lock) and
// the per-treasure guard, so two concurrent callers never observe the
// same treasure as matching.
func (s *swamp) CloneAndDeleteMatchingTreasures(beaconType BeaconType, order BeaconOrder, howMany int32, predicate func(treasure.Treasure) bool, capPredicate func(treasure.Treasure) bool, capMax int32) ([]treasure.Treasure, bool, error) {

	// Cap-bearing flow: serialise against other Cap-bearing flows on this
	// swamp — see swamp_patch_expired.go for the rationale. Shift-style
	// flows remove records under beacon mu (no race window), but if Cap
	// counts records that the shift itself does not move into the
	// cap-filter (e.g. a sibling claim-in-place flow on the same swamp),
	// concurrent callers must still serialise to avoid double-counting
	// budgets.
	//
	// The caller destroys an emptied swamp only after this returned and
	// capMu is free: DestroyIfEmpty waits for every vigil, and a concurrent
	// Cap-bearing caller holds its vigil while it waits for capMu.
	if capPredicate != nil {
		s.capMu.Lock()
		defer s.capMu.Unlock()
	}

	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())

	if howMany <= 0 || predicate == nil {
		return nil, false, nil
	}

	// Ensure the chosen beacon is built before scanning it.
	switch beaconType {
	case BeaconTypeCreationTime:
		s.buildBeacon(s.creationTimeBeaconASC, s.creationTimeBeaconDESC, BeaconTypeCreationTime)
	case BeaconTypeExpirationTime:
		s.buildBeacon(s.expirationTimeBeaconASC, s.expirationTimeBeaconDESC, BeaconTypeExpirationTime)
	case BeaconTypeUpdateTime:
		s.buildBeacon(s.updateTimeBeaconASC, s.updateTimeBeaconDESC, BeaconTypeUpdateTime)
	case BeaconTypeKey:
		s.buildBeacon(s.keyBeaconASC, s.keyBeaconDESC, BeaconTypeKey)
	case BeaconTypeValueUint8, BeaconTypeValueUint16, BeaconTypeValueUint32, BeaconTypeValueUint64,
		BeaconTypeValueInt8, BeaconTypeValueInt16, BeaconTypeValueInt32, BeaconTypeValueInt64,
		BeaconTypeValueFloat32, BeaconTypeValueFloat64, BeaconTypeValueString:
		p := s.valueIndex(beaconType)
		s.buildBeacon(p.asc, p.desc, beaconType)
	default:
		return nil, false, errors.New("unsupported beacon type for ShiftMatching")
	}

	bcn := s.GetBeacon(beaconType, order)
	if bcn == nil {
		return nil, false, errors.New("beacon not available for the requested type/order")
	}

	held, capReached := bcn.ShiftMatching(int(howMany), predicate, capPredicate, int(capMax))

	// Drop shifted treasures from every sibling index — same as
	// CloneAndDeleteExpiredTreasures. Permanent delete (shadowDelete=false).
	shiftedTreasures := s.deleteShiftedTreasures(held)

	// An emptied swamp is destroyed by the caller after its vigil release
	// (DestroyIfEmpty), not here: see DeleteTreasure.

	return shiftedTreasures, capReached, nil
}

// CountMatchingTreasures counts treasures matching the predicate on the
// main key beacon. Used by Cap quota pre-check. Holds the beacon read
// lock for the pass; concurrent Shift/Patch on the same swamp serialise
// against this via the standard beacon mu pattern.
func (s *swamp) CountMatchingTreasures(predicate func(treasure.Treasure) bool) int32 {
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())
	if predicate == nil {
		return 0
	}
	return int32(s.beaconKey.CountMatching(predicate))
}

// LockCapMu acquires the swamp's Cap serialisation mutex. See the swamp
// interface for the lock-pair semantics.
func (s *swamp) LockCapMu() { s.capMu.Lock() }

// UnlockCapMu releases the swamp's Cap serialisation mutex.
func (s *swamp) UnlockCapMu() { s.capMu.Unlock() }

// CloneAndDeleteTreasuresByKeys retrieves and deletes multiple Treasures from the Swamp by their unique keys.
// This is an atomic operation that clones each Treasure and then removes it from the Swamp.
// Use this function carefully as it deletes the Treasures from the Swamp.
func (s *swamp) CloneAndDeleteTreasuresByKeys(keys []string) ([]treasure.Treasure, error) {

	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())

	// If no keys provided, return empty slice
	if len(keys) == 0 {
		return []treasure.Treasure{}, nil
	}

	// Pre-allocate slice with capacity (though actual size may be smaller if some keys don't exist)
	result := make([]treasure.Treasure, 0, len(keys))

	// Iterate through all keys and process existing treasures
	for _, key := range keys {
		// Check if the treasure exists
		if treasureObj := s.beaconKey.Get(key); treasureObj != nil {
			// Clone and delete under one guard, so a concurrent Save cannot
			// land between the two and be deleted without being returned.
			// Permanent deletion, not shadow delete, like
			// CloneAndDeleteExpiredTreasures.
			lockerID := treasureObj.StartTreasureGuard(true, guard.BodyAuthID)
			clonedTreasure := s.deleteGuardedTreasure(treasureObj, lockerID, false)
			treasureObj.ReleaseTreasureGuard(lockerID)

			if clonedTreasure != nil {
				result = append(result, clonedTreasure)
			}
		}
		// Missing keys are silently ignored (as per specification)
	}

	// An emptied swamp is destroyed by the caller after its vigil release
	// (DestroyIfEmpty), not here: see DeleteTreasure.

	return result, nil
}

// TreasureExists Checks if the given key exists in the swamp.
// This function can be useful before attempting to bury a new treasure or unearth an existing one.
func (s *swamp) TreasureExists(key string) bool {
	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())
	return s.beaconKey.IsExists(key)
}

// TreasuresExistByKeys checks if multiple keys exist in the swamp.
// This is the batch equivalent of TreasureExists, using a single read-lock for all lookups.
func (s *swamp) TreasuresExistByKeys(keys []string) map[string]bool {
	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())

	if len(keys) == 0 {
		return map[string]bool{}
	}

	return s.beaconKey.AreExists(keys)
}

// WriteTreasuresToFilesystem writes all new, modified or deleted treasures to the filesystem by the chroniclerInterface
func (s *swamp) WriteTreasuresToFilesystem() {
	// set the last interaction time to the current time
	atomic.StoreInt64(&s.lastInteractionTime, time.Now().UnixNano())
	if atomic.LoadInt32(&s.inMemorySwamp) == 0 {
		s.fileWriterHandler(false)
	}
}

// fileWriterHandler writes all new, modified or deleted treasures to the chroniclerInterface
// and empties the treasuresWaitingForWriter buffer.
//
// Flushes of one swamp are serialised by flushMu, from taking the write
// buffer through the chronicler Write and Sync. Two flushes that ran side by
// side could reach the chronicler in the other order than they took their
// batches: a flush that took a delete marker and then waited (for the flush
// slot or the chronicler lock) wrote it AFTER a later flush wrote the key's
// re-created value, so the file replayed "insert, delete" and the
// acknowledged value was gone after the next load (zero write interval, where
// every Save flushes from its own goroutine). The old check of
// isFilesystemWritingActive returned only from its inner closure and never
// kept a second flush out. Waiting for the running flush instead of skipping
// keeps the zero write interval contract: Save returns after its value is on
// disk.
//
// Lock order: flushMu, then a flush slot, then the chronicler lock and the
// treasure guards inside Write. A caller must not hold a treasure guard or
// s.mu while it calls this; SaveFunction releases the caller's guard first.
func (s *swamp) fileWriterHandler(isCloseWrite bool) {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	s.flushLocked(isCloseWrite)
}

// fileWriterAfterTakeHook is a test-only injection point between taking the
// write buffer and handing the batch to the chronicler. Production leaves it
// unset.
var fileWriterAfterTakeHook atomic.Pointer[func(batch []treasure.Treasure)]

// flushLocked is fileWriterHandler for callers that hold flushMu.
func (s *swamp) flushLocked(isCloseWrite bool) {

	// isFilesystemWritingActive tells the idle evictor and the write ticker
	// that a flush runs. A close write leaves it set: the swamp is closing.
	atomic.StoreInt32(&s.isFilesystemWritingActive, 1)
	if !isCloseWrite {
		defer atomic.StoreInt32(&s.isFilesystemWritingActive, 0)
	}

	// if there is no treasures waiting for write, then return
	if s.treasuresWaitingForWriter.Count() == 0 {
		return
	}

	// The disk part (Write + Sync) runs under a process-wide flush slot so
	// thousands of dirty swamps flushing at once cannot pin thousands of OS
	// threads in write/fsync syscalls. The slot is taken with no treasure
	// guard held and released before returning; see package flushlimit for
	// the lock order. It is taken BEFORE the write buffer: a flush waiting
	// for a slot must not sit on an already-taken batch, or a concurrent
	// Close would find the buffer empty and close the writer under it.
	release := flushlimit.Acquire()
	defer release()

	// Take the whole write buffer in one step. Collecting it and then
	// deleting the collected keys one by one could drop a treasure that
	// replaced one of those keys in between, and that write never reached
	// the disk.
	treasuresToWrite := s.treasuresWaitingForWriter.TakeAll()
	if len(treasuresToWrite) == 0 {
		return
	}

	if hook := fileWriterAfterTakeHook.Load(); hook != nil {
		(*hook)(treasuresToWrite)
	}

	// flushMu keeps every other flush of this swamp out until this batch is
	// written and synced, so batches reach the file in the order they left
	// the buffer.
	s.chroniclerInterface.Write(treasuresToWrite)

	// Durability barrier. Write() only moves entries into the V2 writer's
	// in-memory block buffer; for swamps whose dirty footprint is below the
	// 16 KiB block threshold the bytes would otherwise sit in RAM forever
	// (until the buffer fills or the swamp idle-evicts), and an ungraceful
	// host stop would drop every successful Save in that window. Sync flushes
	// the writer's pending block to the file AND fsyncs the descriptor, so
	// each WriteInterval tick is the actual durability barrier the
	// RegisterSwampRequest contract promises.
	if err := s.chroniclerInterface.Sync(); err != nil {
		slog.Error("chronicler sync failed after periodic write",
			"swamp", s.name.Get(),
			"error", err)
	}
}

// Info returns detailed information about the swamp
func (s *swamp) sendSwampInfo() {
	if atomic.LoadInt32(&s.isInformationSendingActive) == 0 {
		return
	}

	message := &Info{
		SwampName:   s.GetName(),
		AllElements: uint64(s.beaconKey.Count()),
	}

	s.swampInfoCallback(message)

}

// deleteHandler deletes the treasure from the swamp
func (s *swamp) deleteHandler(key string, shadowDelete bool) (deletedTreasure treasure.Treasure) {

	// clone the treasure itself to the clonedTreasure
	treasureObj := s.beaconKey.Get(key)
	if treasureObj == nil {
		return nil
	}

	guardID := treasureObj.StartTreasureGuard(true, guard.BodyAuthID)
	defer treasureObj.ReleaseTreasureGuard(guardID)

	if s.deleteGuardedTreasure(treasureObj, guardID, shadowDelete) == nil {
		return nil
	}
	return treasureObj

}

// deleteShiftedTreasures finishes a beacon shift: every held row is cloned
// and deleted from the swamp under the guard the shift selected it with, and
// the guard is released afterwards. Returns the clones of the deleted rows.
func (s *swamp) deleteShiftedTreasures(held []beacon.HeldTreasure) []treasure.Treasure {
	var shiftedTreasures []treasure.Treasure
	for _, h := range held {
		// A lejárt treasureok esetében mindig valódi törlést végzünk és nem csak "törölt" flaggel jelöljük meg a treasuret
		if clonedTreasure := s.deleteGuardedTreasure(h.Treasure, h.GuardID, false); clonedTreasure != nil {
			shiftedTreasures = append(shiftedTreasures, clonedTreasure)
		}
		h.Treasure.ReleaseTreasureGuard(h.GuardID)
	}
	return shiftedTreasures
}

// deleteGuardedTreasure deletes treasureObj from the swamp. The caller holds
// its guard (guardID, acquired with guard.BodyAuthID) and releases it
// afterwards. Returns a clone of the treasure taken before the delete, or nil
// when the key no longer maps to treasureObj: another goroutine deleted it
// (and maybe re-created the key) while the caller waited for the guard.
func (s *swamp) deleteGuardedTreasure(treasureObj treasure.Treasure, guardID guard.ID, shadowDelete bool) treasure.Treasure {

	key := treasureObj.GetKey()
	if s.beaconKey.Get(key) != treasureObj {
		return nil
	}

	// Még változtatás előtt lemásoljuk a Treasure-t, hogy egy clone-t készíthessünk róla, hogy a törölt treasure-t minden
	// adatával együtt vissza tudjuk adni.
	clonedTreasure := treasureObj.Clone(guardID)

	// Always mark the treasure as deleted, even when it has not been written
	// yet: the file writer may already hold it in the batch it took from the
	// write buffer, and without the marker it would persist the row as live.
	// todo: itt meg kell oldani, hogy a törlésnél legyen kérhető a shadow delete is.
	treasureObj.BodySetForDeletion(guardID, "system", shadowDelete)

	// remove the treasure from the treasuresWaitingForWriter slice if the treasure does not have a loader pointer
	// because it is meaning the treasure is not saved yet to the chroniclerInterface, but it is deleted from the swamp
	if treasureObj.GetFileName() == nil {
		// delete the treasure from the treasuresWaitingForWriter index
		s.treasuresWaitingForWriter.Delete(key)
	} else {
		s.treasuresWaitingForWriter.Add(treasureObj)
		// beállítjuk az utolsó módosítás dátumát a metában
		s.metadataInterface.SetUpdatedAt()
	}

	// delete the treasure from the beaconKey after cloned the treasure
	s.beaconKey.Delete(key)
	atomic.StoreInt32(&s.emptiedByDelete, 1)
	// delete the treasure from all active indexes
	s.deleteTreasureFromBeacons(key)
	// drop the key from every initialised auto-built bucket
	s.notifyBucketsDelete(key)

	// send the deleted event_channel_handler to the neen
	s.sendDeletedEventToClient(clonedTreasure)
	s.sendSwampInfo()

	return clonedTreasure

}

// sendDeletedEventToClient sends the deleted event_channel_handler to the Hydra
func (s *swamp) sendDeletedEventToClient(d treasure.Treasure) {

	if atomic.LoadInt32(&s.isEventSendingActive) == 0 {
		return
	}

	e := &Event{
		SwampName:       s.GetName(),
		Treasure:        nil,
		OldTreasure:     nil,
		DeletedTreasure: d,
		EventTime:       time.Now().UTC().UnixNano(),
		StatusType:      treasure.StatusDeleted,
	}

	s.swampEventCallback(e)

}

// addTreasureToBeacons - add treasures to all the indexes
func (s *swamp) addTreasureToBeacons(d treasure.Treasure) {

	// Serialize incremental beacon maintenance against lazy beacon builds on the
	// SAME mutex buildBeacon uses. Otherwise a writer's addTo*Beacon can land in
	// the middle of a build: beacon.Add() flips the beacon's initialized flag
	// (StoreInt32(1)) as a side effect, so an Add into a not-yet-populated beacon
	// (e.g. the DESC half while buildBeacon has only published the ASC half)
	// marks it "initialized" with just 1-2 rows. buildBeacon then skips it and a
	// reader sees a near-empty beacon while the swamp holds N — the residual
	// "phantom empty / partial" read. Lock order is always beaconBuildMu -> the
	// per-beacon mu (same as buildBeacon), so no deadlock. beaconKey.Add already
	// ran (and released its own lock) in SaveFunction before this call.
	s.beaconBuildMu.Lock()
	defer s.beaconBuildMu.Unlock()

	// try to add the treasure to the keyBeacon
	s.addToKeyBeacon(d)
	if d.GetCreatedAt() != 0 {
		s.addToCreationTimeBeacon(d)
	}
	if d.GetModifiedAt() != 0 {
		s.addToUpdateTimeBeacon(d)
	}
	if d.GetExpirationTime() != 0 {
		s.addToExpirationTimeBeacon(d)
	}

	// value beacon
	s.addToValueBeacon(d)

}

// deleteTreasureFromBeacons - delete the treasure from all beacons if the treasure is exists in the beacon
func (s *swamp) deleteTreasureFromBeacons(key string) {
	// Same lock as addTreasureToBeacons (see there): a delete that ran between
	// the ASC and DESC halves of a build skipped the not yet built DESC half,
	// whose build then filed the key from its earlier snapshot, so the deleted
	// treasure stayed in that index.
	s.beaconBuildMu.Lock()
	defer s.beaconBuildMu.Unlock()
	// delete the key from the beacon only if the beacon is initialized
	s.deleteTreasureIfBeaconInitialized(s.keyBeaconASC, key)
	s.deleteTreasureIfBeaconInitialized(s.keyBeaconDESC, key)
	s.deleteTreasureIfBeaconInitialized(s.creationTimeBeaconASC, key)
	s.deleteTreasureIfBeaconInitialized(s.creationTimeBeaconDESC, key)
	s.deleteTreasureIfBeaconInitialized(s.updateTimeBeaconASC, key)
	s.deleteTreasureIfBeaconInitialized(s.updateTimeBeaconDESC, key)
	s.deleteTreasureIfBeaconInitialized(s.expirationTimeBeaconASC, key)
	s.deleteTreasureIfBeaconInitialized(s.expirationTimeBeaconDESC, key)
	for i := range s.valueIndexes {
		if p := s.valueIndexes[i].Load(); p != nil {
			s.deleteTreasureIfBeaconInitialized(p.asc, key)
			s.deleteTreasureIfBeaconInitialized(p.desc, key)
		}
	}

}

// deleteTreasureIfBeaconInitialized - delete the key from the beacon only if the beacon is initialized
func (s *swamp) deleteTreasureIfBeaconInitialized(b beacon.Beacon, key string) {
	if b.IsInitialized() {
		b.Delete(key)
	}
}

// findInCreationTimeBeacon - find the treasures in the creationTimeBeaconASC or creationTimeBeaconDESC slice
// Build the two indexes if they are not exists or the indexes are empty
func (s *swamp) findInCreationTimeBeacon(order BeaconOrder, from int32, limit int32, fromTime *time.Time, toTime *time.Time) ([]treasure.Treasure, error) {
	s.buildBeacon(s.creationTimeBeaconASC, s.creationTimeBeaconDESC, BeaconTypeCreationTime)
	switch order {
	case IndexOrderAsc:
		return s.creationTimeBeaconASC.GetManyFromOrderPosition(&beacon.OrderPosition{
			From:     int(from),
			Limit:    int(limit),
			FromTime: fromTime,
			ToTime:   toTime,
		})
	case IndexOrderDesc:
		return s.creationTimeBeaconDESC.GetManyFromOrderPosition(&beacon.OrderPosition{
			From:     int(from),
			Limit:    int(limit),
			FromTime: fromTime,
			ToTime:   toTime,
		})
	default:
		return nil, errors.New("invalid order")
	}
}

// findInUpdateTimeBeacon - find the treasures in the updateTimeBeaconASC or updateTimeBeaconDESC slice
// Build the two indexes if they are not exists or the indexes are empty
func (s *swamp) findInUpdateTimeBeacon(order BeaconOrder, from int32, limit int32, fromTime *time.Time, toTime *time.Time) ([]treasure.Treasure, error) {
	s.buildBeacon(s.updateTimeBeaconASC, s.updateTimeBeaconDESC, BeaconTypeUpdateTime)
	switch order {
	case IndexOrderAsc:
		return s.updateTimeBeaconASC.GetManyFromOrderPosition(&beacon.OrderPosition{
			From:     int(from),
			Limit:    int(limit),
			FromTime: fromTime,
			ToTime:   toTime,
		})
	case IndexOrderDesc:
		return s.updateTimeBeaconDESC.GetManyFromOrderPosition(&beacon.OrderPosition{
			From:     int(from),
			Limit:    int(limit),
			FromTime: fromTime,
			ToTime:   toTime,
		})
	default:
		return nil, errors.New("invalid order")
	}
}

// findInKeyBeacon - find the treasures in the keyBeaconASC or keyBeaconDESC slice
// Build the two indexes if they are not exists or the indexes are empty
func (s *swamp) findInKeyBeacon(order BeaconOrder, from int32, limit int32) ([]treasure.Treasure, error) {
	s.buildBeacon(s.keyBeaconASC, s.keyBeaconDESC, BeaconTypeKey)
	switch order {
	case IndexOrderAsc:
		return s.keyBeaconASC.GetManyFromOrderPosition(&beacon.OrderPosition{
			From:  int(from),
			Limit: int(limit),
		})
	case IndexOrderDesc:
		return s.keyBeaconDESC.GetManyFromOrderPosition(&beacon.OrderPosition{
			From:  int(from),
			Limit: int(limit),
		})
	default:
		return nil, errors.New("invalid order")
	}
}

// findInExpirationTimeBeacon - find the treasures in the expirationTimeBeaconASC or expirationTimeBeaconDESC slice
// Build the two indexes if they are not exists or the indexes are empty
func (s *swamp) findInExpirationTimeBeacon(order BeaconOrder, from int32, limit int32, fromTime *time.Time, toTime *time.Time) ([]treasure.Treasure, error) {
	s.buildBeacon(s.expirationTimeBeaconASC, s.expirationTimeBeaconDESC, BeaconTypeExpirationTime)
	switch order {
	case IndexOrderAsc:
		return s.expirationTimeBeaconASC.GetManyFromOrderPosition(&beacon.OrderPosition{
			From:     int(from),
			Limit:    int(limit),
			FromTime: fromTime,
			ToTime:   toTime,
		})
	case IndexOrderDesc:
		return s.expirationTimeBeaconDESC.GetManyFromOrderPosition(&beacon.OrderPosition{
			From:     int(from),
			Limit:    int(limit),
			FromTime: fromTime,
			ToTime:   toTime,
		})
	default:
		return nil, errors.New("invalid order")
	}
}

// findInValueBeacon - find the treasures in the valueIntBeaconASC or valueIntBeaconDESC slice
// Build the two indexes if they are not exists or the indexes are empty
func (s *swamp) findInValueBeacon(order BeaconOrder, bc BeaconType, from int32, limit int32) ([]treasure.Treasure, error) {
	if !isValueBeaconType(bc) {
		return nil, errors.New("not a value beacon type")
	}
	p := s.valueIndex(bc)
	s.buildBeacon(p.asc, p.desc, bc)
	switch order {
	case IndexOrderAsc:
		return p.asc.GetManyFromOrderPosition(&beacon.OrderPosition{
			From:  int(from),
			Limit: int(limit),
		})
	case IndexOrderDesc:
		return p.desc.GetManyFromOrderPosition(&beacon.OrderPosition{
			From:  int(from),
			Limit: int(limit),
		})
	default:
		return nil, errors.New("invalid order")
	}
}

// -- helper functions for beacons -----------------------------------------------------
// ------------------------------------------------------------------------------------
// treasuresForBeacon returns the set of treasures that belong in the given
// beacon type for a cold (on-demand) build. Time-based indexes intentionally
// exclude treasures whose corresponding timestamp is zero, mirroring the
// incremental maintenance guards in addTreasureToBeacons. Without this filter
// the cold build and the hot path would disagree on un-timestamped treasures
// (e.g. a Set without CreatedAt would appear in a cold-built CREATION_TIME
// index but never in an incrementally maintained one).
func (s *swamp) treasuresForBeacon(bc BeaconType) map[string]treasure.Treasure {
	all := s.beaconKey.GetAll()
	switch bc {
	case BeaconTypeCreationTime:
		filtered := make(map[string]treasure.Treasure, len(all))
		for k, t := range all {
			if t.GetCreatedAt() != 0 {
				filtered[k] = t
			}
		}
		return filtered
	case BeaconTypeUpdateTime:
		filtered := make(map[string]treasure.Treasure, len(all))
		for k, t := range all {
			if t.GetModifiedAt() != 0 {
				filtered[k] = t
			}
		}
		return filtered
	case BeaconTypeExpirationTime:
		filtered := make(map[string]treasure.Treasure, len(all))
		for k, t := range all {
			if t.GetExpirationTime() != 0 {
				filtered[k] = t
			}
		}
		return filtered
	default:
		return all
	}
}

// isValueBeaconType reports whether bc sorts by the treasure's content. Each
// value type has its own index pair (valueIndex).
func isValueBeaconType(bc BeaconType) bool {
	switch bc {
	case BeaconTypeValueUint8, BeaconTypeValueUint16, BeaconTypeValueUint32, BeaconTypeValueUint64,
		BeaconTypeValueInt8, BeaconTypeValueInt16, BeaconTypeValueInt32, BeaconTypeValueInt64,
		BeaconTypeValueFloat32, BeaconTypeValueFloat64, BeaconTypeValueString:
		return true
	default:
		return false
	}
}

// sortBeaconBy sorts one beacon with the comparator of the beacon type, for
// buildBeacon. The incremental maintenance sorts with indexOrders, which give
// the same order, so an incrementally maintained beacon stays in the order a
// fresh build gives. (The value maintenance used to re-sort with the int64
// comparator whatever the index type was.)
func sortBeaconBy(b beacon.Beacon, bc BeaconType, order BeaconOrder) error {
	indexReordered()
	sortBy := func(asc, desc func() error) error {
		if order == IndexOrderDesc {
			return desc()
		}
		return asc()
	}
	switch bc {
	case BeaconTypeCreationTime:
		return sortBy(b.SortByCreationTimeAsc, b.SortByCreationTimeDesc)
	case BeaconTypeUpdateTime:
		return sortBy(b.SortByUpdateTimeAsc, b.SortByUpdateTimeDesc)
	case BeaconTypeExpirationTime:
		return sortBy(b.SortByExpirationTimeAsc, b.SortByExpirationTimeDesc)
	case BeaconTypeValueUint8:
		return sortBy(b.SortByValueUint8ASC, b.SortByValueUint8DESC)
	case BeaconTypeValueUint16:
		return sortBy(b.SortByValueUint16ASC, b.SortByValueUint16DESC)
	case BeaconTypeValueUint32:
		return sortBy(b.SortByValueUint32ASC, b.SortByValueUint32DESC)
	case BeaconTypeValueUint64:
		return sortBy(b.SortByValueUint64ASC, b.SortByValueUint64DESC)
	case BeaconTypeValueInt8:
		return sortBy(b.SortByValueInt8ASC, b.SortByValueInt8DESC)
	case BeaconTypeValueInt16:
		return sortBy(b.SortByValueInt16ASC, b.SortByValueInt16DESC)
	case BeaconTypeValueInt32:
		return sortBy(b.SortByValueInt32ASC, b.SortByValueInt32DESC)
	case BeaconTypeValueInt64:
		return sortBy(b.SortByValueInt64ASC, b.SortByValueInt64DESC)
	case BeaconTypeValueFloat32:
		return sortBy(b.SortByValueFloat32ASC, b.SortByValueFloat32DESC)
	case BeaconTypeValueFloat64:
		return sortBy(b.SortByValueFloat64ASC, b.SortByValueFloat64DESC)
	case BeaconTypeValueString:
		return sortBy(b.SortByValueStringASC, b.SortByValueStringDESC)
	default: // BeaconTypeKey
		return sortBy(b.SortByKeyAsc, b.SortByKeyDesc)
	}
}

func (s *swamp) buildBeacon(beaconASC beacon.Beacon, beaconDESC beacon.Beacon, bc BeaconType) {

	// Fast path: both already built. Safe without the lock because a beacon
	// is published as initialized ONLY after it is fully populated+sorted
	// below, so an observed initialized==1 always implies a populated beacon.
	if beaconASC.IsInitialized() && beaconDESC.IsInitialized() {
		return
	}

	// Serialize the whole check → populate → publish. Two concurrent builders
	// would otherwise each PushManyFromMap into the same beacon, and
	// PushManyFromMap APPENDS to treasuresByOrder — the ordered slice would be
	// duplicated. The lock also closes the "phantom empty" window: we call
	// SetInitialized(true) only AFTER populate+sort succeed, so a concurrent
	// reader never sees an initialized-but-empty beacon and read 0 rows while
	// the swamp still holds N treasures.
	s.beaconBuildMu.Lock()
	defer s.beaconBuildMu.Unlock()

	// A beacon left unpublished by an earlier failed sort still holds the rows
	// that build pushed; PushManyFromMap appends, so without the Reset every
	// retried build would add all treasures again. (The value sorts no longer
	// fail on a treasure of another type, but a retry must never grow the
	// beacon.)
	if !beaconASC.IsInitialized() {
		beaconASC.Reset()
		beaconASC.PushManyFromMap(s.treasuresForBeacon(bc))
		if err := sortBeaconBy(beaconASC, bc, IndexOrderAsc); err != nil {
			// Leave it unpublished (initialized stays false) so a later build
			// retries; do NOT publish a half-built beacon.
			slog.Error("failed to sort beaconASC", "error", err)
		} else {
			beaconASC.SetInitialized(true)
		}
	}

	if !beaconDESC.IsInitialized() {
		beaconDESC.Reset()
		beaconDESC.PushManyFromMap(s.treasuresForBeacon(bc))
		if err := sortBeaconBy(beaconDESC, bc, IndexOrderDesc); err != nil {
			// Leave it unpublished (initialized stays false) so a later build
			// retries; do NOT publish a half-built beacon.
			slog.Error("failed to sort beaconDESC", "error", err)
		} else {
			beaconDESC.SetInitialized(true)
		}
	}

}

// indexPair is the ASC and the DESC index of one beacon type.
type indexPair struct {
	asc  beacon.Beacon
	desc beacon.Beacon
}

func newIndexPair() *indexPair {
	p := &indexPair{asc: beacon.New(), desc: beacon.New()}
	p.asc.SetIsOrdered(true)
	p.desc.SetIsOrdered(true)
	return p
}

// valueIndexSlots is the number of value beacon types, one valueIndexes slot each.
const valueIndexSlots = int(BeaconTypeValueString-BeaconTypeValueUint8) + 1

// valueIndex returns the index pair of value type bc (isValueBeaconType),
// creating it unbuilt on the first use; buildBeacon builds it.
//
// A pair, once built, lives and is kept up until the swamp closes; nothing
// drops it when its type is no longer read. Cost: up to 11 built pairs per
// swamp (one per value type read), each holding every treasure of the swamp
// twice, and every insert sorts each built pair whole (insertIntoIndex);
// a content change checks each built pair (refileInIndex). A swamp read by
// one value type pays for one pair, as before the per-type split.
func (s *swamp) valueIndex(bc BeaconType) *indexPair {
	slot := &s.valueIndexes[bc-BeaconTypeValueUint8]
	if p := slot.Load(); p != nil {
		return p
	}
	p := newIndexPair()
	if slot.CompareAndSwap(nil, p) {
		return p
	}
	return slot.Load()
}

// indexReorderTestHook is a test-only injection point: it fires whenever an
// index is sorted whole (sortBeaconBy, AddAndSort, SortWith).
// Production leaves it unset.
var indexReorderTestHook atomic.Pointer[func()]

func indexReordered() {
	if h := indexReorderTestHook.Load(); h != nil {
		(*h)()
	}
}

// indexOrders holds, for every beacon type and order ([type][0] ascending,
// [type][1] descending), the comparator that checks a single entry
// (beacon.InOrder) and the sort that orders a whole slice on a snapshot of
// the sort keys (beacon.SortFunc); both give the order sortBeaconBy sorts
// with.
var indexOrders = func() (c [BeaconTypeValueString + 1][2]indexOrder) {
	setOrder(&c, BeaconTypeKey, treasure.Treasure.GetKey, beacon.CompareKey)
	setOrder(&c, BeaconTypeCreationTime, treasure.Treasure.GetCreatedAt, beacon.CompareCreatedAt)
	setOrder(&c, BeaconTypeUpdateTime, treasure.Treasure.GetModifiedAt, beacon.CompareModifiedAt)
	setOrder(&c, BeaconTypeExpirationTime, treasure.Treasure.GetExpirationTime, beacon.CompareExpirationTime)
	setValueOrder(&c, BeaconTypeValueUint8, treasure.Treasure.GetContentUint8)
	setValueOrder(&c, BeaconTypeValueUint16, treasure.Treasure.GetContentUint16)
	setValueOrder(&c, BeaconTypeValueUint32, treasure.Treasure.GetContentUint32)
	setValueOrder(&c, BeaconTypeValueUint64, treasure.Treasure.GetContentUint64)
	setValueOrder(&c, BeaconTypeValueInt8, treasure.Treasure.GetContentInt8)
	setValueOrder(&c, BeaconTypeValueInt16, treasure.Treasure.GetContentInt16)
	setValueOrder(&c, BeaconTypeValueInt32, treasure.Treasure.GetContentInt32)
	setValueOrder(&c, BeaconTypeValueInt64, treasure.Treasure.GetContentInt64)
	setValueOrder(&c, BeaconTypeValueFloat32, treasure.Treasure.GetContentFloat32)
	setValueOrder(&c, BeaconTypeValueFloat64, treasure.Treasure.GetContentFloat64)
	setValueOrder(&c, BeaconTypeValueString, treasure.Treasure.GetContentString)
	return c
}()

type indexOrder struct {
	compare beacon.Compare
	sort    beacon.SortFunc
}

type indexOrderTable = [BeaconTypeValueString + 1][2]indexOrder

func setOrder[T cmp.Ordered](c *indexOrderTable, bc BeaconType, get func(treasure.Treasure) T, compare func(desc bool) beacon.Compare) {
	c[bc][0] = indexOrder{compare: compare(false), sort: beacon.SnapshotSort(get, false)}
	c[bc][1] = indexOrder{compare: compare(true), sort: beacon.SnapshotSort(get, true)}
}

func setValueOrder[T cmp.Ordered](c *indexOrderTable, bc BeaconType, get func(treasure.Treasure) (T, error)) {
	c[bc][0] = indexOrder{compare: beacon.CompareValue(get, false), sort: beacon.SnapshotSortValue(get, false)}
	c[bc][1] = indexOrder{compare: beacon.CompareValue(get, true), sort: beacon.SnapshotSortValue(get, true)}
}

func orderFor(bc BeaconType, order BeaconOrder) indexOrder {
	if order == IndexOrderDesc {
		return indexOrders[bc][1]
	}
	return indexOrders[bc][0]
}

// insertIntoIndex files a new treasure in each built half of an index pair
// and re-sorts that half whole, in one locked step (beacon.AddAndSort), so a
// concurrent reader never sees it appended out of order. A binary-searched
// insert is not used: it is not safe while other writers change their live
// objects before they save them (see beacon.InOrder). The caller holds
// beaconBuildMu (see addTreasureToBeacons).
func insertIntoIndex(asc, desc beacon.Beacon, bc BeaconType, t treasure.Treasure) {
	for _, half := range indexHalves(asc, desc) {
		if !half.b.IsInitialized() {
			continue
		}
		indexReordered()
		half.b.AddAndSort(t, orderFor(bc, half.order).sort)
	}
}

type indexHalf struct {
	b     beacon.Beacon
	order BeaconOrder
}

func indexHalves(asc, desc beacon.Beacon) [2]indexHalf {
	return [2]indexHalf{{asc, IndexOrderAsc}, {desc, IndexOrderDesc}}
}

// refileInIndex keeps an existing treasure in order in each built half of an
// index pair after its sort key may have changed in place, or drops it when
// it no longer belongs there (inIndex false: its time became 0). An entry
// still in order with its neighbours stays put at O(log n) cost
// (beacon.InOrder); only a half where it is out of order, missing, or held as
// another object is re-sorted whole. The caller holds beaconBuildMu.
func refileInIndex(asc, desc beacon.Beacon, bc BeaconType, t treasure.Treasure, inIndex bool) {
	key := t.GetKey()
	for _, half := range indexHalves(asc, desc) {
		if !half.b.IsInitialized() {
			continue
		}
		if !inIndex {
			half.b.Delete(key)
			continue
		}
		filed, inOrder := half.b.InOrder(t, orderFor(bc, half.order).compare)
		if filed && inOrder {
			continue
		}
		if !filed {
			// missing, or another object for the key: AddAndSort keeps an
			// existing key's object, so drop it first
			half.b.Delete(key)
			indexReordered()
			half.b.AddAndSort(t, orderFor(bc, half.order).sort)
			continue
		}
		// out of order: sort the half whole, on a snapshot of the sort keys
		indexReordered()
		half.b.SortWith(orderFor(bc, half.order).sort)
	}
}

// refileExpirationTime re-files a treasure whose ExpirationTime moved (e.g.
// via PatchTreasures meta) in the expiration-time beacon, unless the new
// value is 0 ("never expires"), in which case it leaves it. Same lock as
// addTreasureToBeacons (see there): without it the re-file could land between
// the ASC and DESC halves of a build, and its Add into the not yet built DESC
// half marked that half initialized with one row, so the build skipped it and
// every descending read returned one treasure.
func (s *swamp) refileExpirationTime(t treasure.Treasure) {
	s.beaconBuildMu.Lock()
	defer s.beaconBuildMu.Unlock()
	refileInIndex(s.expirationTimeBeaconASC, s.expirationTimeBeaconDESC, BeaconTypeExpirationTime, t, t.GetExpirationTime() != 0)
}

// refileChangedSortKeys keeps an existing treasure in order in the indexes
// whose sort key it may have changed in place (content, ModifiedAt,
// CreatedAt). The indexes hold the treasure object, so without this a changed
// value or time kept its old position until the index was rebuilt. A content
// type change and an ExpirationTime change are handled by SaveFunction itself.
// Same lock as addTreasureToBeacons (see there).
//
// The change flags of a treasure stay set after its first change, so this
// runs on every later save of it too, and the mutation is already in the
// object the indexes hold, so the old sort key cannot be read back. Each
// index therefore checks the entry against its neighbours: one whose key did
// not change (or still fits) stays put at O(log n) cost; only an index where
// it is out of order is re-sorted. (Each such save used to delete, add and
// re-sort every built index of the swamp whole.)
func (s *swamp) refileChangedSortKeys(t treasure.Treasure) {
	contentChanged := t.IsContentChanged()
	modifiedAtChanged := t.IsModifiedAtChanged()
	createdAtChanged := t.IsCreatedAtChanged()
	if !contentChanged && !modifiedAtChanged && !createdAtChanged {
		return
	}

	s.beaconBuildMu.Lock()
	defer s.beaconBuildMu.Unlock()

	if contentChanged {
		for i := range s.valueIndexes {
			if p := s.valueIndexes[i].Load(); p != nil {
				refileInIndex(p.asc, p.desc, BeaconTypeValueUint8+BeaconType(i), t, true)
			}
		}
	}
	if modifiedAtChanged {
		refileInIndex(s.updateTimeBeaconASC, s.updateTimeBeaconDESC, BeaconTypeUpdateTime, t, t.GetModifiedAt() != 0)
	}
	if createdAtChanged {
		refileInIndex(s.creationTimeBeaconASC, s.creationTimeBeaconDESC, BeaconTypeCreationTime, t, t.GetCreatedAt() != 0)
	}
}

func (s *swamp) addToKeyBeacon(treasureInterface treasure.Treasure) {
	insertIntoIndex(s.keyBeaconASC, s.keyBeaconDESC, BeaconTypeKey, treasureInterface)
}

func (s *swamp) addToCreationTimeBeacon(treasureInterface treasure.Treasure) {
	insertIntoIndex(s.creationTimeBeaconASC, s.creationTimeBeaconDESC, BeaconTypeCreationTime, treasureInterface)
}

func (s *swamp) addToUpdateTimeBeacon(treasureInterface treasure.Treasure) {
	insertIntoIndex(s.updateTimeBeaconASC, s.updateTimeBeaconDESC, BeaconTypeUpdateTime, treasureInterface)
}

func (s *swamp) addToExpirationTimeBeacon(treasureInterface treasure.Treasure) {
	insertIntoIndex(s.expirationTimeBeaconASC, s.expirationTimeBeaconDESC, BeaconTypeExpirationTime, treasureInterface)
}

// addToValueBeacon files the treasure in the index of every value type that
// was read by (each in its own order).
func (s *swamp) addToValueBeacon(treasureInterface treasure.Treasure) {
	for i := range s.valueIndexes {
		if p := s.valueIndexes[i].Load(); p != nil {
			insertIntoIndex(p.asc, p.desc, BeaconTypeValueUint8+BeaconType(i), treasureInterface)
		}
	}
}

// sendEventToHydra sends the event to the ManagerInterface
func (s *swamp) sendEventToHydra(newTreasure, oldTreasure treasure.Treasure, status treasure.TreasureStatus) {

	if atomic.LoadInt32(&s.isEventSendingActive) == 0 {
		return
	}

	swampName := s.GetName()

	// create the event_channel_handler for the ManagerInterface database
	event := &Event{
		SwampName:       swampName,
		Treasure:        newTreasure,
		OldTreasure:     oldTreasure,
		DeletedTreasure: nil,
		EventTime:       time.Now().UTC().UnixNano(),
		StatusType:      status,
	}

	s.swampEventCallback(event)

}

func (s *swamp) startWriteListener() {

	s.mu.RLock()
	writeInterval := s.writeInterval
	s.mu.RUnlock()

	writeTicker := time.NewTicker(writeInterval)
	defer writeTicker.Stop()

	for {
		select {
		case <-s.goRoutineContext.Done():
			// return
			return
		case <-writeTicker.C:

			func() {

				// zárjuk a lockot, hogy a leállító művelet várakozzon a file kiírásának befejezésére és csak utána legyen képes
				// leállítani a swampot
				s.closeWriteMutex.Lock()
				defer s.closeWriteMutex.Unlock()

				if atomic.LoadInt32(&s.isFilesystemWritingActive) == 1 || atomic.LoadInt32(&s.closing) == 1 || s.treasuresWaitingForWriter.Count() == 0 {
					// nem kell kiírni a fileba, mert vagy már kiírás alatt van, vagy már le van állítva a swamp, vagy nincs mit kiírni így
					// egyből fel is szabadítjuk a lockot
					return
				}

				// kiírjuk a fileba a várakozó treasureket
				s.fileWriterHandler(false)

			}()

		}
	}

}

// closeListenerTestHook is a test-only injection point. It fires inside the
// close-listener tick AFTER the idle clock has been sampled but BEFORE the
// close decision is taken. That gap is precisely the window in which a
// concurrent SummonSwamp -> IsClosing() interaction bump must not be lost:
// a caller that observes closing==0 there is handed a healthy swamp and is
// still on its way to BeginVigil(). It receives the idle span as this tick
// sampled it, so a test can fire only on the tick that is about to evict.
// Production always leaves this unset; the tick then pays one atomic load.
var closeListenerTestHook atomic.Pointer[func(sampledIdle time.Duration)]

func (s *swamp) startCloseListener() {

	closeGapDuration := 1 * time.Second

	closeTicker := time.NewTicker(closeGapDuration)
	defer closeTicker.Stop()

	for {
		select {
		case <-s.goRoutineContext.Done():

			// return
			return

		case <-closeTicker.C:

			// closeMonitoring monitors the object and closes the swamp when the minimum open time is passed and if all
			// goroutines are finished their work
			currentTime := time.Now()
			lastInteractionTime := time.Unix(0, atomic.LoadInt64(&s.lastInteractionTime))

			if hook := closeListenerTestHook.Load(); hook != nil {
				(*hook)(currentTime.Sub(lastInteractionTime))
			}

			func() {

				// lockolunk, hogy az ellenőrzés ideje alatt ne tudjon leállítani senki és írni se tudjon senki, de a fiepointer eventek se kerüljenek be,
				// mert azokat is ki kell írni a fileba.
				s.closeWriteMutex.Lock()
				defer s.closeWriteMutex.Unlock()

				// The decision and the closing flip happen together under
				// closeMutex, and the idle clock is re-read INSIDE that lock.
				//
				// The sample taken above is only good enough for the test hook:
				// deciding on it would mean deciding on stale data, because a
				// concurrent SummonSwamp -> IsClosing() bump can land between
				// the sample and this point. That bump exists precisely to say
				// "somebody is picking this swamp up right now, do not close
				// it", and judging by the pre-bump copy threw it away — the
				// caller then wrote into an evicted instance and lost the data
				// without any error. See TestLostWriteOnCloseListenerRace.
				shouldFinishClose := func() bool {

					s.closeMutex.Lock()
					defer s.closeMutex.Unlock()

					// fresh read: IsClosing() bumps this under the very same mutex
					idleSince := time.Unix(0, atomic.LoadInt64(&s.lastInteractionTime))
					if !time.Now().After(idleSince.Add(s.closeAfterIdle + closeGapDuration)) {
						return false
					}

					if s.Vigil.HasActiveVigils() {
						return false
					}

					// Ha ez egy in-memory swamp, akkor nem kell vizsgálni a lezárásnál, hogy a isFilesystemWritingActive 1-e, mert nincs
					// filerednszer szintű írás, csak a memóriában tároljuk a treasureket és csak azt kell ellenőrizni, hogy nincs-e aktív tranzakció
					// és nincs-e aktív vigília és az utolsó interakció óta eltelt idő nagyobb-e mint a closeAfterIdle
					// és ezt kjövetően már be is lehet zárni a swampot
					if atomic.LoadInt32(&s.inMemorySwamp) == 0 && atomic.LoadInt32(&s.isFilesystemWritingActive) != 0 {
						return false
					}

					// a swampot éppp nem írja senki, nincs aktív tranzakció, nem zárjuk éppen le és megfelelünk annak a követelménynek is, hogy
					// az utoljára történt interakció óta eltelt idő nagyobb legyen mint a closeAfterIdle, így a swamp leállítható biztonságosan
					return s.markClosingLocked()

				}()

				// The teardown itself runs outside closeMutex so a long flush
				// never blocks the summon path.
				if shouldFinishClose {
					s.finishClose()
				}

			}()

		}
	}

}

// FilePointerCallbackFunction ez egy callback funkció, amit a chroniclerInterface hív meg, amikor egy filepointer
// event érkezik
func (s *swamp) FilePointerCallbackFunction(filePointerEvents []*chronicler.FileNameEvent) error {

	// ne tegyünk semmit, ha a swamp éppen leállítás alatt van
	if atomic.LoadInt32(&s.closing) == 1 {
		return errors.New("swamp is closing")
	}

	if filePointerEvents == nil {
		return nil
	}

	for _, e := range filePointerEvents {
		if s.beaconKey != nil && e != nil && e.TreasureKey != "" {

			func() {
				treasureObj := s.beaconKey.Get(e.TreasureKey)
				if treasureObj == nil {
					return
				}
				lockerID := treasureObj.StartTreasureGuard(true, guard.BodyAuthID)
				defer treasureObj.ReleaseTreasureGuard(lockerID)
				// set the loader pointer of the treasure
				treasureObj.BodySetFileName(lockerID, e.FileName)
			}()

		}
	}

	return nil

}
