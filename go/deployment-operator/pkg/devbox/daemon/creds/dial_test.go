package creds

import (
	"context"
	"net"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
)

type authRecorder struct {
	devboxv1.UnimplementedSandboxCredentialsServer
	got chan []string
}

func (a *authRecorder) GetSandboxCredential(ctx context.Context, _ *devboxv1.GetSandboxCredentialRequest) (*devboxv1.GetSandboxCredentialResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	a.got <- md.Get("authorization")
	return &devboxv1.GetSandboxCredentialResponse{}, nil
}

// Egress only swaps the actor JWT into an Authorization header the request already carries.
func TestDialSendsAuthorizationPlaceholder(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	rec := &authRecorder{got: make(chan []string, 1)}
	devboxv1.RegisterSandboxCredentialsServer(srv, rec)
	go func() { _ = srv.Serve(lis) }()
	defer srv.Stop()

	c, conn, err := Dial("http://"+lis.Addr().String(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := c.GetSandboxCredential(context.Background(), &devboxv1.GetSandboxCredentialRequest{}); err != nil {
		t.Fatal(err)
	}
	if got := <-rec.got; len(got) != 1 || got[0] != "Bearer plural-devbox-placeholder" {
		t.Fatalf("authorization = %v", got)
	}
}
