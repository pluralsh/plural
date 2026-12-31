package server

import (
	"context"
	"strconv"
	"sync"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	devboxv1 "github.com/pluralsh/plural/go/kubernetes-agent/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/kubernetes-agent/pkg/module/devbox"
	"github.com/pluralsh/plural/go/kubernetes-agent/pkg/module/modserver"
	"github.com/pluralsh/plural/go/kubernetes-agent/pkg/module/reverse_tunnel/tunnel"
	"github.com/pluralsh/plural/go/kubernetes-agent/pkg/tool/logz"
)

// controlServer serves devbox.v1.Control for console on the API server and forwards each call, as raw frames,
// to the matching devbox.v1.Gateway method of the cluster named by the devbox-cluster-id metadata.
type controlServer struct {
	// gatewayConn routes calls to a gateway tunnel by modserver.RoutingAgentIdMetadataKey, on this or another
	// KAS replica.
	gatewayConn grpc.ClientConnInterface
	// tunnelQuerier, when set, lets a call for a cluster without any registered tunnel fail immediately rather
	// than after the routing timeout.
	tunnelQuerier tunnel.Querier
	// online caches clusters found with a registered tunnel, so the lookup is one Redis scan per cluster every
	// onlineTTL rather than one per call. Only positive answers are cached: a cluster just come online isn't
	// reported offline for the TTL, while one gone offline in it falls through to the router's own lookup and timeout.
	online onlineCache
}

// onlineTTL is how long a cluster found with a registered tunnel isn't looked up again.
const onlineTTL = 5 * time.Second

type onlineCache struct {
	mu    sync.Mutex
	until map[int64]time.Time
	now   func() time.Time
}

func (c *onlineCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *onlineCache) fresh(agentId int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	until, ok := c.until[agentId]
	if ok && !c.clock().Before(until) {
		delete(c.until, agentId)
		return false
	}
	return ok
}

func (c *onlineCache) mark(agentId int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	if c.until == nil {
		c.until = map[int64]time.Time{}
	}
	// drop expired entries as new ones arrive, so clusters that went away don't accumulate
	for id, until := range c.until {
		if !now.Before(until) {
			delete(c.until, id)
		}
	}
	c.until[agentId] = now.Add(onlineTTL)
}

// offline reports whether the cluster has no registered gateway tunnel on any KAS replica. Lookup errors aren't
// offline: the router has its own lookup and timeout.
func (s *controlServer) offline(ctx context.Context, agentId int64, log *zap.Logger) bool {
	if s.tunnelQuerier == nil || s.online.fresh(agentId) {
		return false
	}
	urls, err := s.tunnelQuerier.KasUrlsByAgentId(ctx, agentId)
	switch {
	case err != nil:
		log.Debug("Devbox tunnel lookup failed", logz.Error(err))
		return false
	case len(urls) == 0:
		return true
	}
	s.online.mark(agentId)
	return false
}

func (s *controlServer) handle(_ any, stream grpc.ServerStream) error {
	ctx := stream.Context()
	rpcApi := modserver.RpcApiFromContext(ctx)
	fullMethod, _ := grpc.Method(ctx)
	log := rpcApi.Log().With(logz.GrpcMethod(fullMethod))

	gatewayMethod, ok := devboxv1.GatewayMethodForControl(fullMethod)
	if !ok {
		return status.Errorf(codes.Unimplemented, "%s is not forwarded to devbox gateways", fullMethod)
	}
	md, _ := metadata.FromIncomingContext(ctx)
	clusterId, err := singleValue(md, devboxv1.ClusterIDMetadataKey)
	if err != nil {
		return err
	}
	agentId, err := devbox.AgentIdForCluster(clusterId)
	if err != nil {
		return err
	}
	log = log.With(zap.String("cluster_id", clusterId), logz.AgentId(agentId))

	if s.offline(ctx, agentId, log) {
		log.Debug("No devbox gateway tunnel registered for cluster")
		return devbox.ClusterOfflineError()
	}

	outMD := outgoingMetadata(ctx)
	outMD.Set(modserver.RoutingAgentIdMetadataKey, strconv.FormatInt(agentId, 10))
	return forwardStream(metadata.NewOutgoingContext(ctx, outMD), stream, s.gatewayConn, gatewayMethod)
}

func singleValue(md metadata.MD, key string) (string, error) {
	vals := md.Get(key)
	switch len(vals) {
	case 0:
		return "", status.Errorf(codes.InvalidArgument, "missing %s metadata", key)
	case 1:
		return vals[0], nil
	default:
		return "", status.Errorf(codes.InvalidArgument, "expecting a single %s, got %d", key, len(vals))
	}
}
