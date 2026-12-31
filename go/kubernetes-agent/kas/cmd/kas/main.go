package main

import (
	"github.com/pluralsh/plural/go/kubernetes-agent/cmd"
	"github.com/pluralsh/plural/go/kubernetes-agent/cmd/kas/kasapp"
)

func main() {
	cmd.Run(kasapp.NewCommand())
}
