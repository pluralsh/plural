package agent

import (
	"github.com/pluralsh/plural/go/kubernetes-agent/pkg/module/modagent"
)

var (
	_ modagent.Module = &module{}
)
