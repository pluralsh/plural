package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/deployment-operator/cmd/harness/args"
	"github.com/pluralsh/plural/go/deployment-operator/internal/helpers"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/client"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/federation"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/harness/controller"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/harness/environment"
	internalerrors "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/errors"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/harness/exec"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/harness/signals"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/harness/sink"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/log"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/websocket"
)

func main() {
	klog.V(log.LogLevelDefault).InfoS("starting harness", "version", environment.Version)

	// the run exchanges its projected service account token for the token it talks to the console with
	run := federation.NewLeaf(args.ConsoleUrl(), federation.KindStackRun, args.StackRunID(), args.TokenFile())
	consoleClient := client.NewWithSource(args.ConsoleUrl(), run)
	fetchClient := helpers.Fetch(
		helpers.FetchWithTokenSource(run),
		helpers.FetchToDir(args.WorkingDir()),
	)
	proxy := startProxyOrDie(consoleClient, run)
	ctx := signals.NewCancelableContext(
		signals.SetupSignalHandler(signals.ExitCodeTerminated),
		signals.NewConsoleSignal(consoleClient, args.StackRunID(), cancellationSocket(run)),
	)

	opts := []controller.Option{
		controller.WithStackRun(args.StackRunID()),
		controller.WithConsoleClient(consoleClient),
		controller.WithProxy(proxy),
		// the state backend's credential, which the proxy replaces with the run's current token
		controller.WithConsoleToken(federation.Placeholder),
		controller.WithConsoleURL(args.ConsoleUrl()),
		controller.WithFetchClient(fetchClient),
		controller.WithWorkingDir(args.WorkingDir()),
		controller.WithSinkOptions(
			sink.WithThrottle(args.LogFlushFrequency()),
			sink.WithBufferSizeLimit(args.LogFlushBufferSize()),
		),
		controller.WithExecOptions(
			exec.WithTimeout(args.Timeout()),
		),
	}

	ctrl, err := controller.NewStackRunController(opts...)
	if err != nil {
		handleFatalError(err)
	}

	if err = ctrl.Start(ctx); err != nil {
		handleFatalError(err)
	}
}

// cancellationSocket subscribes to the cluster's agent notifications so cancellation is pushed
// rather than polled. A nil socket falls back to polling only.
func cancellationSocket(tokens federation.TokenSource) websocket.Socket {
	socket, err := websocket.NewClosedWithSource(args.StackRunID(), args.ConsoleUrl(), tokens)
	if err != nil {
		klog.ErrorS(err, "could not create console websocket, falling back to polling for cancellation")
		return nil
	}

	if err := socket.Join(); err != nil {
		klog.ErrorS(err, "could not join console websocket, will retry while polling for cancellation")
	}

	return socket
}

func handleFatalError(err error) {
	switch {
	case errors.Is(err, internalerrors.ErrTimeout):
		klog.ErrorS(err, "timed out waiting for stack run step to complete", "timeout", args.Timeout())
		os.Exit(signals.ExitCodeTimeout.Int())
	case errors.Is(err, internalerrors.ErrRemoteCancel):
		klog.ErrorS(err, "stack run has been cancelled")
		os.Exit(signals.ExitCodeCancel.Int())
	case errors.Is(err, internalerrors.ErrTerminated):
		klog.ErrorS(err, "stack run has been terminated")
		os.Exit(signals.ExitCodeTerminated.Int())
	case errors.Is(err, internalerrors.ErrUnauthenticated):
		klog.ErrorS(err, "console authentication failed, rotate or replace the console token and restart the harness job")
		os.Exit(signals.ExitCodeOther.Int())
	}

	klog.ErrorS(err, "stack run failed")
	os.Exit(signals.ExitCodeOther.Int())
}

// actorTokenTTL is how often the token the run's steps act with is fetched again, it is valid for much longer than that.
const actorTokenTTL = 10 * time.Minute

// startProxyOrDie starts the loopback proxy the run's tools reach the console through, see StackRun.UseProxy.  Their
// credentials are static for the whole run, so the proxy supplies them: the run's own token for its terraform state, and
// the token of the user the run acts as for everything its steps do.
func startProxyOrDie(consoleClient client.Client, run federation.TokenSource) *federation.Proxy {
	actor := federation.NewCachedSource(actorTokenTTL, func(context.Context) (string, error) {
		stackRun, err := consoleClient.GetStackRunBase(args.StackRunID())
		if err != nil {
			return "", err
		}
		if stackRun.ConsoleToken == "" {
			return "", fmt.Errorf("stack run has no actor to act as")
		}
		return stackRun.ConsoleToken, nil
	})

	proxy, err := federation.NewProxy(args.ConsoleUrl(), run, actor)
	if err == nil {
		err = proxy.Start(context.Background())
	}
	if err != nil {
		handleFatalError(fmt.Errorf("could not start the console proxy: %w", err))
	}
	return proxy
}
