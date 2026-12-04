package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/hydraide/hydraide/app/core/hydra"
	"github.com/hydraide/hydraide/app/core/hydra/swamp"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure/guard"
	"github.com/hydraide/hydraide/app/core/settings"
	"github.com/hydraide/hydraide/app/core/zeus"
	"github.com/hydraide/hydraide/app/name"
	"github.com/hydraide/hydraide/app/server/observer"
	"github.com/hydraide/hydraide/app/server/telemetry"
	hydrapb "github.com/hydraide/hydraide/sdk/go/hydraidego/v3/hydraidepbgo"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type Gateway struct {
	hydrapb.UnimplementedHydraideServiceServer
	ObserverInterface     observer.Observer
	SettingsInterface     settings.Settings
	ZeusInterface         zeus.Zeus
	DefaultCloseAfterIdle int64
	DefaultWriteInterval  int64
	DefaultFileSize       int64
	TelemetryCollector    telemetry.Collector
	// ShutdownCtx is cancelled at the very start of server.Stop(). Long-running
	// stream handlers (Subscribe*) select on this so they exit promptly during
	// shutdown instead of blocking grpcServer.GracefulStop() forever.
	// Nil is allowed (handlers fall back to client-context-only) so existing
	// tests/wiring keep working.
	ShutdownCtx context.Context
}

// buildKeySet creates a set from a list of keys for O(1) inclusion/exclusion lookup.
// Returns nil if the input is empty, so callers can skip the check entirely.
func buildKeySet(keys []string) map[string]struct{} {
	if len(keys) == 0 {
		return nil
	}
	m := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		m[k] = struct{}{}
	}
	return m
}

func (g Gateway) Heartbeat(_ context.Context, in *hydrapb.HeartbeatRequest) (*hydrapb.HeartbeatResponse, error) {
	return &hydrapb.HeartbeatResponse{
		Pong: in.Ping,
	}, nil
}

func (g Gateway) Lock(ctx context.Context, in *hydrapb.LockRequest) (*hydrapb.LockResponse, error) {

	// try to summon the swamp
	lockerInterface := g.ZeusInterface.GetHydra().GetLocker()

	// Set the TTL to the required minimum value if it is less than or equal to 1000 milliseconds
	if in.GetTTL() <= 1000 {
		// set the TTL to 1000 milliseconds to prevent too short TTLs
		in.TTL = 1000
	}

	// what is the lock key is an empty string
	if in.GetKey() == "" {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "Lock key cannot be empty")
	}

	// Wait for the lock on the client's own context. A client that gives up
	// (deadline exceeded, cancelled, connection dropped) is removed from the
	// queue and never acquires the lock; otherwise its abandoned request would
	// take the lock once the current holder unlocks and keep it for the full
	// TTL, because the client never learns the lockID and cannot Unlock it.
	// The acquired lock's lifetime is bound to its TTL only (the locker's
	// watchdog does not watch this ctx), so the handler returning, which
	// cancels ctx, does not release a granted lock.
	lockID, err := lockerInterface.Lock(ctx, in.GetKey(), time.Duration(in.GetTTL())*time.Millisecond)
	if err != nil {
		// return with grpc error message
		return nil, status.Error(codes.DeadlineExceeded, fmt.Sprintf("lock deadline exceeded: %s", err.Error()))
	}

	// The client may have gone away between the grant and this point. It
	// will never see the lockID, so release the lock now instead of letting
	// it block the key until the TTL expires.
	if ctx.Err() != nil {
		_ = lockerInterface.Unlock(in.GetKey(), lockID)
		return nil, status.Error(codes.DeadlineExceeded, fmt.Sprintf("lock deadline exceeded: %s", ctx.Err().Error()))
	}

	return &hydrapb.LockResponse{
		LockID: lockID,
	}, nil

}

func (g Gateway) Unlock(_ context.Context, in *hydrapb.UnlockRequest) (*hydrapb.UnlockResponse, error) {

	// wha it the lock key is empty
	if in.GetKey() == "" {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "Lock key cannot be empty")
	}

	// what if the lock ID is empty
	if in.GetLockID() == "" {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "Lock ID cannot be empty")
	}

	// try to summon the swamp
	lockerInterface := g.ZeusInterface.GetHydra().GetLocker()
	// unlock the system
	if err := lockerInterface.Unlock(in.GetKey(), in.GetLockID()); err != nil {
		// return with grpc error message
		return nil, status.Error(codes.NotFound, fmt.Sprintf("lock not found: %s", err.Error()))
	}
	return &hydrapb.UnlockResponse{}, nil

}

func (g Gateway) RegisterSwamp(_ context.Context, in *hydrapb.RegisterSwampRequest) (*hydrapb.RegisterSwampResponse, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	if in.SwampPattern == "" {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "SwampPattern cannot be empty")
	}

	// try to create the pattern from the input string
	swampPattern := name.Load(in.SwampPattern)

	closeAfterIdle := g.DefaultCloseAfterIdle

	if in.CloseAfterIdle > 0 {
		closeAfterIdle = in.CloseAfterIdle
	}

	var fss *settings.FileSystemSettings
	if !in.IsInMemorySwamp {

		fss = &settings.FileSystemSettings{}
		if in.WriteInterval != nil && *in.WriteInterval > 0 {
			fss.WriteIntervalSec = *in.WriteInterval
		} else {
			fss.WriteIntervalSec = g.DefaultWriteInterval
		}

		if in.MaxFileSize != nil && *in.MaxFileSize > 0 {
			fss.MaxFileSizeByte = *in.MaxFileSize
		} else {
			fss.MaxFileSizeByte = g.DefaultFileSize
		}

	}

	g.SettingsInterface.RegisterPattern(swampPattern, in.IsInMemorySwamp, closeAfterIdle, fss)

	return &hydrapb.RegisterSwampResponse{}, nil

}

func (g Gateway) DeRegisterSwamp(_ context.Context, in *hydrapb.DeRegisterSwampRequest) (*hydrapb.DeRegisterSwampResponse, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	if in.SwampPattern == "" {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "SwampPattern cannot be empty")
	}

	// try to create the pattern from the input string
	swampPattern := name.Load(in.SwampPattern)

	g.SettingsInterface.DeregisterPattern(swampPattern)

	return &hydrapb.DeRegisterSwampResponse{}, nil

}

func (g Gateway) Set(ctx context.Context, in *hydrapb.SetRequest) (*hydrapb.SetResponse, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	// validate all the requests
	for _, swampRequest := range in.GetSwamps() {
		// check if the swamp name is valid and exist or not
		// we don't need to check the existence of the swamp because we will create it if it does not exist
		if _, err := checkSwampName(g.ZeusInterface, swampRequest.GetIslandID(), swampRequest.SwampName, false); err != nil {
			return nil, err
		}
		if swampRequest.GetKeyValues() == nil {
			// return with grpc error message
			return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("KeyValues cannot be empty for the swamp: %s", swampRequest.GetSwampName()))
		}
	}

	// try to summon the swamp
	hydraInterface := g.ZeusInterface.GetHydra()

	var swampResponses []*hydrapb.SwampResponse

	// savedAny is set once a Save of this request changed a key: from then on
	// no failure (a key, a later swamp's summon or existence check) may be
	// answered with a code the client retries, the replay would write the
	// saved keys a second time. A Save that changed nothing (StatusSame) does
	// not count: replaying it writes the same value again.
	savedAny := false

	for _, swampRequest := range in.GetSwamps() {

		swampResponse := &hydrapb.SwampResponse{
			SwampName: swampRequest.SwampName,
		}

		// don't need to check the error, because we already checked it in the previous loop
		swampName := name.Load(swampRequest.SwampName)

		var internalError error

		func() {

			// this is a meaningless setting
			if !swampRequest.GetCreateIfNotExist() && !swampRequest.GetOverwrite() {
				swampResponses = append(swampResponses, &hydrapb.SwampResponse{
					SwampName:       swampRequest.SwampName,
					KeysAndStatuses: []*hydrapb.KeyStatusPair{},
					ErrorCode:       hydrapb.SwampResponse_CanNotBeExecuted.Enum(),
				})
				return
			}

			// check if the swamp already exists if the
			if !swampRequest.GetCreateIfNotExist() {
				isExist, err := hydraInterface.IsExistSwamp(swampRequest.GetIslandID(), swampName)
				if err != nil {
					// an error is not "does not exist" (e.g. shutdown in progress)
					internalError = err
					return
				}
				if !isExist {
					swampResponses = append(swampResponses, &hydrapb.SwampResponse{
						SwampName:       swampRequest.SwampName,
						KeysAndStatuses: []*hydrapb.KeyStatusPair{},
						ErrorCode:       hydrapb.SwampResponse_SwampDoesNotExist.Enum(),
					})
					return
				}
			}

			// mutating path: summon with the vigil already held, so the write
			// cannot land in an instance that is being torn down
			swampInterface, releaseVigil, err := summonForWrite(ctx, hydraInterface, swampRequest.GetIslandID(), swampName)
			if err != nil {
				// return with grpc error message
				internalError = err
				return
			}
			defer releaseVigil()

			response := make([]*hydrapb.KeyStatusPair, 0)

			for _, item := range swampRequest.GetKeyValues() {

				// if "create if not" exist is false and the treasure does not exist
				if !swampRequest.GetCreateIfNotExist() && !swampInterface.TreasureExists(item.Key) {
					response = append(response, &hydrapb.KeyStatusPair{
						Key:    item.Key,
						Status: hydrapb.Status_NOT_FOUND,
					})
					continue
				}

				if !swampRequest.Overwrite && swampInterface.TreasureExists(item.Key) {
					response = append(response, &hydrapb.KeyStatusPair{
						Key:    item.Key,
						Status: hydrapb.Status_NOTHING_CHANGED,
					})
					// check the treasure and skip if it exists
					continue
				}

				// anonymous function to handle the treasure
				func() {

					// get or create the live treasure and start its guard;
					// writing into an object that a racing delete detached
					// while this call waited would lose the value
					treasureInterface, guardID, err := guardLiveTreasure(swampInterface, item.Key)
					if err != nil {
						internalError = liveTreasureKeepsChangingStatus(item.Key, err, savedAny,
							"the keys and swamps before it in this request were saved, this key and the ones after it were not")
						return
					}
					defer treasureInterface.ReleaseTreasureGuard(guardID)

					// set the content type and content
					keyValuesToTreasure(item, treasureInterface, guardID)

					treasureStatus := treasureInterface.Save(guardID)
					if treasureStatus != treasure.StatusSame {
						savedAny = true
					}

					// save the treasure to the Hydra
					responseStatus := convertTreasureStatusToPbStatus(treasureStatus)

					// add the key and status to the response
					response = append(response, &hydrapb.KeyStatusPair{
						Key:    item.Key,
						Status: responseStatus,
					})

				}()

				if internalError != nil {
					return
				}

			}

			swampResponse.KeysAndStatuses = response

		}()

		if internalError != nil {
			internalError = hydraErrorStatus(internalError)
			// a key failure already carries the right code (see
			// liveTreasureKeepsChangingStatus); a swamp-level failure after
			// an earlier swamp saved a key must not be retried either
			if savedAny && status.Code(internalError) != codes.OutOfRange {
				return nil, appliedThenFailedStatus(internalError, fmt.Sprintf("swamp %q", swampRequest.GetSwampName()),
					"the swamps before it in this request were saved, this swamp and the ones after it were not")
			}
			// return with grpc error message
			return nil, internalError
		}

		swampResponses = append(swampResponses, swampResponse)

	}

	// return with all the keys and statuses that we saved
	return &hydrapb.SetResponse{
		Swamps: swampResponses,
	}, nil

}

func (g Gateway) Get(ctx context.Context, in *hydrapb.GetRequest) (*hydrapb.GetResponse, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	// validate all the requests
	// For single swamp requests, we validate existence upfront (fail-fast)
	// For batch requests (multiple swamps), we handle existence per-swamp in the response
	checkExistence := len(in.GetSwamps()) == 1

	for _, swampRequest := range in.GetSwamps() {
		// check if the swamp name is valid (and exists if single request)
		if _, err := checkSwampName(g.ZeusInterface, swampRequest.GetIslandID(), swampRequest.SwampName, checkExistence); err != nil {
			return nil, err
		}
		if swampRequest.GetKeys() == nil || swampRequest.GetKeys()[0] == "" {
			// return with grpc error message
			return nil, status.Error(codes.InvalidArgument, "Keys cannot be empty")
		}
	}

	// try to summon the swamp
	hydraInterface := g.ZeusInterface.GetHydra()

	var swamps []*hydrapb.GetSwampResponse

	// iterating over the requests
	for _, swampRequest := range in.GetSwamps() {

		// don't need to check the error, because we already checked it in the previous loop
		swampName := name.Load(swampRequest.SwampName)

		swampResponse := &hydrapb.GetSwampResponse{
			SwampName: swampRequest.SwampName,
		}

		var internalError error

		func() {

			// check if the swamp already exists
			// because we need to prevent the creation of a new swamp
			isExist, err := hydraInterface.IsExistSwamp(swampRequest.GetIslandID(), swampName)
			if err != nil {
				// an error is not "does not exist" (e.g. shutdown in progress)
				internalError = err
				return
			}
			if !isExist {
				swampResponse.IsExist = false // override the default value
				return
			}

			// Swamp exists - set the flag explicitly
			swampResponse.IsExist = true

			swampInterface, err := hydraInterface.SummonSwamp(ctx, swampRequest.GetIslandID(), swampName)
			if err != nil {
				// internal error
				internalError = err
				return
			}

			// begin the vigil, to prevent closing of the swamp
			swampInterface.BeginVigil()
			defer swampInterface.CeaseVigil()

			var response []*hydrapb.Treasure

			for _, key := range swampRequest.GetKeys() {

				t := &hydrapb.Treasure{
					Key:     key,
					IsExist: true, // default value
				}

				treasureInterface, err := swampInterface.GetTreasure(key)
				if err != nil {
					// the treasure does not exist
					t.IsExist = false // override the default value
				} else {
					// convert the treasure from the hydra to the protobuf format
					treasureToKeyValuePair(treasureInterface, t)
				}

				// add the treasure to the response
				response = append(response, t)

			}

			swampResponse.Treasures = response

		}()

		if internalError != nil {
			// return with grpc error message
			return nil, hydraErrorStatus(internalError)
		}

		swamps = append(swamps, swampResponse)

	}

	// return with all the treasures that we found
	return &hydrapb.GetResponse{
		Swamps: swamps,
	}, nil

}

func (g Gateway) GetAll(ctx context.Context, in *hydrapb.GetAllRequest) (*hydrapb.GetAllResponse, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	// check if the swamp name is valid and exist or not
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, true)
	if err != nil {
		return nil, err
	}

	hydraInterface := g.ZeusInterface.GetHydra()

	// summon the swamp
	swampInterface, err := hydraInterface.SummonSwamp(ctx, in.GetIslandID(), swampName)
	if err != nil {
		// return with grpc error message
		return nil, hydraErrorStatus(err)
	}

	// begin the vigil, to prevent closing of the swamp
	swampInterface.BeginVigil()
	defer swampInterface.CeaseVigil()

	treasures := swampInterface.GetAll()

	var response []*hydrapb.Treasure
	for _, treasureInterface := range treasures {
		t := &hydrapb.Treasure{}
		treasureToKeyValuePair(treasureInterface, t)
		response = append(response, t)
	}

	return &hydrapb.GetAllResponse{
		Treasures: response,
	}, nil

}

func (g Gateway) GetByIndex(ctx context.Context, in *hydrapb.GetByIndexRequest) (*hydrapb.GetByIndexResponse, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, true)
	if err != nil {
		return nil, err
	}

	hydraInterface := g.ZeusInterface.GetHydra()

	// summon the swamp
	swampInterface, err := hydraInterface.SummonSwamp(ctx, in.GetIslandID(), swampName)
	if err != nil {
		// return with grpc error message
		return nil, hydraErrorStatus(err)
	}

	// begin the vigil, to prevent closing of the swamp
	swampInterface.BeginVigil()
	defer swampInterface.CeaseVigil()

	fromTime, toTime := parseOptionalTimestamps(in.GetFromTime(), in.GetToTime())

	treasures, err := swampInterface.GetTreasuresByBeacon(inputIndexTypeToBeaconType(in.GetIndexType()),
		inputOrderTypeToBeaconOrderType(in.GetOrderType()), in.GetFrom(), in.GetLimit(), fromTime, toTime)

	if err != nil {
		// return with grpc error message
		return nil, status.Error(codes.Internal, fmt.Sprintf("hydra error: %s", err.Error()))
	}

	// convert all treasures to the protobuf format
	includeMap := buildKeySet(in.IncludedKeys)
	excludeMap := buildKeySet(in.ExcludeKeys)
	var response []*hydrapb.Treasure
	for _, treasureInterface := range treasures {
		key := treasureInterface.GetKey()
		if includeMap != nil {
			if _, included := includeMap[key]; !included {
				continue
			}
		}
		if excludeMap != nil {
			if _, excluded := excludeMap[key]; excluded {
				continue
			}
		}
		if in.KeysOnly {
			response = append(response, &hydrapb.Treasure{Key: treasureInterface.GetKey(), IsExist: true})
		} else {
			t := &hydrapb.Treasure{}
			treasureToKeyValuePair(treasureInterface, t)
			response = append(response, t)
		}
	}

	// get the treasures by the index
	return &hydrapb.GetByIndexResponse{
		Treasures: response,
	}, nil

}

func (g Gateway) GetByKeys(ctx context.Context, in *hydrapb.GetByKeysRequest) (*hydrapb.GetByKeysResponse, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	// Validate the swamp name
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, true)
	if err != nil {
		return nil, err
	}

	// Validate that we have at least one key
	if in.GetKeys() == nil || len(in.GetKeys()) == 0 {
		// Return empty response for empty keys (not an error, as per specification)
		return &hydrapb.GetByKeysResponse{
			Treasures: []*hydrapb.Treasure{},
		}, nil
	}

	hydraInterface := g.ZeusInterface.GetHydra()

	// Check if the swamp exists before trying to summon it
	isExist, err := hydraInterface.IsExistSwamp(in.GetIslandID(), swampName)
	if err != nil {
		// an error is not "does not exist" (e.g. shutdown in progress)
		return nil, hydraErrorStatus(err)
	}
	if !isExist {
		// Return empty response if swamp doesn't exist (not an error, as per specification)
		return &hydrapb.GetByKeysResponse{
			Treasures: []*hydrapb.Treasure{},
		}, nil
	}

	// Summon the swamp
	swampInterface, err := hydraInterface.SummonSwamp(ctx, in.GetIslandID(), swampName)
	if err != nil {
		// Return with grpc error message
		return nil, hydraErrorStatus(err)
	}

	// Begin the vigil, to prevent closing of the swamp
	swampInterface.BeginVigil()
	defer swampInterface.CeaseVigil()

	// Use the new GetTreasuresByKeys method for batch retrieval
	treasures := swampInterface.GetTreasuresByKeys(in.GetKeys())

	// Convert all treasures to the protobuf format
	includeMap := buildKeySet(in.IncludedKeys)
	excludeMap := buildKeySet(in.ExcludeKeys)
	var response []*hydrapb.Treasure
	for _, treasureInterface := range treasures {
		key := treasureInterface.GetKey()
		if includeMap != nil {
			if _, included := includeMap[key]; !included {
				continue
			}
		}
		if excludeMap != nil {
			if _, excluded := excludeMap[key]; excluded {
				continue
			}
		}
		if in.KeysOnly {
			response = append(response, &hydrapb.Treasure{Key: key, IsExist: true})
		} else {
			t := &hydrapb.Treasure{}
			treasureToKeyValuePair(treasureInterface, t)
			response = append(response, t)
		}
	}

	// Return the treasures
	return &hydrapb.GetByKeysResponse{
		Treasures: response,
	}, nil

}

// GetByIndexStream is the streaming variant of GetByIndex.
// It sends each matching Treasure individually over the stream instead of
// collecting them all into a single response message.
// Optional filters are evaluated server-side; only matching Treasures are sent.
func (g Gateway) GetByIndexStream(in *hydrapb.GetByIndexStreamRequest, stream hydrapb.HydraideService_GetByIndexStreamServer) error {

	// Do NOT use LockSystem for streaming RPCs (same pattern as SubscribeToEvents).

	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, true)
	if err != nil {
		return err
	}

	hydraInterface := g.ZeusInterface.GetHydra()

	swampInterface, err := hydraInterface.SummonSwamp(stream.Context(), in.GetIslandID(), swampName)
	if err != nil {
		return hydraErrorStatus(err)
	}

	swampInterface.BeginVigil()
	defer swampInterface.CeaseVigil()

	fromTime, toTime := parseOptionalTimestamps(in.GetFromTime(), in.GetToTime())

	beaconType := inputIndexTypeToBeaconType(in.GetIndexType())
	order := inputOrderTypeToBeaconOrderType(in.GetOrderType())

	filters := in.GetFilters()
	plan := PlanFilter(filters)

	var treasures []treasure.Treasure
	var residualFilters *hydrapb.FilterGroup

	if plan.Mode != PlanModeBypass && bucketExecPreconditions(beaconType) {
		// Bucket-routed: pull candidates from the auto-built index,
		// then apply time-range, sort, paging, residual predicate.
		candidates := collectBucketCandidates(swampInterface, plan.Hints)
		candidates = applyTimeRange(candidates, beaconType, fromTime, toTime)
		sortCandidates(candidates, beaconType, order)
		treasures = applyFromLimit(candidates, in.GetFrom(), in.GetLimit())
		residualFilters = plan.Residual
	} else {
		// Bypass: legacy beacon walk, full per-row predicate.
		var err error
		treasures, err = swampInterface.GetTreasuresByBeacon(
			beaconType, order,
			in.GetFrom(), in.GetLimit(), fromTime, toTime)
		if err != nil {
			return status.Error(codes.Internal, fmt.Sprintf("hydra error: %s", err.Error()))
		}
		residualFilters = filters
	}

	maxResults := in.GetMaxResults()
	includeMap := buildKeySet(in.IncludedKeys)
	excludeMap := buildKeySet(in.ExcludeKeys)
	needsMeta := hasAnyLabels(residualFilters)
	var matchCount int32

	for _, treasureInterface := range treasures {
		// Check for client cancellation
		if stream.Context().Err() != nil {
			return stream.Context().Err()
		}

		key := treasureInterface.GetKey()

		// IncludedKeys: if set, key must be in the whitelist
		if includeMap != nil {
			if _, included := includeMap[key]; !included {
				continue
			}
		}

		// ExcludeKeys: skip before filter eval (cheapest rejection)
		if excludeMap != nil {
			if _, excluded := excludeMap[key]; excluded {
				continue
			}
		}

		var matched bool
		var meta *filterMatchMeta

		if needsMeta {
			matched, meta = evaluateNativeFilterGroupWithMeta(treasureInterface, residualFilters)
		} else {
			matched = evaluateNativeFilterGroup(treasureInterface, residualFilters)
		}

		if !matched {
			continue
		}

		resp := &hydrapb.GetByIndexStreamResponse{}

		if in.KeysOnly {
			resp.Treasure = &hydrapb.Treasure{Key: treasureInterface.GetKey(), IsExist: true}
		} else {
			t := &hydrapb.Treasure{}
			treasureToKeyValuePair(treasureInterface, t)
			resp.Treasure = t
		}

		if meta != nil && (len(meta.vectorScores) > 0 || len(meta.matchedLabels) > 0) {
			resp.Meta = &hydrapb.SearchResultMeta{
				VectorScores:  meta.vectorScores,
				MatchedLabels: meta.matchedLabels,
			}
		}

		if err := stream.Send(resp); err != nil {
			return err
		}

		matchCount++
		if maxResults > 0 && matchCount >= maxResults {
			return nil
		}
	}

	return nil
}

// GetByIndexStreamFromMany reads from multiple swamps in sequence,
// streaming each matching Treasure with its source swamp name.
func (g Gateway) GetByIndexStreamFromMany(in *hydrapb.GetByIndexStreamFromManyRequest, stream hydrapb.HydraideService_GetByIndexStreamFromManyServer) error {

	hydraInterface := g.ZeusInterface.GetHydra()

	globalMax := in.GetMaxResults()
	var globalCount int32

	for _, query := range in.GetQueries() {

		if stream.Context().Err() != nil {
			return stream.Context().Err()
		}

		swampName, err := checkSwampName(g.ZeusInterface, query.GetIslandID(), query.SwampName, true)
		if err != nil {
			return err
		}

		swampInterface, err := hydraInterface.SummonSwamp(stream.Context(), query.GetIslandID(), swampName)
		if err != nil {
			return hydraErrorStatus(err)
		}

		// Per-query processing is wrapped in a closure so that CeaseVigil() is
		// guaranteed by defer — including on panic. The previous code paired
		// BeginVigil() with manual CeaseVigil() calls on every return branch;
		// any missed branch (or a panic, recovered by the gateway's recover
		// interceptor) leaked the vigil permanently, which blocked the swamp's
		// Destroy()/Close() at WaitForActiveVigilsClosed() forever.
		stop, err := func() (stop bool, err error) {
			swampInterface.BeginVigil()
			defer swampInterface.CeaseVigil()

			fromTime, toTime := parseOptionalTimestamps(query.GetFromTime(), query.GetToTime())

			beaconType := inputIndexTypeToBeaconType(query.GetIndexType())
			order := inputOrderTypeToBeaconOrderType(query.GetOrderType())

			filters := query.GetFilters()
			plan := PlanFilter(filters)

			var treasures []treasure.Treasure
			var residualFilters *hydrapb.FilterGroup

			if plan.Mode != PlanModeBypass && bucketExecPreconditions(beaconType) {
				candidates := collectBucketCandidates(swampInterface, plan.Hints)
				candidates = applyTimeRange(candidates, beaconType, fromTime, toTime)
				sortCandidates(candidates, beaconType, order)
				treasures = applyFromLimit(candidates, query.GetFrom(), query.GetLimit())
				residualFilters = plan.Residual
			} else {
				treasures, err = swampInterface.GetTreasuresByBeacon(
					beaconType, order,
					query.GetFrom(), query.GetLimit(), fromTime, toTime)
				if err != nil {
					return false, status.Error(codes.Internal, fmt.Sprintf("hydra error: %s", err.Error()))
				}
				residualFilters = filters
			}

			queryMax := query.GetMaxResults()
			includeMap := buildKeySet(query.IncludedKeys)
			excludeMap := buildKeySet(query.ExcludeKeys)
			needsMeta := hasAnyLabels(residualFilters)
			var queryCount int32

			for _, treasureInterface := range treasures {
				if stream.Context().Err() != nil {
					return false, stream.Context().Err()
				}

				key := treasureInterface.GetKey()

				// IncludedKeys: if set, key must be in the whitelist
				if includeMap != nil {
					if _, included := includeMap[key]; !included {
						continue
					}
				}

				// ExcludeKeys: skip before filter eval (cheapest rejection)
				if excludeMap != nil {
					if _, excluded := excludeMap[key]; excluded {
						continue
					}
				}

				var matched bool
				var meta *filterMatchMeta

				if needsMeta {
					matched, meta = evaluateNativeFilterGroupWithMeta(treasureInterface, residualFilters)
				} else {
					matched = evaluateNativeFilterGroup(treasureInterface, residualFilters)
				}

				if !matched {
					continue
				}

				resp := &hydrapb.GetByIndexStreamFromManyResponse{SwampName: query.SwampName}

				if query.KeysOnly {
					resp.Treasure = &hydrapb.Treasure{Key: treasureInterface.GetKey(), IsExist: true}
				} else {
					t := &hydrapb.Treasure{}
					treasureToKeyValuePair(treasureInterface, t)
					resp.Treasure = t
				}

				if meta != nil && (len(meta.vectorScores) > 0 || len(meta.matchedLabels) > 0) {
					resp.Meta = &hydrapb.SearchResultMeta{
						VectorScores:  meta.vectorScores,
						MatchedLabels: meta.matchedLabels,
					}
				}

				if err := stream.Send(resp); err != nil {
					return false, err
				}

				queryCount++
				globalCount++

				if queryMax > 0 && queryCount >= queryMax {
					break // move to next swamp
				}
				if globalMax > 0 && globalCount >= globalMax {
					return true, nil // stream done
				}
			}

			return false, nil
		}()

		if err != nil {
			return err
		}
		if stop {
			return nil
		}

		if globalMax > 0 && globalCount >= globalMax {
			return nil
		}
	}

	return nil
}

// CompactSwamp forces a full rewrite of the swamp's .hyd file,
// removing all dead entries and reducing fragmentation to 0%.
func (g Gateway) CompactSwamp(ctx context.Context, in *hydrapb.CompactSwampRequest) (*hydrapb.CompactSwampResponse, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, true)
	if err != nil {
		return nil, err
	}

	hydraInterface := g.ZeusInterface.GetHydra()

	swampInterface, err := hydraInterface.SummonSwamp(ctx, in.GetIslandID(), swampName)
	if err != nil {
		return nil, hydraErrorStatus(err)
	}

	swampInterface.BeginVigil()
	defer swampInterface.CeaseVigil()

	if err := swampInterface.ForceCompaction(); err != nil {
		return nil, status.Error(codes.Internal, fmt.Sprintf("compaction error: %s", err.Error()))
	}

	return &hydrapb.CompactSwampResponse{}, nil
}

// GetStream reads profiles from multiple swamps with server-side filtering,
// streaming each matching profile as a complete set of Treasures.
// This is the profile-mode counterpart to GetByIndexStream/GetByIndexStreamFromMany.
func (g Gateway) GetStream(in *hydrapb.GetStreamRequest, stream hydrapb.HydraideService_GetStreamServer) error {

	// Do NOT use LockSystem for streaming RPCs.

	hydraInterface := g.ZeusInterface.GetHydra()

	maxResults := in.GetMaxResults()
	var matchCount int32

	for _, query := range in.GetQueries() {

		if stream.Context().Err() != nil {
			return stream.Context().Err()
		}

		swampName, err := checkSwampName(g.ZeusInterface, query.GetIslandID(), query.SwampName, true)
		if err != nil {
			return err
		}

		swampInterface, err := hydraInterface.SummonSwamp(stream.Context(), query.GetIslandID(), swampName)
		if err != nil {
			return hydraErrorStatus(err)
		}

		// Per-query processing is wrapped in a closure so that CeaseVigil() is
		// guaranteed by defer — including on panic. Manual CeaseVigil() on every
		// branch leaks the vigil if any branch is missed or a panic is recovered
		// by the gateway's recover interceptor, which then blocks the swamp's
		// Destroy()/Close() at WaitForActiveVigilsClosed() forever.
		stop, err := func() (stop bool, err error) {
			swampInterface.BeginVigil()
			defer swampInterface.CeaseVigil()

			swampExists := true

			// First pass: collect native treasures for filtering (no proto conversion)
			nativeTreasures := make(map[string]treasure.Treasure, len(query.GetKeys()))
			missingKeys := make(map[string]bool)

			for _, key := range query.GetKeys() {
				treasureInterface, getErr := swampInterface.GetTreasure(key)
				if getErr != nil {
					missingKeys[key] = true
				} else {
					nativeTreasures[key] = treasureInterface
				}
			}

			// Evaluate profile filters against native treasures (no proto overhead)
			filters := query.GetFilters()
			if evaluateNativeProfileFilterGroup(nativeTreasures, filters) {
				// Filter passed — now convert to proto for the response
				var treasureList []*hydrapb.Treasure
				for _, key := range query.GetKeys() {
					t := &hydrapb.Treasure{
						Key:     key,
						IsExist: true,
					}
					if missingKeys[key] {
						t.IsExist = false
					} else {
						treasureToKeyValuePair(nativeTreasures[key], t)
					}
					treasureList = append(treasureList, t)
				}

				if err := stream.Send(&hydrapb.GetStreamResponse{
					SwampName: query.SwampName,
					Treasures: treasureList,
					IsExist:   swampExists,
				}); err != nil {
					return false, err
				}

				matchCount++
				if maxResults > 0 && matchCount >= maxResults {
					return true, nil
				}
			}

			return false, nil
		}()

		if err != nil {
			return err
		}
		if stop {
			return nil
		}
	}

	return nil
}

func (g Gateway) ShiftByKeys(ctx context.Context, in *hydrapb.ShiftByKeysRequest) (*hydrapb.ShiftByKeysResponse, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	// Validate the swamp name
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, true)
	if err != nil {
		return nil, err
	}

	// Validate that we have at least one key
	if in.GetKeys() == nil || len(in.GetKeys()) == 0 {
		// Return empty response for empty keys (not an error, as per specification)
		return &hydrapb.ShiftByKeysResponse{
			Treasures: []*hydrapb.Treasure{},
		}, nil
	}

	hydraInterface := g.ZeusInterface.GetHydra()

	// Check if the swamp exists before trying to summon it
	isExist, err := hydraInterface.IsExistSwamp(in.GetIslandID(), swampName)
	if err != nil {
		// an error is not "does not exist" (e.g. shutdown in progress)
		return nil, hydraErrorStatus(err)
	}
	if !isExist {
		// Return empty response if swamp doesn't exist (not an error, as per specification)
		return &hydrapb.ShiftByKeysResponse{
			Treasures: []*hydrapb.Treasure{},
		}, nil
	}

	// Summon the swamp
	// mutating path: the vigil is taken inside, so this write cannot
	// land in a swamp instance that is already being torn down
	swampInterface, releaseVigil, err := summonSwampForWrite(ctx, hydraInterface, in.GetIslandID(), swampName)
	if err != nil {
		return nil, err
	}
	defer releaseVigil()

	// Use the CloneAndDeleteTreasuresByKeys method for batch shift operation
	treasures, err := swampInterface.CloneAndDeleteTreasuresByKeys(in.GetKeys())
	if err != nil {
		// Return with grpc error message
		return nil, status.Error(codes.Internal, fmt.Sprintf("internal server error during shift operation: %s", err.Error()))
	}

	// the shift emptied the swamp: release the vigil and destroy it
	destroyEmptiedAfterRelease(swampInterface, releaseVigil)

	// Convert all treasures to the protobuf format
	var response []*hydrapb.Treasure
	for _, treasureInterface := range treasures {
		// Convert the treasure to the protobuf format
		t := &hydrapb.Treasure{}
		treasureToKeyValuePair(treasureInterface, t)
		response = append(response, t)
	}

	// Return the shifted treasures
	return &hydrapb.ShiftByKeysResponse{
		Treasures: response,
	}, nil

}

func (g Gateway) ShiftExpiredTreasures(ctx context.Context, in *hydrapb.ShiftExpiredTreasuresRequest) (*hydrapb.ShiftExpiredTreasuresResponse, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	treasures, err := shiftExpiredOneSwamp(ctx, g, in)
	if err != nil {
		return nil, err
	}
	return &hydrapb.ShiftExpiredTreasuresResponse{Treasures: treasures}, nil
}

// shiftExpiredOneSwamp runs the per-swamp body of ShiftExpiredTreasures
// and is shared between the single-RPC handler and the Many-RPC handler.
// Returns a typed gRPC error for swamp-level failures.
func shiftExpiredOneSwamp(ctx context.Context, g Gateway, in *hydrapb.ShiftExpiredTreasuresRequest) ([]*hydrapb.Treasure, error) {
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, true)
	if err != nil {
		return nil, err
	}

	hydraInterface := g.ZeusInterface.GetHydra()

	// mutating path: the vigil is taken inside, so this write cannot
	// land in a swamp instance that is already being torn down
	swampInterface, releaseVigil, err := summonSwampForWrite(ctx, hydraInterface, in.GetIslandID(), swampName)
	if err != nil {
		return nil, err
	}
	defer releaseVigil()

	howMany := in.GetHowMany()
	if howMany == 0 {
		howMany = 1000000000
	}

	treasures, err := swampInterface.CloneAndDeleteExpiredTreasures(howMany)
	if err != nil {
		return nil, status.Error(codes.Internal, fmt.Sprintf("hydra error: %s", err.Error()))
	}

	// the shift emptied the swamp: release the vigil and destroy it
	destroyEmptiedAfterRelease(swampInterface, releaseVigil)

	slog.Debug("ShiftExpiredTreasures completed",
		"swamp", in.SwampName,
		"shifted", len(treasures),
		"isClosing", swampInterface.IsClosing())

	response := make([]*hydrapb.Treasure, 0, len(treasures))
	for _, treasureInterface := range treasures {
		t := &hydrapb.Treasure{}
		treasureToKeyValuePair(treasureInterface, t)
		response = append(response, t)
	}
	return response, nil
}

// ShiftExpiredTreasuresMany dispatches a batch of ShiftExpiredTreasures
// requests against multiple swamps on the same server. Each entry runs
// independently; per-swamp failures populate the matching response
// entry's Error field instead of aborting the batch.
func (g Gateway) ShiftExpiredTreasuresMany(ctx context.Context, in *hydrapb.ShiftExpiredTreasuresManyRequest) (*hydrapb.ShiftExpiredTreasuresManyResponse, error) {
	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	requests := in.GetRequests()
	if len(requests) == 0 {
		return &hydrapb.ShiftExpiredTreasuresManyResponse{Responses: nil}, nil
	}

	responses := make([]*hydrapb.ShiftExpiredTreasuresManyEntry, 0, len(requests))
	for _, req := range requests {
		entry := &hydrapb.ShiftExpiredTreasuresManyEntry{}
		if req == nil {
			s := "nil request"
			entry.Error = &s
			responses = append(responses, entry)
			continue
		}
		treasures, err := shiftExpiredOneSwamp(ctx, g, req)
		if err != nil {
			s := err.Error()
			entry.Error = &s
		} else {
			entry.Treasures = treasures
		}
		responses = append(responses, entry)
	}
	return &hydrapb.ShiftExpiredTreasuresManyResponse{Responses: responses}, nil
}

func (g Gateway) Destroy(ctx context.Context, in *hydrapb.DestroyRequest) (*hydrapb.DestroyResponse, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	// check and validate the name of the swamp
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, false)
	if err != nil {
		return nil, err
	}

	// get the hydra interface
	hydraInterface := g.ZeusInterface.GetHydra()

	// summon and destroy the swamp; Destroy reports false when a close (idle
	// eviction, shutdown, or an emptied swamp that got a write while it
	// destroyed itself) flushed the summoned instance first, so destroy the
	// freshly loaded one
	for {
		swampInterface, err := hydraInterface.SummonSwamp(ctx, in.GetIslandID(), swampName)
		if err != nil {
			// return with grpc error message
			return nil, hydraErrorStatus(err)
		}
		if swampInterface.Destroy() {
			break
		}
	}

	return &hydrapb.DestroyResponse{}, nil

}

func (g Gateway) DestroyBulk(stream hydrapb.HydraideService_DestroyBulkServer) error {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	hydraInterface := g.ZeusInterface.GetHydra()

	var destroyed, failed, totalReceived atomic.Int64
	var lastError atomic.Value
	lastError.Store("")

	// Work channel for incoming targets
	workCh := make(chan *hydrapb.DestroyBulkTarget, 1024)

	// Start workers
	numWorkers := 8
	var wg sync.WaitGroup
	for i := 0; i < numWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for target := range workCh {
				destroyBulkTarget(target, func(target *hydrapb.DestroyBulkTarget) {
					if destroyBulkTargetHook != nil {
						destroyBulkTargetHook(target)
					}
					swampName := name.Load(target.GetSwampName())
					// Destroy reports false when a close flushed the summoned
					// instance first: destroy the freshly loaded one
					var summonErr error
					for {
						swampInterface, err := hydraInterface.SummonSwamp(stream.Context(), target.GetIslandID(), swampName)
						if err != nil {
							summonErr = err
							break
						}
						if swampInterface.Destroy() {
							break
						}
					}
					if summonErr != nil {
						failed.Add(1)
						lastError.Store(fmt.Sprintf("%s: %v", target.GetSwampName(), summonErr))
						return
					}
					destroyed.Add(1)
				}, func(target *hydrapb.DestroyBulkTarget, r any) {
					failed.Add(1)
					lastError.Store(fmt.Sprintf("%s: internal panic: %v", target.GetSwampName(), r))
				})
			}
		}()
	}

	// A panic on the handler's own goroutine (recovered by the gRPC
	// interceptor) must still stop the workers and the progress reporter, or
	// they would wait on workCh forever. closeWork and stopReporter are safe to
	// call more than once.
	var closeWorkOnce, stopProgressOnce sync.Once
	closeWork := func() { closeWorkOnce.Do(func() { close(workCh) }) }

	// Progress reporter goroutine
	stopProgress := make(chan struct{})
	progressDone := make(chan struct{})
	stopReporter := func() { stopProgressOnce.Do(func() { close(stopProgress) }) }
	defer func() {
		stopReporter()
		closeWork()
	}()
	go func() {
		defer close(progressDone)
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				_ = stream.Send(&hydrapb.DestroyBulkResponse{
					Destroyed:     destroyed.Load(),
					Failed:        failed.Load(),
					TotalReceived: totalReceived.Load(),
					LastError:     lastError.Load().(string),
					Done:          false,
				})
			case <-stopProgress:
				return
			case <-stream.Context().Done():
				return
			}
		}
	}()

	// Receive targets from client
	for {
		req, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			stopReporter()
			<-progressDone
			closeWork()
			wg.Wait()
			return err
		}
		for _, target := range req.GetTargets() {
			totalReceived.Add(1)
			workCh <- target
		}
	}

	// All targets received, close work channel and wait for workers
	closeWork()
	wg.Wait()

	// Stop progress reporter
	stopReporter()
	<-progressDone

	// Send final response
	_ = stream.Send(&hydrapb.DestroyBulkResponse{
		Destroyed:     destroyed.Load(),
		Failed:        failed.Load(),
		TotalReceived: totalReceived.Load(),
		LastError:     lastError.Load().(string),
		Done:          true,
	})

	return nil
}

func (g Gateway) Delete(ctx context.Context, in *hydrapb.DeleteRequest) (*hydrapb.DeleteResponse, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	responses := make([]*hydrapb.DeleteResponse_SwampDeleteResponse, 0, len(in.GetSwamps()))

	// deletedAnySwamp is set once a key of this request was deleted: a later
	// swamp's failure is then not answered with a code the client retries. A
	// replay would report the deleted keys NOT_FOUND and delete a key another
	// client re-created in between.
	deletedAnySwamp := false
	const deleteDone = "the keys of the swamps before it in this request were deleted, this swamp and the ones after it were not touched"

	// validate all the requests
	for _, swampRequest := range in.GetSwamps() {

		// check if the swamp name is valid and exist or not
		// we don't need to check the existence of the swamp because we will create it if it does not exist
		swampNameObj, err := checkSwampName(g.ZeusInterface, swampRequest.GetIslandID(), swampRequest.SwampName, true)
		if err != nil {
			// only a missing swamp or a bad name is a per-swamp answer; a
			// hydra error (e.g. shutdown in progress) fails the whole call
			if code := status.Code(err); code != codes.FailedPrecondition && code != codes.InvalidArgument {
				if deletedAnySwamp {
					return nil, appliedThenFailedStatus(err, fmt.Sprintf("swamp %q", swampRequest.GetSwampName()), deleteDone)
				}
				return nil, err
			}
			responses = append(responses, &hydrapb.DeleteResponse_SwampDeleteResponse{
				SwampName: swampRequest.SwampName,
				ErrorCode: hydrapb.DeleteResponse_SwampDeleteResponse_SwampDoesNotExist.Enum(),
			})
			continue
		}

		hydraInterface := g.ZeusInterface.GetHydra()

		// mutating path: the vigil is taken inside, so this delete cannot land
		// in a swamp instance that is already being torn down
		swampInterface, releaseVigil, err := summonForWrite(ctx, hydraInterface, swampRequest.GetIslandID(), swampNameObj)
		if err != nil {
			if deletedAnySwamp {
				return nil, appliedThenFailedStatus(err, fmt.Sprintf("swamp %q", swampRequest.GetSwampName()), deleteDone)
			}
			// return with grpc error message
			return nil, err
		}

		func() {

			// release the vigil held since the summon; the closure keeps the
			// release panic-safe and scoped to this loop iteration. It is
			// released early when the swamp became empty (see below).
			vigilReleased := false
			defer func() {
				if !vigilReleased {
					releaseVigil()
				}
			}()

			sr := &hydrapb.DeleteResponse_SwampDeleteResponse{
				SwampName: swampRequest.SwampName,
				ErrorCode: nil,
			}

			keyStatuses := make([]*hydrapb.KeyStatusPair, 0)
			deletedAny := false

			// Every key is deleted in this one live instance, and the swamp is
			// destroyed only after the loop. DeleteTreasure would destroy it
			// as soon as the count hits 0 mid-loop; if a racing write kept it
			// alive, that destroy ends in a close, and the later keys of this
			// request were then deleted only in the closed in-memory instance:
			// reported deleted while still on disk.
			for _, key := range swampRequest.GetKeys() {
				statusPair := &hydrapb.KeyStatusPair{
					Key: key,
				}
				if deleteKeyKeepSwamp(swampInterface, key) {
					statusPair.Status = hydrapb.Status_DELETED
					deletedAny = true
					deletedAnySwamp = true
				} else {
					statusPair.Status = hydrapb.Status_NOT_FOUND
				}
				keyStatuses = append(keyStatuses, statusPair)
			}

			// The deletes emptied the swamp: destroy it, so no empty swamp is
			// left behind. DestroyIfEmpty waits for every vigil, so the
			// handler's own goes first; a write that lands meanwhile turns the
			// destroy into a close with a flush, so it is never lost.
			if deletedAny && swampInterface.CountTreasures() == 0 {
				vigilReleased = true
				releaseVigil()
				swampInterface.DestroyIfEmpty()
			}

			sr.KeyStatuses = keyStatuses
			responses = append(responses, sr)

		}()
	}

	return &hydrapb.DeleteResponse{
		Responses: responses,
	}, nil

}

func (g Gateway) Count(ctx context.Context, in *hydrapb.CountRequest) (*hydrapb.CountResponse, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	// try to count the treasures in all the swamps
	var response []*hydrapb.CountSwamp

	type SwampIdentifier struct {
		IslandID  uint64
		SwampName name.Name
	}

	var swamps []*SwampIdentifier

	for _, swampIdentifier := range in.GetSwamps() {

		swampNameObject, err := checkSwampName(g.ZeusInterface, swampIdentifier.GetIslandID(), swampIdentifier.GetSwampName(), true)
		if err != nil {
			slog.Debug("Count: checkSwampName failed",
				"swamp", swampIdentifier.GetSwampName(),
				"error", err)
			// Returned as-is: a missing swamp is FailedPrecondition, which the
			// SDK maps to ErrCodeSwampNotFound; a failed existence check is
			// Unavailable or Internal.
			return nil, err
		}

		swamps = append(swamps, &SwampIdentifier{
			IslandID:  swampIdentifier.GetIslandID(),
			SwampName: swampNameObject,
		})
	}

	hydraInterface := g.ZeusInterface.GetHydra()

	// iterating over only the existing swamps
	for _, swampIdentifier := range swamps {

		// summon the swamp
		swampInterface, err := hydraInterface.SummonSwamp(ctx, swampIdentifier.IslandID, swampIdentifier.SwampName)
		if err != nil {
			// return with grpc error message
			return nil, hydraErrorStatus(err)
		}
		if swampInterface == nil {
			// return with grpc error message
			return nil, status.Error(codes.Internal, "internal server error in hydra: swamp interface is nil")
		}

		func() {

			// begin the vigil, to prevent closing of the swamp
			swampInterface.BeginVigil()
			defer swampInterface.CeaseVigil()

			count := swampInterface.CountTreasures()
			response = append(response, &hydrapb.CountSwamp{
				SwampName: swampIdentifier.SwampName.Get(),
				Count:     int32(count),
				IsExist:   true,
			})

		}()

	}

	// return with the count of the treasures
	return &hydrapb.CountResponse{
		Swamps: response,
	}, nil

}

func (g Gateway) IsSwampExist(_ context.Context, in *hydrapb.IsSwampExistRequest) (*hydrapb.IsSwampExistResponse, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	_, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, true)
	if err != nil {
		if s, ok := status.FromError(err); ok {
			switch s.Code() {
			// The swamp does not exist, but this is not an error in this case
			case codes.FailedPrecondition:
				return &hydrapb.IsSwampExistResponse{
					IsExist: false,
				}, nil
			}
		}

		// there is an error with the swamp name
		return &hydrapb.IsSwampExistResponse{
			IsExist: false,
		}, err
	}

	return &hydrapb.IsSwampExistResponse{
		IsExist: true,
	}, nil

}

func (g Gateway) IsKeyExist(_ context.Context, in *hydrapb.IsKeyExistRequest) (*hydrapb.IsKeyExistResponse, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	// check if the swamp name is correct and exist
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, true)
	if err != nil {
		return nil, err
	}

	// summon the swamp
	hydraInterface := g.ZeusInterface.GetHydra()
	swampInterface, err := hydraInterface.SummonSwamp(context.Background(), in.GetIslandID(), swampName)
	if err != nil {
		// return with grpc error message
		return nil, hydraErrorStatus(err)
	}

	// begin the vigil, to prevent closing of the swamp
	swampInterface.BeginVigil()
	defer swampInterface.CeaseVigil()

	isExist := swampInterface.TreasureExists(in.Key)

	return &hydrapb.IsKeyExistResponse{
		IsExist: isExist,
	}, nil

}

func (g Gateway) AreKeysExist(_ context.Context, in *hydrapb.AreKeysExistRequest) (*hydrapb.AreKeysExistResponse, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	// validate the swamp name
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, true)
	if err != nil {
		return nil, err
	}

	// validate that we have at least one key
	if len(in.GetKeys()) == 0 {
		return &hydrapb.AreKeysExistResponse{
			Results: map[string]bool{},
		}, nil
	}

	// check if the swamp exists before summoning
	hydraInterface := g.ZeusInterface.GetHydra()
	isExist, err := hydraInterface.IsExistSwamp(in.GetIslandID(), swampName)
	if err != nil {
		// an error is not "does not exist" (e.g. shutdown in progress)
		return nil, hydraErrorStatus(err)
	}
	if !isExist {
		// swamp doesn't exist — all keys are non-existent
		results := make(map[string]bool, len(in.GetKeys()))
		for _, key := range in.GetKeys() {
			results[key] = false
		}
		return &hydrapb.AreKeysExistResponse{
			Results: results,
		}, nil
	}

	// summon the swamp
	swampInterface, err := hydraInterface.SummonSwamp(context.Background(), in.GetIslandID(), swampName)
	if err != nil {
		return nil, hydraErrorStatus(err)
	}

	// begin the vigil, to prevent closing of the swamp
	swampInterface.BeginVigil()
	defer swampInterface.CeaseVigil()

	results := swampInterface.TreasuresExistByKeys(in.GetKeys())

	return &hydrapb.AreKeysExistResponse{
		Results: results,
	}, nil

}

func (g Gateway) SubscribeToEvents(in *hydrapb.SubscribeToEventsRequest, eventServer hydrapb.HydraideService_SubscribeToEventsServer) error {

	// do not use the g.ZeusInterface.GetSafeops().LockSystem() because if we use it, we can never stop the server because of the active subscribers
	// until the client closes the connection

	// check if the swamp name is correct
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, false)
	if err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}

	subscriberUUID := uuid.New()

	// the subscription is successful, now we can start to send the events to the client
	// Get the server context
	hydraInterface := g.ZeusInterface.GetHydra()

	eventCallbackFunction := func(event *swamp.Event) {

		if event == nil {
			return
		}

		// send the event to the client
		defer handlePanic()

		// get the canonical form of the swamp name
		eventSwampName := event.SwampName.Get()
		// convert the hydra treasure to the protobuf format
		convertedTreasure := &hydrapb.Treasure{}
		// convert the status type to the protobuf format
		convertedStatusType := convertTreasureStatusToPbStatus(event.StatusType)

		// convert the event time to the protobuf format
		convertedEventTime := timestamppb.New(time.Unix(event.EventTime, 0))
		convertedOldTreasure := &hydrapb.Treasure{}
		convertedDeletedTreasure := &hydrapb.Treasure{}

		switch event.StatusType {
		case treasure.StatusNew:

			if event.Treasure != nil {
				treasureToKeyValuePair(event.Treasure, convertedTreasure)
			}

		case treasure.StatusModified:

			if event.Treasure != nil {
				treasureToKeyValuePair(event.Treasure, convertedTreasure)
			}
			if event.OldTreasure != nil {
				treasureToKeyValuePair(event.OldTreasure, convertedOldTreasure)
			}

		case treasure.StatusDeleted:

			if event.DeletedTreasure != nil {
				treasureToKeyValuePair(event.DeletedTreasure, convertedDeletedTreasure)
			}

		default:

			return

		}

		// send the message to the client
		if sendErr := eventServer.SendMsg(&hydrapb.SubscribeToEventsResponse{
			SwampName:       eventSwampName,
			Treasure:        convertedTreasure,
			Status:          convertedStatusType,
			OldTreasure:     convertedOldTreasure,
			DeletedTreasure: convertedDeletedTreasure,
			EventTime:       convertedEventTime,
		}); sendErr != nil {
			slog.Error("failed to send the event to the client",
				"error", sendErr.Error(),
				"swamp_name", eventSwampName)
		}

	}

	if err := hydraInterface.SubscribeToSwampEvents(subscriberUUID, swampName, eventCallbackFunction); err != nil {
		return hydraErrorStatus(err)
	}

	// Resolve the shutdown channel exactly once. Nil ShutdownCtx is allowed
	// (legacy wiring); reading from a nil channel blocks forever, which
	// preserves the original behaviour of waiting purely on the client.
	var shutdownDone <-chan struct{}
	if g.ShutdownCtx != nil {
		shutdownDone = g.ShutdownCtx.Done()
	}

	unsubscribe := func() {
		if err := hydraInterface.UnsubscribeFromSwampEvents(subscriberUUID, swampName); err != nil {
			slog.Error("failed to unsubscribe the subscriber from the swamp",
				"uuid", subscriberUUID,
				"error", err.Error())
		}
	}

	select {
	case <-eventServer.Context().Done():

		err := eventServer.Context().Err()
		if err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("connection closed with an unexpected error",
				"uuid", subscriberUUID,
				"error", err.Error())
		} else {
			slog.Debug("the client closed the connection gracefully",
				"uuid", subscriberUUID)
		}

		unsubscribe()
		return nil

	case <-shutdownDone:
		// Server is shutting down — terminate the stream so grpcServer.GracefulStop()
		// can return. The client receives codes.Unavailable.
		slog.Info("subscribe stream terminated by server shutdown",
			"uuid", subscriberUUID,
			"swamp", swampName.Get())
		unsubscribe()
		return status.Error(codes.Unavailable, "server is shutting down")
	}

}

func (g Gateway) SubscribeToInfo(in *hydrapb.SubscribeToInfoRequest, infoServer hydrapb.HydraideService_SubscribeToInfoServer) error {

	// do not use the g.ZeusInterface.GetSafeops().LockSystem() because if we use it, we can never stop the server because of the active subscribers
	// until the client closes the connection

	// check if the swamp name is correct
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, false)
	if err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}

	// make the channel for the subscriber
	subscriberUUID := uuid.New()

	infoSubscriptionCallbackFunction := func(info *swamp.Info) {
		// send the event to the client
		func() {

			defer handlePanic()

			// get the canonical form of the swamp name
			infoSwampName := info.SwampName.Get()

			// send the info to the client
			if sendErr := infoServer.Send(&hydrapb.SubscribeToInfoResponse{
				SwampName:   infoSwampName,
				AllElements: info.AllElements,
			}); sendErr != nil {
				slog.Error("failed to send the info to the client",
					"error", sendErr.Error(),
					"swamp_name", infoSwampName)
			}

		}()
	}

	// subscribe to the swamp for information
	hydraInterface := g.ZeusInterface.GetHydra()
	if err := hydraInterface.SubscribeToSwampInfo(subscriberUUID, swampName, infoSubscriptionCallbackFunction); err != nil {
		return hydraErrorStatus(err)
	}

	defer func() {
		// remove the subscriber from the swamp when the client closes the connection
		if err := hydraInterface.UnsubscribeFromSwampInfo(subscriberUUID, swampName); err != nil {
			slog.Error("failed to unsubscribe the subscriber from the swamp",
				"uuid", subscriberUUID,
				"error", err.Error())
		}
		slog.Debug("the subscriber is removed from the swamp",
			"uuid", subscriberUUID,
		)
	}()

	var shutdownDone <-chan struct{}
	if g.ShutdownCtx != nil {
		shutdownDone = g.ShutdownCtx.Done()
	}

	select {
	case <-infoServer.Context().Done():
		// the deferred cleanup above handles unsubscribe
		return nil

	case <-shutdownDone:
		slog.Info("info subscribe stream terminated by server shutdown",
			"uuid", subscriberUUID,
			"swamp", swampName.Get())
		return status.Error(codes.Unavailable, "server is shutting down")
	}

}

func (g Gateway) Uint32SlicePush(ctx context.Context, in *hydrapb.AddToUint32SlicePushRequest) (*hydrapb.AddToUint32SlicePushResponse, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	if in.SwampName == "" {
		return nil, status.Error(codes.InvalidArgument, "SwampName cannot be empty")
	}

	// check the name of the swamp
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, false)
	if err != nil {
		return nil, err
	}

	// get the hydra interface
	hydraInterface := g.ZeusInterface.GetHydra()

	// summon the swamp
	// mutating path: the vigil is taken inside, so this write cannot
	// land in a swamp instance that is already being torn down
	swampObj, releaseVigil, err := summonSwampForWrite(ctx, hydraInterface, in.GetIslandID(), swampName)
	if err != nil {
		return nil, err
	}
	defer releaseVigil()

	var errorsWhilePush []string
	// the first key whose treasure kept being replaced, and whether any key
	// of the request was pushed and saved (see liveTreasureKeepsChangingStatus)
	var abortedKey string
	var abortedErr error
	pushedAny := false

	for _, pair := range in.KeySlicePairs {

		func() {

			// The live treasure with its guard held. A plain CreateTreasure
			// plus guard could hand back an object that a racing emptying
			// Uint32SliceDelete detached while this call waited; another
			// push then re-creates the key with a new object, and the values
			// pushed into the detached one are lost.
			treasureObj, guardID, err := guardLiveTreasure(swampObj, pair.GetKey())
			if err != nil {
				if abortedErr == nil {
					abortedKey, abortedErr = pair.GetKey(), err
				}
				return
			}
			defer treasureObj.ReleaseTreasureGuard(guardID)

			pushErr := treasureObj.Uint32SlicePush(pair.GetValues())
			if pushErr != nil {
				errorsWhilePush = append(errorsWhilePush, pushErr.Error())
			}

			// only a push that changed the slice makes a replay unsafe; a
			// failed push or one whose values were all present wrote nothing
			if treasureObj.Save(guardID) != treasure.StatusSame && pushErr == nil {
				pushedAny = true
			}

		}()

	}

	if abortedErr != nil {
		return nil, liveTreasureKeepsChangingStatus(abortedKey, abortedErr, pushedAny,
			"the other keys of this request were pushed")
	}

	if len(errorsWhilePush) > 0 {
		return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("the following errors occurred: %s", strings.Join(errorsWhilePush, ", ")))
	}

	return nil, nil

}

func (g Gateway) Uint32SliceDelete(ctx context.Context, in *hydrapb.Uint32SliceDeleteRequest) (*hydrapb.Uint32SliceDeleteResponse, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	if in.SwampName == "" {
		return nil, status.Error(codes.InvalidArgument, "SwampName cannot be empty")
	}

	// check the name of the swamp
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, false)
	if err != nil {
		return nil, err
	}

	// get the hydra interface
	hydraInterface := g.ZeusInterface.GetHydra()

	// summon the swamp
	// mutating path: the vigil is taken inside, so this write cannot
	// land in a swamp instance that is already being torn down
	swampObj, releaseVigil, err := summonSwampForWrite(ctx, hydraInterface, in.GetIslandID(), swampName)
	if err != nil {
		return nil, err
	}
	// The vigil is released early when the swamp became empty (see below);
	// the deferred release must then not drop it a second time.
	vigilReleased := false
	defer func() {
		if !vigilReleased {
			releaseVigil()
		}
	}()

	var errorsWhileDelete []string
	deletedAny := false

	for _, pair := range in.KeySlicePairs {

		func() {

			// try to load the treasure
			treasureObj, err := swampObj.GetTreasure(pair.GetKey())
			// the treasure does not exist so we can't delete the slice from it
			if err != nil {
				return
			}

			guardID := treasureObj.StartTreasureGuard(true)
			defer treasureObj.ReleaseTreasureGuard(guardID)

			// Another call may have deleted the key while this one waited for
			// the guard. The object is then detached from the swamp with its
			// content cleared: saving it would re-create the key with no
			// content. The key is gone, so there is nothing to delete from.
			// While the guard is held the key cannot be deleted, so this check
			// stays true for the rest of the closure.
			if current, err := swampObj.GetTreasure(pair.GetKey()); err != nil || current != treasureObj {
				return
			}

			if err := treasureObj.Uint32SliceDelete(pair.GetValues()); err != nil {
				errorsWhileDelete = append(errorsWhileDelete, err.Error())
			}

			// check the length of the slice in the treasure
			// if the length is 0, we can delete the treasure
			size, err := treasureObj.Uint32SliceSize()
			if err != nil {
				// A failed size read is not an empty slice: the treasure holds
				// other content (or none). Report it and never delete the
				// treasure on an error.
				treasureObj.Save(guardID)
				errorsWhileDelete = append(errorsWhileDelete, fmt.Sprintf("key %s: %s", pair.GetKey(), err.Error()))
				return
			}
			if size > 0 {
				treasureObj.Save(guardID)
				return
			}

			// The slice is empty: delete the treasure under the guard this
			// handler already holds. DeleteTreasure would wait for the same
			// guard forever, and releasing the guard first would let a
			// concurrent push land in between and be deleted with the
			// treasure. No Save before the delete: with a zero write interval
			// Save releases the guard, and the delete would then run unguarded.
			if err := swampObj.DeleteTreasureGuarded(treasureObj, guardID); err != nil {
				if err.Error() != swamp.ErrorTreasureDoesNotExists {
					// a key that is already gone is the state the caller asked for
					errorsWhileDelete = append(errorsWhileDelete, err.Error())
				}
			} else {
				deletedAny = true
			}

		}()

	}

	// A delete above emptied the swamp: destroy it, so no empty swamp is left
	// behind. Only now, with no treasure guard held: DestroyIfEmpty waits for
	// every vigil, and a concurrent push holding a vigil may be waiting for a
	// guard. The handler's own vigil goes first, for the same reason. If a
	// concurrent push lands while DestroyIfEmpty waits for the vigils, the
	// swamp is no longer empty and is closed with a flush instead, so that
	// push is never lost.
	if deletedAny && swampObj.CountTreasures() == 0 {
		vigilReleased = true
		releaseVigil()
		swampObj.DestroyIfEmpty()
	}

	if len(errorsWhileDelete) > 0 {
		return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("the following errors occurred: %s", strings.Join(errorsWhileDelete, ", ")))
	}

	return nil, nil

}

func (g Gateway) Uint32SliceSize(ctx context.Context, in *hydrapb.Uint32SliceSizeRequest) (*hydrapb.Uint32SliceSizeResponse, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	if in.SwampName == "" {
		return nil, status.Error(codes.InvalidArgument, "SwampName cannot be empty")
	}

	// check the name of the swamp
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, false)
	if err != nil {
		return nil, err
	}

	// get the hydra interface
	hydraInterface := g.ZeusInterface.GetHydra()

	// summon the swamp
	swampObj, err := hydraInterface.SummonSwamp(ctx, in.GetIslandID(), swampName)
	if err != nil {
		// return with grpc error message
		return nil, hydraErrorStatus(err)
	}

	// begin the vigil, to prevent closing of the swamp
	swampObj.BeginVigil()
	defer swampObj.CeaseVigil()

	treasureObj, err := swampObj.GetTreasure(in.GetKey())
	if err != nil {
		return &hydrapb.Uint32SliceSizeResponse{Size: 0}, status.Error(codes.InvalidArgument, fmt.Sprintf("the key does not exist: %s", err.Error()))
	}

	size, err := treasureObj.Uint32SliceSize()
	if err != nil {
		return nil, status.Error(codes.FailedPrecondition, fmt.Sprintf("the treasure type is not slice. err: %s", err.Error()))
	}

	return &hydrapb.Uint32SliceSizeResponse{Size: int64(size)}, nil

}

func (g Gateway) Uint32SliceIsValueExist(ctx context.Context, in *hydrapb.Uint32SliceIsValueExistRequest) (*hydrapb.Uint32SliceIsValueExistResponse, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	if in.SwampName == "" {
		return nil, status.Error(codes.InvalidArgument, "SwampName cannot be empty")
	}

	// check the name of the swamp
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, false)
	if err != nil {
		return nil, err
	}

	// get the hydra interface
	hydraInterface := g.ZeusInterface.GetHydra()

	// summon the swamp
	swampObj, err := hydraInterface.SummonSwamp(ctx, in.GetIslandID(), swampName)
	if err != nil {
		// return with grpc error message
		return nil, hydraErrorStatus(err)
	}

	// begin the vigil, to prevent closing of the swamp
	swampObj.BeginVigil()
	defer swampObj.CeaseVigil()

	treasureObj, err := swampObj.GetTreasure(in.GetKey())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("the key does not exist: %s", err.Error()))
	}

	sl, err := treasureObj.Uint32SliceGetAll()
	if err != nil {
		// The key holds other content (or none), so the slice could not be
		// read: that is not "value not present". Same code as Uint32SliceSize
		// for the same treasure error.
		return nil, status.Error(codes.FailedPrecondition, fmt.Sprintf("the treasure type is not slice. err: %s", err.Error()))
	}
	for _, value := range sl {
		if value == in.GetValue() {
			return &hydrapb.Uint32SliceIsValueExistResponse{IsExist: true}, nil
		}
	}

	return &hydrapb.Uint32SliceIsValueExistResponse{IsExist: false}, nil
}

func (g Gateway) IncrementInt8(ctx context.Context, in *hydrapb.IncrementInt8Request) (*hydrapb.IncrementInt8Response, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	if in.SwampName == "" {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "SwampName cannot be empty")
	}
	if in.IncrementBy == 0 {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "IncrementBy cannot be zero")
	}

	// check the name of the swamp
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, false)
	if err != nil {
		return nil, err
	}

	// get the hydra interface
	hydraInterface := g.ZeusInterface.GetHydra()

	// summon the swamp
	// mutating path: the vigil is taken inside, so this write cannot
	// land in a swamp instance that is already being torn down
	swampObj, releaseVigil, err := summonSwampForWrite(ctx, hydraInterface, in.GetIslandID(), swampName)
	if err != nil {
		return nil, err
	}
	defer releaseVigil()

	// create the condition if it is not nil
	var condition *swamp.IncrementInt8Condition
	if in.GetCondition() != nil {
		condition = &swamp.IncrementInt8Condition{
			RelationalOperator: relationalOperatorToSwampRelationalOperator(in.GetCondition().GetRelationalOperator()),
			Value:              int8(in.GetCondition().GetValue()),
		}
	}

	setIfNotExist := convertIncrementMetaToSwampMeta(in.SetIfNotExist)
	setIfExist := convertIncrementMetaToSwampMeta(in.SetIfExist)

	// increment the value with the condition
	newValue, isIncremented, metaResponse, err := swampObj.IncrementInt8(in.Key, int8(in.IncrementBy), condition, setIfNotExist, setIfExist)
	if err != nil {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("the value of the key is not an integer: %s", err.Error()))
	}

	// return with the new value and the status of the increment
	return &hydrapb.IncrementInt8Response{
		Value:         int32(newValue),
		IsIncremented: isIncremented,
		Metadata:      convertIncrementMetaResponseToProtoResponse(metaResponse),
	}, nil

}
func (g Gateway) IncrementInt16(ctx context.Context, in *hydrapb.IncrementInt16Request) (*hydrapb.IncrementInt16Response, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	if in.SwampName == "" {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "SwampName cannot be empty")
	}
	if in.IncrementBy == 0 {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "IncrementBy cannot be zero")
	}

	// check the name of the swamp
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, false)
	if err != nil {
		return nil, err
	}

	// get the hydra interface
	hydraInterface := g.ZeusInterface.GetHydra()

	// summon the swamp
	// mutating path: the vigil is taken inside, so this write cannot
	// land in a swamp instance that is already being torn down
	swampObj, releaseVigil, err := summonSwampForWrite(ctx, hydraInterface, in.GetIslandID(), swampName)
	if err != nil {
		return nil, err
	}
	defer releaseVigil()

	// create the condition if it is not nil
	var condition *swamp.IncrementInt16Condition
	if in.GetCondition() != nil {
		condition = &swamp.IncrementInt16Condition{
			RelationalOperator: relationalOperatorToSwampRelationalOperator(in.GetCondition().GetRelationalOperator()),
			Value:              int16(in.GetCondition().GetValue()),
		}
	}

	setIfNotExist := convertIncrementMetaToSwampMeta(in.SetIfNotExist)
	setIfExist := convertIncrementMetaToSwampMeta(in.SetIfExist)
	// increment the value with the condition
	newValue, isIncremented, metaResponse, err := swampObj.IncrementInt16(in.Key, int16(in.IncrementBy), condition, setIfNotExist, setIfExist)
	if err != nil {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("the value of the key is not an integer: %s", err.Error()))
	}

	// return with the new value and the status of the increment
	return &hydrapb.IncrementInt16Response{
		Value:         int32(newValue),
		IsIncremented: isIncremented,
		Metadata:      convertIncrementMetaResponseToProtoResponse(metaResponse),
	}, nil

}
func (g Gateway) IncrementInt32(ctx context.Context, in *hydrapb.IncrementInt32Request) (*hydrapb.IncrementInt32Response, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	if in.SwampName == "" {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "SwampName cannot be empty")
	}
	if in.IncrementBy == 0 {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "IncrementBy cannot be zero")
	}

	// check the name of the swamp
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, false)
	if err != nil {
		return nil, err
	}

	// get the hydra interface
	hydraInterface := g.ZeusInterface.GetHydra()

	// summon the swamp
	// mutating path: the vigil is taken inside, so this write cannot
	// land in a swamp instance that is already being torn down
	swampObj, releaseVigil, err := summonSwampForWrite(ctx, hydraInterface, in.GetIslandID(), swampName)
	if err != nil {
		return nil, err
	}
	defer releaseVigil()

	// create the condition if it is not nil
	var condition *swamp.IncrementInt32Condition
	if in.GetCondition() != nil {
		condition = &swamp.IncrementInt32Condition{
			RelationalOperator: relationalOperatorToSwampRelationalOperator(in.GetCondition().GetRelationalOperator()),
			Value:              in.GetCondition().GetValue(),
		}
	}

	setIfNotExist := convertIncrementMetaToSwampMeta(in.SetIfNotExist)
	setIfExist := convertIncrementMetaToSwampMeta(in.SetIfExist)
	// increment the value with the condition
	newValue, isIncremented, metaResponse, err := swampObj.IncrementInt32(in.Key, in.IncrementBy, condition, setIfNotExist, setIfExist)
	if err != nil {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("the value of the key is not an integer: %s", err.Error()))
	}

	// return with the new value and the status of the increment
	return &hydrapb.IncrementInt32Response{
		Value:         newValue,
		IsIncremented: isIncremented,
		Metadata:      convertIncrementMetaResponseToProtoResponse(metaResponse),
	}, nil

}
func (g Gateway) IncrementInt64(ctx context.Context, in *hydrapb.IncrementInt64Request) (*hydrapb.IncrementInt64Response, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	if in.SwampName == "" {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "SwampName cannot be empty")
	}
	if in.IncrementBy == 0 {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "IncrementBy cannot be zero")
	}

	// check the name of the swamp
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, false)
	if err != nil {
		return nil, err
	}

	// get the hydra interface
	hydraInterface := g.ZeusInterface.GetHydra()

	// summon the swamp
	// mutating path: the vigil is taken inside, so this write cannot
	// land in a swamp instance that is already being torn down
	swampObj, releaseVigil, err := summonSwampForWrite(ctx, hydraInterface, in.GetIslandID(), swampName)
	if err != nil {
		return nil, err
	}
	defer releaseVigil()

	// create the condition if it is not nil
	var condition *swamp.IncrementInt64Condition
	if in.GetCondition() != nil {
		condition = &swamp.IncrementInt64Condition{
			RelationalOperator: relationalOperatorToSwampRelationalOperator(in.GetCondition().GetRelationalOperator()),
			Value:              in.GetCondition().GetValue(),
		}
	}

	setIfNotExist := convertIncrementMetaToSwampMeta(in.SetIfNotExist)
	setIfExist := convertIncrementMetaToSwampMeta(in.SetIfExist)
	// increment the value with the condition
	newValue, isIncremented, metaResponse, err := swampObj.IncrementInt64(in.Key, in.IncrementBy, condition, setIfNotExist, setIfExist)
	if err != nil {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("the value of the key is not an integer: %s", err.Error()))
	}

	// return with the new value and the status of the increment
	return &hydrapb.IncrementInt64Response{
		Value:         newValue,
		IsIncremented: isIncremented,
		Metadata:      convertIncrementMetaResponseToProtoResponse(metaResponse),
	}, nil

}
func (g Gateway) IncrementUint8(ctx context.Context, in *hydrapb.IncrementUint8Request) (*hydrapb.IncrementUint8Response, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	if in.SwampName == "" {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "SwampName cannot be empty")
	}
	if in.IncrementBy == 0 {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "IncrementBy cannot be zero")
	}

	// check the name of the swamp
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, false)
	if err != nil {
		return nil, err
	}

	// get the hydra interface
	hydraInterface := g.ZeusInterface.GetHydra()

	// summon the swamp
	// mutating path: the vigil is taken inside, so this write cannot
	// land in a swamp instance that is already being torn down
	swampObj, releaseVigil, err := summonSwampForWrite(ctx, hydraInterface, in.GetIslandID(), swampName)
	if err != nil {
		return nil, err
	}
	defer releaseVigil()

	// create the condition if it is not nil
	var condition *swamp.IncrementUInt8Condition
	if in.GetCondition() != nil {
		condition = &swamp.IncrementUInt8Condition{
			RelationalOperator: relationalOperatorToSwampRelationalOperator(in.GetCondition().GetRelationalOperator()),
			Value:              uint8(in.GetCondition().GetValue()),
		}
	}

	setIfNotExist := convertIncrementMetaToSwampMeta(in.SetIfNotExist)
	setIfExist := convertIncrementMetaToSwampMeta(in.SetIfExist)
	// increment the value with the condition
	newValue, isIncremented, metaResponse, err := swampObj.IncrementUint8(in.Key, uint8(in.IncrementBy), condition, setIfNotExist, setIfExist)
	if err != nil {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("the value of the key is not an integer: %s", err.Error()))
	}

	// return with the new value and the status of the increment
	return &hydrapb.IncrementUint8Response{
		Value:         uint32(newValue),
		IsIncremented: isIncremented,
		Metadata:      convertIncrementMetaResponseToProtoResponse(metaResponse),
	}, nil

}
func (g Gateway) IncrementUint16(ctx context.Context, in *hydrapb.IncrementUint16Request) (*hydrapb.IncrementUint16Response, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	if in.SwampName == "" {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "SwampName cannot be empty")
	}
	if in.IncrementBy == 0 {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "IncrementBy cannot be zero")
	}

	// check the name of the swamp
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, false)
	if err != nil {
		return nil, err
	}

	// get the hydra interface
	hydraInterface := g.ZeusInterface.GetHydra()

	// summon the swamp
	// mutating path: the vigil is taken inside, so this write cannot
	// land in a swamp instance that is already being torn down
	swampObj, releaseVigil, err := summonSwampForWrite(ctx, hydraInterface, in.GetIslandID(), swampName)
	if err != nil {
		return nil, err
	}
	defer releaseVigil()

	// create the condition if it is not nil
	var condition *swamp.IncrementUInt16Condition
	if in.GetCondition() != nil {
		condition = &swamp.IncrementUInt16Condition{
			RelationalOperator: relationalOperatorToSwampRelationalOperator(in.GetCondition().GetRelationalOperator()),
			Value:              uint16(in.GetCondition().GetValue()),
		}
	}

	setIfNotExist := convertIncrementMetaToSwampMeta(in.SetIfNotExist)
	setIfExist := convertIncrementMetaToSwampMeta(in.SetIfExist)
	// increment the value with the condition
	newValue, isIncremented, metaResponse, err := swampObj.IncrementUint16(in.Key, uint16(in.IncrementBy), condition, setIfNotExist, setIfExist)
	if err != nil {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("the value of the key is not an integer: %s", err.Error()))
	}

	// return with the new value and the status of the increment
	return &hydrapb.IncrementUint16Response{
		Value:         uint32(newValue),
		IsIncremented: isIncremented,
		Metadata:      convertIncrementMetaResponseToProtoResponse(metaResponse),
	}, nil

}
func (g Gateway) IncrementUint32(ctx context.Context, in *hydrapb.IncrementUint32Request) (*hydrapb.IncrementUint32Response, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	if in.SwampName == "" {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "SwampName cannot be empty")
	}
	if in.IncrementBy == 0 {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "IncrementBy cannot be zero")
	}

	// check the name of the swamp
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, false)
	if err != nil {
		return nil, err
	}

	// get the hydra interface
	hydraInterface := g.ZeusInterface.GetHydra()

	// summon the swamp
	// mutating path: the vigil is taken inside, so this write cannot
	// land in a swamp instance that is already being torn down
	swampObj, releaseVigil, err := summonSwampForWrite(ctx, hydraInterface, in.GetIslandID(), swampName)
	if err != nil {
		return nil, err
	}
	defer releaseVigil()

	// create the condition if it is not nil
	var condition *swamp.IncrementUInt32Condition
	if in.GetCondition() != nil {
		condition = &swamp.IncrementUInt32Condition{
			RelationalOperator: relationalOperatorToSwampRelationalOperator(in.GetCondition().GetRelationalOperator()),
			Value:              in.GetCondition().GetValue(),
		}
	}

	setIfNotExist := convertIncrementMetaToSwampMeta(in.SetIfNotExist)
	setIfExist := convertIncrementMetaToSwampMeta(in.SetIfExist)
	// increment the value with the condition
	newValue, isIncremented, metaResponse, err := swampObj.IncrementUint32(in.Key, in.IncrementBy, condition, setIfNotExist, setIfExist)
	if err != nil {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("the value of the key is not an integer: %s", err.Error()))
	}

	// return with the new value and the status of the increment
	return &hydrapb.IncrementUint32Response{
		Value:         newValue,
		IsIncremented: isIncremented,
		Metadata:      convertIncrementMetaResponseToProtoResponse(metaResponse),
	}, nil

}
func (g Gateway) IncrementUint64(ctx context.Context, in *hydrapb.IncrementUint64Request) (*hydrapb.IncrementUint64Response, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	if in.SwampName == "" {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "SwampName cannot be empty")
	}
	if in.IncrementBy == 0 {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "IncrementBy cannot be zero")
	}

	// check the name of the swamp
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, false)
	if err != nil {
		return nil, err
	}

	// get the hydra interface
	hydraInterface := g.ZeusInterface.GetHydra()

	// summon the swamp
	// mutating path: the vigil is taken inside, so this write cannot
	// land in a swamp instance that is already being torn down
	swampObj, releaseVigil, err := summonSwampForWrite(ctx, hydraInterface, in.GetIslandID(), swampName)
	if err != nil {
		return nil, err
	}
	defer releaseVigil()

	// create the condition if it is not nil
	var condition *swamp.IncrementUInt64Condition
	if in.GetCondition() != nil {
		condition = &swamp.IncrementUInt64Condition{
			RelationalOperator: relationalOperatorToSwampRelationalOperator(in.GetCondition().GetRelationalOperator()),
			Value:              in.GetCondition().GetValue(),
		}
	}

	setIfNotExist := convertIncrementMetaToSwampMeta(in.SetIfNotExist)
	setIfExist := convertIncrementMetaToSwampMeta(in.SetIfExist)
	// increment the value with the condition
	newValue, isIncremented, metaResponse, err := swampObj.IncrementUint64(in.Key, in.IncrementBy, condition, setIfNotExist, setIfExist)
	if err != nil {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("the value of the key is not an integer: %s", err.Error()))
	}

	// return with the new value and the status of the increment
	return &hydrapb.IncrementUint64Response{
		Value:         newValue,
		IsIncremented: isIncremented,
		Metadata:      convertIncrementMetaResponseToProtoResponse(metaResponse),
	}, nil

}
func (g Gateway) IncrementFloat32(ctx context.Context, in *hydrapb.IncrementFloat32Request) (*hydrapb.IncrementFloat32Response, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	if in.SwampName == "" {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "SwampName cannot be empty")
	}
	if in.IncrementBy == 0 {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "IncrementBy cannot be zero")
	}

	// check the name of the swamp
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, false)
	if err != nil {
		return nil, err
	}

	// get the hydra interface
	hydraInterface := g.ZeusInterface.GetHydra()

	// summon the swamp
	// mutating path: the vigil is taken inside, so this write cannot
	// land in a swamp instance that is already being torn down
	swampObj, releaseVigil, err := summonSwampForWrite(ctx, hydraInterface, in.GetIslandID(), swampName)
	if err != nil {
		return nil, err
	}
	defer releaseVigil()

	// create the condition if it is not nil
	var condition *swamp.IncrementFloat32Condition
	if in.GetCondition() != nil {
		condition = &swamp.IncrementFloat32Condition{
			RelationalOperator: relationalOperatorToSwampRelationalOperator(in.GetCondition().GetRelationalOperator()),
			Value:              in.GetCondition().GetValue(),
		}
	}

	setIfNotExist := convertIncrementMetaToSwampMeta(in.SetIfNotExist)
	setIfExist := convertIncrementMetaToSwampMeta(in.SetIfExist)
	// increment the value with the condition
	newValue, isIncremented, metaResponse, err := swampObj.IncrementFloat32(in.Key, in.IncrementBy, condition, setIfNotExist, setIfExist)

	if err != nil {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("the value of the key is not a float: %s", err.Error()))
	}

	// return with the new value and the status of the increment
	return &hydrapb.IncrementFloat32Response{
		Value:         newValue,
		IsIncremented: isIncremented,
		Metadata:      convertIncrementMetaResponseToProtoResponse(metaResponse),
	}, nil

}
func (g Gateway) IncrementFloat64(ctx context.Context, in *hydrapb.IncrementFloat64Request) (*hydrapb.IncrementFloat64Response, error) {

	g.ZeusInterface.GetSafeops().LockSystem()
	defer g.ZeusInterface.GetSafeops().UnlockSystem()

	if in.SwampName == "" {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "SwampName cannot be empty")
	}
	if in.IncrementBy == 0 {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "IncrementBy cannot be zero")
	}

	// check the name of the swamp
	swampName, err := checkSwampName(g.ZeusInterface, in.GetIslandID(), in.SwampName, false)
	if err != nil {
		return nil, err
	}

	// get the hydra interface
	hydraInterface := g.ZeusInterface.GetHydra()

	// summon the swamp
	// mutating path: the vigil is taken inside, so this write cannot
	// land in a swamp instance that is already being torn down
	swampObj, releaseVigil, err := summonSwampForWrite(ctx, hydraInterface, in.GetIslandID(), swampName)
	if err != nil {
		return nil, err
	}
	defer releaseVigil()

	// create the condition if it is not nil
	var condition *swamp.IncrementFloat64Condition
	if in.GetCondition() != nil {
		condition = &swamp.IncrementFloat64Condition{
			RelationalOperator: relationalOperatorToSwampRelationalOperator(in.GetCondition().GetRelationalOperator()),
			Value:              in.GetCondition().GetValue(),
		}
	}

	setIfNotExist := convertIncrementMetaToSwampMeta(in.SetIfNotExist)
	setIfExist := convertIncrementMetaToSwampMeta(in.SetIfExist)
	// increment the value with the condition
	newValue, isIncremented, metaResponse, err := swampObj.IncrementFloat64(in.Key, in.IncrementBy, condition, setIfNotExist, setIfExist)

	if err != nil {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("the value of the key is not a float: %s", err.Error()))
	}

	// return with the new value and the status of the increment
	return &hydrapb.IncrementFloat64Response{
		Value:         newValue,
		IsIncremented: isIncremented,
		Metadata:      convertIncrementMetaResponseToProtoResponse(metaResponse),
	}, nil

}

// convertIncrementMetaToSwampMeta helper function that converts the IncrementRequestMetadata from hydra to swamp IncrementMetadataRequest
func convertIncrementMetaToSwampMeta(in *hydrapb.IncrementRequestMetadata) *swamp.IncrementMetadataRequest {
	if in == nil {
		return nil
	}
	imr := &swamp.IncrementMetadataRequest{
		SetCreatedAt: in.GetCreatedAt(),
		SetUpdatedAt: in.GetUpdatedAt(),
	}
	if in.GetExpiredAt() != nil && in.GetExpiredAt().IsValid() {
		imr.ExpiredAt = in.GetExpiredAt().AsTime()
	}
	if in.GetCreatedBy() != "" {
		imr.CreatedBy = in.GetCreatedBy()
	}
	if in.GetUpdatedBy() != "" {
		imr.UpdatedBy = in.GetUpdatedBy()
	}
	return imr
}

// convertIncrementMetaResponseToProtoResponse helper function that converts the IncrementMetadataResponse from swamp to hydra IncrementResponseMetadata
func convertIncrementMetaResponseToProtoResponse(metaResponse *swamp.IncrementMetadataResponse) *hydrapb.IncrementResponseMetadata {
	if metaResponse == nil {
		return nil
	}
	resp := &hydrapb.IncrementResponseMetadata{}
	if !metaResponse.CreatedAt.IsZero() {
		resp.CreatedAt = timestamppb.New(metaResponse.CreatedAt)
	}
	if !metaResponse.UpdatedAt.IsZero() {
		resp.UpdatedAt = timestamppb.New(metaResponse.UpdatedAt)
	}
	if !metaResponse.ExpiredAt.IsZero() {
		resp.ExpiredAt = timestamppb.New(metaResponse.ExpiredAt)
	}
	if metaResponse.CreatedBy != "" {
		resp.CreatedBy = &metaResponse.CreatedBy
	}
	if metaResponse.UpdatedBy != "" {
		resp.UpdatedBy = &metaResponse.UpdatedBy
	}
	return resp
}

// keyValuesToTreasure converts the key value pairs to the treasure content
// this function not save the treasure, only set its content
func keyValuesToTreasure(keyValuePair *hydrapb.KeyValuePair, treasureInterface treasure.Treasure, guardID guard.ID) {

	// Ensure keyValuePair is not nil to avoid panic
	if keyValuePair == nil {
		treasureInterface.SetContentVoid(guardID)
		return
	}

	// convert interface to the correct type and set the content
	switch {
	case keyValuePair.Int8Val != nil:
		treasureInterface.SetContentInt8(guardID, int8(*keyValuePair.Int8Val))
	case keyValuePair.Int16Val != nil:
		treasureInterface.SetContentInt16(guardID, int16(*keyValuePair.Int16Val))
	case keyValuePair.Int32Val != nil:
		treasureInterface.SetContentInt32(guardID, *keyValuePair.Int32Val)
	case keyValuePair.Int64Val != nil:
		treasureInterface.SetContentInt64(guardID, *keyValuePair.Int64Val)
	case keyValuePair.Uint8Val != nil:
		treasureInterface.SetContentUint8(guardID, uint8(*keyValuePair.Uint8Val))
	case keyValuePair.Uint16Val != nil:
		treasureInterface.SetContentUint16(guardID, uint16(*keyValuePair.Uint16Val))
	case keyValuePair.Uint32Val != nil:
		treasureInterface.SetContentUint32(guardID, *keyValuePair.Uint32Val)
	case keyValuePair.Uint64Val != nil:
		treasureInterface.SetContentUint64(guardID, *keyValuePair.Uint64Val)
	case keyValuePair.Float32Val != nil:
		treasureInterface.SetContentFloat32(guardID, *keyValuePair.Float32Val)
	case keyValuePair.Float64Val != nil:
		treasureInterface.SetContentFloat64(guardID, *keyValuePair.Float64Val)
	case keyValuePair.StringVal != nil:
		treasureInterface.SetContentString(guardID, *keyValuePair.StringVal)
	case keyValuePair.BoolVal != nil:
		var booleanValue bool
		switch *keyValuePair.BoolVal {
		case hydrapb.Boolean_TRUE:
			booleanValue = true
		case hydrapb.Boolean_FALSE:
			booleanValue = false
		default:
			booleanValue = false
		}
		treasureInterface.SetContentBool(guardID, booleanValue)
	case keyValuePair.BytesVal != nil:
		treasureInterface.SetContentByteArray(guardID, keyValuePair.BytesVal)
	case keyValuePair.Uint32Slice != nil:

		if err := treasureInterface.Uint32SlicePush(keyValuePair.Uint32Slice); err != nil {
			slog.Error("failed to push the uint32 slice to the treasure", "error", err.Error())
		}
	case keyValuePair.VoidVal != nil && *keyValuePair.VoidVal:
		// set the content to void
		treasureInterface.SetContentVoid(guardID)
	default:
		treasureInterface.SetContentVoid(guardID)
	}

	// set other values if they are not empty
	if isValidTimestamp(keyValuePair.GetCreatedAt()) {
		treasureInterface.SetCreatedAt(guardID, keyValuePair.GetCreatedAt().AsTime())
	}
	if keyValuePair.GetCreatedBy() != "" {
		treasureInterface.SetCreatedBy(guardID, keyValuePair.GetCreatedBy())
	}
	if isValidTimestamp(keyValuePair.GetUpdatedAt()) {
		treasureInterface.SetModifiedAt(guardID, keyValuePair.GetUpdatedAt().AsTime())
	}
	if keyValuePair.GetUpdatedBy() != "" {
		treasureInterface.SetModifiedBy(guardID, keyValuePair.GetUpdatedBy())
	}
	if isValidTimestamp(keyValuePair.GetExpiredAt()) {
		treasureInterface.SetExpirationTime(guardID, keyValuePair.GetExpiredAt().AsTime())
	}
}

// treasureToKeyValuePair converts the treasure content from the hydra to the protobuf format
func treasureToKeyValuePair(treasureInterface treasure.Treasure, t *hydrapb.Treasure) {

	// Set the key of the treasure
	t.Key = treasureInterface.GetKey()
	t.IsExist = true

	switch treasureInterface.GetContentType() {
	case treasure.ContentTypeInt8:
		val, contentErr := treasureInterface.GetContentInt8()
		if contentErr == nil {
			v := int32(val)
			t.Int8Val = &v
		}
	case treasure.ContentTypeInt16:
		val, contentErr := treasureInterface.GetContentInt16()
		if contentErr == nil {
			v := int32(val)
			t.Int16Val = &v
		}
	case treasure.ContentTypeInt32:
		val, contentErr := treasureInterface.GetContentInt32()
		if contentErr == nil {
			t.Int32Val = &val
		}
	case treasure.ContentTypeInt64:
		val, contentErr := treasureInterface.GetContentInt64()
		if contentErr == nil {
			t.Int64Val = &val
		}
	case treasure.ContentTypeUint8:
		val, contentErr := treasureInterface.GetContentUint8()
		if contentErr == nil {
			v := uint32(val)
			t.Uint8Val = &v
		}
	case treasure.ContentTypeUint16:
		val, contentErr := treasureInterface.GetContentUint16()
		if contentErr == nil {
			v := uint32(val)
			t.Uint16Val = &v
		}
	case treasure.ContentTypeUint32:
		val, contentErr := treasureInterface.GetContentUint32()
		if contentErr == nil {
			t.Uint32Val = &val
		}
	case treasure.ContentTypeUint64:
		val, contentErr := treasureInterface.GetContentUint64()
		if contentErr == nil {
			t.Uint64Val = &val
		}
	case treasure.ContentTypeFloat32:
		val, contentErr := treasureInterface.GetContentFloat32()
		if contentErr == nil {
			t.Float32Val = &val
		}
	case treasure.ContentTypeFloat64:
		val, contentErr := treasureInterface.GetContentFloat64()
		if contentErr == nil {
			t.Float64Val = &val
		}
	case treasure.ContentTypeString:
		val, contentErr := treasureInterface.GetContentString()
		if contentErr == nil {
			t.StringVal = &val
		}
	case treasure.ContentTypeBoolean:
		val, contentErr := treasureInterface.GetContentBool()
		if contentErr == nil {
			// convert the boolean to the protobuf type
			if val {
				t.BoolVal = hydrapb.Boolean_TRUE.Enum()
			} else {
				t.BoolVal = hydrapb.Boolean_FALSE.Enum()
			}
		}
	case treasure.ContentTypeByteArray:
		val, contentErr := treasureInterface.GetContentByteArray()
		if contentErr == nil {
			t.BytesVal = val
		}
	case treasure.ContentTypeUint32Slice:
		val, contentErr := treasureInterface.Uint32SliceGetAll()
		if contentErr == nil {
			t.Uint32Slice = val
		}
	default:
		// do nothing
	}

	if treasureInterface.GetCreatedAt() > 0 {
		t.CreatedAt = timestamppb.New(time.Unix(0, treasureInterface.GetCreatedAt()))
	}
	if treasureInterface.GetCreatedBy() != "" {
		createdBy := treasureInterface.GetCreatedBy()
		t.CreatedBy = &createdBy
	}
	if treasureInterface.GetModifiedAt() > 0 {
		t.UpdatedAt = timestamppb.New(time.Unix(0, treasureInterface.GetModifiedAt()))
	}
	if treasureInterface.GetModifiedBy() != "" {
		modifiedBy := treasureInterface.GetModifiedBy()
		t.UpdatedBy = &modifiedBy
	}
	if treasureInterface.GetExpirationTime() > 0 {
		t.ExpiredAt = timestamppb.New(time.Unix(0, treasureInterface.GetExpirationTime()))
	}

}

// isValidTimestamp checks if the timestamp is valid
func isValidTimestamp(ts *timestamppb.Timestamp) bool {
	if ts == nil {
		return false
	}
	return ts.GetSeconds() > 0 || ts.GetNanos() > 0
}

// deleteKeyKeepSwamp permanently deletes key from swampInterface under the
// treasure guard and reports whether it deleted it. Unlike DeleteTreasure it
// never destroys the swamp when the last key goes: a handler that deletes
// several keys destroys the emptied swamp once, after its loop. A key that is
// deleted and re-created while this call waits for the guard is retried on
// the new treasure, so a key reported missing really is missing.
func deleteKeyKeepSwamp(swampInterface swamp.Swamp, key string) bool {
	for {
		treasureObj, err := swampInterface.GetTreasure(key)
		if err != nil {
			return false
		}
		guardID := treasureObj.StartTreasureGuard(true)
		err = swampInterface.DeleteTreasureGuarded(treasureObj, guardID)
		treasureObj.ReleaseTreasureGuard(guardID)
		if err == nil {
			return true
		}
		// the key no longer maps to this treasure: it was deleted (and maybe
		// re-created) while this call waited for the guard; look again
	}
}

// hydraErrorStatus maps an error from the hydra layer to a gRPC status. A
// shutdown in progress is codes.Unavailable, the same code the shutdown
// interceptor uses, so clients retry instead of treating it as a server bug.
// This covers the window where a call passed the interceptor just before the
// shutdown flag flipped. An error that already carries a gRPC status (e.g.
// from summonSwampForWrite) is returned as is. Everything else is
// codes.Internal.
func hydraErrorStatus(err error) error {
	if _, ok := status.FromError(err); ok {
		return err
	}
	if err.Error() == hydra.ErrorHydraIsShuttingDown {
		return status.Error(codes.Unavailable, "server is shutting down")
	}
	return status.Error(codes.Internal, fmt.Sprintf("internal server error in hydra: %s", err.Error()))
}

// guardLiveTreasure is swamp.GuardLiveTreasure; a test replaces it to make it fail.
var guardLiveTreasure = swamp.GuardLiveTreasure

// summonForWrite is summonSwampForWrite for the multi-swamp writes (Set,
// Delete); a test replaces it to fail the summon of a later swamp.
var summonForWrite = summonSwampForWrite

// appliedThenFailedStatus answers a request that failed at failedAt after an
// earlier part of it was applied (done says which part). err's code may be
// one the Go SDK client retries (Unavailable for a shutdown or a swamp that
// kept closing, Internal for a hydra error); a replay would apply that part
// a second time, so the answer is codes.OutOfRange, which the client does not
// retry (see liveTreasureKeepsChangingStatus). The message keeps err's code
// and message.
func appliedThenFailedStatus(err error, failedAt, done string) error {
	st := status.Convert(err)
	return status.Error(codes.OutOfRange, fmt.Sprintf("%s: %s (%s); %s; do not repeat the whole request, the applied part would be applied again",
		failedAt, st.Message(), st.Code(), done))
}

// liveTreasureKeepsChangingStatus answers a write whose key's treasure was
// replaced on every guard attempt (swamp.ErrLiveTreasureKeepsChanging), a
// transient conflict on a hot key. applied says whether the request already
// saved another key; done says what it saved in that case.
//
// codes.Aborted is not used: the Go SDK reads it as "the server is shutting
// down" (ErrorShuttingDown).
//
// Nothing applied: codes.ResourceExhausted. It is in the Go SDK client's
// retry policy (client.go RetryableStatusCodes), so grpc-go replays the call
// with backoff; a replay of a request that wrote nothing is the same as the
// client sending it again later.
//
// Something applied: codes.OutOfRange, which the client does not retry. A
// replay would apply the saved keys a second time: CatalogCreateMany would
// report ErrCodeAlreadyExists for keys this call created, CatalogSaveMany
// would read NEW as NOTHING_CHANGED, a newer write of another client to a
// saved key would be overwritten with this request's older value, and a push
// would put back values that a racing Uint32SliceDelete removed. The client's
// retry list also holds UNAVAILABLE, DEADLINE_EXCEEDED, INTERNAL and UNKNOWN;
// FailedPrecondition reads as "swamp not found" for Uint32SlicePush in the SDK
// (errorHandler), NotFound as a missing key, AlreadyExists as an existing key,
// DataLoss as corruption. OutOfRange has no special meaning in the SDK: the
// caller gets ErrCodeUnknown with this message, which says what was saved.
func liveTreasureKeepsChangingStatus(key string, err error, applied bool, done string) error {
	if !applied {
		return status.Error(codes.ResourceExhausted, fmt.Sprintf("key %q: %v; nothing in this request was written, the request can be repeated", key, err))
	}
	return status.Error(codes.OutOfRange, fmt.Sprintf("key %q: %v; %s; do not repeat the whole request, the saved keys would be written again", key, err, done))
}

// convertTreasureStatusToPbStatus converts the treasure status from the hydra to the protobuf status
func convertTreasureStatusToPbStatus(treasureStatus treasure.TreasureStatus) hydrapb.Status_Code {
	switch treasureStatus {
	case treasure.StatusNew:
		return hydrapb.Status_NEW
	case treasure.StatusModified:
		return hydrapb.Status_UPDATED
	case treasure.StatusSame:
		return hydrapb.Status_NOTHING_CHANGED
	case treasure.StatusDeleted:
		return hydrapb.Status_DELETED
	default:
		return hydrapb.Status_NOT_FOUND
	}
}

// handle all the panics in the gateway
// parseOptionalTimestamps converts optional protobuf Timestamps to Go *time.Time pointers.
// Returns nil for each timestamp that is nil in the input.
func parseOptionalTimestamps(from, to *timestamppb.Timestamp) (fromTime, toTime *time.Time) {
	if from != nil {
		t := from.AsTime()
		fromTime = &t
	}
	if to != nil {
		t := to.AsTime()
		toTime = &t
	}
	return
}

// checkSwampName check if the swamp name is valid and exist or not.
// The function will return a grpc error message if the swamp name is invalid or does not exist.
func checkSwampName(zeusInterface zeus.Zeus, islandID uint64, inputSwampName string, checkExist bool) (name.Name, error) {

	// check the input
	if inputSwampName == "" {
		// return with grpc error message
		return nil, status.Error(codes.InvalidArgument, "SwampName cannot be empty")
	}
	swampName := name.Load(inputSwampName)

	// check the existence of the swamp only if it is needed
	// because the Set method does not need to check the existence of the swamp
	if checkExist {
		// check if the swamp is exist or not
		hydraInterface := zeusInterface.GetHydra()
		isExist, err := hydraInterface.IsExistSwamp(islandID, swampName)
		if err != nil {
			// An error is NOT "does not exist". Clients (the Go SDK) read
			// FailedPrecondition as "swamp not found", i.e. empty, so a
			// shutdown refusal reported that way made an existing swamp look
			// empty. Shutdown maps to Unavailable (retry), anything else to
			// Internal.
			return nil, hydraErrorStatus(err)
		}
		if !isExist {
			// return with grpc error message
			return nil, status.Error(codes.FailedPrecondition, "Swamp does not exist")
		}
	}

	return swampName, nil

}

func inputIndexTypeToBeaconType(inputIndexType hydrapb.IndexType_Type) swamp.BeaconType {
	switch inputIndexType {
	case hydrapb.IndexType_KEY:
		return swamp.BeaconTypeKey
	case hydrapb.IndexType_EXPIRATION_TIME:
		return swamp.BeaconTypeExpirationTime
	case hydrapb.IndexType_CREATION_TIME:
		return swamp.BeaconTypeCreationTime
	case hydrapb.IndexType_UPDATE_TIME:
		return swamp.BeaconTypeUpdateTime
	case hydrapb.IndexType_VALUE_INT8:
		return swamp.BeaconTypeValueInt8
	case hydrapb.IndexType_VALUE_INT16:
		return swamp.BeaconTypeValueInt16
	case hydrapb.IndexType_VALUE_INT32:
		return swamp.BeaconTypeValueInt32
	case hydrapb.IndexType_VALUE_INT64:
		return swamp.BeaconTypeValueInt64
	case hydrapb.IndexType_VALUE_UINT8:
		return swamp.BeaconTypeValueUint8
	case hydrapb.IndexType_VALUE_UINT16:
		return swamp.BeaconTypeValueUint16
	case hydrapb.IndexType_VALUE_UINT32:
		return swamp.BeaconTypeValueUint32
	case hydrapb.IndexType_VALUE_UINT64:
		return swamp.BeaconTypeValueUint64
	case hydrapb.IndexType_VALUE_FLOAT32:
		return swamp.BeaconTypeValueFloat32
	case hydrapb.IndexType_VALUE_FLOAT64:
		return swamp.BeaconTypeValueFloat64
	case hydrapb.IndexType_VALUE_STRING:
		return swamp.BeaconTypeValueString
	default:
		return swamp.BeaconTypeValueString
	}
}

func inputOrderTypeToBeaconOrderType(inputOrderType hydrapb.OrderType_Type) swamp.BeaconOrder {
	switch inputOrderType {
	case hydrapb.OrderType_ASC:
		return swamp.IndexOrderAsc
	case hydrapb.OrderType_DESC:
		return swamp.IndexOrderDesc
	default:
		return swamp.IndexOrderAsc
	}
}

func relationalOperatorToSwampRelationalOperator(operator hydrapb.Relational_Operator) swamp.RelationalOperator {
	switch operator {
	case hydrapb.Relational_EQUAL:
		return swamp.RelationalOperatorEqual
	case hydrapb.Relational_LESS_THAN:
		return swamp.RelationalOperatorLessThan
	case hydrapb.Relational_LESS_THAN_OR_EQUAL:
		return swamp.RelationalOperatorLessThanOrEqual
	case hydrapb.Relational_GREATER_THAN:
		return swamp.RelationalOperatorGreaterThan
	case hydrapb.Relational_GREATER_THAN_OR_EQUAL:
		return swamp.RelationalOperatorGreaterThanOrEqual
	case hydrapb.Relational_NOT_EQUAL:
		return swamp.RelationalOperatorNotEqual
	default:
		return swamp.RelationalOperatorEqual
	}
}

// ============ TELEMETRY ENDPOINTS ============

// SubscribeToTelemetry streams real-time telemetry events to the client.
func (g Gateway) SubscribeToTelemetry(req *hydrapb.TelemetrySubscribeRequest, stream hydrapb.HydraideService_SubscribeToTelemetryServer) error {
	// Check if telemetry is enabled
	if g.TelemetryCollector == nil {
		return status.Error(codes.Unavailable, "telemetry collection is not enabled on this server")
	}

	// Build the subscription filter
	filter := telemetry.SubscribeFilter{
		ErrorsOnly:       req.GetErrorsOnly(),
		Methods:          req.GetFilterMethods(),
		SwampPattern:     req.GetFilterSwampPattern(),
		IncludeSuccesses: req.GetIncludeSuccesses(),
	}

	// Default to including successes if not specified
	if !req.GetErrorsOnly() && !req.GetIncludeSuccesses() {
		filter.IncludeSuccesses = true
	}

	// Subscribe to telemetry events
	ch, unsubscribe := g.TelemetryCollector.Subscribe(filter)
	defer unsubscribe()

	var shutdownDone <-chan struct{}
	if g.ShutdownCtx != nil {
		shutdownDone = g.ShutdownCtx.Done()
	}

	// Stream events to the client
	for {
		select {
		case <-shutdownDone:
			return status.Error(codes.Unavailable, "server is shutting down")
		case event, ok := <-ch:
			if !ok {
				// Channel closed, telemetry collector is shutting down
				return nil
			}

			// Convert to proto message
			protoEvent := &hydrapb.TelemetryEvent{
				Id:            event.ID,
				Timestamp:     timestamppb.New(event.Timestamp),
				Method:        event.Method,
				SwampName:     event.SwampName,
				Keys:          event.Keys,
				DurationUs:    event.DurationUs,
				Success:       event.Success,
				ErrorCode:     event.ErrorCode,
				ErrorMessage:  event.ErrorMsg,
				ClientIp:      event.ClientIP,
				RequestSize:   event.RequestSize,
				ResponseSize:  event.ResponseSize,
				HasStackTrace: event.HasDetails,
			}

			if err := stream.Send(protoEvent); err != nil {
				return err
			}

		case <-stream.Context().Done():
			// Client disconnected
			return stream.Context().Err()
		}
	}
}

// GetTelemetryHistory retrieves historical telemetry events within a time range.
func (g Gateway) GetTelemetryHistory(_ context.Context, req *hydrapb.TelemetryHistoryRequest) (*hydrapb.TelemetryHistoryResponse, error) {
	// Check if telemetry is enabled
	if g.TelemetryCollector == nil {
		return nil, status.Error(codes.Unavailable, "telemetry collection is not enabled on this server")
	}

	// Parse time range
	fromTime := req.GetFromTime().AsTime()
	toTime := req.GetToTime().AsTime()

	// Build the filter
	filter := telemetry.HistoryFilter{
		ErrorsOnly:   req.GetErrorsOnly(),
		Methods:      req.GetFilterMethods(),
		SwampPattern: req.GetFilterSwampPattern(),
		Limit:        int(req.GetLimit()),
	}

	if filter.Limit <= 0 {
		filter.Limit = 1000 // Default limit
	}

	// Get historical events
	events := g.TelemetryCollector.GetHistory(fromTime, toTime, filter)

	// Convert to proto messages
	protoEvents := make([]*hydrapb.TelemetryEvent, len(events))
	for i, event := range events {
		protoEvents[i] = &hydrapb.TelemetryEvent{
			Id:            event.ID,
			Timestamp:     timestamppb.New(event.Timestamp),
			Method:        event.Method,
			SwampName:     event.SwampName,
			Keys:          event.Keys,
			DurationUs:    event.DurationUs,
			Success:       event.Success,
			ErrorCode:     event.ErrorCode,
			ErrorMessage:  event.ErrorMsg,
			ClientIp:      event.ClientIP,
			RequestSize:   event.RequestSize,
			ResponseSize:  event.ResponseSize,
			HasStackTrace: event.HasDetails,
		}
	}

	return &hydrapb.TelemetryHistoryResponse{
		Events:     protoEvents,
		TotalCount: int32(len(protoEvents)),
		HasMore:    len(protoEvents) >= filter.Limit,
	}, nil
}

// GetErrorDetails retrieves detailed information about a specific error event.
func (g Gateway) GetErrorDetails(_ context.Context, req *hydrapb.ErrorDetailsRequest) (*hydrapb.ErrorDetailsResponse, error) {
	// Check if telemetry is enabled
	if g.TelemetryCollector == nil {
		return nil, status.Error(codes.Unavailable, "telemetry collection is not enabled on this server")
	}

	// Get the error store from collector (type assert to access internal ErrorStore)
	// Since we can't access internal fields directly, we'll need to expose this via the Collector interface
	// For now, return a basic response indicating the feature needs the ErrorStore to be exposed

	// Try to get the event from history as a fallback
	// This is a simplified implementation - the full implementation would need ErrorStore access
	filter := telemetry.HistoryFilter{
		Limit: 10000,
	}

	// Search through recent history for the event
	now := time.Now()
	events := g.TelemetryCollector.GetHistory(now.Add(-30*time.Minute), now, filter)

	for _, event := range events {
		if event.ID == req.GetEventId() {
			protoEvent := &hydrapb.TelemetryEvent{
				Id:            event.ID,
				Timestamp:     timestamppb.New(event.Timestamp),
				Method:        event.Method,
				SwampName:     event.SwampName,
				Keys:          event.Keys,
				DurationUs:    event.DurationUs,
				Success:       event.Success,
				ErrorCode:     event.ErrorCode,
				ErrorMessage:  event.ErrorMsg,
				ClientIp:      event.ClientIP,
				RequestSize:   event.RequestSize,
				ResponseSize:  event.ResponseSize,
				HasStackTrace: event.HasDetails,
			}

			return &hydrapb.ErrorDetailsResponse{
				Event:         protoEvent,
				StackTrace:    "", // Would need ErrorStore access for full stack trace
				ErrorCategory: categorizeErrorCode(event.ErrorCode, event.ErrorMsg),
				Context: map[string]string{
					"swamp":       event.SwampName,
					"client_ip":   event.ClientIP,
					"duration_us": fmt.Sprintf("%d", event.DurationUs),
				},
			}, nil
		}
	}

	return nil, status.Error(codes.NotFound, "error event not found")
}

// GetTelemetryStats returns aggregated statistics for a given time window.
func (g Gateway) GetTelemetryStats(_ context.Context, req *hydrapb.TelemetryStatsRequest) (*hydrapb.TelemetryStatsResponse, error) {
	// Check if telemetry is enabled
	if g.TelemetryCollector == nil {
		return nil, status.Error(codes.Unavailable, "telemetry collection is not enabled on this server")
	}

	windowMinutes := int(req.GetWindowMinutes())
	if windowMinutes <= 0 {
		windowMinutes = 5 // Default to 5 minutes
	}

	// Get stats from collector
	stats := g.TelemetryCollector.GetStats(windowMinutes)

	// Convert top swamps
	topSwamps := make([]*hydrapb.TelemetrySwampStats, len(stats.TopSwamps))
	for i, s := range stats.TopSwamps {
		topSwamps[i] = &hydrapb.TelemetrySwampStats{
			SwampName:     s.SwampName,
			CallCount:     s.CallCount,
			ErrorCount:    s.ErrorCount,
			AvgDurationUs: s.AvgDurationUs,
		}
	}

	// Convert top errors
	topErrors := make([]*hydrapb.TelemetryErrorSummary, len(stats.TopErrors))
	for i, e := range stats.TopErrors {
		topErrors[i] = &hydrapb.TelemetryErrorSummary{
			ErrorCode:      e.ErrorCode,
			ErrorMessage:   e.ErrorMessage,
			Count:          e.Count,
			LastSwamp:      e.LastSwamp,
			LastOccurrence: timestamppb.New(e.LastOccurrence),
		}
	}

	return &hydrapb.TelemetryStatsResponse{
		TotalCalls:    stats.TotalCalls,
		ErrorCount:    stats.ErrorCount,
		ErrorRate:     stats.ErrorRate,
		AvgDurationUs: stats.AvgDurationUs,
		ActiveClients: int32(stats.ActiveClients),
		TopSwamps:     topSwamps,
		TopErrors:     topErrors,
	}, nil
}

// categorizeErrorCode categorizes an error based on its code and message.
func categorizeErrorCode(code, msg string) string {
	msgLower := strings.ToLower(msg)

	if strings.Contains(msgLower, "decompress") || strings.Contains(msgLower, "decompression") {
		return "decompression"
	}
	if strings.Contains(msgLower, "compress") || strings.Contains(msgLower, "compression") {
		return "compression"
	}

	switch code {
	case "InvalidArgument":
		return "validation"
	case "NotFound":
		return "not_found"
	case "PermissionDenied", "Unauthenticated":
		return "permission"
	case "DeadlineExceeded":
		return "timeout"
	case "Internal":
		return "internal"
	default:
		return "unknown"
	}
}

// destroyBulkTargetHook is a test hook run at the start of every DestroyBulk
// target on its worker goroutine. Nil in production.
var destroyBulkTargetHook func(*hydrapb.DestroyBulkTarget)

// destroyBulkTarget runs one DestroyBulk target on a worker goroutine. A panic
// there is not on the handler's stack, so the gRPC recover interceptor cannot
// catch it and it would stop the whole server: it is recovered here, logged
// with its stack, and counted as a failed target through onPanic.
func destroyBulkTarget(target *hydrapb.DestroyBulkTarget, run func(*hydrapb.DestroyBulkTarget), onPanic func(*hydrapb.DestroyBulkTarget, any)) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("DestroyBulk worker panic", "swamp", target.GetSwampName(), "error", r, "stack", string(debug.Stack()))
			onPanic(target, r)
		}
	}()
	run(target)
}
