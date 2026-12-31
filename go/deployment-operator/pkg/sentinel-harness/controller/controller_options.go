package controller

import (
	console "github.com/pluralsh/plural/go/deployment-operator/pkg/client"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/federation"
)

func WithSentinelRun(id string) Option {
	return func(s *sentinelRunController) {
		s.sentinelRunID = id
	}
}

func WithConsoleClient(client console.Client) Option {
	return func(s *sentinelRunController) {
		s.consoleClient = client
	}
}

func WithTestDir(dir string) Option {
	return func(s *sentinelRunController) {
		s.testDir = dir
	}
}

func WithOutputDir(dir string) Option {
	return func(s *sentinelRunController) {
		s.outputDir = dir
	}
}

// WithTokenSource sets the credentials the run fetches its tests with.
func WithTokenSource(tokens federation.TokenSource) Option {
	return func(s *sentinelRunController) {
		s.tokens = tokens
	}
}

func WithOutputFormat(format string) Option {
	return func(s *sentinelRunController) {
		s.outputFormat = format
	}
}

func WithTimeout(timeout string) Option {
	return func(s *sentinelRunController) {
		s.timeoutDuration = timeout
	}
}

func WithConsoleURL(url string) Option {
	return func(s *sentinelRunController) {
		s.consoleURL = url
	}
}
