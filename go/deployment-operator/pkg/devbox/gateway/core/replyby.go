package core

import (
	"context"
	"strconv"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
)

type replyByKey struct{}

// replyBy is when console stops waiting for the call in ctx, from the timeout KAS sends with it down the tunnel, if
// it sent one.
func replyBy(ctx context.Context) (time.Time, bool) {
	t, ok := ctx.Value(replyByKey{}).(time.Time)
	return t, ok
}

// withReplyBy records in ctx when console stops waiting, from the devboxv1.TimeoutMetadataKey the tunnel client
// sets from TunnelRequestInfo.timeout. It is deliberately not a context deadline: the call keeps running after
// console gave up, as it did before KAS sent the timeout, so an operation such as a suspend or a cancel is never
// cut off halfway. Only answerBy reads it, to answer in time that an operation carries on. A missing or malformed
// value (an older KAS, a call without a deadline) changes nothing.
func withReplyBy(ctx context.Context, now time.Time) context.Context {
	md, _ := metadata.FromIncomingContext(ctx)
	vals := md.Get(devboxv1.TimeoutMetadataKey)
	if len(vals) != 1 {
		return ctx
	}
	ms, err := strconv.ParseInt(vals[0], 10, 64)
	if err != nil || ms <= 0 {
		return ctx
	}
	// Capped well below where the Duration would overflow: no call waits a day.
	ms = min(ms, maxReplyBy.Milliseconds())
	return context.WithValue(ctx, replyByKey{}, now.Add(time.Duration(ms)*time.Millisecond))
}

const maxReplyBy = 24 * time.Hour

func replyByUnary(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	return handler(withReplyBy(ctx, time.Now()), req)
}

func replyByStream(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	return handler(srv, &replyByServerStream{ServerStream: ss, ctx: withReplyBy(ss.Context(), time.Now())})
}

type replyByServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *replyByServerStream) Context() context.Context { return s.ctx }
