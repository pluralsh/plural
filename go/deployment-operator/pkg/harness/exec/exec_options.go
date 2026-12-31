package exec

import (
	"io"
	"time"

	"github.com/pluralsh/plural/go/polly/algorithms"

	v1 "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/stackrun/v1"
)

func WithDir(workingDirectory string) Option {
	return func(t *executable) {
		t.workingDirectory = workingDirectory
	}
}

func WithOutputSinks(sinks ...io.WriteCloser) Option {
	return func(e *executable) {
		e.outputSinks = algorithms.Filter(sinks, func(sink io.WriteCloser) bool { return sink != nil })
	}
}

func WithEnv(env []string) Option {
	return func(e *executable) {
		e.env = env
	}
}

func WithArgs(args []string) Option {
	return func(e *executable) {
		e.args = args
	}
}

func WithID(id string) Option {
	return func(e *executable) {
		e.id = id
	}
}

func WithHook(lifecycle v1.Lifecycle, fn v1.HookFunction) Option {
	return func(e *executable) {
		e.hookFunctions[lifecycle] = fn
	}
}

func WithTimeout(timeout time.Duration) Option {
	return func(e *executable) {
		e.timeout = timeout
	}
}

func WithCancelGracePeriod(gracePeriod time.Duration) Option {
	return func(e *executable) {
		e.cancelGracePeriod = gracePeriod
	}
}

func WithProcessWaiter(waiter *ProcessWaiter) Option {
	return func(e *executable) {
		e.waiter = waiter
	}
}

func WithOutputAnalyzer(heuristics []OutputAnalyzerHeuristic, opts ...AnalyzerOption) Option {
	return func(e *executable) {
		e.outputAnalyzer = NewOutputAnalyzer(heuristics, opts...)
	}
}
