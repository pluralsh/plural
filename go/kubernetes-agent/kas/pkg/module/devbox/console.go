package devbox

import (
	"fmt"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/pluralsh/plural/go/kubernetes-agent/pkg/module/modserver"
	"github.com/pluralsh/plural/go/kubernetes-agent/pkg/tool/grpctool"
	"github.com/pluralsh/plural/go/kubernetes-agent/pkg/tool/ioz"
	"github.com/pluralsh/plural/go/kubernetes-agent/pkg/tool/tlstool"
)

// DialConsole connects to console's gRPC server configured in devbox.console. Besides devbox Ingest forwarding, the
// kubernetes_api module uses it to fetch the jwt salt.
func DialConsole(config *modserver.Config) (*grpc.ClientConn, error) {
	cfg := config.Config.Devbox.Console
	secret, err := ioz.LoadBase64Secret(cfg.AuthenticationSecretFile)
	if err != nil {
		return nil, fmt.Errorf("auth secret file: %w", err)
	}
	transportCreds := insecure.NewCredentials()
	if cfg.Tls {
		tlsConfig, err := tlstool.DefaultClientTLSConfigWithCACert(cfg.CaCertificateFile)
		if err != nil {
			return nil, err
		}
		transportCreds = credentials.NewTLS(tlsConfig)
	}
	return grpc.NewClient(cfg.Address,
		grpc.WithTransportCredentials(transportCreds),
		grpc.WithPerRPCCredentials(&grpctool.JwtCredentials{
			Secret:   secret,
			Audience: ConsoleJwtAudience,
			Issuer:   config.KasName,
			Insecure: !cfg.Tls,
		}),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler(
			otelgrpc.WithTracerProvider(config.TraceProvider),
			otelgrpc.WithMeterProvider(config.MeterProvider),
			otelgrpc.WithPropagators(config.TracePropagator),
		)),
		grpc.WithUserAgent(fmt.Sprintf("%s/%s/%s", config.KasName, config.Version, config.CommitId)),
	)
}
