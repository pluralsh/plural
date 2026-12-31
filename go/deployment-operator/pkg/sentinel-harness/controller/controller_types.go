package controller

import (
	"context"

	"github.com/pluralsh/plural/go/client"

	console "github.com/pluralsh/plural/go/deployment-operator/pkg/client"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/federation"
)

type Controller interface {
	Start(ctx context.Context) error
}

type sentinelRunController struct {
	sentinelRunID string

	// consoleClient
	consoleClient console.Client

	testDir string

	outputDir string

	outputFormat string

	// tokens authenticates the fetch of the run's tests
	tokens federation.TokenSource

	timeoutDuration string

	consoleURL string
}

type Option func(*sentinelRunController)

type TestCase struct {
	Configurations []client.TestCaseConfigurationFragment                           `json:"configurations,omitempty"`
	Defaults       *client.SentinelCheckIntegrationTestDefaultConfigurationFragment `json:"defaults,omitempty"`
}
