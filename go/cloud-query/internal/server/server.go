package server

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"slices"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/encoding/gzip"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/reflection"
	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/cloud-query/internal/log"
	"github.com/pluralsh/plural/go/cloud-query/internal/service"
)

// Server represents a gRPC server instance
type Server struct {
	config   *Config
	server   *grpc.Server
	services []service.Service
	stopped  chan struct{} // Channel to signal when server is stopped
}

// Start initializes and starts the gRPC server
func (in *Server) Start(ctx context.Context) error {
	lis, err := net.Listen("tcp", in.config.Address)
	if err != nil {
		return fmt.Errorf("failed to listen on %s: %w", in.config.Address, err)
	}

	klog.InfoS("gRPC server starting", "address", in.config.Address)
	go func() {
		if err := in.server.Serve(lis); err != nil {
			klog.ErrorS(err, "failed to serve")
		}
	}()

	// Wait for the context to be canceled or for a shutdown signal
	<-ctx.Done()

	// Gracefully stop the server
	in.Stop()
	return nil
}

// Stop gracefully shuts down the server
func (in *Server) Stop() {
	klog.Info("stopping gRPC server")
	go func() {
		in.server.GracefulStop()
		close(in.stopped)
	}()

	// Wait for a graceful stop with a timeout
	timeout := time.After(10 * time.Second)
	select {
	case <-in.stopped:
		klog.Info("gRPC server stopped gracefully")
	case <-timeout:
		klog.Info("timeout waiting for server to stop, forcing shutdown")
		in.server.Stop()
	}
}

func (in *Server) register() {
	for _, route := range in.services {
		route.Install(in.server)
	}

	klog.V(log.LogLevelVerbose).InfoS("gRPC services registered", "count", len(in.services))
}

// compressResponses gzips unary responses for clients that advertise gzip in grpc-accept-encoding.
// grpc-go otherwise only compresses responses to compressed requests.
func compressResponses(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	if supported, err := grpc.ClientSupportedCompressors(ctx); err == nil && slices.Contains(supported, gzip.Name) {
		if err := grpc.SetSendCompressor(ctx, gzip.Name); err != nil {
			klog.V(log.LogLevelExtended).InfoS("failed to enable response compression", "error", err)
		}
	}

	return handler(ctx, req)
}

func (in *Server) init() (*Server, error) {
	opts := []grpc.ServerOption{
		grpc.KeepaliveParams(keepalive.ServerParameters{
			MaxConnectionAge:      in.config.MaxConnectionAge,
			MaxConnectionAgeGrace: in.config.MaxConnectionAgeGrace,
			Time:                  in.config.KeepAlive,
			Timeout:               in.config.KeepAliveTimeout,
		}),
		// the console pings every 15s (even when idle) to detect dead connections, the grpc-go default
		// (5m, streams only) would GOAWAY it with too_many_pings
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             10 * time.Second,
			PermitWithoutStream: true,
		}),
		grpc.ChainUnaryInterceptor(compressResponses),
	}

	// Add TLS credentials if certificates are provided
	if in.config.TLSCertPath != "" && in.config.TLSKeyPath != "" {
		cert, err := tls.LoadX509KeyPair(in.config.TLSCertPath, in.config.TLSKeyPath)
		if err != nil {
			return nil, err
		}
		opts = append(opts, grpc.Creds(credentials.NewServerTLSFromCert(&cert)))
	}

	// Create the gRPC server
	in.server = grpc.NewServer(opts...)
	in.register()

	// Enable reflection service for debugging and tools like grpcurl
	if in.config.EnableReflection {
		klog.V(log.LogLevelExtended).InfoS("enabling gRPC reflection service")
		reflection.Register(in.server)
	}

	return in, nil
}

// New creates and returns a new Server with the provided configuration
func New(config *Config, services ...service.Service) (*Server, error) {
	if config == nil {
		config = DefaultConfig()
	}

	if err := config.Sanitize(); err != nil {
		return nil, fmt.Errorf("invalid server configuration: %w", err)
	}

	return (&Server{
		config:   config,
		services: services,
		stopped:  make(chan struct{}),
	}).init()
}
