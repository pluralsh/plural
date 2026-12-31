// Package usage meters the llm tokens proxied through nexus and reports them to Console, which bills
// them when this is a Plural Cloud instance still routed through Plural's ai proxy.  Every request
// nexus serves is metered, since its api can be hit directly rather than only via Console.
package usage

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/pluralsh/plural/go/nexus/internal/console"
	"github.com/pluralsh/plural/go/nexus/internal/log"
	pb "github.com/pluralsh/plural/go/nexus/internal/proto"
)

// DefaultInterval is how often aggregated usage is reported to Console
const DefaultInterval = 15 * time.Second

// Tokens is the token usage of a single llm call
type Tokens struct {
	Input     int64
	Output    int64
	Cached    int64
	Reasoning int64
}

func (t Tokens) empty() bool {
	return t.Input <= 0 && t.Output <= 0
}

type key struct {
	provider string
	model    string
}

// report is a batch of usage sent to Console under a stable id
type report struct {
	id     string
	usages []*pb.AiUsage
}

// Meter aggregates token usage per provider and model, and periodically reports it to Console.
//
// A report that fails is retried as-is, with the same id, before any newer usage is sent.  A failure
// doesn't prove Console didn't record it (eg the reply was lost or arrived after the deadline), and
// Console ignores ids it has already recorded, so retries can never bill the same tokens twice.
type Meter struct {
	mu       sync.Mutex
	pending  map[key]*pb.AiUsage
	inflight *report
	// flushMu serializes flushes, so a report is never sent concurrently with its own retry
	flushMu  sync.Mutex
	reporter console.UsageReporter
	interval time.Duration
	logger   *zap.Logger
	stop     chan struct{}
	done     chan struct{}
}

// NewMeter creates a meter reporting to the given reporter every interval
func NewMeter(reporter console.UsageReporter, interval time.Duration) *Meter {
	return &Meter{
		pending:  map[key]*pb.AiUsage{},
		reporter: reporter,
		interval: interval,
		logger:   log.Logger().With(zap.String("component", "usage-meter")),
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
}

// Record adds the tokens of a single llm call to the pending report
func (m *Meter) Record(provider, model string, tokens Tokens) {
	if tokens.empty() {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.add(&pb.AiUsage{
		Provider:        provider,
		Model:           model,
		InputTokens:     max(tokens.Input, 0),
		OutputTokens:    max(tokens.Output, 0),
		CachedTokens:    max(tokens.Cached, 0),
		ReasoningTokens: max(tokens.Reasoning, 0),
	})
}

// add merges a usage into the pending report, the caller must hold the lock
func (m *Meter) add(usage *pb.AiUsage) {
	k := key{provider: usage.Provider, model: usage.Model}
	existing, ok := m.pending[k]
	if !ok {
		m.pending[k] = usage
		return
	}

	existing.InputTokens += usage.InputTokens
	existing.OutputTokens += usage.OutputTokens
	existing.CachedTokens += usage.CachedTokens
	existing.ReasoningTokens += usage.ReasoningTokens
}

// Flush reports all pending usage to Console.  A report that fails is kept, with its id, and retried
// on the next flush before newer usage is sent.
func (m *Meter) Flush(ctx context.Context) error {
	m.flushMu.Lock()
	defer m.flushMu.Unlock()

	// keep going until nothing is left, so a successful retry is followed by the usage recorded since
	for {
		batch := m.next()
		if batch == nil {
			return nil
		}

		if err := m.reporter.MeterAiUsage(ctx, batch.id, batch.usages); err != nil {
			return err
		}

		m.mu.Lock()
		m.inflight = nil
		m.mu.Unlock()
	}
}

// next returns the report to send: the unacknowledged in-flight report if any, otherwise a new one
// built from the pending usage
func (m *Meter) next() *report {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.inflight != nil {
		return m.inflight
	}

	if len(m.pending) == 0 {
		return nil
	}

	usages := make([]*pb.AiUsage, 0, len(m.pending))
	for _, usage := range m.pending {
		usages = append(usages, usage)
	}

	m.pending = map[key]*pb.AiUsage{}
	m.inflight = &report{id: uuid.NewString(), usages: usages}
	return m.inflight
}

// Start reports usage every interval until Stop is called
func (m *Meter) Start() {
	go func() {
		defer close(m.done)
		ticker := time.NewTicker(m.interval)
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				if err := m.Flush(context.Background()); err != nil {
					m.logger.Error("failed to report ai usage, will retry", zap.Error(err))
				}
			case <-m.stop:
				return
			}
		}
	}()
}

// Stop halts periodic reporting and makes a final attempt to report pending usage
func (m *Meter) Stop() {
	close(m.stop)
	<-m.done

	if err := m.Flush(context.Background()); err != nil {
		m.logger.Error("failed to report ai usage on shutdown", zap.Error(err))
	}
}
