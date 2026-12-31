package tools

import (
	"context"
	"errors"
	"strings"

	"github.com/pluralsh/plural/go/cloud-query/internal/proto/toolquery"
	"github.com/pluralsh/plural/go/cloud-query/internal/tools/series"
)

var (
	ErrUnsupportedOperation = errors.New("unsupported operation for provider")
	ErrInvalidArgument      = errors.New("invalid argument")
)

func logFacetOperator(operator toolquery.LogQueryOperator) string {
	if operator == toolquery.LogQueryOperator_LOG_QUERY_OPERATOR_OR {
		return " or "
	}
	return " and "
}

func escapeDoubleQuoted(value string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value)
}

func defaultLogQuery(query, fallback string) string {
	if strings.TrimSpace(query) == "" {
		return fallback
	}
	return query
}

type MetricsProvider interface {
	MetricsSeries(ctx context.Context, input *toolquery.MetricsQueryInput) (*toolquery.MetricsSeriesOutput, error)
	MetricsSearch(ctx context.Context, input *toolquery.MetricsSearchInput) (*toolquery.MetricsSearchOutput, error)
	MetricsLabelSearch(ctx context.Context, input *toolquery.MetricsLabelSearchInput) (*toolquery.MetricsLabelSearchOutput, error)
}

func newMetricsProvider(conn *toolquery.ToolConnection) (MetricsProvider, error) {
	switch provider := conn.GetConnection().(type) {
	case *toolquery.ToolConnection_Prometheus:
		return NewPrometheusProvider(provider.Prometheus), nil
	case *toolquery.ToolConnection_Datadog:
		return NewDatadogProvider(provider.Datadog), nil
	case *toolquery.ToolConnection_Dynatrace:
		return NewDynatraceProvider(provider.Dynatrace), nil
	case *toolquery.ToolConnection_Cloudwatch:
		return NewCloudwatchProvider(provider.Cloudwatch), nil
	case *toolquery.ToolConnection_Azure:
		return NewAzureProvider(provider.Azure)
	default:
		return nil, nil
	}
}

type LogsProvider interface {
	Logs(ctx context.Context, input *toolquery.LogsQueryInput) (*toolquery.LogsQueryOutput, error)
	LogAggregate(ctx context.Context, input *toolquery.LogAggregateInput) (*toolquery.LogAggregateOutput, error)
}

func newLogsProvider(conn *toolquery.ToolConnection) (LogsProvider, error) {
	switch provider := conn.GetConnection().(type) {
	case *toolquery.ToolConnection_Elastic:
		return NewElasticProvider(provider.Elastic)
	case *toolquery.ToolConnection_Opensearch:
		return NewOpensearchProvider(provider.Opensearch)
	case *toolquery.ToolConnection_Loki:
		return NewLokiProvider(provider.Loki), nil
	case *toolquery.ToolConnection_Datadog:
		return NewDatadogProvider(provider.Datadog), nil
	case *toolquery.ToolConnection_Dynatrace:
		return NewDynatraceProvider(provider.Dynatrace), nil
	case *toolquery.ToolConnection_Splunk:
		return NewSplunkProvider(provider.Splunk), nil
	case *toolquery.ToolConnection_Cloudwatch:
		return NewCloudwatchProvider(provider.Cloudwatch), nil
	case *toolquery.ToolConnection_Azure:
		return NewAzureProvider(provider.Azure)
	case *toolquery.ToolConnection_VictoriaLogs:
		return NewVictoriaLogsProvider(provider.VictoriaLogs), nil
	default:
		return nil, nil
	}
}

type TracesProvider interface {
	Traces(ctx context.Context, input *toolquery.TracesQueryInput) (*toolquery.TracesQueryOutput, error)
	TraceFacets(ctx context.Context, input *toolquery.TraceFacetsInput) (*toolquery.TraceFacetsOutput, error)
}

func newTracesProvider(conn *toolquery.ToolConnection) TracesProvider {
	switch provider := conn.GetConnection().(type) {
	case *toolquery.ToolConnection_Tempo:
		return NewTempoProvider(provider.Tempo)
	case *toolquery.ToolConnection_Jaeger:
		return NewJaegerProvider(provider.Jaeger)
	case *toolquery.ToolConnection_Datadog:
		return NewDatadogProvider(provider.Datadog)
	case *toolquery.ToolConnection_Dynatrace:
		return NewDynatraceProvider(provider.Dynatrace)
	default:
		return nil
	}
}

type Provider interface {
	Metrics(ctx context.Context, input *toolquery.MetricsQueryInput) (*toolquery.MetricsQueryOutput, error)
	MetricsProvider
	LogsProvider
	TracesProvider
}

type toolProvider struct {
	metrics MetricsProvider
	logs    LogsProvider
	traces  TracesProvider
}

func (p *toolProvider) Metrics(ctx context.Context, input *toolquery.MetricsQueryInput) (*toolquery.MetricsQueryOutput, error) {
	output, err := p.MetricsSeries(ctx, input)
	if err != nil {
		return nil, err
	}

	return series.Flatten(output), nil
}

func (p *toolProvider) MetricsSeries(ctx context.Context, input *toolquery.MetricsQueryInput) (*toolquery.MetricsSeriesOutput, error) {
	if p.metrics == nil {
		return nil, ErrUnsupportedOperation
	}

	output, err := p.metrics.MetricsSeries(ctx, input)
	if err != nil {
		return nil, err
	}

	return series.Bound(output), nil
}

func (p *toolProvider) MetricsSearch(ctx context.Context, input *toolquery.MetricsSearchInput) (*toolquery.MetricsSearchOutput, error) {
	if p.metrics == nil {
		return nil, ErrUnsupportedOperation
	}

	return p.metrics.MetricsSearch(ctx, input)
}

func (p *toolProvider) MetricsLabelSearch(ctx context.Context, input *toolquery.MetricsLabelSearchInput) (*toolquery.MetricsLabelSearchOutput, error) {
	if p.metrics == nil {
		return nil, ErrUnsupportedOperation
	}

	return p.metrics.MetricsLabelSearch(ctx, input)
}

func (p *toolProvider) Logs(ctx context.Context, input *toolquery.LogsQueryInput) (*toolquery.LogsQueryOutput, error) {
	if p.logs == nil {
		return nil, ErrUnsupportedOperation
	}

	return p.logs.Logs(ctx, input)
}

func (p *toolProvider) LogAggregate(ctx context.Context, input *toolquery.LogAggregateInput) (*toolquery.LogAggregateOutput, error) {
	if p.logs == nil {
		return nil, ErrUnsupportedOperation
	}

	return p.logs.LogAggregate(ctx, input)
}

func (p *toolProvider) Traces(ctx context.Context, input *toolquery.TracesQueryInput) (*toolquery.TracesQueryOutput, error) {
	if p.traces == nil {
		return nil, ErrUnsupportedOperation
	}

	return p.traces.Traces(ctx, input)
}

func (p *toolProvider) TraceFacets(ctx context.Context, input *toolquery.TraceFacetsInput) (*toolquery.TraceFacetsOutput, error) {
	if p.traces == nil {
		return nil, ErrUnsupportedOperation
	}

	return p.traces.TraceFacets(ctx, input)
}

func NewProvider(conn *toolquery.ToolConnection) (Provider, error) {
	logs, err := newLogsProvider(conn)
	if err != nil {
		return nil, err
	}

	metrics, err := newMetricsProvider(conn)
	if err != nil {
		return nil, err
	}

	return &toolProvider{
		metrics: metrics,
		logs:    logs,
		traces:  newTracesProvider(conn),
	}, nil
}
