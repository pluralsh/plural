package scm

import (
	"errors"
	"fmt"
	"net"

	"google.golang.org/grpc"
	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/deployment-operator/cmd/mcpserver/agent/args"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/log"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/scm"
)

type Server struct {
	*grpc.Server

	clientProvider func() scm.Client
}

func (in *Server) Start() (<-chan error, error) {
	in.Server = grpc.NewServer()
	scm.RegisterGRPCServer(in.Server, in.clientProvider)

	listener, err := net.Listen("tcp", args.GRPCAddress())
	if err != nil {
		return nil, fmt.Errorf("could not listen for scm grpc api: %w", err)
	}

	errChan := make(chan error, 1)

	go func() {
		defer func() { _ = listener.Close() }()
		klog.V(log.LogLevelDefault).InfoS("starting scm grpc api", "address", args.GRPCAddress())
		serveErr := in.Serve(listener)

		if serveErr != nil && !errors.Is(serveErr, grpc.ErrServerStopped) {
			errChan <- serveErr
			close(errChan)
			return
		}

		errChan <- nil
		close(errChan)
	}()

	return errChan, nil
}

func (in *Server) GracefulStop() {
	in.Server.GracefulStop()
}

func (in *Server) Stop() {
	in.Server.Stop()
}

func NewServer(clientProvider func() scm.Client) *Server {
	return &Server{clientProvider: clientProvider}
}
