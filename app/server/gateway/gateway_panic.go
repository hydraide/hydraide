package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// RecoverUnaryInterceptor and RecoverStreamInterceptor turn a panic in any
// gRPC handler into an error for the client. The handlers used to defer
// handlePanic(), which recovered and only logged, so the handler returned its
// zero values and the client got OK with an empty response for a request that
// stopped midway (a write may be half applied while the client believes it
// succeeded).
//
// The server cannot know whether the panicking request applied anything, so
// the answer is codes.OutOfRange: the Go SDK client does not retry it
// (client.go RetryableStatusCodes holds UNAVAILABLE, DEADLINE_EXCEEDED,
// RESOURCE_EXHAUSTED, INTERNAL and UNKNOWN, and grpc-go would replay the whole
// request), and the SDK maps it to neither a shutdown nor a not-found error.
// It is the code appliedThenFailedStatus uses for "partly applied, do not
// repeat".
//
// Register them as the innermost interceptors (after the logging/telemetry
// one), so that one sees the error the client gets. Deferred functions of the
// handler (UnlockSystem, CeaseVigil, vigil releases) still run while the
// panic unwinds to the interceptor.

// RecoverUnaryInterceptor recovers a panic of a unary handler; see above.
func RecoverUnaryInterceptor(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp interface{}, err error) {
	defer func() {
		if r := recover(); r != nil {
			resp = nil
			err = panicStatus(info.FullMethod, r, debug.Stack())
		}
	}()
	return handler(ctx, req)
}

// RecoverStreamInterceptor recovers a panic of a streaming handler; see
// above. Messages the handler sent before the panic stay delivered; the
// stream ends with the error instead of OK.
func RecoverStreamInterceptor(srv interface{}, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = panicStatus(info.FullMethod, r, debug.Stack())
		}
	}()
	return handler(srv, ss)
}

// panicStatus logs the recovered panic with its stack and returns the status
// the client gets.
func panicStatus(method string, r interface{}, stack []byte) error {
	slog.Error("grpc gateway panic", "method", method, "error", r, "stack", string(stack))
	return status.Error(codes.OutOfRange, fmt.Sprintf(
		"internal panic in %s: %v; the request may be partly applied, do not repeat it blindly", method, r))
}

// handlePanic recovers and logs a panic of a subscription event or info
// callback. Those run outside the subscriber's handler, on the goroutine of
// the swamp change (often another client's write handler), so a panic there
// must not reach that write's client nor crash the server. Handlers must
// not use it: a panic there has to reach the client as an error through the
// recover interceptors above.
func handlePanic() {
	if r := recover(); r != nil {
		// get the stack trace
		stackTrace := debug.Stack()
		// log the panic with the error and stack trace
		slog.Error("grpc gateway panic", "error", r, "stack", string(stackTrace))
	}
}
