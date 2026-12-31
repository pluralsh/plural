package tools

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/prometheus/client_golang/api"
	v1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	"github.com/samber/lo"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/pluralsh/plural/go/cloud-query/internal/proto/toolquery"
	"github.com/pluralsh/plural/go/cloud-query/internal/tools/client"
	"github.com/pluralsh/plural/go/cloud-query/internal/tools/series"
)

type PrometheusProvider struct {
	conn *toolquery.PrometheusConnection
}

func NewPrometheusProvider(conn *toolquery.PrometheusConnection) MetricsProvider {
	return &PrometheusProvider{conn: conn}
}

func (in *PrometheusProvider) newClient() (v1.API, error) {
	if len(in.conn.GetUrl()) == 0 {
		return nil, fmt.Errorf("%w: missing url", ErrInvalidArgument)
	}

	httpClient, err := client.NewPrometheusHTTPClient(in.conn)
	if err != nil {
		return nil, err
	}

	apiClient, err := api.NewClient(api.Config{
		Address: in.conn.GetUrl(),
		Client:  httpClient,
	})
	if err != nil {
		return nil, err
	}

	return v1.NewAPI(apiClient), nil
}

func (in *PrometheusProvider) MetricsSeries(ctx context.Context, input *toolquery.MetricsQueryInput) (*toolquery.MetricsSeriesOutput, error) {
	if in.conn == nil {
		return nil, fmt.Errorf("%w: prometheus connection is required", ErrInvalidArgument)
	}
	if input == nil || input.Query == "" {
		return nil, fmt.Errorf("%w: query is required", ErrInvalidArgument)
	}

	client, err := in.newClient()
	if err != nil {
		return nil, err
	}

	step, err := in.toStep(input)
	if err != nil {
		return nil, err
	}
	start, end := normalizeRange(
		input.GetRange().GetStart().AsTime(),
		input.GetRange().GetEnd().AsTime(),
		step,
	)

	value, _, err := client.QueryRange(ctx, input.Query, v1.Range{
		Start: start,
		End:   end,
		Step:  step,
	})
	if err != nil {
		return nil, err
	}

	return in.toMetricsSeriesOutput(value)
}

func (in *PrometheusProvider) MetricsSearch(ctx context.Context, input *toolquery.MetricsSearchInput) (*toolquery.MetricsSearchOutput, error) {
	if in.conn == nil {
		return nil, fmt.Errorf("%w: prometheus connection is required", ErrInvalidArgument)
	}

	client, err := in.newClient()
	if err != nil {
		return nil, err
	}

	// Use the Prometheus v1 client to fetch metric names over a recent time window.
	end := time.Now()
	start := end.Add(-24 * time.Hour)
	query := strings.TrimSpace(input.GetQuery())

	// Filter server-side: backends apply the limit before returning values (VictoriaMetrics
	// returns an arbitrary subset), so filtering only the returned page misses matches.
	var matches []string
	if query != "" {
		matches = []string{metricNameSearchSelector(query)}
	}

	labelValues, _, err := client.LabelValues(ctx, model.MetricNameLabel, matches, start, end, v1.WithLimit(5000))
	if err != nil {
		return nil, err
	}

	if query != "" {
		labelValues = lo.Filter(labelValues, func(lv model.LabelValue, _ int) bool {
			return strings.Contains(strings.ToLower(string(lv)), strings.ToLower(query))
		})
	}

	if input.GetLimit() > 0 {
		labelValues = labelValues[:min(len(labelValues), int(input.GetLimit()))]
	}

	results := lo.Map(labelValues, func(lv model.LabelValue, _ int) *toolquery.MetricsSearchResult {
		return &toolquery.MetricsSearchResult{Name: string(lv)}
	})

	return &toolquery.MetricsSearchOutput{Metrics: results}, nil
}

func metricNameSearchSelector(query string) string {
	return fmt.Sprintf(`{__name__=~%q}`, "(?i).*"+regexp.QuoteMeta(query)+".*")
}

func (in *PrometheusProvider) MetricsLabelSearch(ctx context.Context, input *toolquery.MetricsLabelSearchInput) (*toolquery.MetricsLabelSearchOutput, error) {
	if in.conn == nil {
		return nil, fmt.Errorf("%w: prometheus connection is required", ErrInvalidArgument)
	}
	if input == nil || strings.TrimSpace(input.GetMetric()) == "" {
		return nil, fmt.Errorf("%w: metric is required", ErrInvalidArgument)
	}

	client, err := in.newClient()
	if err != nil {
		return nil, err
	}

	start, end := metricsLabelSearchRange(input)
	limit := metricsLabelSearchLimit(input.GetLimit())
	matches := []string{fmt.Sprintf(`{__name__=%q}`, strings.TrimSpace(input.GetMetric()))}

	label := strings.TrimSpace(input.GetLabel())
	if label == "" {
		names, _, err := client.LabelNames(ctx, matches, start, end, v1.WithLimit(uint64(limit)))
		if err != nil {
			return nil, err
		}

		names = lo.Filter(names, func(name string, _ int) bool {
			return name != model.MetricNameLabel
		})

		return newMetricsLabelSearchOutput(names, input.GetQuery(), limit), nil
	}

	values, _, err := client.LabelValues(ctx, label, matches, start, end, v1.WithLimit(uint64(limit)))
	if err != nil {
		return nil, err
	}

	resultValues := lo.Map(values, func(value model.LabelValue, _ int) string {
		return string(value)
	})

	return newMetricsLabelSearchOutput(resultValues, input.GetQuery(), limit), nil
}

// toStep raises the requested step (30s by default) to the range's series.MinStep, since every step is a sample.
func (in *PrometheusProvider) toStep(input *toolquery.MetricsQueryInput) (time.Duration, error) {
	step := 30 * time.Second
	if len(input.GetStep()) > 0 {
		parsed, err := model.ParseDuration(input.GetStep())
		if err != nil {
			return time.Duration(0), fmt.Errorf("%w: invalid step duration: %s", ErrInvalidArgument, input.GetStep())
		}
		step = time.Duration(parsed)
	}

	return max(step, series.MinStep(input.GetRange().GetStart().AsTime(), input.GetRange().GetEnd().AsTime())), nil
}

func normalizeRange(start, end time.Time, step time.Duration) (time.Time, time.Time) {
	if step <= 0 {
		return start, end
	}
	return floorTime(start, step), ceilTime(end, step)
}

func floorTime(timestamp time.Time, step time.Duration) time.Time {
	nanos := timestamp.UnixNano()
	remainder := nanos % step.Nanoseconds()
	if remainder < 0 {
		remainder += step.Nanoseconds()
	}
	return time.Unix(0, nanos-remainder).UTC()
}

func ceilTime(timestamp time.Time, step time.Duration) time.Time {
	nanos := timestamp.UnixNano()
	remainder := nanos % step.Nanoseconds()
	if remainder < 0 {
		remainder += step.Nanoseconds()
	}
	if remainder == 0 {
		return timestamp.UTC()
	}
	return time.Unix(0, nanos+step.Nanoseconds()-remainder).UTC()
}

func (in *PrometheusProvider) toMetricsSeriesOutput(value model.Value) (*toolquery.MetricsSeriesOutput, error) {
	matrix, ok := value.(model.Matrix)
	if !ok {
		return nil, fmt.Errorf("unexpected prometheus result type %T", value)
	}

	output := make([]*toolquery.MetricSeries, 0, len(matrix))
	for _, stream := range matrix {
		if len(stream.Values) == 0 {
			continue
		}

		labels := make(map[string]string, len(stream.Metric))
		for k, v := range stream.Metric {
			if k == model.MetricNameLabel {
				continue
			}
			labels[string(k)] = string(v)
		}

		samples := make([]*toolquery.MetricSample, 0, len(stream.Values))
		for _, sample := range stream.Values {
			ts := time.Unix(0, int64(sample.Timestamp)*int64(time.Millisecond))
			samples = append(samples, &toolquery.MetricSample{
				Timestamp: timestamppb.New(ts),
				Value:     float64(sample.Value),
			})
		}

		output = append(output, &toolquery.MetricSeries{
			Name:    string(stream.Metric[model.MetricNameLabel]),
			Labels:  labels,
			Samples: samples,
		})
	}

	return &toolquery.MetricsSeriesOutput{Series: output}, nil
}
