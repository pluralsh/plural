package controller

import (
	"github.com/pluralsh/plural/go/deployment-operator/internal/helpers"
	console "github.com/pluralsh/plural/go/deployment-operator/pkg/client"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/harness/exec"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/harness/sink"
	stackrunv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/stackrun/v1"
)

func WithStackRun(id string) Option {
	return func(s *stackRunController) {
		s.stackRunID = id
	}
}

func WithConsoleClient(client console.Client) Option {
	return func(s *stackRunController) {
		s.consoleClient = client
	}
}

func WithFetchClient(client helpers.FetchClient) Option {
	return func(s *stackRunController) {
		s.fetchClient = client
	}
}

func WithWorkingDir(dir string) Option {
	return func(s *stackRunController) {
		s.dir = dir
	}
}

func WithSinkOptions(options ...sink.Option) Option {
	return func(s *stackRunController) {
		s.sinkOptions = options
	}
}

func WithExecOptions(options ...exec.Option) Option {
	return func(s *stackRunController) {
		s.execOptions = options
	}
}

func WithConsoleToken(token string) Option {
	return func(s *stackRunController) {
		s.consoleToken = token
	}
}

// WithProxy has the run's tools talk to the console through a proxy which authenticates them with current tokens, see
// federation.Proxy.
func WithProxy(proxy stackrunv1.Endpoint) Option {
	return func(s *stackRunController) {
		s.proxy = proxy
	}
}

func WithConsoleURL(url string) Option {
	return func(s *stackRunController) {
		s.consoleURL = url
	}
}
