package gateway

import (
	"context"
	"errors"
	"testing"

	"github.com/hydraide/hydraide/app/core/hydra"
	"github.com/hydraide/hydraide/app/name"
	hydrapb "github.com/hydraide/hydraide/sdk/go/hydraidego/v3/hydraidepbgo"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestHydraErrorStatus(t *testing.T) {
	t.Run("shutdown maps to Unavailable", func(t *testing.T) {
		err := hydraErrorStatus(errors.New(hydra.ErrorHydraIsShuttingDown))
		require.Equal(t, codes.Unavailable, status.Code(err))
	})
	t.Run("an existing status passes through unchanged", func(t *testing.T) {
		in := status.Error(codes.Unavailable, "swamp kept closing")
		require.Same(t, in, hydraErrorStatus(in))
	})
	t.Run("anything else maps to Internal", func(t *testing.T) {
		err := hydraErrorStatus(errors.New("disk on fire"))
		require.Equal(t, codes.Internal, status.Code(err))
		require.Contains(t, status.Convert(err).Message(), "disk on fire")
	})
}

type fakeEventsStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (f *fakeEventsStream) Context() context.Context                      { return f.ctx }
func (f *fakeEventsStream) SendMsg(any) error                             { return nil }
func (f *fakeEventsStream) Send(*hydrapb.SubscribeToEventsResponse) error { return nil }

// TestGateway_HandlersAfterShutdownFlag_ReturnUnavailable covers the window in
// which a call has already passed the shutdown interceptor when hydra flips to
// shutting down: the handler must answer codes.Unavailable (retry elsewhere),
// not codes.Internal (server bug).
func TestGateway_HandlersAfterShutdownFlag_ReturnUnavailable(t *testing.T) {
	rig := newStreamVigilRig(t, "shutdown-status", "realm", "sw-1")
	rig.gw.ZeusInterface.GetHydra().MarkShuttingDown()

	value := "v"
	_, err := rig.gw.Set(context.Background(), &hydrapb.SetRequest{
		Swamps: []*hydrapb.SwampRequest{{
			IslandID:         rig.islandID,
			SwampName:        rig.swampName,
			KeyValues:        []*hydrapb.KeyValuePair{{Key: "k", StringVal: &value}},
			CreateIfNotExist: true,
			Overwrite:        true,
		}},
	})
	require.Error(t, err)
	require.Equal(t, codes.Unavailable, status.Code(err), "Set: %v", err)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err = rig.gw.SubscribeToEvents(&hydrapb.SubscribeToEventsRequest{
		IslandID:  rig.islandID,
		SwampName: rig.swampName,
	}, &fakeEventsStream{ctx: ctx})
	require.Error(t, err)
	require.Equal(t, codes.Unavailable, status.Code(err), "SubscribeToEvents: %v", err)
}

// TestGateway_ExistenceCheckDuringShutdown_IsNotSwampNotFound covers the
// existence check of the read paths. hydra.IsExistSwamp refuses while the
// engine is shutting down; the gateway used to fold that error into
// "swamp does not exist" (codes.FailedPrecondition, an empty result or a
// SwampDoesNotExist code), which the Go SDK reads as an empty swamp. During a
// restart an existing swamp, e.g. an exclusion list, then looked empty. It
// must answer codes.Unavailable so the client retries.
func TestGateway_ExistenceCheckDuringShutdown_IsNotSwampNotFound(t *testing.T) {
	rig := newStreamVigilRig(t, "shutdown-exist", "realm", "sw-1")
	rig.summonAndSeed(t, "k")
	other := name.New().Sanctuary("shutdown-exist").Realm("realm").Swamp("sw-2").Get()
	rig.gw.ZeusInterface.GetHydra().MarkShuttingDown()

	ctx := context.Background()
	gw := rig.gw
	id := rig.islandID
	sw := rig.swampName
	value := "v"

	calls := map[string]func() error{
		"Get": func() error {
			_, err := gw.Get(ctx, &hydrapb.GetRequest{Swamps: []*hydrapb.GetSwamp{{IslandID: id, SwampName: sw, Keys: []string{"k"}}}})
			return err
		},
		"Get batch": func() error {
			_, err := gw.Get(ctx, &hydrapb.GetRequest{Swamps: []*hydrapb.GetSwamp{
				{IslandID: id, SwampName: sw, Keys: []string{"k"}},
				{IslandID: id, SwampName: other, Keys: []string{"k"}},
			}})
			return err
		},
		"GetAll": func() error {
			_, err := gw.GetAll(ctx, &hydrapb.GetAllRequest{IslandID: id, SwampName: sw})
			return err
		},
		"GetByKeys": func() error {
			_, err := gw.GetByKeys(ctx, &hydrapb.GetByKeysRequest{IslandID: id, SwampName: sw, Keys: []string{"k"}})
			return err
		},
		"ShiftByKeys": func() error {
			_, err := gw.ShiftByKeys(ctx, &hydrapb.ShiftByKeysRequest{IslandID: id, SwampName: sw, Keys: []string{"k"}})
			return err
		},
		"Count": func() error {
			_, err := gw.Count(ctx, &hydrapb.CountRequest{Swamps: []*hydrapb.CountRequest_SwampIdentifier{{IslandID: id, SwampName: sw}}})
			return err
		},
		"IsSwampExist": func() error {
			_, err := gw.IsSwampExist(ctx, &hydrapb.IsSwampExistRequest{IslandID: id, SwampName: sw})
			return err
		},
		"IsKeyExist": func() error {
			_, err := gw.IsKeyExist(ctx, &hydrapb.IsKeyExistRequest{IslandID: id, SwampName: sw, Key: "k"})
			return err
		},
		"AreKeysExist": func() error {
			_, err := gw.AreKeysExist(ctx, &hydrapb.AreKeysExistRequest{IslandID: id, SwampName: sw, Keys: []string{"k"}})
			return err
		},
		"Delete": func() error {
			_, err := gw.Delete(ctx, &hydrapb.DeleteRequest{Swamps: []*hydrapb.DeleteRequest_SwampKeys{{IslandID: id, SwampName: sw, Keys: []string{"k"}}}})
			return err
		},
		"Set without create": func() error {
			_, err := gw.Set(ctx, &hydrapb.SetRequest{Swamps: []*hydrapb.SwampRequest{{
				IslandID:  id,
				SwampName: sw,
				KeyValues: []*hydrapb.KeyValuePair{{Key: "k", StringVal: &value}},
				Overwrite: true,
			}}})
			return err
		},
	}

	for callName, call := range calls {
		t.Run(callName, func(t *testing.T) {
			err := call()
			require.Error(t, err, "an existing swamp must not be answered as missing or empty")
			require.Equal(t, codes.Unavailable, status.Code(err), "%s: %v", callName, err)
		})
	}
}

// TestGateway_MissingSwamp_StillFailedPrecondition guards the other half: a
// swamp that really does not exist keeps its "does not exist" answer.
func TestGateway_MissingSwamp_StillFailedPrecondition(t *testing.T) {
	rig := newStreamVigilRig(t, "missing-exist", "realm", "never-written")
	ctx := context.Background()
	id := rig.islandID
	sw := rig.swampName

	_, err := rig.gw.Get(ctx, &hydrapb.GetRequest{Swamps: []*hydrapb.GetSwamp{{IslandID: id, SwampName: sw, Keys: []string{"k"}}}})
	require.Equal(t, codes.FailedPrecondition, status.Code(err), "Get: %v", err)

	_, err = rig.gw.Count(ctx, &hydrapb.CountRequest{Swamps: []*hydrapb.CountRequest_SwampIdentifier{{IslandID: id, SwampName: sw}}})
	require.Equal(t, codes.FailedPrecondition, status.Code(err), "Count: %v", err)

	_, err = rig.gw.AreKeysExist(ctx, &hydrapb.AreKeysExistRequest{IslandID: id, SwampName: sw, Keys: []string{"k"}})
	require.Equal(t, codes.FailedPrecondition, status.Code(err), "AreKeysExist: %v", err)

	exist, err := rig.gw.IsSwampExist(ctx, &hydrapb.IsSwampExistRequest{IslandID: id, SwampName: sw})
	require.NoError(t, err)
	require.False(t, exist.GetIsExist())

	del, err := rig.gw.Delete(ctx, &hydrapb.DeleteRequest{Swamps: []*hydrapb.DeleteRequest_SwampKeys{{IslandID: id, SwampName: sw, Keys: []string{"k"}}}})
	require.NoError(t, err)
	require.Len(t, del.GetResponses(), 1)
	require.Equal(t, hydrapb.DeleteResponse_SwampDeleteResponse_SwampDoesNotExist, del.GetResponses()[0].GetErrorCode())
}
