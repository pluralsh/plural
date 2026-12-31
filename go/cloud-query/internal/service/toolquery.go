package service

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/cloud-query/internal/log"
	"github.com/pluralsh/plural/go/cloud-query/internal/proto/toolquery"
	"github.com/pluralsh/plural/go/cloud-query/internal/tools"
	lambdatools "github.com/pluralsh/plural/go/cloud-query/internal/tools/lambda"
	luatools "github.com/pluralsh/plural/go/cloud-query/internal/tools/lua"
)

// ToolQueryService implements the toolquery.ToolQueryServer interface.
type ToolQueryService struct {
	toolquery.UnimplementedToolQueryServer
}

// Install registers the ToolQuery service with the gRPC server.
func (in *ToolQueryService) Install(server *grpc.Server) {
	klog.V(log.LogLevelVerbose).InfoS("registering service", "service", "ToolQueryService")
	toolquery.RegisterToolQueryServer(server, in)
}

// NewToolQueryService creates a new instance of the ToolQuery server.
func NewToolQueryService() Service {
	return &ToolQueryService{}
}

func (in *ToolQueryService) Metrics(ctx context.Context, input *toolquery.MetricsQueryInput) (*toolquery.MetricsQueryOutput, error) {
	if input == nil {
		return nil, status.Error(codes.InvalidArgument, "input is required")
	}

	if err := in.validateInput(input.GetConnection(), input.GetQuery(), input.GetRange()); err != nil {
		return nil, err
	}

	provider, err := tools.NewProvider(input.GetConnection())
	if err != nil {
		return nil, in.mapError("metrics", err)
	}

	output, err := provider.Metrics(ctx, input)
	if err != nil {
		return nil, in.mapError("metrics", err)
	}

	return output, nil
}

func (in *ToolQueryService) MetricsSeries(ctx context.Context, input *toolquery.MetricsQueryInput) (*toolquery.MetricsSeriesOutput, error) {
	if input == nil {
		return nil, status.Error(codes.InvalidArgument, "input is required")
	}

	if err := in.validateInput(input.GetConnection(), input.GetQuery(), input.GetRange()); err != nil {
		return nil, err
	}

	provider, err := tools.NewProvider(input.GetConnection())
	if err != nil {
		return nil, in.mapError("metrics_series", err)
	}

	output, err := provider.MetricsSeries(ctx, input)
	if err != nil {
		return nil, in.mapError("metrics_series", err)
	}

	return output, nil
}

func (in *ToolQueryService) MetricsSearch(ctx context.Context, input *toolquery.MetricsSearchInput) (*toolquery.MetricsSearchOutput, error) {
	if input == nil {
		return nil, status.Error(codes.InvalidArgument, "input is required")
	}

	if err := in.validateSearchInput(input.GetConnection()); err != nil {
		return nil, err
	}

	provider, err := tools.NewProvider(input.GetConnection())
	if err != nil {
		return nil, in.mapError("metrics_search", err)
	}

	output, err := provider.MetricsSearch(ctx, input)
	if err != nil {
		return nil, in.mapError("metrics_search", err)
	}

	return output, nil
}

func (in *ToolQueryService) MetricsLabelSearch(ctx context.Context, input *toolquery.MetricsLabelSearchInput) (*toolquery.MetricsLabelSearchOutput, error) {
	if input == nil {
		return nil, status.Error(codes.InvalidArgument, "input is required")
	}

	if err := in.validateSearchInput(input.GetConnection()); err != nil {
		return nil, err
	}
	if input.GetRange() != nil {
		if err := in.validateTimeRange(input.GetRange()); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(input.GetMetric()) == "" {
		return nil, status.Error(codes.InvalidArgument, "metric is required")
	}

	provider, err := tools.NewProvider(input.GetConnection())
	if err != nil {
		return nil, in.mapError("metrics_label_search", err)
	}

	output, err := provider.MetricsLabelSearch(ctx, input)
	if err != nil {
		return nil, in.mapError("metrics_label_search", err)
	}

	return output, nil
}

func (in *ToolQueryService) Logs(ctx context.Context, input *toolquery.LogsQueryInput) (*toolquery.LogsQueryOutput, error) {
	if input == nil {
		return nil, status.Error(codes.InvalidArgument, "input is required")
	}

	if err := in.validateLogsInput(input.GetConnection(), input.GetQuery(), input.GetRange()); err != nil {
		return nil, err
	}
	provider, err := tools.NewProvider(input.GetConnection())
	if err != nil {
		return nil, in.mapError("logs", err)
	}

	output, err := provider.Logs(ctx, input)
	if err != nil {
		return nil, in.mapError("logs", err)
	}

	return output, nil
}

func (in *ToolQueryService) LogAggregate(ctx context.Context, input *toolquery.LogAggregateInput) (*toolquery.LogAggregateOutput, error) {
	if input == nil {
		return nil, status.Error(codes.InvalidArgument, "input is required")
	}

	if err := in.validateLogsInput(input.GetConnection(), input.GetQuery(), input.GetRange()); err != nil {
		return nil, err
	}
	if err := validateBucketSize(input.GetBucketSize()); err != nil {
		return nil, err
	}

	provider, err := tools.NewProvider(input.GetConnection())
	if err != nil {
		return nil, in.mapError("log_aggregate", err)
	}

	output, err := provider.LogAggregate(ctx, input)
	if err != nil {
		return nil, in.mapError("log_aggregate", err)
	}

	return output, nil
}

func (in *ToolQueryService) Traces(ctx context.Context, input *toolquery.TracesQueryInput) (*toolquery.TracesQueryOutput, error) {
	if input == nil {
		return nil, status.Error(codes.InvalidArgument, "input is required")
	}

	if err := in.validateTracesInput(input); err != nil {
		return nil, err
	}

	provider, err := tools.NewProvider(input.GetConnection())
	if err != nil {
		return nil, in.mapError("traces", err)
	}

	output, err := provider.Traces(ctx, input)
	if err != nil {
		return nil, in.mapError("traces", err)
	}

	return output, nil
}

func (in *ToolQueryService) TraceFacets(ctx context.Context, input *toolquery.TraceFacetsInput) (*toolquery.TraceFacetsOutput, error) {
	if input == nil {
		return nil, status.Error(codes.InvalidArgument, "input is required")
	}
	if err := in.validateSearchInput(input.GetConnection()); err != nil {
		return nil, err
	}
	if input.GetRange() != nil {
		if err := in.validateTimeRange(input.GetRange()); err != nil {
			return nil, err
		}
	}

	provider, err := tools.NewProvider(input.GetConnection())
	if err != nil {
		return nil, in.mapError("trace_facets", err)
	}

	output, err := provider.TraceFacets(ctx, input)
	if err != nil {
		return nil, in.mapError("trace_facets", err)
	}

	return output, nil
}

// validateTracesInput accepts structured filters in place of a native query.
func (in *ToolQueryService) validateTracesInput(input *toolquery.TracesQueryInput) error {
	if !tools.HasTraceFilters(input.GetFilters()) {
		return in.validateInput(input.GetConnection(), input.GetQuery(), input.GetRange())
	}

	if err := in.validateSearchInput(input.GetConnection()); err != nil {
		return err
	}
	if input.GetConnection().GetDynatrace() != nil || strings.TrimSpace(input.GetFilters().GetTraceId()) != "" {
		return nil
	}

	return in.validateTimeRange(input.GetRange())
}

func (in *ToolQueryService) InvokeLambda(ctx context.Context, input *toolquery.InvokeLambdaInput) (*toolquery.InvokeLambdaOutput, error) {
	if input == nil {
		return nil, status.Error(codes.InvalidArgument, "input is required")
	}
	if input.GetConnection() == nil {
		return nil, status.Error(codes.InvalidArgument, "connection is required")
	}
	if strings.TrimSpace(input.GetIdentifier()) == "" {
		return nil, status.Error(codes.InvalidArgument, "identifier is required")
	}

	payload := strings.TrimSpace(input.GetPayloadJson())
	if payload == "" {
		payload = "{}"
	}
	if !json.Valid([]byte(payload)) {
		return nil, status.Error(codes.InvalidArgument, "payload_json must be valid json")
	}

	provider, err := lambdatools.NewProvider(input.GetConnection())
	if err != nil {
		return nil, in.mapLambdaError("invoke_lambda", err)
	}

	output, err := provider.Invoke(ctx, lambdatools.InvocationInput{
		Identifier: input.GetIdentifier(),
		Payload:    []byte(payload),
	})
	if err != nil {
		return nil, in.mapLambdaError("invoke_lambda", err)
	}

	return &toolquery.InvokeLambdaOutput{
		Result: output.Result,
		Error:  output.Error,
	}, nil
}

func (in *ToolQueryService) RunLua(ctx context.Context, input *toolquery.RunLuaInput) (*toolquery.RunLuaOutput, error) {
	if input == nil {
		return nil, status.Error(codes.InvalidArgument, "input is required")
	}
	if strings.TrimSpace(input.GetScript()) == "" {
		return nil, status.Error(codes.InvalidArgument, "script is required")
	}

	output, err := luatools.Run(ctx, luatools.RunInput{
		Script: input.GetScript(),
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "lua execution failed: %v", err)
	}

	return &toolquery.RunLuaOutput{
		ResultJson: output.ResultJSON,
	}, nil
}

func (in *ToolQueryService) validateInput(connection *toolquery.ToolConnection, query string, timeRange *toolquery.TimeRange) error {
	if err := in.validateSearchInput(connection); err != nil {
		return err
	}

	if len(query) == 0 {
		return status.Error(codes.InvalidArgument, "query is required")
	}

	if connection.GetDynatrace() != nil {
		// skip time range validation for dynatrace as it is not required
		return nil
	}

	return in.validateTimeRange(timeRange)
}

func (in *ToolQueryService) validateLogsInput(connection *toolquery.ToolConnection, _ string, timeRange *toolquery.TimeRange) error {
	if err := in.validateSearchInput(connection); err != nil {
		return err
	}

	if connection.GetDynatrace() != nil {
		return nil
	}

	return in.validateTimeRange(timeRange)
}

var goDurationSyntax = regexp.MustCompile(`^[+-]?(?:(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:ns|us|µs|μs|ms|s|m|h))+$`)

const maxGoDuration = time.Duration(1<<63 - 1)

func validateBucketSize(value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return status.Error(codes.InvalidArgument, "bucket_size is required")
	}

	bucketSize, err := time.ParseDuration(value)
	if err != nil {
		if goDurationSyntax.MatchString(value) {
			return status.Errorf(
				codes.InvalidArgument,
				"bucket_size exceeds this endpoint's maximum duration of %s; got %q",
				maxGoDuration,
				value,
			)
		}

		return status.Errorf(
			codes.InvalidArgument,
			"bucket_size must use Go duration syntax (for example 30s, 5m, or 2h; supported units are ns, us, µs/μs, ms, s, m, and h); got %q: %v",
			value,
			err,
		)
	}
	if bucketSize <= 0 {
		return status.Errorf(
			codes.InvalidArgument,
			"bucket_size must be greater than zero; got %q",
			value,
		)
	}

	return nil
}

func (in *ToolQueryService) validateSearchInput(connection *toolquery.ToolConnection) error {
	if connection == nil {
		return status.Error(codes.InvalidArgument, "connection is required")
	}

	return nil
}

func (in *ToolQueryService) validateTimeRange(timeRange *toolquery.TimeRange) error {
	if timeRange == nil {
		return status.Error(codes.InvalidArgument, "time range is required")
	}

	if timeRange.GetStart() == nil || timeRange.GetEnd() == nil {
		return status.Error(codes.InvalidArgument, "start and end times are required")
	}

	from := timeRange.GetStart().AsTime()
	to := timeRange.GetEnd().AsTime()

	if from.After(to) {
		return status.Error(codes.InvalidArgument, "start time must be before end time")
	}

	return nil
}

func (in *ToolQueryService) mapError(operation string, err error) error {
	switch {
	case errors.Is(err, tools.ErrUnsupportedOperation):
		return status.Errorf(codes.Unimplemented, "%s not supported for this provider", operation)
	case errors.Is(err, tools.ErrInvalidArgument):
		return status.Errorf(codes.InvalidArgument, "%s provider error: %v", operation, err)
	default:
		return status.Errorf(codes.Internal, "%s failed: %v", operation, err)
	}
}

func (in *ToolQueryService) mapLambdaError(operation string, err error) error {
	switch {
	case errors.Is(err, tools.ErrUnsupportedOperation):
		return status.Errorf(codes.Unimplemented, "%s not supported for this provider", operation)
	case errors.Is(err, tools.ErrInvalidArgument):
		return status.Errorf(codes.InvalidArgument, "%s provider error: %v", operation, err)
	default:
		return status.Errorf(codes.Internal, "%s failed: %v", operation, err)
	}
}
