package gateway

import (
	"context"
	"io"
	"sync/atomic"
	"testing"

	"github.com/hydraide/hydraide/app/core/hydra"
	"github.com/hydraide/hydraide/app/core/hydra/swamp"
	"github.com/hydraide/hydraide/app/name"
	hydrapb "github.com/hydraide/hydraide/sdk/go/hydraidego/v3/hydraidepbgo"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// recoverServerOptions installs the recover interceptors the way server.go
// does.
func recoverServerOptions() []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(RecoverUnaryInterceptor),
		grpc.ChainStreamInterceptor(RecoverStreamInterceptor),
	}
}

// requirePanicStatus checks the answer to a request whose handler panicked:
// codes.OutOfRange (not retried by the SDK client, not a shutdown or
// not-found error) with the method and the "do not repeat" warning.
func requirePanicStatus(t *testing.T, err error, method string) {
	t.Helper()
	require.Error(t, err, "a panicking handler must not answer OK")
	require.Equal(t, codes.OutOfRange, status.Code(err), "%v", err)
	msg := status.Convert(err).Message()
	require.Contains(t, msg, "internal panic in /hydraidepbgo.HydraideService/"+method)
	require.Contains(t, msg, "the request may be partly applied, do not repeat it blindly")
}

// TestGateway_HandlerPanic_UnaryReachesClientAsError (6.34): handlePanic()
// in every handler recovered and only logged, so a Set that panicked midway
// answered OK with an empty response. Through a real gRPC client with the
// SDK's retry policy the panic now arrives as codes.OutOfRange, the request
// is not replayed, and the system lock the handler held is released.
func TestGateway_HandlerPanic_UnaryReachesClientAsError(t *testing.T) {
	rig := newUint32DeleteRig(t, "handler-panic-unary", 0)
	keepSwampAlive(t, rig)

	var calls atomic.Int32
	orig := summonForWrite
	summonForWrite = func(ctx context.Context, h hydra.Hydra, islandID uint64, n name.Name) (swamp.Swamp, func(), error) {
		calls.Add(1)
		panic("injected panic in Set")
	}
	t.Cleanup(func() { summonForWrite = orig })

	client := dialGatewayWithSDKRetry(t, rig, recoverServerOptions()...)
	v := "v"
	set := func() error {
		_, err := client.Set(context.Background(), &hydrapb.SetRequest{Swamps: []*hydrapb.SwampRequest{{
			IslandID: rig.islandID, SwampName: rig.swampName, CreateIfNotExist: true, Overwrite: true,
			KeyValues: []*hydrapb.KeyValuePair{{Key: "a", StringVal: &v}},
		}}})
		return err
	}

	requirePanicStatus(t, set(), "Set")
	require.Equal(t, int32(1), calls.Load(), "the client must not replay a request that panicked")

	// the panic unwound through the handler's deferred UnlockSystem
	summonForWrite = orig
	require.NoError(t, set())
}

// TestGateway_HandlerPanic_StreamReachesClientAsError (6.34): a streaming
// handler that panicked ended the stream with OK (io.EOF on the client) after
// handlePanic() recovered. DestroyBulk on a gateway without a Zeus panics on
// its first line; the client now gets codes.OutOfRange.
func TestGateway_HandlerPanic_StreamReachesClientAsError(t *testing.T) {
	client := dialGatewayWithSDKRetry(t, &streamVigilRig{gw: Gateway{}}, recoverServerOptions()...)

	stream, err := client.DestroyBulk(context.Background())
	require.NoError(t, err)
	require.NoError(t, stream.CloseSend())
	_, err = stream.Recv()
	requirePanicStatus(t, err, "DestroyBulk")
}

// TestGateway_DestroyBulk_WorkerPanicIsAFailedTarget (6.35): DestroyBulk runs
// its targets on worker goroutines started with a bare go statement. A panic
// there is not on the handler's stack, so neither handlePanic nor the recover
// interceptor saw it and it stopped the whole server. It is now recovered on
// the worker, counted as a failed target, and the server keeps serving.
func TestGateway_DestroyBulk_WorkerPanicIsAFailedTarget(t *testing.T) {
	rig := newUint32DeleteRig(t, "destroy-bulk-worker-panic", 0)
	keepSwampAlive(t, rig)

	destroyBulkTargetHook = func(*hydrapb.DestroyBulkTarget) { panic("injected panic in a DestroyBulk worker") }
	t.Cleanup(func() { destroyBulkTargetHook = nil })

	client := dialGatewayWithSDKRetry(t, rig, recoverServerOptions()...)
	stream, err := client.DestroyBulk(context.Background())
	require.NoError(t, err)
	require.NoError(t, stream.Send(&hydrapb.DestroyBulkRequest{Targets: []*hydrapb.DestroyBulkTarget{{
		IslandID: rig.islandID, SwampName: rig.swampName,
	}}}))
	require.NoError(t, stream.CloseSend())

	var last *hydrapb.DestroyBulkResponse
	for {
		resp, err := stream.Recv()
		if err != nil {
			require.ErrorIs(t, err, io.EOF)
			break
		}
		last = resp
	}
	require.NotNil(t, last)
	require.True(t, last.GetDone())
	require.Equal(t, int64(1), last.GetFailed())
	require.Equal(t, int64(0), last.GetDestroyed())
	require.Contains(t, last.GetLastError(), "internal panic")

	// the server is still up: a following DestroyBulk without the hook works
	destroyBulkTargetHook = nil
	stream, err = client.DestroyBulk(context.Background())
	require.NoError(t, err)
	require.NoError(t, stream.Send(&hydrapb.DestroyBulkRequest{Targets: []*hydrapb.DestroyBulkTarget{{
		IslandID: rig.islandID, SwampName: rig.swampName,
	}}}))
	require.NoError(t, stream.CloseSend())
	for {
		resp, err := stream.Recv()
		if err != nil {
			require.ErrorIs(t, err, io.EOF)
			break
		}
		last = resp
	}
	require.Equal(t, int64(1), last.GetDestroyed())
}
