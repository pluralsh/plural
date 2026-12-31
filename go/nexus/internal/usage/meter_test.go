package usage

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pluralsh/plural/go/nexus/internal/log"
	pb "github.com/pluralsh/plural/go/nexus/internal/proto"
)

func TestMain(m *testing.M) {
	if err := log.Init("error"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

type fakeReporter struct {
	mu      sync.Mutex
	err     error
	ids     []string
	reports [][]*pb.AiUsage
	// attempts records the id of every call, including failed ones
	attempts []string
}

func (f *fakeReporter) MeterAiUsage(_ context.Context, id string, usages []*pb.AiUsage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attempts = append(f.attempts, id)
	if f.err != nil {
		return f.err
	}
	f.ids = append(f.ids, id)
	f.reports = append(f.reports, usages)
	return nil
}

func TestMeter_AggregatesPerModel(t *testing.T) {
	reporter := &fakeReporter{}
	meter := NewMeter(reporter, DefaultInterval)

	meter.Record("openai", "gpt-5.6-terra", Tokens{Input: 100, Output: 50, Cached: 10, Reasoning: 5})
	meter.Record("openai", "gpt-5.6-terra", Tokens{Input: 200, Output: 25})
	meter.Record("anthropic", "claude-sonnet-5-5", Tokens{Input: 10, Output: 1})
	meter.Record("openai", "gpt-5.6-terra", Tokens{})

	require.NoError(t, meter.Flush(context.Background()))
	require.Len(t, reporter.reports, 1)

	byModel := map[string]*pb.AiUsage{}
	for _, usage := range reporter.reports[0] {
		byModel[usage.Model] = usage
	}

	require.Len(t, byModel, 2)
	assert.Equal(t, int64(300), byModel["gpt-5.6-terra"].InputTokens)
	assert.Equal(t, int64(75), byModel["gpt-5.6-terra"].OutputTokens)
	assert.Equal(t, int64(10), byModel["gpt-5.6-terra"].CachedTokens)
	assert.Equal(t, int64(5), byModel["gpt-5.6-terra"].ReasoningTokens)
	assert.Equal(t, "anthropic", byModel["claude-sonnet-5-5"].Provider)

	// nothing pending, so nothing is reported
	require.NoError(t, meter.Flush(context.Background()))
	assert.Len(t, reporter.reports, 1)
}

func TestMeter_RetriesFailedReportWithSameID(t *testing.T) {
	reporter := &fakeReporter{err: errors.New("deadline exceeded")}
	meter := NewMeter(reporter, DefaultInterval)

	meter.Record("openai", "gpt-5.6-terra", Tokens{Input: 100, Output: 50})
	require.Error(t, meter.Flush(context.Background()))
	require.Error(t, meter.Flush(context.Background()))
	require.Len(t, reporter.attempts, 2)
	require.NotEmpty(t, reporter.attempts[0])
	assert.Equal(t, reporter.attempts[0], reporter.attempts[1], "a failed report is retried under the same id")

	// usage recorded while a report is unacknowledged isn't merged into it, it goes in the next report
	meter.Record("openai", "gpt-5.6-terra", Tokens{Input: 1, Output: 1})
	reporter.err = nil
	require.NoError(t, meter.Flush(context.Background()))

	require.Len(t, reporter.reports, 2)
	assert.Equal(t, reporter.attempts[0], reporter.ids[0])
	assert.NotEqual(t, reporter.ids[0], reporter.ids[1])
	assert.Equal(t, int64(100), reporter.reports[0][0].InputTokens)
	assert.Equal(t, int64(50), reporter.reports[0][0].OutputTokens)
	assert.Equal(t, int64(1), reporter.reports[1][0].InputTokens)

	// nothing left
	require.NoError(t, meter.Flush(context.Background()))
	assert.Len(t, reporter.reports, 2)
}

func TestMeter_StopReportsEverythingPending(t *testing.T) {
	reporter := &fakeReporter{err: errors.New("unavailable")}
	meter := NewMeter(reporter, DefaultInterval)
	meter.Start()

	meter.Record("openai", "gpt-5.6-terra", Tokens{Input: 10, Output: 5})
	require.Error(t, meter.Flush(context.Background()))
	meter.Record("anthropic", "claude-sonnet-5-5", Tokens{Input: 3, Output: 1})

	reporter.mu.Lock()
	reporter.err = nil
	reporter.mu.Unlock()
	meter.Stop()

	require.Len(t, reporter.reports, 2, "the retried report and the newer usage are both sent on shutdown")
}

func chatResponse(requestType schemas.RequestType, usage *schemas.BifrostLLMUsage) *schemas.BifrostResponse {
	return &schemas.BifrostResponse{ChatResponse: &schemas.BifrostChatResponse{
		Model: "gpt-5.6-terra",
		Usage: usage,
		ExtraFields: schemas.BifrostResponseExtraFields{
			RequestType: requestType,
			Provider:    schemas.OpenAI,
		},
	}}
}

func pending(meter *Meter) []*pb.AiUsage {
	meter.mu.Lock()
	defer meter.mu.Unlock()
	usages := []*pb.AiUsage{}
	for _, usage := range meter.pending {
		usages = append(usages, usage)
	}
	return usages
}

func TestPlugin_MetersCompletions(t *testing.T) {
	meter := NewMeter(&fakeReporter{}, DefaultInterval)
	plugin := NewPlugin(meter)
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)

	_, _, err := plugin.PostLLMHook(ctx, chatResponse(schemas.ChatCompletionRequest, &schemas.BifrostLLMUsage{
		PromptTokens:            100,
		CompletionTokens:        40,
		PromptTokensDetails:     &schemas.ChatPromptTokensDetails{CachedReadTokens: 30},
		CompletionTokensDetails: &schemas.ChatCompletionTokensDetails{ReasoningTokens: 10},
	}), nil)
	require.NoError(t, err)

	usages := pending(meter)
	require.Len(t, usages, 1)
	assert.Equal(t, "openai", usages[0].Provider)
	assert.Equal(t, "gpt-5.6-terra", usages[0].Model)
	assert.Equal(t, int64(100), usages[0].InputTokens)
	assert.Equal(t, int64(40), usages[0].OutputTokens)
	assert.Equal(t, int64(30), usages[0].CachedTokens)
	assert.Equal(t, int64(10), usages[0].ReasoningTokens)
}

func TestPlugin_MetersSuccessfulAttemptAfterFailedOne(t *testing.T) {
	meter := NewMeter(&fakeReporter{}, DefaultInterval)
	plugin := NewPlugin(meter)
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)

	// bifrost runs the post hooks for a failed attempt, then retries or falls back on the same context
	_, _, err := plugin.PostLLMHook(ctx, nil, &schemas.BifrostError{})
	require.NoError(t, err)
	assert.Empty(t, pending(meter))

	_, _, err = plugin.PostLLMHook(ctx, chatResponse(schemas.ChatCompletionRequest, &schemas.BifrostLLMUsage{PromptTokens: 10, CompletionTokens: 4}), nil)
	require.NoError(t, err)

	usages := pending(meter)
	require.Len(t, usages, 1)
	assert.Equal(t, int64(10), usages[0].InputTokens)
}

func TestPlugin_MetersStreamsOnceAtTheEnd(t *testing.T) {
	meter := NewMeter(&fakeReporter{}, DefaultInterval)
	plugin := NewPlugin(meter)
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)

	// content chunks without usage, then a cumulative usage snapshot
	_, _, _ = plugin.PostLLMHook(ctx, chatResponse(schemas.ChatCompletionStreamRequest, nil), nil)
	_, _, _ = plugin.PostLLMHook(ctx, chatResponse(schemas.ChatCompletionStreamRequest, &schemas.BifrostLLMUsage{PromptTokens: 100, CompletionTokens: 20}), nil)
	assert.Empty(t, pending(meter), "streams are only metered once they end")

	ctx.SetValue(schemas.BifrostContextKeyStreamEndIndicator, true)
	_, _, _ = plugin.PostLLMHook(ctx, chatResponse(schemas.ChatCompletionStreamRequest, &schemas.BifrostLLMUsage{PromptTokens: 100, CompletionTokens: 50}), nil)
	_, _, _ = plugin.PostLLMHook(ctx, chatResponse(schemas.ChatCompletionStreamRequest, &schemas.BifrostLLMUsage{PromptTokens: 100, CompletionTokens: 50}), nil)

	usages := pending(meter)
	require.Len(t, usages, 1)
	assert.Equal(t, int64(100), usages[0].InputTokens)
	assert.Equal(t, int64(50), usages[0].OutputTokens)
}
