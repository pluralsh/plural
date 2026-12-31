package main

import (
	"github.com/pluralsh/plural/go/kubernetes-agent/cmd"
	"github.com/pluralsh/plural/go/kubernetes-agent/cmd/agentk/agentkapp"
)

func main() {
	cmd.Run(agentkapp.NewCommand())
}
