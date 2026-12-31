package server

import (
	"strings"
	"time"

	"github.com/pluralsh/plural/go/kubernetes-agent/pkg/kascfg"
	"github.com/pluralsh/plural/go/kubernetes-agent/pkg/tool/prototool"
)

const (
	defaultListenNetwork          = "tcp"
	defaultListenAddress          = "0.0.0.0:8156"
	defaultListenMaxConnectionAge = 2 * time.Hour
	defaultListenGracePeriod      = 5 * time.Second
	// Matches the gateway's and daemon's limit (64 MiB), so no hop is the narrowest: room for prompt attachments
	// (console caps them at 24 MiB per prompt) and for a transcript entity's tool output. Agents cap text output far
	// below this, and the daemon links images out of the transcript rather than carrying them.
	defaultListenMaxMessageSize = 64 * 1024 * 1024
	DefaultUrlPathPrefix        = "/ext/devbox"
	defaultConsoleTimeout       = 30 * time.Second
	defaultStreamTokenLeeway    = 10 * time.Second
	defaultRoutingTimeout       = 10 * time.Second
	defaultRedisConnInfoTTL     = 5 * time.Minute
	defaultRedisConnInfoRefresh = 4 * time.Minute
)

func ApplyDefaults(config *kascfg.ConfigurationFile) {
	d := config.Devbox
	if d == nil {
		return
	}
	prototool.NotNil(&d.Listen)
	prototool.StringPtr(&d.Listen.Network, defaultListenNetwork)
	prototool.String(&d.Listen.Address, defaultListenAddress)
	prototool.Duration(&d.Listen.MaxConnectionAge, defaultListenMaxConnectionAge)
	prototool.Duration(&d.Listen.ListenGracePeriod, defaultListenGracePeriod)
	prototool.Uint32(&d.Listen.MaxMessageSize, defaultListenMaxMessageSize)

	prototool.String(&d.UrlPathPrefix, DefaultUrlPathPrefix)
	d.UrlPathPrefix = "/" + strings.Trim(d.UrlPathPrefix, "/")

	prototool.NotNil(&d.Console)
	prototool.Duration(&d.Console.Timeout, defaultConsoleTimeout)
	if d.Console.AuthenticationSecretFile == "" && config.Api != nil && config.Api.Listen != nil {
		d.Console.AuthenticationSecretFile = config.Api.Listen.AuthenticationSecretFile
	}

	prototool.NotNil(&d.Streams)
	prototool.String(&d.Streams.TokenAudience, DefaultStreamTokenAudience)
	prototool.Duration(&d.Streams.TokenLeeway, defaultStreamTokenLeeway)

	prototool.Duration(&d.RoutingTimeout, defaultRoutingTimeout)
	prototool.Duration(&d.RedisConnInfoTtl, defaultRedisConnInfoTTL)
	prototool.Duration(&d.RedisConnInfoRefresh, defaultRedisConnInfoRefresh)
}
