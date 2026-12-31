package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/DataDog/datadog-api-client-go/v2/api/datadog"
	"github.com/DataDog/datadog-api-client-go/v2/api/datadogV1"
	"github.com/DataDog/datadog-api-client-go/v2/api/datadogV2"
	"github.com/samber/lo"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/pluralsh/plural/go/cloud-query/internal/proto/toolquery"
)

type DatadogProvider struct {
	conn *toolquery.DatadogConnection
}

func NewDatadogProvider(conn *toolquery.DatadogConnection) *DatadogProvider {
	return &DatadogProvider{conn: conn}
}

func (in *DatadogProvider) MetricsSeries(ctx context.Context, input *toolquery.MetricsQueryInput) (*toolquery.MetricsSeriesOutput, error) {
	if in.conn == nil {
		return nil, ErrInvalidArgument
	}
	if input == nil || input.Query == "" {
		return nil, ErrInvalidArgument
	}

	ctx, client, err := in.newDatadogClient(ctx, in.conn)
	if err != nil {
		return nil, err
	}

	api := datadogV1.NewMetricsApi(client)
	resp, _, err := api.QueryMetrics(
		ctx,
		input.GetRange().GetStart().AsTime().Unix(),
		input.GetRange().GetEnd().AsTime().Unix(),
		input.Query,
	)
	if err != nil {
		return nil, err
	}

	return in.toMetricsSeriesOutput(resp), nil
}

func (in *DatadogProvider) MetricsSearch(ctx context.Context, input *toolquery.MetricsSearchInput) (*toolquery.MetricsSearchOutput, error) {
	if in.conn == nil {
		return nil, ErrInvalidArgument
	}

	ctx, client, err := in.newDatadogClient(ctx, in.conn)
	if err != nil {
		return nil, err
	}

	api := datadogV1.NewMetricsApi(client)
	resp, _, err := api.ListMetrics(ctx, input.Query) //nolint:staticcheck // SA1019 ignore: ListMetrics is deprecated in Datadog API, but required here
	if err != nil {
		return nil, err
	}

	resultVals := resp.GetResults().Metrics
	if input.GetLimit() > 0 {
		resultVals = resultVals[:min(len(resultVals), int(input.GetLimit()))]
	}

	results := lo.Map(resultVals, func(name string, _ int) *toolquery.MetricsSearchResult {
		return &toolquery.MetricsSearchResult{Name: name}
	})

	return &toolquery.MetricsSearchOutput{Metrics: results}, nil
}

func (in *DatadogProvider) MetricsLabelSearch(ctx context.Context, input *toolquery.MetricsLabelSearchInput) (*toolquery.MetricsLabelSearchOutput, error) {
	if in.conn == nil {
		return nil, ErrInvalidArgument
	}
	if input == nil || strings.TrimSpace(input.GetMetric()) == "" {
		return nil, fmt.Errorf("%w: metric is required", ErrInvalidArgument)
	}

	ctx, client, err := in.newDatadogClient(ctx, in.conn)
	if err != nil {
		return nil, err
	}

	api := datadogV2.NewMetricsApi(client)
	resp, _, err := api.ListTagsByMetricName(ctx, strings.TrimSpace(input.GetMetric()))
	if err != nil {
		return nil, err
	}

	data := resp.GetData()
	attributes := data.GetAttributes()
	tags := attributes.GetTags()
	label := strings.TrimSpace(input.GetLabel())
	values := in.datadogMetricLabelNames(tags)
	if label != "" {
		values = in.datadogMetricLabelValues(tags, label)
	}

	return newMetricsLabelSearchOutput(values, input.GetQuery(), metricsLabelSearchLimit(input.GetLimit())), nil
}

func (in *DatadogProvider) toMetricsSeriesOutput(resp datadogV1.MetricsQueryResponse) *toolquery.MetricsSeriesOutput {
	output := make([]*toolquery.MetricSeries, 0, len(resp.GetSeries()))

	for _, series := range resp.GetSeries() {
		labels := in.tagsToLabels(series.TagSet)
		if len(labels) == 0 {
			if scope := series.GetScope(); scope != "" {
				labels = in.tagsToLabels(strings.Split(scope, ","))
			}
		}

		samples := make([]*toolquery.MetricSample, 0, len(series.Pointlist))
		for _, pair := range series.Pointlist {
			if len(pair) < 2 || pair[0] == nil || pair[1] == nil {
				continue
			}

			samples = append(samples, &toolquery.MetricSample{
				Timestamp: timestamppb.New(time.Unix(0, int64(*pair[0])*int64(time.Millisecond))),
				Value:     *pair[1],
			})
		}
		if len(samples) == 0 {
			continue
		}

		output = append(output, &toolquery.MetricSeries{
			Name:    series.GetMetric(),
			Labels:  labels,
			Samples: samples,
		})
	}

	return &toolquery.MetricsSeriesOutput{Series: output}
}

func (in *DatadogProvider) Logs(ctx context.Context, input *toolquery.LogsQueryInput) (*toolquery.LogsQueryOutput, error) {
	if in.conn == nil {
		return nil, ErrInvalidArgument
	}
	if input == nil {
		return nil, ErrInvalidArgument
	}

	ctx, client, err := in.newDatadogClient(ctx, in.conn)
	if err != nil {
		return nil, err
	}

	filter := datadogV2.NewLogsQueryFilter()
	filter.SetFrom(input.GetRange().GetStart().AsTime().UTC().Format(time.RFC3339Nano))
	filter.SetTo(input.GetRange().GetEnd().AsTime().UTC().Format(time.RFC3339Nano))
	filter.SetQuery(datadogLogsQueryWithFacets(defaultLogQuery(input.Query, "*"), input.GetFacets()))

	request := datadogV2.NewLogsListRequest()
	request.SetFilter(*filter)

	if input.GetLimit() > 0 {
		page := datadogV2.NewLogsListRequestPage()
		page.SetLimit(input.GetLimit())
		request.SetPage(*page)
	}

	api := datadogV2.NewLogsApi(client)
	resp, _, err := api.ListLogs(ctx, *datadogV2.NewListLogsOptionalParameters().WithBody(*request))
	if err != nil {
		return nil, err
	}

	return in.toLogsQueryOutput(resp), nil
}

func (in *DatadogProvider) LogAggregate(ctx context.Context, input *toolquery.LogAggregateInput) (*toolquery.LogAggregateOutput, error) {
	if in.conn == nil {
		return nil, ErrInvalidArgument
	}
	if input == nil {
		return nil, ErrInvalidArgument
	}

	ctx, client, err := in.newDatadogClient(ctx, in.conn)
	if err != nil {
		return nil, err
	}

	api := datadogV2.NewLogsApi(client)
	resp, _, err := api.AggregateLogs(ctx, *datadogLogAggregateRequest(input))
	if err != nil {
		return nil, err
	}

	return in.toLogAggregateOutput(resp)
}

func datadogLogAggregateRequest(input *toolquery.LogAggregateInput) *datadogV2.LogsAggregateRequest {
	filter := datadogV2.NewLogsQueryFilter()
	filter.SetFrom(input.GetRange().GetStart().AsTime().UTC().Format(time.RFC3339Nano))
	filter.SetTo(input.GetRange().GetEnd().AsTime().UTC().Format(time.RFC3339Nano))
	filter.SetQuery(datadogLogsQueryWithFacets(datadogAggregateQuery(defaultLogQuery(input.Query, "*"), input.GetOperator()), input.GetFacets()))

	compute := datadogV2.NewLogsCompute(datadogV2.LOGSAGGREGATIONFUNCTION_COUNT)
	compute.SetType(datadogV2.LOGSCOMPUTETYPE_TIMESERIES)
	compute.SetInterval(input.GetBucketSize())

	request := datadogV2.NewLogsAggregateRequest()
	request.SetFilter(*filter)
	request.SetCompute([]datadogV2.LogsCompute{*compute})
	return request
}

func datadogAggregateQuery(query string, queryOperator toolquery.LogQueryOperator) string {
	query = strings.TrimSpace(query)
	if queryOperator != toolquery.LogQueryOperator_LOG_QUERY_OPERATOR_OR ||
		strings.Contains(query, " AND ") ||
		strings.Contains(query, " OR ") {
		return query
	}

	terms := strings.Fields(query)
	if len(terms) < 2 {
		return query
	}
	return strings.Join(terms, " OR ")
}

func (in *DatadogProvider) toLogAggregateOutput(resp datadogV2.LogsAggregateResponse) (*toolquery.LogAggregateOutput, error) {
	buckets := make([]*toolquery.LogAggregateBucket, 0)
	data := resp.GetData()
	for _, bucket := range data.GetBuckets() {
		for _, compute := range bucket.GetComputes() {
			if compute.LogsAggregateBucketValueTimeseries == nil {
				continue
			}
			for _, point := range compute.LogsAggregateBucketValueTimeseries.Items {
				timestamp, err := time.Parse(time.RFC3339Nano, point.GetTime())
				if err != nil {
					return nil, err
				}
				buckets = append(buckets, &toolquery.LogAggregateBucket{
					Timestamp: timestamppb.New(timestamp),
					Count:     int64(point.GetValue()),
				})
			}
		}
	}

	return &toolquery.LogAggregateOutput{Buckets: buckets}, nil
}

func (in *DatadogProvider) toLogsQueryOutput(resp datadogV2.LogsListResponse) *toolquery.LogsQueryOutput {
	logs := make([]*toolquery.LogEntry, 0, len(resp.GetData()))

	for _, entry := range resp.GetData() {
		attributes := entry.GetAttributes()
		timestamp := attributes.GetTimestamp()
		if timestamp.IsZero() {
			timestamp = time.Now()
		}

		labels := in.tagsToLabels(attributes.Tags)
		if service := attributes.GetService(); service != "" {
			labels["service"] = service
		}
		if host := attributes.GetHost(); host != "" {
			labels["host"] = host
		}
		if status := attributes.GetStatus(); status != "" {
			labels["status"] = status
		}

		logs = append(logs, &toolquery.LogEntry{
			Timestamp: timestamppb.New(timestamp),
			Message:   attributes.GetMessage(),
			Labels:    labels,
		})
	}

	return &toolquery.LogsQueryOutput{Logs: logs}
}

func (in *DatadogProvider) Traces(ctx context.Context, input *toolquery.TracesQueryInput) (*toolquery.TracesQueryOutput, error) {
	if in.conn == nil {
		return nil, ErrInvalidArgument
	}
	if input == nil || (input.Query == "" && !HasTraceFilters(input.GetFilters())) {
		return nil, ErrInvalidArgument
	}

	query, err := toDatadogQuery(input.GetQuery(), input.GetFilters())
	if err != nil {
		return nil, err
	}

	return in.listSpans(ctx, query, input.GetRange(), input.GetLimit())
}

// TraceFacets counts spans per facet value with span analytics. Datadog has
// no API listing span attributes, so names are sampled from recent spans.
func (in *DatadogProvider) TraceFacets(ctx context.Context, input *toolquery.TraceFacetsInput) (*toolquery.TraceFacetsOutput, error) {
	if in.conn == nil || input == nil {
		return nil, ErrInvalidArgument
	}

	query, err := toDatadogQuery("", input.GetFilters())
	if err != nil {
		return nil, err
	}

	attribute := strings.TrimSpace(input.GetAttribute())
	if attribute == "" {
		output, err := in.listSpans(ctx, query, input.GetRange(), datadogSpanSampleSize)
		if err != nil {
			return nil, err
		}
		return facetValues(input, spanAttributeNames(output.GetSpans())), nil
	}

	ctx, client, err := in.newDatadogClient(ctx, in.conn)
	if err != nil {
		return nil, err
	}

	facet := datadogFacet(attribute)
	filter := in.spansFilter(query, input.GetRange())
	groupBy := datadogV2.NewSpansGroupBy(facet)
	groupBy.SetLimit(int64(traceFacetLimit(input)))

	attrs := datadogV2.NewSpansAggregateRequestAttributes()
	attrs.SetFilter(*filter)
	attrs.SetCompute([]datadogV2.SpansCompute{*datadogV2.NewSpansCompute(datadogV2.SPANSAGGREGATIONFUNCTION_COUNT)})
	attrs.SetGroupBy([]datadogV2.SpansGroupBy{*groupBy})

	data := datadogV2.NewSpansAggregateData()
	data.SetAttributes(*attrs)
	request := datadogV2.NewSpansAggregateRequest()
	request.SetData(*data)

	resp, _, err := datadogV2.NewSpansApi(client).AggregateSpans(ctx, *request)
	if err != nil {
		return nil, err
	}

	values := make([]*toolquery.TraceFacetValue, 0, len(resp.GetData()))
	for _, bucket := range resp.GetData() {
		bucketAttrs := bucket.GetAttributes()
		value, ok := bucketAttrs.GetBy()[facet]
		if !ok || value == nil {
			continue
		}

		facetValue := &toolquery.TraceFacetValue{Name: fmt.Sprint(value)}
		for _, compute := range bucketAttrs.GetComputes() {
			if compute.SpansAggregateBucketValueSingleNumber != nil {
				count := int64(*compute.SpansAggregateBucketValueSingleNumber)
				facetValue.Count = &count
				break
			}
		}
		values = append(values, facetValue)
	}

	return facetValues(input, values), nil
}

const datadogSpanSampleSize = 200

func (in *DatadogProvider) spansFilter(query string, timeRange *toolquery.TimeRange) *datadogV2.SpansQueryFilter {
	filter := datadogV2.NewSpansQueryFilter()
	if timeRange.GetStart() != nil && timeRange.GetEnd() != nil {
		filter.SetFrom(timeRange.GetStart().AsTime().UTC().Format(time.RFC3339Nano))
		filter.SetTo(timeRange.GetEnd().AsTime().UTC().Format(time.RFC3339Nano))
	}
	filter.SetQuery(query)

	return filter
}

func (in *DatadogProvider) listSpans(ctx context.Context, query string, timeRange *toolquery.TimeRange, limit int32) (*toolquery.TracesQueryOutput, error) {
	ctx, client, err := in.newDatadogClient(ctx, in.conn)
	if err != nil {
		return nil, err
	}

	attrs := datadogV2.NewSpansListRequestAttributes()
	attrs.SetFilter(*in.spansFilter(query, timeRange))

	if limit > 0 {
		page := datadogV2.NewSpansListRequestPage()
		page.SetLimit(limit)
		attrs.SetPage(*page)
	}

	sort := datadogV2.SPANSSORT_TIMESTAMP_ASCENDING
	attrs.SetSort(sort)

	data := datadogV2.NewSpansListRequestData()
	data.SetAttributes(*attrs)

	request := datadogV2.NewSpansListRequest()
	request.SetData(*data)

	api := datadogV2.NewSpansApi(client)
	resp, _, err := api.ListSpans(ctx, *request)
	if err != nil {
		return nil, err
	}

	return in.toTraceQueryOutput(resp), nil
}

func (in *DatadogProvider) toTraceQueryOutput(resp datadogV2.SpansListResponse) *toolquery.TracesQueryOutput {
	spans := make([]*toolquery.TraceSpan, 0, len(resp.GetData()))

	for _, span := range resp.GetData() {
		attributes := span.GetAttributes()
		startTime := attributes.GetStartTimestamp()
		endTime := attributes.GetEndTimestamp()
		if endTime.IsZero() {
			endTime = startTime
		}

		labels := in.tagsToLabels(attributes.Tags)
		if env := attributes.GetEnv(); env != "" {
			labels["env"] = env
		}
		if resource := attributes.GetResourceName(); resource != "" {
			labels["resource"] = resource
		}

		spans = append(spans, &toolquery.TraceSpan{
			TraceId:  attributes.GetTraceId(),
			SpanId:   attributes.GetSpanId(),
			ParentId: attributes.GetParentId(),
			Name:     attributes.GetResourceName(),
			Service:  attributes.GetService(),
			Start:    timestamppb.New(startTime),
			End:      timestamppb.New(endTime),
			Tags:     labels,
		})
	}

	return &toolquery.TracesQueryOutput{Spans: spans}
}

func (in *DatadogProvider) newDatadogClient(ctx context.Context, conn *toolquery.DatadogConnection) (context.Context, *datadog.APIClient, error) {
	if len(conn.GetApiKey()) == 0 {
		return ctx, nil, fmt.Errorf("%w: missing api key", ErrInvalidArgument)
	}
	keys := map[string]datadog.APIKey{
		"apiKeyAuth": {
			Key: conn.GetApiKey(),
		},
	}

	if len(conn.GetAppKey()) > 0 {
		keys["appKeyAuth"] = datadog.APIKey{
			Key: conn.GetAppKey(),
		}
	}

	ctx = context.WithValue(ctx, datadog.ContextAPIKeys, keys)

	configuration := datadog.NewConfiguration()
	client := datadog.NewAPIClient(configuration)

	return in.datadogWithSite(ctx, conn.GetSite()), client, nil
}

func (in *DatadogProvider) datadogWithSite(ctx context.Context, site string) context.Context {
	if len(site) == 0 {
		return ctx
	}

	return context.WithValue(ctx, datadog.ContextServerVariables, map[string]string{
		"site": site,
	})
}

func (in *DatadogProvider) tagsToLabels(tags []string) map[string]string {
	labels := make(map[string]string, len(tags))
	for _, tag := range tags {
		parts := strings.SplitN(tag, ":", 2)
		if len(parts) == 2 {
			labels[parts[0]] = parts[1]
		} else if len(parts) == 1 {
			labels[parts[0]] = ""
		}
	}
	return labels
}

func (in *DatadogProvider) datadogMetricLabelNames(tags []string) []string {
	labels := make([]string, 0, len(tags))
	for _, tag := range tags {
		key, _, _ := strings.Cut(tag, ":")
		labels = append(labels, key)
	}

	return labels
}

func (in *DatadogProvider) datadogMetricLabelValues(tags []string, label string) []string {
	values := make([]string, 0, len(tags))
	for _, tag := range tags {
		key, value, ok := strings.Cut(tag, ":")
		if ok && key == label {
			values = append(values, value)
		}
	}

	return values
}
