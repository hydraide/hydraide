package hydra

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/hydraide/hydraide/app/core/filesystem"
	"github.com/hydraide/hydraide/app/core/hydra/lock"
	"github.com/hydraide/hydraide/app/core/hydra/swamp"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/chronicler"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/metadata"
	"github.com/hydraide/hydraide/app/core/safeops"
	"github.com/hydraide/hydraide/app/core/settings"
	"github.com/hydraide/hydraide/app/core/settings/setting"
	"github.com/hydraide/hydraide/app/name"
	"github.com/hydraide/hydraide/app/panichandler"
)

type Hydra interface {

	// GetLocker returns the locker interface
	GetLocker() lock.Lock

	// SummonSwamp retrieves a single Swamp object based on its deterministic Island location,
	// and loads all associated Treasures from disk into memory.
	//
	// Parameters:
	// - `islandID`: the ID of the Island (i.e. top-level storage folder) where the Swamp physically resides.
	//               This ID is always provided by the client. It is deterministically computed from the full Swamp name
	//               (Sanctuary / Realm / Swamp) using a fixed hash function. It is not the HydrAIDE server's
	//               responsibility to calculate this value.
	// - `swampName`: the unique logical name of the Swamp.
	//
	// 🧭 Why does the IslandID come from the client?
	// - The routing logic is entirely client-driven: only the client computes the IslandID via hashing.
	// - This ensures that the HydrAIDE server remains stateless and does not make routing decisions.
	// - The same Swamp name will always map to the same IslandID, enabling deterministic access.
	//
	// 🏝️ Why is this important for scaling?
	// - Islands are the smallest physical storage units in HydrAIDE.
	// - They can be freely moved between servers (e.g. via rsync or ZFS) to balance load.
	// - Once moved, only the client’s IslandID → server mapping needs to change — Swamp names remain untouched.
	// - This allows orchestrator-free horizontal scaling and seamless server rebalancing.
	//
	// 💾 Behavior:
	// - If the Swamp is already in memory, the existing instance is returned.
	// - Otherwise, the function uses the provided IslandID and SwampName to construct the disk path,
	//   loads all associated Treasures, and returns the hydrated Swamp.
	//
	// Returns:
	// - A `swamp.Swamp` interface to interact with the loaded Swamp
	// - An error if the Swamp is missing or invalid
	//
	// Example:
	//
	//     island := swampName.GetIslandID(1000)
	//     mySwamp, err := myHydra.SummonSwamp(ctx, island, swampName)
	//     if err != nil {
	//         log.Fatal(err)
	//     }
	//
	//     // Interact with Swamp and its Treasures fully loaded into memory
	SummonSwamp(ctx context.Context, islandID uint64, swampName name.Name) (swampObj swamp.Swamp, err error)

	// IsExistSwamp checks whether the specified Swamp physically exists in the system.
	// This function does not load the Swamp into memory and does not create a new Swamp if it is missing —
	// it performs a non-intrusive existence check, either in-memory or on-disk.
	//
	// Parameters:
	// - `islandID`: the deterministic storage location (Island) where the Swamp is expected to reside.
	//               This must be computed on the client side using the full Swamp name.
	//               See the `SummonSwamp` function for detailed explanation on IslandID usage.
	// - `swampName`: the logical name of the Swamp to check.
	//
	// Returns:
	// - `true` if the Swamp exists (either in memory or on disk)
	// - `false` if the Swamp does not exist
	// - An error if an access or I/O issue occurs
	//
	// Example:
	//
	//     island := swampName.GetIslandID(1000)
	//     exists, err := myHydra.IsExistSwamp(island, swampName)
	//     if err != nil {
	//         log.Fatal(err)
	//     }
	//     if exists {
	//         // Swamp exists
	//     } else {
	//         // Swamp does not exist
	//     }
	IsExistSwamp(islandID uint64, swampName name.Name) (bool, error)

	// SubscribeToSwampEvents enables a Head to subscribe to events from a specific Swamp using a callback function,
	// allowing real-time monitoring or triggering business logic. This is a NON blocking function.
	//
	// This function takes three parameters:
	// - clientID of type uuid.UUID: Uniquely identifies the subscribing Head.
	// - swampName of type name.Name: Specifies the Swamp whose events the Head is interested in.
	// - subscriberEventCallbackFunction of type func(event *swamp.Event): A callback function that is invoked with each event related to the specified Swamp.
	//
	// Once subscribed, the provided callback function is executed in real-time whenever an event occurs in the specified Swamp.
	// This approach simplifies handling events by abstracting away channel management.
	//
	// Example:
	//
	//     myCallback := func(event *swamp.Event) {
	//         // Handle the received event
	//         ...
	//     }
	//
	//     // Subscribe to events of a specific Swamp
	//     err := myHydra.SubscribeToSwampEvents(uuid.New(), name.New("someSwamp"), myCallback)
	//     if err != nil {
	//         // Handle subscription error
	//         ...
	//     }
	//
	// Returns:
	// - An error value: Returns nil if the subscription was successful, otherwise returns an error detailing the issue.
	//
	// Use-cases:
	// 1. Real-time monitoring of a specific Swamp, enabling a Head to react quickly to changes.
	// 2. Triggering other business logic or actions based on events occurring within a Swamp.
	SubscribeToSwampEvents(clientID uuid.UUID, swampName name.Name, subscriberEventCallbackFunction func(event *swamp.Event)) (err error)

	// UnsubscribeFromSwampEvents allows a Head to unsubscribe from events of a specific Swamp, effectively stopping
	// real-time monitoring or triggering of business logic based on those events.
	//
	// This function takes two parameters:
	// - clientID of type uuid.UUID to uniquely identify the unsubscribing Head.
	// - swampName of type name.Name to specify which Swamp's events the Head wants to unsubscribe from.
	//
	// Once unsubscribed, the Head will no longer receive any events related to the specified Swamp. This is useful
	// when a Head no longer needs to monitor the Swamp, or when business logic tied to the Swamp's events is no longer relevant.
	//
	// Example:
	//
	//     // Unsubscribe from events of a specific Swamp
	//     myHydra.UnsubscribeFromSwampEvents(myExistingUUID, name.New("someSwamp"))
	//
	//     // The Head will no longer receive events from the specified Swamp
	//
	// Returns:
	// - No direct return value; the Head will stop receiving events related to the specified Swamp.
	//
	// Use-cases:
	// 1. Ending real-time monitoring of a specific Swamp when it's no longer needed.
	// 2. Preventing unnecessary triggering of business logic or actions that were previously dependent on the Swamp's events.
	//
	// It's in our interest to manage resources efficiently; unsubscribing when monitoring is no longer necessary helps in resource optimization.
	UnsubscribeFromSwampEvents(clientID uuid.UUID, swampName name.Name) (err error)

	// SubscribeToSwampInfo allows a Head to subscribe to specific updates about the state of a given Swamp, particularly
	// changes in the number of Treasures stored within.
	//
	// This function takes three parameters:
	// - clientID of type uuid.UUID: Uniquely identifies the subscribing Head.
	// - swampName of type name.Name: Specifies the Swamp whose state updates the Head wants to receive.
	// - subscriberInfoCallbackFunction of type func(info *swamp.Info): A callback function that is invoked whenever a significant state change occurs.
	//
	// The function provides updates only when the total number of Treasures in the Swamp decreases or becomes zero.
	// This approach ensures performance optimization by limiting notifications to significant changes.
	//
	// If a Swamp with 100 Treasures is destroyed, the last update will indicate that the total count of Treasures is now zero.
	// The subscriber will not be notified of each individual Treasure being destroyed.
	//
	// Example:
	//
	//     myCallback := func(info *swamp.Info) {
	//         // Process the new info update
	//         ...
	//     }
	//
	//     // Subscribe to information updates of a specific Swamp
	//     err := myHydra.SubscribeToSwampInfo(uuid.New(), name.New("someSwamp"), myCallback)
	//     if err != nil {
	//         // Handle subscription error
	//         ...
	//     }
	//
	// Returns:
	// - An error value: Returns nil if the subscription was successful, otherwise returns an error detailing the issue.
	//
	// Use-cases:
	// 1. Real-time analytics related to the Swamp.
	// 2. Dashboard updates to reflect changes in the Swamp's state.
	//
	// It's in our interest to ensure performance efficiency; limiting updates to only significant changes in the Swamp helps achieve this.
	SubscribeToSwampInfo(clientID uuid.UUID, swampName name.Name, subscriberInfoCallbackFunction func(info *swamp.Info)) (err error)

	// UnsubscribeFromSwampInfo allows a Head to unsubscribe from receiving updates about a specific Swamp's state.
	//
	// Parameters:
	// - clientID of type uuid.UUID: Uniquely identifies the unsubscribing Head.
	// - swampName of type name.Name: Specifies which Swamp the Head wants to stop receiving updates about.
	//
	// This function is particularly useful for performance optimization and resource management. Once a Head is unsubscribed,
	// it will no longer receive updates from the specified Swamp, freeing up computational and network resources.
	//
	// Example:
	//
	//     // Unsubscribe from updates of a specific Swamp
	//     myHydra.UnsubscribeFromSwampInfo(myExistingUUID, name.NewName("someSwamp"))
	//
	// Returns:
	// - No direct return value; stops updates from being sent to the Head for the specified Swamp.
	//
	// Use-cases:
	// 1. To stop receiving real-time analytics when no longer required.
	// 2. To manage resources effectively by unsubscribing from Swamps that are no longer of interest.
	//
	// Unsubscribing a Head when updates are no longer needed is in our interest to maintain efficient system performance.
	UnsubscribeFromSwampInfo(clientID uuid.UUID, swampName name.Name) (err error)

	// ListActiveSwamps retrieves and returns a list of currently active Swamps within the system.
	//
	// Parameters: None
	//
	// This function scans the internal data structures to identify Swamps that are currently in an active state,
	// meaning they are either engaged in data processing or are available for task assignment.
	//
	// Example:
	//
	//     // Retrieve the list of active swamps
	//     activeSwamps := myHydra.ListActiveSwamps()
	//
	// Returns:
	// - []string: An array of strings, where each string is the name or identifier of an active Swamp.
	//
	// Use-cases:
	// 1. To monitor the system's current state for debugging or analytical purposes.
	// 2. To identify which Swamps are available for immediate task assignments.
	// 3. To generate reports or dashboards that provide insights into system performance and utilization.
	//
	// Utilizing the ListActiveSwamps function is in our interest when we want to gain visibility into
	// the operational state of our Swamps, thereby enhancing our ability to manage resources and tasks effectively.
	ListActiveSwamps() []string

	// CountActiveSwamps calculates and returns the total number of currently active Swamps in the system.
	//
	// Parameters: None
	//
	// This function is responsible for iterating through the system's internal data structures to count
	// the number of Swamps that are currently active, meaning they are either processing tasks or are ready for new assignments.
	//
	// Example:
	//
	//     // Retrieve the count of active swamps
	//     activeSwampCount := myHydra.CountActiveSwamps()
	//
	// Returns:
	// - int: The total number of active Swamps as an integer.
	//
	// Use-cases:
	// 1. For real-time monitoring of system resource utilization.
	// 2. To help with load balancing decisions by gauging the system’s capacity.
	// 3. To quickly assess the need for scaling the system up or down based on active Swamps.
	//
	// Utilizing the CountActiveSwamps function is in our interest for effective resource allocation and system monitoring,
	// ensuring that we can respond swiftly to changing operational conditions.
	CountActiveSwamps() int

	// GracefulStop cleanly shuts down the server by finishing all ongoing processes and freeing up resources.
	//
	// Important: DO NOT CALL THIS FUNCTION DIRECTLY.
	//
	// This method is invoked automatically by the graceful stop package whenever the server is shutting down.
	// It ensures that all active connections are closed, ongoing tasks are completed, and resources are released,
	// thus enabling a graceful termination of the application.
	//
	// Use-cases:
	// 1. To ensure that no data is lost or corrupted during unplanned shutdowns.
	// 2. To maintain system integrity by safely concluding any in-flight transactions.
	// 3. To prevent abrupt termination that might cause issues in interconnected services or databases.
	//
	// Employing GracefulStop is in our interest as it allows us to maintain high availability and reliability
	// in our services, ensuring a seamless user experience even during maintenance periods.
	GracefulStop()

	// IsShuttingDown reports whether the engine is in the process of shutting down.
	// gRPC interceptors check this so that new write requests can be rejected with
	// codes.Unavailable as soon as a SIGTERM is received, while in-flight writes are
	// allowed to drain naturally.
	IsShuttingDown() bool

	// MarkShuttingDown atomically flips the shutting-down flag and clears the
	// event/info subscriber maps. This is the first stage of shutdown — it does NOT
	// touch open swamps. After this call:
	//   - SummonSwamp and IsExistSwamp return ErrorHydraIsShuttingDown. Both
	//     serve reads as well as writes, so new swamp reads are refused too;
	//     only callers that already hold their swamp can finish.
	//   - IsShuttingDown returns true.
	//   - Subscribers can be detected (via IsShuttingDown) and exit their stream loops.
	//
	// Calling MarkShuttingDown is idempotent and safe to call before GracefulStop.
	// GracefulStop will still perform the same flag flip if MarkShuttingDown was not
	// invoked first.
	MarkShuttingDown()
}

const (
	ErrorHydraIsShuttingDown = "hydra is shutting down"

	// swampGracefulCloseTimeout bounds how long a summon waits for a swamp
	// that is already closing. See the call site in SummonSwamp for the
	// measurements behind the value.
	swampGracefulCloseTimeout = 90 * time.Second

	// swampSlowCloseWarnAfter is the point where a successful but slow close
	// is worth a log line, so the timeout above can be tuned from production
	// evidence rather than from a failed request.
	swampSlowCloseWarnAfter = 10 * time.Second
)

type hydra struct {
	mu           sync.RWMutex
	shuttingDown int32 // Hydra shutting down flag

	// maps that we need to protect by mutexes
	// swamps           map[string]swamp.Swamp
	swamps sync.Map
	// eventSubscribers map[string]map[uuid.UUID]chan *swamp.Event
	eventSubscribers sync.Map
	// infoSubscribers  map[string]map[uuid.UUID]chan *swamp.Info
	infoSubscribers sync.Map

	// summonGates serialises the summons of one swamp name, so two
	// goroutines can never both find the swamp missing and each create (and
	// hand out) their own instance. Guarded by summonGatesMu; see
	// enterSummon.
	summonGatesMu sync.Mutex
	summonGates   map[string]*summonGate

	// creationMu orders the shutdown check of a swamp creation against
	// GracefulStop: a creation registers in creations only while holding it
	// and only when shuttingDown is not set yet. GracefulStop sets the flag,
	// takes and releases creationMu once, and from then on no creation can
	// start, so creations.Wait returns once every creation that passed the
	// check has stored its swamp in the map, where the close pass finds it.
	creationMu        sync.Mutex
	creations         sync.WaitGroup
	creationsInFlight int32 // same count as creations, readable

	// test hooks, nil in production: afterShutdownCheck runs in SummonSwamp
	// right after its first shutdown check, duringSwampCreation runs after a
	// creation registered and before the swamp is built.
	afterShutdownCheck  func()
	duringSwampCreation func()
	// afterFirstClosePass runs when GracefulStop's first close pass
	// finished, beforeCreationsClosePass in its second closer before it
	// waits for the racing creations.
	afterFirstClosePass      func()
	beforeCreationsClosePass func()

	// interfaces
	elysiumInterface  safeops.Safeops
	settingsInterface settings.Settings

	// channels
	eventChannel      chan *swamp.Event
	closeEventChannel chan name.Name
	infoChannel       chan *swamp.Info
	// egyedi locker interface
	lockerInterface     lock.Lock
	filesystemInterface filesystem.Filesystem
}

// New creates a new hydra database
func New(settingsInterface settings.Settings, elysiumInterface safeops.Safeops,
	lockerInterface lock.Lock, filesystemInterface filesystem.Filesystem) Hydra {

	h := &hydra{
		// set interfaces
		settingsInterface: settingsInterface,
		elysiumInterface:  elysiumInterface,
		// set channels
		eventChannel:      make(chan *swamp.Event, 100000),
		closeEventChannel: make(chan name.Name, 100000),
		infoChannel:       make(chan *swamp.Info, 100000),

		// set locker interface
		lockerInterface:     lockerInterface,
		filesystemInterface: filesystemInterface,
	}

	return h

}

// GetLocker returns the locker interface
func (h *hydra) GetLocker() lock.Lock {
	return h.lockerInterface
}

// summonGate is the per-name mutual exclusion of SummonSwamp. sem holds one
// token: the summoner that put it in owns the summon of that name. refs
// counts the summoners that use the gate (inside or waiting) and is guarded
// by hydra.summonGatesMu; the last one removes the gate from the map.
//
// The old gate (a sync.Cond with a waiter count) deleted itself from the map
// whenever its count hit 0, but the count was raised only by summoners that
// waited and lowered by every summoner. With one summoner inside and one
// waiting, the first one's exit removed the gate while the second was taking
// it; a third summoner then created a new gate and ran next to the second.
// Both found no instance after a close, both created one, and both handed
// theirs out: two live instances of one swamp. Writes into the replaced one
// were acknowledged and never seen again, and its destroy deleted the file
// and folders under the other one (PLAN 6.17, 6.18).
type summonGate struct {
	sem  chan struct{}
	refs int
}

// summonGateTestHook is a test-only injection point: it runs right after a
// summoner entered the gate of swampName. Production leaves it unset.
var summonGateTestHook atomic.Pointer[func(swampName string)]

// enterSummon waits until the caller owns the summon of swampName (or ctx is
// done) and returns the release function.
func (h *hydra) enterSummon(ctx context.Context, swampName string) (func(), error) {
	h.summonGatesMu.Lock()
	if h.summonGates == nil {
		h.summonGates = make(map[string]*summonGate)
	}
	gate := h.summonGates[swampName]
	if gate == nil {
		gate = &summonGate{sem: make(chan struct{}, 1)}
		h.summonGates[swampName] = gate
	}
	gate.refs++
	h.summonGatesMu.Unlock()

	leave := func() {
		h.summonGatesMu.Lock()
		gate.refs--
		if gate.refs == 0 {
			delete(h.summonGates, swampName)
		}
		h.summonGatesMu.Unlock()
	}

	select {
	case gate.sem <- struct{}{}:
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}

	if hook := summonGateTestHook.Load(); hook != nil {
		(*hook)(swampName)
	}

	return func() {
		<-gate.sem
		leave()
	}, nil
}

// SummonSwamp creates a new swamp or returns the existing one
// mutexes: clean
func (h *hydra) SummonSwamp(ctx context.Context, islandID uint64, swampName name.Name) (swampObj swamp.Swamp, err error) {

	if atomic.LoadInt32(&h.shuttingDown) == 1 {
		return nil, errors.New(ErrorHydraIsShuttingDown)
	}
	if h.afterShutdownCheck != nil {
		h.afterShutdownCheck()
	}

	// Only one goroutine summons a given swamp at a time, so the swamp can
	// never be created twice.
	leaveSummon, err := h.enterSummon(ctx, swampName.Get())
	if err != nil {
		return nil, err
	}
	defer leaveSummon()

	var swampObject swamp.Swamp

	for {
		select {
		case <-ctx.Done():

			// we can not wait the summoning to finish, because the caller context is done
			// maybe this is a very long-running process, and the caller context is done meanwhile
			slog.Warn("the summoning context is done, summoning is cancelled", "swampName", swampName)

			return nil, errors.New("context is done")

		default:

			// get the info object of the swamp
			swampObject = h.getSwamp(swampName)

			// is the swamp is existing in the hydra
			if swampObject != nil {

				// existing, but it is closing now, so we need to wait for the closing
				// after the closing, the swamp object will be nil, and we will create a new swamp again
				// waiting for the swamp to be closed and deleted from the hydra's map
				// after the closing, the swamp object will be nil, and we will create a new swamp
				// Calling the IsClosing function – if it returns false, it prevents the swamp from closing immediately,
				// giving the caller time to set the BeginVigil instruction so that the swamp doesn't close
				// during the transaction.
				if swampObject.IsClosing() {

					var swampCloseError error

					// We wait until the swamp is removed from the hydra map, so that we can
					// summon it again later. This is a blocking function and will only release
					// once the swamp has been successfully closed.

					func() {

						// This budget has to cover Close()'s flush of the pending write
						// buffer plus the chronicler close, because WaitForGracefulClose
						// returns only once goRoutineContext is cancelled at the end of
						// that teardown.
						//
						// Measured on a single host, no race detector, one treasure per
						// key: a settled 1M-treasure swamp (65 MB) closes in ~6.7s, and
						// the pathological case where the whole backlog is still pending
						// takes ~14.2s. The previous 30s budget therefore left only ~2x
						// headroom at 1M and would have been exhausted somewhere around
						// 2M treasures — on production storage under concurrent load,
						// sooner than that.
						//
						// It stays bounded on purpose. This is also the circuit breaker
						// for a genuinely stuck close: without a ceiling, every summon of
						// that swamp would block indefinitely.
						waitingCtx, cancelFunc := context.WithTimeout(context.Background(), swampGracefulCloseTimeout)
						defer cancelFunc()

						// There are two cases where an error may occur:
						// 1. If the waitingCtx is done, which would indicate the swamp couldn't close in time.
						// 2. If the swamp is not closing at all, for some reason.
						// In both cases, the swamp must be discarded, as it cannot be closed and the code cannot proceed.
						waitStarted := time.Now()
						if closeErr := swampObject.WaitForGracefulClose(waitingCtx); closeErr != nil {
							slog.Error("the swamp could not be closed within the graceful close timeout, so we need to drop it",
								"swampName", swampName, "timeout", swampGracefulCloseTimeout, "closeError", closeErr)
							swampCloseError = closeErr
							return
						}

						// A close that succeeds but takes a long time is the early warning
						// that the budget above is becoming too tight for this dataset.
						// Without this line the only signal is a request that already
						// failed, which is far too late to tune anything.
						if waited := time.Since(waitStarted); waited > swampSlowCloseWarnAfter {
							slog.Warn("waiting for a swamp to close took unusually long",
								"swampName", swampName, "waited", waited, "timeout", swampGracefulCloseTimeout)
						}

					}()

					// Return with an error, because closing took too long — this is a critical failure,
					// and this swamp cannot be summoned again.
					if swampCloseError != nil {
						return nil, swampCloseError
					}

					// No error occurred, the swamp has been successfully closed,
					// so we can move on and begin summoning it again.
					continue

				}

				return swampObject, nil

			}

			// The swamp does not exist in memory, so we need to create it.
			// During creation, other processes trying to access this swamp will still have to wait.
			// A swamp whose files exist but cannot be loaded is refused: it is not
			// stored in the map (it would look empty to reads, and a write plus a
			// delete would remove its file), and every summon tries the load again.
			//
			// The shutdown check at the top is not enough here: a summon that
			// passed it can reach this point after GracefulStop took its
			// snapshot of the open swamps, and a swamp stored after that is
			// never closed, so its buffered writes and deletes are never
			// flushed. beginSwampCreation refuses the creation once the hydra
			// is shutting down, and GracefulStop waits for every creation that
			// it let through, then closes those swamps too.
			if !h.beginSwampCreation() {
				return nil, errors.New(ErrorHydraIsShuttingDown)
			}
			swampObject, err = func() (swamp.Swamp, error) {
				// Deferred, so a panic in the creation (recovered by the
				// gateway) ends it too: a creation left open kept every later
				// GracefulStop waiting for it until the budget ran out. It
				// runs after the Store below, so GracefulStop's close pass
				// after creations.Wait sees this swamp.
				defer h.endSwampCreation()
				if h.duringSwampCreation != nil {
					h.duringSwampCreation()
				}
				created, createErr := h.createNewSwamp(islandID, swampName)
				if createErr != nil {
					return nil, createErr
				}
				// Store the swamp in the hydra map, which is a sync.Map.
				h.swamps.Store(swampName.Get(), created)
				return created, nil
			}()
			if err != nil {
				return nil, err
			}

			// start sending events to the subscribers if there are any clients subscribed to the events
			if h.hasEventSubscriber(swampName) {
				swampObject.StartSendingEvents()
			}

			// start sending information to the subscribers if there are any clients subscribed to the information
			if h.hasInfoSubscriber(swampName) {
				swampObject.StartSendingInformation()
			}

			return swampObject, nil

		}

	}

}

// IsExistSwamp checks if the swamp is existing in the hydras map or in the filesystem
// mutexes: clean
func (h *hydra) IsExistSwamp(islandID uint64, swampName name.Name) (bool, error) {

	// Refuse while shutting down instead of answering. An answer would not let
	// a read through: every read summons the swamp next, and SummonSwamp
	// refuses from the same flag, so the client gets codes.Unavailable either
	// way. Refusing here keeps the two in step and keeps the check out of the
	// close pass. Callers must treat this error as "unknown, retry" (the
	// gateway answers codes.Unavailable), never as "does not exist": the
	// Go SDK reads "does not exist" as an empty swamp.
	if atomic.LoadInt32(&h.shuttingDown) == 1 {
		return false, errors.New(ErrorHydraIsShuttingDown)
	}

	if h.getSwamp(swampName) != nil {
		return true, nil
	}

	// Construct the full path to the swamp's directory.
	swampDataFolderPath := swampName.GetFullHashPath(h.settingsInterface.GetHydraAbsDataFolderPath(), islandID, h.settingsInterface.GetHashFolderDepth(), h.settingsInterface.GetMaxFoldersPerLevel())

	// Check for V2 engine first (.hyd file), then V1 engine (folder)
	// V2 uses a single .hyd file, V1 uses a folder with chunk files
	hydFilePath := swampDataFolderPath + ".hyd"
	_, err := os.Stat(hydFilePath)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		// Permission denied, I/O error and the like: the answer is unknown,
		// not "does not exist". The V1 check below cannot tell either
		// (IsFolderExists reports true on such errors), and "does not exist"
		// would make the Go SDK read the swamp as empty.
		return false, fmt.Errorf("failed to stat swamp file %s: %w", hydFilePath, err)
	}

	// Not found as a V2 file: fall back to V1 folder check
	v1Exists := h.filesystemInterface.IsFolderExists(swampDataFolderPath)
	return v1Exists, nil

}

// ListActiveSwamps returns the list of opened and active swamps
// mutexes: clean
func (h *hydra) ListActiveSwamps() []string {
	var swampNames []string
	h.swamps.Range(func(key, value interface{}) bool {
		swampNames = append(swampNames, key.(string))
		return true
	})
	return swampNames
}

// CountActiveSwamps count the number of opened and active swamps
// mutexes: clean
func (h *hydra) CountActiveSwamps() int {
	elements := 0
	h.swamps.Range(func(key, value interface{}) bool {
		elements++
		return true
	})
	return elements
}

// SubscribeToSwampInfo subscribes to the information channel of the swamp
// mutexes: clean
func (h *hydra) SubscribeToSwampInfo(clientID uuid.UUID, swampName name.Name, subscriberInfoCallbackFunction func(info *swamp.Info)) error {

	if atomic.LoadInt32(&h.shuttingDown) == 1 {
		return errors.New(ErrorHydraIsShuttingDown)
	}

	canonicalForm := swampName.Get()

	defer func() {
		// starts sending information if the swamp exists in the hydra
		if swampObject, ok := h.swamps.Load(canonicalForm); ok {
			swampObject.(swamp.Swamp).StartSendingInformation()
		}
	}()

	if subscribers, ok := h.infoSubscribers.Load(canonicalForm); ok {
		// Always overwrite the subscriber, since the channel may have changed as well.
		subscribers.(*sync.Map).Store(clientID.String(), subscriberInfoCallbackFunction)
		return nil
	}

	// there is no subscribers to this swamp yet
	subscribers := &sync.Map{}
	subscribers.Store(clientID.String(), subscriberInfoCallbackFunction)
	h.infoSubscribers.Store(canonicalForm, subscribers)

	return nil

}

// UnsubscribeFromSwampInfo unsubscribes the user from the information channel of the swamp
// mutexes: clean
func (h *hydra) UnsubscribeFromSwampInfo(clientID uuid.UUID, swampName name.Name) error {

	if atomic.LoadInt32(&h.shuttingDown) == 1 {
		return errors.New(ErrorHydraIsShuttingDown)
	}

	canonicalForm := swampName.Get()

	if subscribers, ok := h.infoSubscribers.Load(canonicalForm); ok {
		subscribers.(*sync.Map).Delete(clientID.String())
	}

	allSubscribers := 0
	h.infoSubscribers.Range(func(key, value interface{}) bool {
		allSubscribers++
		return true
	})

	// stops sending information if the swamp exists and there are no subscribers to information
	if allSubscribers == 0 {
		if swampObject, ok := h.swamps.Load(canonicalForm); ok {
			swampObject.(swamp.Swamp).StopSendingInformation()
		}
	}

	return nil

}

// SubscribeToSwampEvents subscribes to the events channel of the swamp
// mutexes: clean
func (h *hydra) SubscribeToSwampEvents(clientID uuid.UUID, swampName name.Name, subscriberEventCallbackFunction func(event *swamp.Event)) error {

	if atomic.LoadInt32(&h.shuttingDown) == 1 {
		return errors.New(ErrorHydraIsShuttingDown)
	}

	canonicalForm := swampName.Get()

	defer func() {
		// starts the sending events if the swamp exists
		if swampObject, ok := h.swamps.Load(canonicalForm); ok {
			swampObject.(swamp.Swamp).StartSendingEvents()
		}
	}()

	if subscribers, ok := h.eventSubscribers.Load(canonicalForm); ok {
		// Always overwrite the subscriber, since the channel may have changed as well.
		subscribers.(*sync.Map).Store(clientID.String(), subscriberEventCallbackFunction)
		return nil
	}

	// there is no subscribers to this swamp yet
	subscribers := &sync.Map{}
	subscribers.Store(clientID.String(), subscriberEventCallbackFunction)
	h.eventSubscribers.Store(canonicalForm, subscribers)

	return nil

}

// UnsubscribeFromSwampEvents unsubscribes the user from the events channel of the swamp
// mutexes: clean
func (h *hydra) UnsubscribeFromSwampEvents(clientID uuid.UUID, swampName name.Name) error {

	if atomic.LoadInt32(&h.shuttingDown) == 1 {
		return errors.New(ErrorHydraIsShuttingDown)
	}

	canonicalForm := swampName.Get()

	if subscribers, ok := h.eventSubscribers.Load(canonicalForm); ok {
		// ha létezik a subscriber, akkor töröljük azt a mapből
		if _, ok := subscribers.(*sync.Map).Load(clientID.String()); ok {
			subscribers.(*sync.Map).Delete(clientID.String())
		}
	}

	allSubscribers := 0
	h.eventSubscribers.Range(func(key, value interface{}) bool {
		allSubscribers++
		return true
	})

	// stops sending events if the swamp exists and there are no subscribers to events
	if allSubscribers == 0 {
		if swampObject, ok := h.swamps.Load(canonicalForm); ok {
			swampObject.(swamp.Swamp).StopSendingEvents()
		}
	}

	return nil

}

// IsShuttingDown returns whether MarkShuttingDown / GracefulStop has been called.
// Cheap atomic read — safe to call from gRPC interceptors on every request.
func (h *hydra) IsShuttingDown() bool {
	return atomic.LoadInt32(&h.shuttingDown) == 1
}

// MarkShuttingDown flips the shutting-down flag and detaches subscribers.
// Idempotent. Does not touch open swamps; that is GracefulStop's job.
func (h *hydra) MarkShuttingDown() {
	if !atomic.CompareAndSwapInt32(&h.shuttingDown, 0, 1) {
		return
	}
	slog.Info("Hydra marked as shutting down — new writes will be rejected")
	// Drop subscribers so subscribe loops watching IsShuttingDown can exit promptly.
	// Clear, not an assignment of a new sync.Map: summons, callbacks and
	// subscribe calls that are still running read these maps concurrently.
	h.eventSubscribers.Clear()
	h.infoSubscribers.Clear()
}

// beginSwampCreation registers a swamp creation and reports whether it may
// go on. It refuses once the hydra is shutting down. A true result must be
// paired with exactly one endSwampCreation, after the swamp is in the map or
// after the creation failed.
func (h *hydra) beginSwampCreation() bool {
	h.creationMu.Lock()
	defer h.creationMu.Unlock()
	if atomic.LoadInt32(&h.shuttingDown) == 1 {
		return false
	}
	h.creations.Add(1)
	atomic.AddInt32(&h.creationsInFlight, 1)
	return true
}

// endSwampCreation ends a creation that beginSwampCreation let through.
func (h *hydra) endSwampCreation() {
	atomic.AddInt32(&h.creationsInFlight, -1)
	h.creations.Done()
}

// swampCreationsInFlight returns how many swamp creations that passed
// beginSwampCreation have not finished yet. Call it only after shuttingDown is
// set: reading the count under creationMu orders this call after every
// beginSwampCreation that registered and before every later one, which sees
// the flag and refuses. So the count can only fall from here, no Add can
// follow, and the WaitGroup is never reused across a Wait. A 0 means every
// creation has already stored its swamp (or failed).
func (h *hydra) swampCreationsInFlight() int32 {
	h.creationMu.Lock()
	defer h.creationMu.Unlock()
	return atomic.LoadInt32(&h.creationsInFlight)
}

const (
	// gracefulStopBudget is how long GracefulStop waits for every open swamp
	// to finish closing (flush + fsync + file close) before it gives up and
	// returns. systemd sends SIGKILL after TimeoutStopSec=3min, and
	// server.Stop() can spend up to 60 s on the gRPC GracefulStop before it
	// reaches hydra, so 100 s keeps the whole shutdown inside that window with
	// a margin. Returning earlier while closes are still running lets main()
	// call os.Exit in the middle of block writes, which tears .hyd files.
	gracefulStopBudget = 100 * time.Second

	// gracefulStopForceCloseAfter is when GracefulStop starts the force-close
	// pass over the swamps that are still open.
	gracefulStopForceCloseAfter = 10 * time.Second

	// gracefulStopVigilWait is how long, from the start of GracefulStop, a
	// swamp close waits for the operations that still hold the swamp (active
	// vigils) before it flushes anyway. server.Stop() has already drained the
	// gRPC calls, so a vigil still held here belongs to a call that outlived
	// that drain. 30 s leaves the flush (measured up to ~14 s for a 1M-treasure
	// backlog, see swampGracefulCloseTimeout) inside gracefulStopBudget.
	gracefulStopVigilWait = 30 * time.Second

	// gracefulStopPollInterval is how often GracefulStop checks progress.
	gracefulStopPollInterval = 1 * time.Second

	// swampCloseWorkers bounds how many swamps are closed in parallel during
	// shutdown. Each swamp has its own file, so closes are independent; a
	// sequential pass is too slow on instances with many open swamps.
	swampCloseWorkers = 32

	// maxSwampNamesInStopLog bounds the swamp name list logged when the
	// budget runs out.
	maxSwampNamesInStopLog = 50
)

// GracefulStop close function for the graceful stop package
// DO NOT CALL THIS FUNCTION DIRECTLY
// the graceful stop package calls this function when the server is shutting down
//
// It closes every open swamp in parallel and returns only when no swamp is
// open and every close goroutine it started has finished, or when
// gracefulStopBudget runs out. After gracefulStopForceCloseAfter a second
// (force-close) pass calls Close on the swamps that are still open; Close is
// idempotent, so a swamp whose close is already running is not touched twice.
// mutexes: clean
func (h *hydra) GracefulStop() {
	h.gracefulStopWithin(gracefulStopBudget, gracefulStopForceCloseAfter, gracefulStopPollInterval, gracefulStopVigilWait)
}

// gracefulStopWithin is GracefulStop with injectable timings for tests.
//
// Every swamp close waits for the swamp's active vigils before its flush, at
// most until start+vigilWait. A vigil that is still held then is logged with
// the swamp name and the swamp is flushed anyway: its data saved so far is
// kept, only a save the holder makes after the flush is lost. The budget
// logic below is unchanged.
func (h *hydra) gracefulStopWithin(budget, forceCloseAfter, pollInterval, vigilWait time.Duration) {

	slog.Info("Graceful stop of the hydra executed")

	// Idempotent flag set + subscriber detach. Safe even if MarkShuttingDown
	// was already called from server.Stop().
	h.MarkShuttingDown()

	start := time.Now()
	vigilDeadline := start.Add(vigilWait)

	// A summon that passed the shutdown check before the flag flipped may
	// still be building its swamp, which the first close pass does not see.
	// The count is taken here, before that pass starts: a creation counted
	// in it is closed by the pass after creations.Wait below, and one that
	// is not counted had already stored its swamp, which the first pass then
	// finds. (Read later, in the second closer, a creation that stored its
	// swamp after the first pass's snapshot and ended before the read was
	// missed by both passes and left to the force pass.)
	racingCreations := h.swampCreationsInFlight()

	// closersWG tracks the two close passes, so we never return while one of
	// them is still in the middle of a flush, even if its swamp has already
	// left the swamps map.
	var closersWG sync.WaitGroup
	closersWG.Add(2)
	panichandler.SafeGo("swamp-closing", func() {
		defer closersWG.Done()
		h.tryToCloseAllSwamps(vigilDeadline)
		if h.afterFirstClosePass != nil {
			h.afterFirstClosePass()
		}
	})
	// Wait for the racing creations (bounded by the budget loop below like
	// every closer) and close what they stored. A swamp the first pass is
	// already closing returns from Close at once (Close is idempotent).
	// Without this pass GracefulStop returned with such a swamp open and its
	// acknowledged buffered writes and deletes were never flushed.
	panichandler.SafeGo("swamp-closing-after-creations", func() {
		defer closersWG.Done()
		if h.beforeCreationsClosePass != nil {
			h.beforeCreationsClosePass()
		}
		if racingCreations > 0 {
			h.creations.Wait()
			slog.Info("swamp creations that raced the shutdown finished, closing their swamps")
			h.tryToCloseAllSwamps(vigilDeadline)
		}
	})
	closersDone := make(chan struct{})
	panichandler.SafeGo("swamp-closing-wait", func() {
		closersWG.Wait()
		close(closersDone)
	})
	// The force pass has its own done channel: started after the two passes
	// may already have finished, an Add on closersWG could follow its count
	// reaching zero (a WaitGroup reused while its Wait may not have
	// returned), and closersDone, already closed, would let GracefulStop
	// return in the middle of the force pass's flushes.
	var forceDone chan struct{}

	slog.Info("waiting for graceful stop", "budget", budget)

	forceCloseStarted := false
	for {

		openedSwamps := h.CountActiveSwamps()
		closersFinished := isClosed(closersDone) && (forceDone == nil || isClosed(forceDone))

		if openedSwamps == 0 && closersFinished {
			slog.Info("all swamps are gracefully closed, hydra is shutting down",
				"elapsed", time.Since(start))
			return
		}

		elapsed := time.Since(start)
		if elapsed >= budget {
			names := h.ListActiveSwamps()
			listed := names
			if len(listed) > maxSwampNamesInStopLog {
				listed = listed[:maxSwampNamesInStopLog]
			}
			slog.Error("graceful stop budget exhausted, returning with swamps still open",
				"budget", budget,
				"openSwamps", openedSwamps,
				"closersFinished", closersFinished,
				"swampNames", strings.Join(listed, ", "),
				"swampNamesTruncated", len(names) > len(listed))
			return
		}

		slog.Info("opened swamps", "count", openedSwamps, "closersFinished", closersFinished, "elapsed", elapsed)

		if !forceCloseStarted && elapsed >= forceCloseAfter && openedSwamps > 0 {
			forceCloseStarted = true
			slog.Error("can not close all swamps in time, force close the remaining swamps",
				"after", forceCloseAfter,
				"openSwamps", openedSwamps)
			done := make(chan struct{})
			forceDone = done
			panichandler.SafeGo("force-close-swamps", func() {
				defer close(done)
				h.forceCloseRemainingSwamps(vigilDeadline)
			})
		}

		// Sleep until the next poll, but wake up as soon as the closers finish.
		wake := closersDone
		if isClosed(closersDone) && forceDone != nil {
			wake = forceDone
		}
		select {
		case <-wake:
		case <-time.After(pollInterval):
		}
	}

}

// isClosed reports whether ch is closed, without blocking.
func isClosed(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// forceCloseRemainingSwamps calls Close on every swamp that is still open.
// It does not write treasures itself: Close flushes them, and a separate
// write next to a close that is already running could reopen the chronicler
// writer after the close released it. A swamp whose close is in progress
// returns from Close immediately; GracefulStop keeps waiting until it leaves
// the swamps map.
func (h *hydra) forceCloseRemainingSwamps(vigilDeadline time.Time) {
	h.closeSwampsInParallel(func(s swamp.Swamp) {
		slog.Error("the swamp is still open, closing it again",
			"swampName", s.GetName().Get(),
			"swampIsClosing", s.IsClosing())
		s.StopSendingInformation()
		s.StopSendingEvents()
		s.CloseWithVigilDeadline(vigilDeadline)
	})
}

func (h *hydra) tryToCloseAllSwamps(vigilDeadline time.Time) {

	slog.Info("try to closing all open swamps.....")

	h.closeSwampsInParallel(func(s swamp.Swamp) {
		// Stop it from sending any more information to the channel.
		// This is important in case there are still active subscribers.
		s.StopSendingInformation()
		s.StopSendingEvents()
		// close the swamp; the vigil wait before its flush ends at the
		// shutdown's vigil deadline
		s.CloseWithVigilDeadline(vigilDeadline)
	})

}

// closeSwampsInParallel runs closeFn on every swamp in the map with at most
// swampCloseWorkers running at once, and returns when all of them finished.
func (h *hydra) closeSwampsInParallel(closeFn func(s swamp.Swamp)) {
	var swamps []swamp.Swamp
	h.swamps.Range(func(_, value interface{}) bool {
		swamps = append(swamps, value.(swamp.Swamp))
		return true
	})
	if len(swamps) == 0 {
		return
	}

	work := make(chan swamp.Swamp)
	var wg sync.WaitGroup
	workers := swampCloseWorkers
	if len(swamps) < workers {
		workers = len(swamps)
	}
	for i := 0; i < workers; i++ {
		wg.Add(1)
		panichandler.SafeGo("swamp-close-worker", func() {
			defer wg.Done()
			for s := range work {
				closeFn(s)
			}
		})
	}
	for _, s := range swamps {
		work <- s
	}
	close(work)
	wg.Wait()
}

// createNewSwamp creates a new swamp (the caller adds it to the map). It
// returns an error when the swamp's files exist but cannot be loaded.
func (h *hydra) createNewSwamp(islandID uint64, swampName name.Name) (swamp.Swamp, error) {

	// get the setting of the swamp
	swampSettings := h.settingsInterface.GetBySwampName(swampName)

	swampDataFolderPath := swampName.GetFullHashPath(h.settingsInterface.GetHydraAbsDataFolderPath(), islandID, h.settingsInterface.GetHashFolderDepth(), h.settingsInterface.GetMaxFoldersPerLevel())

	// Check if V2 engine is enabled (needed before creating metadata)
	useV2 := h.settingsInterface.IsV2Engine() || swampSettings.UseChroniclerV2()

	// Create metadata interface - different for V1 and V2 engines
	// - V1: Full metadata with file persistence (GOB encoded meta file)
	// - V2: NoOp metadata (dummy) - actual metadata is in .hyd file
	var metadataInterface metadata.Metadata
	if useV2 {
		// V2 engine: Use lightweight NoOp metadata (no file I/O, minimal memory)
		// The V2 chronicler handles all metadata in the .hyd file
		metadataInterface = metadata.NewNoop()
	} else {
		// V1 engine: Full metadata with file persistence
		metadataInterface = metadata.New(swampDataFolderPath)
		metadataInterface.LoadFromFile()
	}
	// Set swamp name for both engines (needed for reverse lookup)
	metadataInterface.SetSwampName(swampName)

	// create the new filesystem
	var fss *swamp.FilesystemSettings
	// init chronicler if the swamp is permanent-type
	if swampSettings.GetSwampType() == setting.PermanentSwamp {
		fss = &swamp.FilesystemSettings{}
		fss.ChroniclerInterface = h.loadChronicler(swampSettings, swampDataFolderPath, metadataInterface, swampName, useV2)
		fss.WriteInterval = swampSettings.GetWriteInterval()
	}

	// create the swamp with the filesystem
	swampObject, err := swamp.Open(swampName, swampSettings.GetCloseAfterIdle(), fss, h.eventCallbackFunction, h.infoCallbackFunction, h.closeEventCallbackFunction, metadataInterface)
	if err != nil {
		return nil, fmt.Errorf("summon swamp %s: %w", swampName.Get(), err)
	}
	return swampObject, nil

}

// loadChronicler loads the filesystem of the swamp or create a new one if it is not existing
func (h *hydra) loadChronicler(swampSettings setting.Setting, swampDataFolderPath string, metadataInterface metadata.Metadata, swampName name.Name, useV2 bool) chronicler.Chronicler {

	// Construct the full path to the swamp's directory.
	maxFileSizeBytes := swampSettings.GetMaxFileSizeByte()

	var fs chronicler.Chronicler

	if useV2 {
		// Use new append-only V2 chronicler (32-112x faster, 50% less storage)
		// V2 chronicler stores metadata (including swamp name) directly in the .hyd file
		fs = chronicler.NewV2WithName(swampDataFolderPath, h.settingsInterface.GetHashFolderDepth(), swampName.Get())
	} else {
		// Use legacy V1 chronicler (filesystem-based, multi-chunk)
		fs = chronicler.New(swampDataFolderPath, maxFileSizeBytes, h.settingsInterface.GetHashFolderDepth(), h.filesystemInterface, metadataInterface)
	}

	fs.CreateDirectoryIfNotExists()

	return fs

}

// getSwamp returns the swamp itself from the map
func (h *hydra) getSwamp(swampName name.Name) (swampObject swamp.Swamp) {
	if swampObj, ok := h.swamps.Load(swampName.Get()); ok {
		s := swampObj.(swamp.Swamp)
		return s
	}
	return nil
}

// hasEventSubscriber checks if the swamp has any event subscribers
func (h *hydra) hasEventSubscriber(swampName name.Name) bool {

	canonicalForm := swampName.Get()

	if subscribers, ok := h.eventSubscribers.Load(canonicalForm); ok {
		eventSubscribers := 0
		subscribers.(*sync.Map).Range(func(key, value interface{}) bool {
			eventSubscribers++
			return true
		})
		if eventSubscribers > 0 {
			return true
		}
	}

	return false

}

// hasEventSubscriber checks if the swamp has any event subscribers
func (h *hydra) hasInfoSubscriber(swampName name.Name) bool {

	canonicalForm := swampName.Get()
	if subscribers, ok := h.infoSubscribers.Load(canonicalForm); ok {
		infoSubscribers := 0
		subscribers.(*sync.Map).Range(func(key, value interface{}) bool {
			infoSubscribers++
			return true
		})
		if infoSubscribers > 0 {
			return true
		}
	}

	return false
}

// eventCallbackFunction send the eventChannelHandler to all subscribed clients
func (h *hydra) eventCallbackFunction(event *swamp.Event) {

	swampName := event.SwampName

	if subscribers, ok := h.eventSubscribers.Load(swampName.Get()); ok {

		treasureID := ""
		if event.Treasure != nil {
			treasureID = event.Treasure.GetKey()
		}
		oldTreasureID := ""
		if event.OldTreasure != nil {
			oldTreasureID = event.OldTreasure.GetKey()
		}

		subscribers.(*sync.Map).Range(func(key, value interface{}) bool {

			if value == nil {

				slog.Error("the callback function is nil, this is a bug, the callback function should not be nil",
					"swampName", swampName,
					"subscriberID", key,
					"eventTreasureKey", treasureID,
					"eventOldTreasureKey", oldTreasureID)

				return true
			}

			// let's try to send the event to the client
			// select for the case when the channel is full or closed
			if function, ok := value.(func(event *swamp.Event)); ok {

				function(event) // Csak akkor hívjuk, ha a type assertion sikeres.

			} else {

				clientUUID, err := uuid.Parse(key.(string))
				if err != nil {

					slog.Error("can not parse the subscriberID to UUID",
						"swampName", swampName,
						"subscriberID", key)

					return true
				}

				// unsubscribe the client from the event channel, because the channel is full or closed
				if err := h.UnsubscribeFromSwampEvents(clientUUID, event.SwampName); err != nil {

					slog.Error("can not unsubscribe the client from the event channel",
						"swampName", swampName,
						"subscriberID", key)

					return true
				}

				slog.Warn("can not send event to the subscribed user because the callback function is not a func(event *swamp.Event) type. The client forced to unsubscribe from the event channel.",
					"swampName", swampName,
					"subscriberID", key)

				return true

			}

			return true

		})
	}

}

func (h *hydra) infoCallbackFunction(si *swamp.Info) {

	if subscribers, ok := h.infoSubscribers.Load(si.SwampName.Get()); ok {

		subscribers.(*sync.Map).Range(func(key, value interface{}) bool {

			if value == nil {

				slog.Error("the callback function is nil, this is a bug, the callback function should not be nil",
					"swampName", si.SwampName,
					"subscriberID", key,
					"info", si.AllElements)

				return true
			}

			if function, ok := value.(func(info *swamp.Info)); ok {
				function(si)
			} else {

				// unsubscribe the client from the event channel if the swamp is closing
				clientUUID, err := uuid.Parse(key.(string))
				if err != nil {

					slog.Error("can not parse the subscriberID to UUID",
						"swampName", si.SwampName,
						"subscriberID", key)

					return true
				}
				// unsubscribe the client from the event channel, because the channel is full or closed
				if err := h.UnsubscribeFromSwampInfo(clientUUID, si.SwampName); err != nil {

					slog.Error("can not unsubscribe the client from the swamp information",
						"swampName", si.SwampName,
						"subscriberID", key)

					return true
				}

				slog.Warn("can not send info to the subscribed user because the callback function is not a func(info *swamp.Info) type. The client forced to unsubscribe from the swamp informations.",
					"swampName", si.SwampName)

				return true

			}

			return true

		})
	}

}

// closeEventCallbackFunction removes the swamp from the opened swamps map
func (h *hydra) closeEventCallbackFunction(swampName name.Name) {
	h.swamps.Delete(swampName.Get())
}
