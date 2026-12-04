package hydraidego

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/hydraide/hydraide/sdk/go/hydraidego/v3/client"
	hydraidepbgo "github.com/hydraide/hydraide/sdk/go/hydraidego/v3/hydraidepbgo"
	"github.com/hydraide/hydraide/sdk/go/hydraidego/v3/name"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// These tests pin the SDK's gRPC status-code handling against what the
// server gateway can answer. The invariant: a server error never reaches the
// caller as an empty result, false, zero, nil or "not found", except for a
// genuine missing swamp or missing key; and every code the SDK has a name for
// (shutdown = Unavailable, Internal, InvalidArgument, ...) keeps that name
// instead of ErrCodeUnknown.

// ---------- fake transport ----------

// fakeService implements hydraidepbgo.HydraideServiceClient. Only the
// methods a test sets are usable; any other call panics on the nil embedded
// interface, which flags an unexpected RPC.
type fakeService struct {
	hydraidepbgo.HydraideServiceClient

	uint32SliceIsValueExist func() (*hydraidepbgo.Uint32SliceIsValueExistResponse, error)
	uint32SliceSize         func() (*hydraidepbgo.Uint32SliceSizeResponse, error)
	deleteFn                func() (*hydraidepbgo.DeleteResponse, error)
	setFn                   func() (*hydraidepbgo.SetResponse, error)
	getFn                   func() (*hydraidepbgo.GetResponse, error)
	getByIndex              func() (*hydraidepbgo.GetByIndexResponse, error)
	subscribeToEvents       func() (grpc.ServerStreamingClient[hydraidepbgo.SubscribeToEventsResponse], error)
	destroyFn               func() (*hydraidepbgo.DestroyResponse, error)
	compactSwamp            func() (*hydraidepbgo.CompactSwampResponse, error)
	destroyBulk             func() (grpc.BidiStreamingClient[hydraidepbgo.DestroyBulkRequest, hydraidepbgo.DestroyBulkResponse], error)
	lockFn                  func() (*hydraidepbgo.LockResponse, error)
	unlockFn                func() (*hydraidepbgo.UnlockResponse, error)
	isSwampExist            func() (*hydraidepbgo.IsSwampExistResponse, error)
	isKeyExist              func() (*hydraidepbgo.IsKeyExistResponse, error)
	heartbeat               func() (*hydraidepbgo.HeartbeatResponse, error)

	// request-aware variants, used instead of deleteFn / setFn when set
	deleteReq func(*hydraidepbgo.DeleteRequest) (*hydraidepbgo.DeleteResponse, error)
	setReq    func(*hydraidepbgo.SetRequest) (*hydraidepbgo.SetResponse, error)

	setCalls int
}

func (f *fakeService) Uint32SliceIsValueExist(context.Context, *hydraidepbgo.Uint32SliceIsValueExistRequest, ...grpc.CallOption) (*hydraidepbgo.Uint32SliceIsValueExistResponse, error) {
	return f.uint32SliceIsValueExist()
}
func (f *fakeService) Uint32SliceSize(context.Context, *hydraidepbgo.Uint32SliceSizeRequest, ...grpc.CallOption) (*hydraidepbgo.Uint32SliceSizeResponse, error) {
	return f.uint32SliceSize()
}
func (f *fakeService) Delete(_ context.Context, in *hydraidepbgo.DeleteRequest, _ ...grpc.CallOption) (*hydraidepbgo.DeleteResponse, error) {
	if f.deleteReq != nil {
		return f.deleteReq(in)
	}
	return f.deleteFn()
}
func (f *fakeService) Set(_ context.Context, in *hydraidepbgo.SetRequest, _ ...grpc.CallOption) (*hydraidepbgo.SetResponse, error) {
	f.setCalls++
	if f.setReq != nil {
		return f.setReq(in)
	}
	return f.setFn()
}
func (f *fakeService) Get(context.Context, *hydraidepbgo.GetRequest, ...grpc.CallOption) (*hydraidepbgo.GetResponse, error) {
	return f.getFn()
}
func (f *fakeService) GetByIndex(context.Context, *hydraidepbgo.GetByIndexRequest, ...grpc.CallOption) (*hydraidepbgo.GetByIndexResponse, error) {
	return f.getByIndex()
}
func (f *fakeService) SubscribeToEvents(context.Context, *hydraidepbgo.SubscribeToEventsRequest, ...grpc.CallOption) (grpc.ServerStreamingClient[hydraidepbgo.SubscribeToEventsResponse], error) {
	return f.subscribeToEvents()
}
func (f *fakeService) Destroy(context.Context, *hydraidepbgo.DestroyRequest, ...grpc.CallOption) (*hydraidepbgo.DestroyResponse, error) {
	return f.destroyFn()
}
func (f *fakeService) CompactSwamp(context.Context, *hydraidepbgo.CompactSwampRequest, ...grpc.CallOption) (*hydraidepbgo.CompactSwampResponse, error) {
	return f.compactSwamp()
}
func (f *fakeService) DestroyBulk(context.Context, ...grpc.CallOption) (grpc.BidiStreamingClient[hydraidepbgo.DestroyBulkRequest, hydraidepbgo.DestroyBulkResponse], error) {
	return f.destroyBulk()
}
func (f *fakeService) Lock(context.Context, *hydraidepbgo.LockRequest, ...grpc.CallOption) (*hydraidepbgo.LockResponse, error) {
	return f.lockFn()
}
func (f *fakeService) Unlock(context.Context, *hydraidepbgo.UnlockRequest, ...grpc.CallOption) (*hydraidepbgo.UnlockResponse, error) {
	return f.unlockFn()
}
func (f *fakeService) IsSwampExist(context.Context, *hydraidepbgo.IsSwampExistRequest, ...grpc.CallOption) (*hydraidepbgo.IsSwampExistResponse, error) {
	return f.isSwampExist()
}
func (f *fakeService) IsKeyExist(context.Context, *hydraidepbgo.IsKeyExistRequest, ...grpc.CallOption) (*hydraidepbgo.IsKeyExistResponse, error) {
	return f.isKeyExist()
}

func (f *fakeService) Heartbeat(context.Context, *hydraidepbgo.HeartbeatRequest, ...grpc.CallOption) (*hydraidepbgo.HeartbeatResponse, error) {
	return f.heartbeat()
}

// multiClient routes each swamp (by full name) to its own fakeService, like
// a deployment with several servers.
type multiClient struct {
	byName map[string]*fakeService
}

func (c *multiClient) Connect(bool) error { return nil }
func (c *multiClient) CloseConnection()   {}
func (c *multiClient) GetServiceClient(n name.Name) hydraidepbgo.HydraideServiceClient {
	return c.byName[n.Get()]
}
func (c *multiClient) GetServiceClientAndHost(n name.Name) *client.ServiceClient {
	return &client.ServiceClient{GrpcClient: c.byName[n.Get()], Host: n.Get()}
}
func (c *multiClient) GetUniqueServiceClients() []hydraidepbgo.HydraideServiceClient {
	out := make([]hydraidepbgo.HydraideServiceClient, 0, len(c.byName))
	for _, svc := range c.byName {
		out = append(out, svc)
	}
	return out
}
func (c *multiClient) GetAllIslands() uint64 { return 100 }

// fakeClient routes every swamp to one fakeService.
type fakeClient struct {
	svc *fakeService
}

func (c *fakeClient) Connect(bool) error { return nil }
func (c *fakeClient) CloseConnection()   {}
func (c *fakeClient) GetServiceClient(name.Name) hydraidepbgo.HydraideServiceClient {
	return c.svc
}
func (c *fakeClient) GetServiceClientAndHost(name.Name) *client.ServiceClient {
	return &client.ServiceClient{GrpcClient: c.svc, Host: "fake:1"}
}
func (c *fakeClient) GetUniqueServiceClients() []hydraidepbgo.HydraideServiceClient {
	return []hydraidepbgo.HydraideServiceClient{c.svc}
}
func (c *fakeClient) GetAllIslands() uint64 { return 100 }

func newFakeSDK(svc *fakeService) Hydraidego {
	return New(&fakeClient{svc: svc})
}

// fakeBulkStream is a DestroyBulk client stream that accepts every Send and
// answers Recv from a fixed script.
type fakeBulkStream struct {
	grpc.ClientStream
	recv []func() (*hydraidepbgo.DestroyBulkResponse, error)
}

func (s *fakeBulkStream) Send(*hydraidepbgo.DestroyBulkRequest) error { return nil }
func (s *fakeBulkStream) CloseSend() error                            { return nil }
func (s *fakeBulkStream) Recv() (*hydraidepbgo.DestroyBulkResponse, error) {
	if len(s.recv) == 0 {
		return nil, io.EOF
	}
	next := s.recv[0]
	s.recv = s.recv[1:]
	return next()
}

// fakeEventStream is a SubscribeToEvents stream that returns one error.
type fakeEventStream struct {
	grpc.ClientStream
	err error
}

func (s *fakeEventStream) Recv() (*hydraidepbgo.SubscribeToEventsResponse, error) {
	return nil, s.err
}

func testSwamp() name.Name {
	return name.New().Sanctuary("status").Realm("test").Swamp("one")
}

func grpcErr(c codes.Code) error {
	return status.Error(c, "server says "+c.String())
}

type statusProfile struct {
	Name  string `hydraide:"deletable"`
	Count int
}

type statusCatalog struct {
	Key   string `hydraide:"key"`
	Value string `hydraide:"value"`
}

// ---------- Uint32SliceIsValueExist (the known gap) ----------

// A missing key is answered with InvalidArgument; it must read like it does
// for Uint32SliceSize (ErrCodeInvalidArgument), not ErrCodeUnknown.
func TestUint32SliceIsValueExist_MissingKeyIsInvalidArgument(t *testing.T) {
	svc := &fakeService{
		uint32SliceIsValueExist: func() (*hydraidepbgo.Uint32SliceIsValueExistResponse, error) {
			return nil, status.Error(codes.InvalidArgument, "the key does not exist: x")
		},
		uint32SliceSize: func() (*hydraidepbgo.Uint32SliceSizeResponse, error) {
			return nil, status.Error(codes.InvalidArgument, "the key does not exist: x")
		},
	}
	sdk := newFakeSDK(svc)

	exists, err := sdk.Uint32SliceIsValueExist(context.Background(), testSwamp(), "k", 1)
	require.Error(t, err)
	assert.False(t, exists)
	assert.Equal(t, ErrCodeInvalidArgument, GetErrorCode(err))

	_, sizeErr := sdk.Uint32SliceSize(context.Background(), testSwamp(), "k")
	assert.Equal(t, GetErrorCode(sizeErr), GetErrorCode(err), "both calls must map a missing key the same way")
}

// The codes that were already mapped keep their mapping, and the codes that
// fell to ErrCodeUnknown now get their own code.
func TestUint32SliceCalls_StatusMapping(t *testing.T) {
	cases := []struct {
		code codes.Code
		want ErrorCode
	}{
		{codes.Unavailable, ErrCodeConnectionError},
		{codes.DeadlineExceeded, ErrCodeCtxTimeout},
		{codes.FailedPrecondition, ErrCodeFailedPrecondition},
		{codes.InvalidArgument, ErrCodeInvalidArgument},
		{codes.Internal, ErrCodeInternalDatabaseError},
		{codes.Canceled, ErrCodeCtxClosedByClient},
		{codes.Aborted, ErrorShuttingDown},
		{codes.Unknown, ErrCodeUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.code.String(), func(t *testing.T) {
			svc := &fakeService{
				uint32SliceIsValueExist: func() (*hydraidepbgo.Uint32SliceIsValueExistResponse, error) {
					return nil, grpcErr(tc.code)
				},
				uint32SliceSize: func() (*hydraidepbgo.Uint32SliceSizeResponse, error) {
					return nil, grpcErr(tc.code)
				},
			}
			sdk := newFakeSDK(svc)

			exists, err := sdk.Uint32SliceIsValueExist(context.Background(), testSwamp(), "k", 1)
			require.Error(t, err)
			assert.False(t, exists)
			assert.Equal(t, tc.want, GetErrorCode(err), "IsValueExist")

			size, err := sdk.Uint32SliceSize(context.Background(), testSwamp(), "k")
			require.Error(t, err)
			assert.Zero(t, size)
			assert.Equal(t, tc.want, GetErrorCode(err), "Size")
		})
	}
}

// ---------- ProfileSave / ProfileSaveBatch: the delete step ----------

// ProfileSave deletes the empty deletable fields before the Set. An Internal
// error on that delete used to return nil and skip the Set: the save was
// lost and reported as a success.
func TestProfileSave_DeleteStepInternalIsAnError(t *testing.T) {
	svc := &fakeService{
		deleteFn: func() (*hydraidepbgo.DeleteResponse, error) {
			return nil, grpcErr(codes.Internal)
		},
		setFn: func() (*hydraidepbgo.SetResponse, error) {
			return &hydraidepbgo.SetResponse{}, nil
		},
	}
	sdk := newFakeSDK(svc)

	err := sdk.ProfileSave(context.Background(), testSwamp(), &statusProfile{Count: 3})
	require.Error(t, err)
	assert.Equal(t, ErrCodeInternalDatabaseError, GetErrorCode(err))
	assert.Equal(t, 0, svc.setCalls, "the Set must not run after a failed delete")
}

func TestProfileSave_DeleteStepNonStatusErrorIsAnError(t *testing.T) {
	svc := &fakeService{
		deleteFn: func() (*hydraidepbgo.DeleteResponse, error) {
			return nil, errors.New("broken transport")
		},
		setFn: func() (*hydraidepbgo.SetResponse, error) {
			return &hydraidepbgo.SetResponse{}, nil
		},
	}
	sdk := newFakeSDK(svc)

	err := sdk.ProfileSave(context.Background(), testSwamp(), &statusProfile{Count: 3})
	require.Error(t, err)
	assert.Equal(t, ErrCodeUnknown, GetErrorCode(err))
}

// A swamp that does not exist yet has nothing to delete: the save goes on.
func TestProfileSave_DeleteStepMissingSwampStillSaves(t *testing.T) {
	svc := &fakeService{
		deleteFn: func() (*hydraidepbgo.DeleteResponse, error) {
			return nil, grpcErr(codes.FailedPrecondition)
		},
		setFn: func() (*hydraidepbgo.SetResponse, error) {
			return &hydraidepbgo.SetResponse{}, nil
		},
	}
	sdk := newFakeSDK(svc)

	require.NoError(t, sdk.ProfileSave(context.Background(), testSwamp(), &statusProfile{Count: 3}))
	assert.Equal(t, 1, svc.setCalls)
}

// A failed delete step is reported for that swamp through the iterator and
// its Set is skipped (a save after a failed delete keeps stale fields).
// Before F2 it was the top-level error of the whole batch.
func TestProfileSaveBatch_DeleteStepInternalIsAnError(t *testing.T) {
	svc := &fakeService{
		deleteFn: func() (*hydraidepbgo.DeleteResponse, error) {
			return nil, grpcErr(codes.Internal)
		},
		setFn: func() (*hydraidepbgo.SetResponse, error) {
			return &hydraidepbgo.SetResponse{}, nil
		},
	}
	sdk := newFakeSDK(svc)

	got := map[string]error{}
	err := sdk.ProfileSaveBatch(context.Background(), []name.Name{testSwamp()}, []any{&statusProfile{Count: 3}},
		func(n name.Name, err error) error { got[n.Get()] = err; return nil })
	require.NoError(t, err)
	require.Contains(t, got, testSwamp().Get())
	assert.Equal(t, ErrCodeInternalDatabaseError, GetErrorCode(got[testSwamp().Get()]))
	assert.Equal(t, 0, svc.setCalls)
}

// fakeDeleteServer answers Delete like the gateway: swamps are processed in
// order, and the first swamp it cannot open fails the whole RPC after the
// earlier swamps' keys were already deleted. Set records the saved swamps.
type fakeDeleteServer struct {
	bad     map[string]bool
	deleted map[string]int
	saved   map[string]int
}

func newFakeDeleteServer(bad ...string) *fakeDeleteServer {
	f := &fakeDeleteServer{bad: map[string]bool{}, deleted: map[string]int{}, saved: map[string]int{}}
	for _, b := range bad {
		f.bad[b] = true
	}
	return f
}

func (f *fakeDeleteServer) service() *fakeService {
	return &fakeService{
		deleteReq: func(in *hydraidepbgo.DeleteRequest) (*hydraidepbgo.DeleteResponse, error) {
			for _, sw := range in.GetSwamps() {
				if f.bad[sw.GetSwampName()] {
					return nil, grpcErr(codes.Internal)
				}
				f.deleted[sw.GetSwampName()]++
			}
			return &hydraidepbgo.DeleteResponse{}, nil
		},
		setReq: func(in *hydraidepbgo.SetRequest) (*hydraidepbgo.SetResponse, error) {
			for _, sw := range in.GetSwamps() {
				f.saved[sw.GetSwampName()]++
			}
			return &hydraidepbgo.SetResponse{}, nil
		},
	}
}

func batchSwamps(names ...string) []name.Name {
	out := make([]name.Name, 0, len(names))
	for _, n := range names {
		out = append(out, name.New().Sanctuary("status").Realm("batch").Swamp(n))
	}
	return out
}

// F2: one swamp that the server cannot open must not stop the batch. The
// healthy swamps get both their delete and their Set, the bad one is reported
// through the iterator and not saved, and the batch itself succeeds.
func TestProfileSaveBatch_OneBadSwampDoesNotBlockTheOthers(t *testing.T) {
	swamps := batchSwamps("good-1", "bad", "good-2")
	models := []any{&statusProfile{Count: 1}, &statusProfile{Count: 2}, &statusProfile{Count: 3}}
	bad := swamps[1].Get()

	check := func(t *testing.T, srv map[string]*fakeDeleteServer, sdk Hydraidego) {
		t.Helper()
		got := map[string]error{}
		err := sdk.ProfileSaveBatch(context.Background(), swamps, models,
			func(n name.Name, err error) error { got[n.Get()] = err; return nil })
		require.NoError(t, err, "one bad swamp must not fail the whole batch")
		require.Len(t, got, 3, "every swamp is reported exactly once")
		assert.Equal(t, ErrCodeInternalDatabaseError, GetErrorCode(got[bad]))
		deleted, saved := map[string]int{}, map[string]int{}
		for _, s := range srv {
			for k, v := range s.deleted {
				deleted[k] += v
			}
			for k, v := range s.saved {
				saved[k] += v
			}
		}
		for _, sw := range []name.Name{swamps[0], swamps[2]} {
			assert.NoError(t, got[sw.Get()], sw.Get())
			assert.GreaterOrEqual(t, deleted[sw.Get()], 1, "stale fields of %s must be deleted", sw.Get())
			assert.Equal(t, 1, saved[sw.Get()], "%s must be saved once", sw.Get())
		}
		assert.Zero(t, saved[bad], "the bad swamp must not be saved after its failed delete")
	}

	t.Run("one server", func(t *testing.T) {
		srv := newFakeDeleteServer(bad)
		check(t, map[string]*fakeDeleteServer{"one": srv}, newFakeSDK(srv.service()))
	})

	t.Run("one server per swamp", func(t *testing.T) {
		srv := map[string]*fakeDeleteServer{}
		mc := &multiClient{byName: map[string]*fakeService{}}
		for _, sw := range swamps {
			s := newFakeDeleteServer(bad)
			srv[sw.Get()] = s
			mc.byName[sw.Get()] = s.service()
		}
		check(t, srv, New(mc))
	})
}

// A missing swamp on the delete step is still no error, also in a batch.
func TestProfileSaveBatch_DeleteStepMissingSwampStillSaves(t *testing.T) {
	saved := 0
	svc := &fakeService{
		deleteFn: func() (*hydraidepbgo.DeleteResponse, error) {
			return nil, grpcErr(codes.FailedPrecondition)
		},
		setReq: func(in *hydraidepbgo.SetRequest) (*hydraidepbgo.SetResponse, error) {
			saved += len(in.GetSwamps())
			return &hydraidepbgo.SetResponse{}, nil
		},
	}
	sdk := newFakeSDK(svc)
	swamps := batchSwamps("a", "b")
	var errs []error
	require.NoError(t, sdk.ProfileSaveBatch(context.Background(), swamps,
		[]any{&statusProfile{Count: 1}, &statusProfile{Count: 2}},
		func(_ name.Name, err error) error { errs = append(errs, err); return nil }))
	assert.Equal(t, []error{nil, nil}, errs)
	assert.Equal(t, 2, saved)
}

// ---------- Subscribe ----------

// With getExistingData, a failed initial read used to be swallowed for every
// code except Unavailable/DeadlineExceeded/Internal and the subscription went
// on as if the swamp were empty.
func TestSubscribe_ExistingDataErrorIsNotEmpty(t *testing.T) {
	cases := []struct {
		err  error
		want ErrorCode
	}{
		{grpcErr(codes.Canceled), ErrCodeCtxClosedByClient},
		{grpcErr(codes.InvalidArgument), ErrCodeInvalidArgument},
		{grpcErr(codes.Aborted), ErrorShuttingDown},
		{grpcErr(codes.Unknown), ErrCodeUnknown},
		{errors.New("broken transport"), ErrCodeUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.err.Error(), func(t *testing.T) {
			svc := &fakeService{
				getByIndex: func() (*hydraidepbgo.GetByIndexResponse, error) { return nil, tc.err },
				subscribeToEvents: func() (grpc.ServerStreamingClient[hydraidepbgo.SubscribeToEventsResponse], error) {
					return &fakeEventStream{err: io.EOF}, nil
				},
			}
			sdk := newFakeSDK(svc)

			err := sdk.Subscribe(context.Background(), testSwamp(), true, statusCatalog{},
				func(any, EventStatus, error) error { return nil })
			require.Error(t, err)
			assert.Equal(t, tc.want, GetErrorCode(err))
		})
	}
}

// A missing swamp (FailedPrecondition) is genuinely empty: subscribe anyway.
func TestSubscribe_ExistingDataMissingSwampSubscribes(t *testing.T) {
	svc := &fakeService{
		getByIndex: func() (*hydraidepbgo.GetByIndexResponse, error) { return nil, grpcErr(codes.FailedPrecondition) },
		subscribeToEvents: func() (grpc.ServerStreamingClient[hydraidepbgo.SubscribeToEventsResponse], error) {
			return &fakeEventStream{err: io.EOF}, nil
		},
	}
	sdk := newFakeSDK(svc)

	require.NoError(t, sdk.Subscribe(context.Background(), testSwamp(), true, statusCatalog{},
		func(any, EventStatus, error) error { return nil }))
}

// A shutdown that ends the event stream reaches the iterator as a retryable
// connection error, not ErrCodeUnknown.
func TestSubscribe_StreamUnavailableIsConnectionError(t *testing.T) {
	svc := &fakeService{
		subscribeToEvents: func() (grpc.ServerStreamingClient[hydraidepbgo.SubscribeToEventsResponse], error) {
			return &fakeEventStream{err: grpcErr(codes.Unavailable)}, nil
		},
	}
	sdk := newFakeSDK(svc)

	got := make(chan error, 1)
	require.NoError(t, sdk.Subscribe(context.Background(), testSwamp(), false, statusCatalog{},
		func(_ any, _ EventStatus, err error) error {
			got <- err
			return nil
		}))

	select {
	case err := <-got:
		require.Error(t, err)
		assert.Equal(t, ErrCodeConnectionError, GetErrorCode(err))
	case <-time.After(5 * time.Second):
		t.Fatal("iterator was not called with the stream error")
	}
}

// ---------- Destroy / CompactSwamp / DestroyBulk ----------

func TestDestroyAndCompact_StatusMapping(t *testing.T) {
	cases := []struct {
		code        codes.Code
		wantDestroy ErrorCode
		wantCompact ErrorCode
	}{
		{codes.Unavailable, ErrCodeConnectionError, ErrCodeConnectionError},
		{codes.DeadlineExceeded, ErrCodeCtxTimeout, ErrCodeCtxTimeout},
		{codes.Canceled, ErrCodeCtxClosedByClient, ErrCodeCtxClosedByClient},
		{codes.InvalidArgument, ErrCodeInvalidArgument, ErrCodeInvalidArgument},
		{codes.FailedPrecondition, ErrCodeSwampNotFound, ErrCodeSwampNotFound},
		// unchanged: everything else stays an internal database error
		{codes.Internal, ErrCodeInternalDatabaseError, ErrCodeInternalDatabaseError},
		{codes.Unknown, ErrCodeInternalDatabaseError, ErrCodeInternalDatabaseError},
	}
	for _, tc := range cases {
		t.Run(tc.code.String(), func(t *testing.T) {
			svc := &fakeService{
				destroyFn:    func() (*hydraidepbgo.DestroyResponse, error) { return nil, grpcErr(tc.code) },
				compactSwamp: func() (*hydraidepbgo.CompactSwampResponse, error) { return nil, grpcErr(tc.code) },
			}
			sdk := newFakeSDK(svc)

			err := sdk.Destroy(context.Background(), testSwamp())
			require.Error(t, err)
			assert.Equal(t, tc.wantDestroy, GetErrorCode(err), "Destroy")

			err = sdk.CompactSwamp(context.Background(), testSwamp())
			require.Error(t, err)
			assert.Equal(t, tc.wantCompact, GetErrorCode(err), "CompactSwamp")
		})
	}
}

// A DestroyBulk stream that the server ends with an error (a shutdown
// refusal) used to break out of the loop and return nil: success.
func TestDestroyBulk_StreamErrorIsNotSuccess(t *testing.T) {
	svc := &fakeService{
		destroyBulk: func() (grpc.BidiStreamingClient[hydraidepbgo.DestroyBulkRequest, hydraidepbgo.DestroyBulkResponse], error) {
			return &fakeBulkStream{recv: []func() (*hydraidepbgo.DestroyBulkResponse, error){
				func() (*hydraidepbgo.DestroyBulkResponse, error) { return nil, grpcErr(codes.Unavailable) },
			}}, nil
		},
	}
	sdk := newFakeSDK(svc)

	err := sdk.DestroyBulk(context.Background(), []name.Name{testSwamp()}, nil)
	require.Error(t, err)
	assert.Equal(t, ErrCodeConnectionError, GetErrorCode(err))
}

func TestDestroyBulk_StreamEndWithoutReportIsNotSuccess(t *testing.T) {
	svc := &fakeService{
		destroyBulk: func() (grpc.BidiStreamingClient[hydraidepbgo.DestroyBulkRequest, hydraidepbgo.DestroyBulkResponse], error) {
			return &fakeBulkStream{recv: []func() (*hydraidepbgo.DestroyBulkResponse, error){
				func() (*hydraidepbgo.DestroyBulkResponse, error) {
					return &hydraidepbgo.DestroyBulkResponse{Destroyed: 0, TotalReceived: 1}, nil
				},
			}}, nil
		},
	}
	sdk := newFakeSDK(svc)

	err := sdk.DestroyBulk(context.Background(), []name.Name{testSwamp()}, nil)
	require.Error(t, err)
	assert.Equal(t, ErrCodeInternalDatabaseError, GetErrorCode(err))
}

func TestDestroyBulk_DoneReportIsSuccess(t *testing.T) {
	svc := &fakeService{
		destroyBulk: func() (grpc.BidiStreamingClient[hydraidepbgo.DestroyBulkRequest, hydraidepbgo.DestroyBulkResponse], error) {
			return &fakeBulkStream{recv: []func() (*hydraidepbgo.DestroyBulkResponse, error){
				func() (*hydraidepbgo.DestroyBulkResponse, error) {
					return &hydraidepbgo.DestroyBulkResponse{Destroyed: 1, TotalReceived: 1, Done: true}, nil
				},
			}}, nil
		},
	}
	sdk := newFakeSDK(svc)

	require.NoError(t, sdk.DestroyBulk(context.Background(), []name.Name{testSwamp()}, nil))
}

// ---------- codes that used to fall to ErrCodeUnknown ----------

// The server answers bad input with InvalidArgument on Get, Set, Lock and
// Unlock, and a failed swamp load with Internal on IsSwampExist; these used
// to reach callers as ErrCodeUnknown.
func TestPreviouslyUnknownCodesAreMapped(t *testing.T) {
	svc := &fakeService{
		getFn:        func() (*hydraidepbgo.GetResponse, error) { return nil, grpcErr(codes.InvalidArgument) },
		setFn:        func() (*hydraidepbgo.SetResponse, error) { return nil, grpcErr(codes.InvalidArgument) },
		lockFn:       func() (*hydraidepbgo.LockResponse, error) { return nil, grpcErr(codes.InvalidArgument) },
		unlockFn:     func() (*hydraidepbgo.UnlockResponse, error) { return nil, grpcErr(codes.InvalidArgument) },
		isSwampExist: func() (*hydraidepbgo.IsSwampExistResponse, error) { return nil, grpcErr(codes.Internal) },
		isKeyExist:   func() (*hydraidepbgo.IsKeyExistResponse, error) { return nil, grpcErr(codes.Internal) },
	}
	sdk := newFakeSDK(svc)
	ctx := context.Background()

	err := sdk.CatalogRead(ctx, testSwamp(), "k", &statusCatalog{})
	assert.Equal(t, ErrCodeInvalidArgument, GetErrorCode(err), "CatalogRead")

	_, err = sdk.CatalogSave(ctx, testSwamp(), &statusCatalog{Key: "k", Value: "v"})
	assert.Equal(t, ErrCodeInvalidArgument, GetErrorCode(err), "CatalogSave")

	_, err = sdk.Lock(ctx, "k", time.Second)
	assert.Equal(t, ErrCodeInvalidArgument, GetErrorCode(err), "Lock")

	err = sdk.Unlock(ctx, "k", "id")
	assert.Equal(t, ErrCodeInvalidArgument, GetErrorCode(err), "Unlock")

	exists, err := sdk.IsSwampExist(ctx, testSwamp())
	assert.False(t, exists)
	assert.Equal(t, ErrCodeInternalDatabaseError, GetErrorCode(err), "IsSwampExist")

	exists, err = sdk.IsKeyExists(ctx, testSwamp(), "k")
	assert.False(t, exists)
	assert.Equal(t, ErrCodeInternalDatabaseError, GetErrorCode(err), "IsKeyExists")
}

// ---------- mappings that must not change ----------

func TestExistingMappingsUnchanged(t *testing.T) {
	ctx := context.Background()

	// IsSwampExist: FailedPrecondition is "does not exist", not an error
	svc := &fakeService{isSwampExist: func() (*hydraidepbgo.IsSwampExistResponse, error) {
		return nil, grpcErr(codes.FailedPrecondition)
	}}
	exists, err := newFakeSDK(svc).IsSwampExist(ctx, testSwamp())
	require.NoError(t, err)
	assert.False(t, exists)

	// IsKeyExists: FailedPrecondition is a missing swamp, InvalidArgument stays ErrCodeNotFound
	svc = &fakeService{isKeyExist: func() (*hydraidepbgo.IsKeyExistResponse, error) {
		return nil, grpcErr(codes.FailedPrecondition)
	}}
	_, err = newFakeSDK(svc).IsKeyExists(ctx, testSwamp(), "k")
	assert.Equal(t, ErrCodeSwampNotFound, GetErrorCode(err))
	svc = &fakeService{isKeyExist: func() (*hydraidepbgo.IsKeyExistResponse, error) {
		return nil, grpcErr(codes.InvalidArgument)
	}}
	_, err = newFakeSDK(svc).IsKeyExists(ctx, testSwamp(), "k")
	assert.Equal(t, ErrCodeNotFound, GetErrorCode(err))

	// errorHandler-based reads: FailedPrecondition is a missing swamp,
	// Unavailable (shutdown) a connection error, Internal an internal error
	for code, want := range map[codes.Code]ErrorCode{
		codes.FailedPrecondition: ErrCodeSwampNotFound,
		codes.Unavailable:        ErrCodeConnectionError,
		codes.Internal:           ErrCodeInternalDatabaseError,
		codes.DeadlineExceeded:   ErrCodeCtxTimeout,
		codes.Canceled:           ErrCodeCtxClosedByClient,
		codes.Aborted:            ErrorShuttingDown,
	} {
		svc = &fakeService{getFn: func() (*hydraidepbgo.GetResponse, error) { return nil, grpcErr(code) }}
		err = newFakeSDK(svc).CatalogRead(ctx, testSwamp(), "k", &statusCatalog{})
		assert.Equal(t, want, GetErrorCode(err), "CatalogRead %s", code)
	}
}

// ---------- DestroyBulk across servers ----------

func bulkDone(destroyed, failed, received int64) func() (grpc.BidiStreamingClient[hydraidepbgo.DestroyBulkRequest, hydraidepbgo.DestroyBulkResponse], error) {
	return func() (grpc.BidiStreamingClient[hydraidepbgo.DestroyBulkRequest, hydraidepbgo.DestroyBulkResponse], error) {
		return &fakeBulkStream{recv: []func() (*hydraidepbgo.DestroyBulkResponse, error){
			func() (*hydraidepbgo.DestroyBulkResponse, error) {
				return &hydraidepbgo.DestroyBulkResponse{Destroyed: destroyed, Failed: failed, TotalReceived: received, Done: true}, nil
			},
		}}, nil
	}
}

// A failure on any one server must surface, whatever order the servers are
// read in: the totals used to be overwritten by each server's report, so a
// clean server read last hid another server's failures.
func TestDestroyBulk_FailureOnOneServerSurfaces(t *testing.T) {
	one := name.New().Sanctuary("status").Realm("test").Swamp("one")
	two := name.New().Sanctuary("status").Realm("test").Swamp("two")
	three := name.New().Sanctuary("status").Realm("test").Swamp("three")

	for run := 0; run < 20; run++ { // map order varies between runs
		mc := &multiClient{byName: map[string]*fakeService{
			one.Get():   {destroyBulk: bulkDone(0, 1, 1)},
			two.Get():   {destroyBulk: bulkDone(1, 0, 1)},
			three.Get(): {destroyBulk: bulkDone(1, 0, 1)},
		}}
		sdk := New(mc)

		err := sdk.DestroyBulk(context.Background(), []name.Name{one, two, three}, nil)
		require.Error(t, err, "run %d", run)
		assert.Equal(t, ErrCodeInternalDatabaseError, GetErrorCode(err))
		assert.Contains(t, GetErrorMessage(err), "1 failures out of 3 targets")
	}
}

func TestDestroyBulk_AllServersCleanIsSuccess(t *testing.T) {
	one := name.New().Sanctuary("status").Realm("test").Swamp("one")
	two := name.New().Sanctuary("status").Realm("test").Swamp("two")
	mc := &multiClient{byName: map[string]*fakeService{
		one.Get(): {destroyBulk: bulkDone(1, 0, 1)},
		two.Get(): {destroyBulk: bulkDone(1, 0, 1)},
	}}
	require.NoError(t, New(mc).DestroyBulk(context.Background(), []name.Name{one, two}, nil))
}

// ---------- Heartbeat ----------

// A server that is down (Unavailable) makes Heartbeat return a connection
// error the caller can classify; the aggregated message stays.
func TestHeartbeat_UnavailableIsConnectionError(t *testing.T) {
	svc := &fakeService{heartbeat: func() (*hydraidepbgo.HeartbeatResponse, error) {
		return nil, grpcErr(codes.Unavailable)
	}}
	err := newFakeSDK(svc).Heartbeat(context.Background())
	require.Error(t, err)
	assert.True(t, IsConnectionError(err))
	assert.Contains(t, GetErrorMessage(err), "one or many servers are not reachable")
	assert.Contains(t, GetErrorMessage(err), "server says Unavailable")
}

func TestHeartbeat_AllReachableIsNil(t *testing.T) {
	svc := &fakeService{heartbeat: func() (*hydraidepbgo.HeartbeatResponse, error) {
		return &hydraidepbgo.HeartbeatResponse{Pong: "pong"}, nil
	}}
	require.NoError(t, newFakeSDK(svc).Heartbeat(context.Background()))
}
