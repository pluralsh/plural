package core

import (
	"context"
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/gateway/utf8safe"
)

// statusError returns a gRPC status carrying an ErrorDetail, the form console maps to user-facing reasons.
func statusError(code codes.Code, reason devboxv1.ErrorReason, format string, args ...any) error {
	// Fixed here too, or WithDetails can't marshal the detail and drops it, and with it the reason console reads.
	msg := utf8safe.String(fmt.Sprintf(format, args...))
	st := status.New(code, msg)
	if withDetail, err := st.WithDetails(&devboxv1.ErrorDetail{Reason: reason, Message: msg}); err == nil {
		return withDetail.Err()
	}
	return st.Err()
}

func errNotFound(id string) error {
	return statusError(codes.NotFound, devboxv1.ErrorReason_ERROR_REASON_INSTANCE_NOT_FOUND, "instance %s is not known to this gateway", id)
}

func errSuspended(id string) error {
	return statusError(codes.FailedPrecondition, devboxv1.ErrorReason_ERROR_REASON_INSTANCE_SUSPENDED, "instance %s is suspended", id)
}

// errStarting tells a caller that gave up waiting that the wake carries on; console retries rather than reporting
// the cluster offline.
func errStarting(id string) error {
	return statusError(codes.Unavailable, devboxv1.ErrorReason_ERROR_REASON_INSTANCE_STARTING, "instance %s is still starting", id)
}

func errRecord(err error) error {
	return status.Errorf(codes.Unavailable, "persisting the instance record: %v", err)
}

// ServerOptions are the options of the server console's calls reach the gateway through. Console reads an
// Unavailable without an ErrorDetail as KAS failing to reach the cluster, so every Unavailable the gateway answers
// (a daemon behind an actor that won't resume, say) carries one with its message.
// The utf8safe interceptors run outermost, so they also fix the messages explainUnavailable builds: a string with
// invalid UTF-8 in any response or error would fail to marshal and fail the call.
func ServerOptions() []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(utf8safe.UnaryServerInterceptor, replyByUnary, func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			resp, err := handler(ctx, req)
			return resp, explainUnavailable(err)
		}),
		grpc.ChainStreamInterceptor(utf8safe.StreamServerInterceptor, replyByStream, func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			return explainUnavailable(handler(srv, ss))
		}),
	}
}

func explainUnavailable(err error) error {
	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.Unavailable {
		return err
	}
	for _, d := range st.Details() {
		if _, ok := d.(*devboxv1.ErrorDetail); ok {
			return err
		}
	}
	return statusError(codes.Unavailable, devboxv1.ErrorReason_ERROR_REASON_UNSPECIFIED, "%s", st.Message())
}

// detailOf extracts an ErrorDetail for status reports.
func detailOf(err error, reason devboxv1.ErrorReason) *devboxv1.ErrorDetail {
	if err == nil {
		return nil
	}
	for _, d := range status.Convert(err).Details() {
		if ed, ok := d.(*devboxv1.ErrorDetail); ok {
			return ed
		}
	}
	return &devboxv1.ErrorDetail{Reason: reason, Message: err.Error()}
}
