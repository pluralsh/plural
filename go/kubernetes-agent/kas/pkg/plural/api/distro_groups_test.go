package api

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pluralsh/console/go/kubernetes-agent/pkg/plural/consolepb"
)

type fakeDistroClient struct {
	consolepb.PluralServerClient
	distro string
	err    error
	calls  int
	// block, if set, holds an answer back until it is closed
	block chan struct{}
}

func (f *fakeDistroClient) GetClusterDistro(_ context.Context, _ *consolepb.ClusterDistroRequest, _ ...grpc.CallOption) (*consolepb.ClusterDistroResponse, error) {
	f.calls++
	if f.block != nil {
		<-f.block
	}
	if f.err != nil {
		return nil, f.err
	}
	if f.distro == "" {
		return &consolepb.ClusterDistroResponse{}, nil
	}
	return &consolepb.ClusterDistroResponse{Distro: &f.distro}, nil
}

func newDistroSource(client *fakeDistroClient) (*GrpcDistroSource, *fakeClock) {
	source := NewGrpcDistroSource(nil)
	clock := &fakeClock{t: source.now()}
	source.client, source.now = client, clock.now
	return source, clock
}

func authWithGroups(groups ...string) *AuthorizeProxyUserResponse {
	return &AuthorizeProxyUserResponse{
		User: &User{Id: "user-1", Username: "someone@example.com"},
		AccessAs: &AccessAsProxyAuthorization{AccessAs: &AccessAsProxyAuthorization_User{
			User: &AccessAsUserAuthorization{Groups: groups, Roles: []string{"role"}},
		}},
	}
}

func TestWithoutDistroGroups(t *testing.T) {
	all := []string{"devs", "cluster-admins", " dedicated-admins\n", "my-cluster-admins"}
	stripped := []string{"devs", "my-cluster-admins"}

	tests := []struct {
		name   string
		client *fakeDistroClient
		want   []string
	}{
		{name: "openshift", client: &fakeDistroClient{distro: "openshift"}, want: stripped},
		{name: "another distro", client: &fakeDistroClient{distro: "eks"}, want: all},
		{name: "generic", client: &fakeDistroClient{distro: "generic"}, want: all},
		{name: "not reported yet", client: &fakeDistroClient{}, want: stripped},
		{name: "console unavailable", client: &fakeDistroClient{err: errors.New("unavailable")}, want: stripped},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			source, _ := newDistroSource(tc.client)
			auth := authWithGroups(all...)
			got := WithoutDistroGroups(context.Background(), zap.NewNop(), source, auth, testClusterID)

			assert.Equal(t, tc.want, got.GetAccessAs().GetUser().GetGroups())
			assert.Equal(t, []string{"role"}, got.GetAccessAs().GetUser().GetRoles())
			assert.Equal(t, "someone@example.com", got.GetUser().GetUsername())
			assert.Equal(t, all, auth.GetAccessAs().GetUser().GetGroups(), "the given one, which may be cached, is left as is")
		})
	}

	t.Run("without a source", func(t *testing.T) {
		got := WithoutDistroGroups(context.Background(), zap.NewNop(), nil, authWithGroups(all...), testClusterID)
		assert.Equal(t, stripped, got.GetAccessAs().GetUser().GetGroups())
	})

	t.Run("console isn't asked for users in none of the groups", func(t *testing.T) {
		client := &fakeDistroClient{distro: "openshift"}
		source, _ := newDistroSource(client)
		got := WithoutDistroGroups(context.Background(), zap.NewNop(), source, authWithGroups("devs"), testClusterID)
		assert.Equal(t, []string{"devs"}, got.GetAccessAs().GetUser().GetGroups())
		assert.Zero(t, client.calls)
	})
}

func TestGrpcDistroSourceCaches(t *testing.T) {
	client := &fakeDistroClient{distro: "eks"}
	source, clock := newDistroSource(client)
	for range 3 {
		distro, err := source.Distro(context.Background(), testClusterID)
		require.NoError(t, err)
		assert.Equal(t, "eks", distro)
	}
	assert.Equal(t, 1, client.calls)

	client.distro = "openshift"
	clock.advance(distroRefreshInterval)
	distro, err := source.Distro(context.Background(), testClusterID)
	require.NoError(t, err)
	assert.Equal(t, "openshift", distro)
	assert.Equal(t, 2, client.calls)
}

func TestGrpcDistroSourceCachesUnsetDistros(t *testing.T) {
	client := &fakeDistroClient{}
	source, clock := newDistroSource(client)
	for range 3 {
		distro, err := source.Distro(context.Background(), testClusterID)
		require.NoError(t, err)
		assert.Empty(t, distro)
	}
	assert.Equal(t, 1, client.calls)

	client.distro = "eks"
	clock.advance(distroUnsetRefreshInterval)
	distro, err := source.Distro(context.Background(), testClusterID)
	require.NoError(t, err)
	assert.Equal(t, "eks", distro, "it is picked up soon after the cluster reports it")
}

func TestGrpcDistroSourceSharesConcurrentFetches(t *testing.T) {
	client := &fakeDistroClient{distro: "eks", block: make(chan struct{})}
	source, _ := newDistroSource(client)

	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			distro, err := source.Distro(context.Background(), testClusterID)
			assert.NoError(t, err)
			assert.Equal(t, "eks", distro)
		})
	}
	close(client.block)
	wg.Wait()
	assert.Equal(t, 1, client.calls)
}

func TestGrpcDistroSourceFailures(t *testing.T) {
	t.Run("the last known distro is served while console is down", func(t *testing.T) {
		client := &fakeDistroClient{distro: "eks"}
		source, clock := newDistroSource(client)
		_, err := source.Distro(context.Background(), testClusterID)
		require.NoError(t, err)

		client.err = errors.New("unavailable")
		clock.advance(distroRefreshInterval)
		for range 2 {
			distro, err := source.Distro(context.Background(), testClusterID)
			require.NoError(t, err)
			assert.Equal(t, "eks", distro)
		}
		assert.Equal(t, 2, client.calls, "a failure is backed off from")
	})

	t.Run("it recovers after the backoff", func(t *testing.T) {
		client := &fakeDistroClient{err: errors.New("unavailable")}
		source, clock := newDistroSource(client)
		for range 2 {
			_, err := source.Distro(context.Background(), testClusterID)
			require.Error(t, err)
		}
		assert.Equal(t, 1, client.calls)

		client.err, client.distro = nil, "gke"
		clock.advance(distroFailureBackoff)
		distro, err := source.Distro(context.Background(), testClusterID)
		require.NoError(t, err)
		assert.Equal(t, "gke", distro)
	})

	t.Run("an unknown cluster doesn't back off others", func(t *testing.T) {
		client := &fakeDistroClient{err: status.Error(codes.NotFound, "cluster does not exist")}
		source, _ := newDistroSource(client)
		_, err := source.Distro(context.Background(), "unknown")
		require.Error(t, err)

		client.err, client.distro = nil, "eks"
		distro, err := source.Distro(context.Background(), testClusterID)
		require.NoError(t, err)
		assert.Equal(t, "eks", distro)
	})
}
