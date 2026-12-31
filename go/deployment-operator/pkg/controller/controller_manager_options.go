package controller

import (
	"time"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/client"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/federation"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/websocket"
)

type ControllerManagerOption func(*Manager) error

func WithConsoleClient(client client.Client) ControllerManagerOption {
	return func(o *Manager) error {
		o.client = client
		return nil
	}
}

func WithConsoleClientArgs(url string, deployToken string) ControllerManagerOption {
	return func(o *Manager) error {
		o.client = client.New(url, deployToken)
		return nil
	}
}

// WithConsoleClientSource is WithConsoleClientArgs for credentials which are renewed, see the federation package.
func WithConsoleClientSource(url string, tokens federation.TokenSource) ControllerManagerOption {
	return func(o *Manager) error {
		o.client = client.NewWithSource(url, tokens)
		return nil
	}
}

func WithSocket(socket websocket.Socket) ControllerManagerOption {
	return func(o *Manager) error {
		o.Socket = socket
		return nil
	}
}

func WithSocketArgs(clusterID, url, deployToken string) ControllerManagerOption {
	return func(o *Manager) (err error) {
		// Start with a closed socket and let manager poll decide when to open it.
		// This avoids establishing a websocket connection before runtime config
		// (disableWebsocket) has been applied by AgentConfiguration reconciliation.
		socket, err := websocket.NewClosed(clusterID, url, deployToken)
		o.Socket = socket
		return err
	}
}

// WithSocketSource is WithSocketArgs for credentials which are renewed, see the federation package.
func WithSocketSource(clusterID, url string, tokens federation.TokenSource) ControllerManagerOption {
	return func(o *Manager) (err error) {
		socket, err := websocket.NewClosedWithSource(clusterID, url, tokens)
		o.Socket = socket
		return err
	}
}

func WithMaxConcurrentReconciles(maxConcurrentReconciles int) ControllerManagerOption {
	return func(o *Manager) error {
		o.MaxConcurrentReconciles = maxConcurrentReconciles
		return nil
	}
}

func WithCacheSyncTimeout(timeout time.Duration) ControllerManagerOption {
	return func(o *Manager) error {
		o.CacheSyncTimeout = timeout
		return nil
	}
}

func WithPollInterval(interval time.Duration) ControllerManagerOption {
	return func(o *Manager) error {
		o.PollInterval = interval
		return nil
	}
}

func WithJitter(jitter time.Duration) ControllerManagerOption {
	return func(o *Manager) error {
		o.PollJitter = jitter
		return nil
	}
}

func WithRecoverPanic(recoverPanic bool) ControllerManagerOption {
	return func(o *Manager) error {
		o.RecoverPanic = &recoverPanic
		return nil
	}
}

func WithLivenessCheckInterval(interval time.Duration) ControllerManagerOption {
	return func(o *Manager) error {
		o.LivenessCheckInterval = interval
		return nil
	}
}
