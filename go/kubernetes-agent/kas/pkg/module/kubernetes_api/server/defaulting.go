package server

import (
	"strings"
	"time"

	"github.com/pluralsh/plural/go/kubernetes-agent/pkg/kascfg"
	"github.com/pluralsh/plural/go/kubernetes-agent/pkg/tool/prototool"
)

const (
	defaultKubernetesApiListenNetwork    = "tcp"
	defaultKubernetesApiListenAddress    = "0.0.0.0:8154"
	defaultListenGracePeriod             = 5 * time.Second
	defaultAllowedAgentInfoCacheTTL      = 1 * time.Minute
	defaultAllowedAgentInfoCacheErrorTTL = 10 * time.Second
	defaultShutdownGracePeriod           = 1 * time.Hour
	defaultAuditLogFlushInterval         = 30 * time.Second
	defaultAuditLogFlushEvents           = 128
	defaultAuditLogDrainTimeout          = 45 * time.Second
)

func ApplyDefaults(config *kascfg.ConfigurationFile) {
	prototool.NotNil(&config.Agent)
	o := config.Agent.KubernetesApi

	if o == nil {
		return
	}
	prototool.NotNil(&o.Listen)
	prototool.StringPtr(&o.Listen.Network, defaultKubernetesApiListenNetwork)
	prototool.String(&o.Listen.Address, defaultKubernetesApiListenAddress)
	prototool.Duration(&o.Listen.ListenGracePeriod, defaultListenGracePeriod)
	prototool.Duration(&o.Listen.ShutdownGracePeriod, defaultShutdownGracePeriod)
	if !strings.HasSuffix(o.UrlPathPrefix, "/") {
		o.UrlPathPrefix += "/"
	}
	prototool.Duration(&o.AllowedAgentCacheTtl, defaultAllowedAgentInfoCacheTTL)
	prototool.Duration(&o.AllowedAgentCacheErrorTtl, defaultAllowedAgentInfoCacheErrorTTL)
	prototool.Duration(&o.AuditLogFlushInterval, defaultAuditLogFlushInterval)
	prototool.Uint32(&o.AuditLogFlushEvents, defaultAuditLogFlushEvents)
	prototool.Duration(&o.AuditLogDrainTimeout, defaultAuditLogDrainTimeout)
}
