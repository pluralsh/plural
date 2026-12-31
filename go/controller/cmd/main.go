/*
Copyright 2023.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"context"
	"fmt"
	"os"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	kubernetestrace "github.com/DataDog/dd-trace-go/contrib/k8s.io/client-go/v2/kubernetes"
	datadogtracer "github.com/DataDog/dd-trace-go/v2/ddtrace/tracer"
	datadogprofiler "github.com/DataDog/dd-trace-go/v2/profiler"

	deploymentsv1alpha "github.com/pluralsh/plural/go/controller/api/v1alpha1"
	"github.com/pluralsh/plural/go/controller/cmd/args"
	"github.com/pluralsh/plural/go/controller/internal/credentials"
	"github.com/pluralsh/plural/go/controller/internal/types"
	"github.com/pluralsh/plural/go/controller/internal/utils"

	_ "github.com/pluralsh/plural/go/controller/internal/identity"
)

var (
	scheme   = runtime.NewScheme()
	setupLog = klog.NewKlogr()

	// version is managed by GoReleaser, see: https://goreleaser.com/cookbooks/using-main.version/
	version = "dev"
	// commit is managed by GoReleaser, see: https://goreleaser.com/cookbooks/using-main.version/
	commit = "none"
)

func init() {
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(deploymentsv1alpha.AddToScheme(scheme))
}

func main() {
	args.Init()
	utils.AllowCrossNamespaceSecrets(args.AllowCrossNamespaceSecrets())
	config := ctrl.GetConfigOrDie()
	ctrl.SetLogger(setupLog)
	ctx := ctrl.LoggerInto(ctrl.SetupSignalHandler(), setupLog)

	if args.DatadogEnabled() {
		err := args.InitDatadog()
		if err != nil {
			panic("unable to initialize datadog")
		}

		// Trace kubernetes client calls
		config.WrapTransport = kubernetestrace.WrapRoundTripper

		defer func() {
			datadogtracer.Stop()
			datadogprofiler.Stop()
		}()
	}

	if args.Version() {
		versionInfo()
		return
	}

	mgr, err := ctrl.NewManager(config, ctrl.Options{
		Scheme:                 scheme,
		Logger:                 setupLog,
		Metrics:                metricsserver.Options{BindAddress: args.MetricsBindAddress()},
		HealthProbeBindAddress: args.HealthProbeBindAddress(),
		LeaderElection:         args.EnableLeaderElection(),
		LeaderElectionID:       "144e1fda.plural.sh",
	})
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1) //nolint:gocritic
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1) //nolint:gocritic
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1) //nolint:gocritic
	}

	credentialsCache, err := credentials.NewNamespaceCredentialsCache(args.ConsoleTokens(), args.FederatedTokens(), scheme)
	if err != nil {
		setupLog.Error(err, "unable to initialize credentials cache")
		os.Exit(1) //nolint:gocritic
	}

	controllers, shardedControllers, err := args.Reconcilers().ToControllers(mgr, args.ConsoleUrl(),
		args.ConsoleTokens(), args.DatadogEnabled(), args.ConsoleInsecureSkipTLSVerify(), credentialsCache)
	if err != nil {
		setupLog.Error(err, "error when creating controllers")
		os.Exit(1) //nolint:gocritic
	}

	runOrDie(ctx, controllers, shardedControllers, mgr)
}

func runOrDie(ctx context.Context, controllers []types.Controller, shardedControllers []types.Processor,
	mgr ctrl.Manager) {
	for _, c := range controllers {
		if err := c.SetupWithManager(mgr); err != nil {
			setupLog.Error(err, "unable to setup controller")
			os.Exit(1)
		}
	}

	setupLog.Info("starting sharded controllers")
	for _, c := range shardedControllers {
		m := types.NewManager(
			c,
			types.WithMaxConcurrentReconciles(args.ShardedReconcilerWorkers(c.Name())),
		)
		go m.Start(ctx)
	}

	setupLog.Info("starting manager")
	if err := mgr.Start(ctx); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}

func versionInfo() {
	fmt.Println("PLURAL CONTROLLER:")
	fmt.Printf("   version\t%s\n", version)
	fmt.Printf("   git commit\t%s\n", commit)
}
