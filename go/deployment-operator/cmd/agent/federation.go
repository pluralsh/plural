package main

import (
	"context"
	"os"
	"time"

	"k8s.io/client-go/kubernetes"

	"github.com/pluralsh/plural/go/deployment-operator/cmd/agent/args"
	"github.com/pluralsh/plural/go/deployment-operator/internal/controller"
	"github.com/pluralsh/plural/go/deployment-operator/internal/utils"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/federation"
)

// initFederationTimeout bounds how long the operator waits to be admitted by the console at boot.  Past it the operator
// carries on with its deploy token, as it did before federating, while it keeps trying in the background, so a console
// which isn't ready for it yet doesn't crashloop an operator which was working.
const initFederationTimeout = 2 * time.Minute

// initFederationOrDie establishes the operator's federated identity with the console, the credential every other call to the
// console is authenticated with.  The deploy token is only used to register.
func initFederationOrDie(ctx context.Context, clientSet kubernetes.Interface) federation.TokenSource {
	namespace, err := utils.GetOperatorNamespace()
	if err != nil {
		setupLog.Error(err, "unable to get operator namespace")
		os.Exit(1)
	}

	op := federation.NewOperator(federation.OperatorConfig{
		ConsoleURL:  args.ConsoleUrl(),
		ClusterID:   args.ClusterId(),
		DeployToken: args.DeployToken(),
		Namespace:   namespace,
		TokenFile:   args.FederationTokenFile(),
		JWKS:        federation.NewKubeJWKS(clientSet),
		Kube:        clientSet,
		Workloads:   controller.WorkloadIdentities(namespace),
	})

	if err := op.Start(ctx, initFederationTimeout); err != nil {
		setupLog.Error(err, "unable to establish federation with the console")
		os.Exit(1)
	}

	return op
}
