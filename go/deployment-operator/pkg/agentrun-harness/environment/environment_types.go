package environment

import (
	v1 "github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/agentrun/v1"
	console "github.com/pluralsh/plural/go/deployment-operator/pkg/client"
)

// environment implements Environment interface.
type environment struct {
	// agentRun provides all information required to prepare
	// the environment and working directory for the actual
	// execution of the agent run, including repository URL
	// and SCM credentials for cloning.
	agentRun *v1.AgentRun
	// dir is the working directory where the repository will be cloned.
	dir string
	// console is the Plural Console Client
	consoleTokenClient console.Client // Console token client for Me()
	// movePrebakedRepository moves the selected prebake into the working directory.
	movePrebakedRepository func(src, dst string) error
}

// Option allows modifying Environment behavior.
type Option func(*environment)
