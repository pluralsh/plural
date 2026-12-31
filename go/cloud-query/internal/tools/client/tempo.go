package client

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"resty.dev/v3"

	"github.com/pluralsh/plural/go/cloud-query/internal/tools/datasource"
)

type TempoSearchResponse struct {
	Traces []struct {
		TraceID string `json:"traceID"`
	} `json:"traces"`
}

type TempoClient struct {
	*resty.Client

	baseUrl string
}

func (in *TempoClient) Search(ctx context.Context, query, start, end, limit string) (*TempoSearchResponse, error) {
	var resp TempoSearchResponse
	response, err := in.R().
		SetContext(ctx).
		SetQueryString(in.searchParams(query, start, end, limit).Encode()).
		SetResult(&resp).
		Get(in.searchEndpoint())
	if err != nil {
		return nil, err
	}
	if response.IsError() {
		return nil, fmt.Errorf("tempo search failed: status=%d body=%s", response.StatusCode(), response.String())
	}

	return &resp, nil
}

func (in *TempoClient) Trace(ctx context.Context, traceID string) (*datasource.TempoTraceResponse, error) {
	var resp datasource.TempoTraceResponse
	response, err := in.R().
		SetContext(ctx).
		SetResult(&resp).
		Get(in.traceEndpoint(traceID))
	if err != nil {
		return nil, err
	}
	if response.IsError() {
		return nil, fmt.Errorf("tempo trace fetch failed: status=%d body=%s", response.StatusCode(), response.String())
	}

	return &resp, nil
}

type TempoTagsResponse struct {
	Scopes []struct {
		Name string   `json:"name"`
		Tags []string `json:"tags"`
	} `json:"scopes"`
}

type TempoTagValuesResponse struct {
	TagValues []struct {
		Value string `json:"value"`
	} `json:"tagValues"`
}

// Tags lists attribute names, scoped to traces matching a TraceQL query.
func (in *TempoClient) Tags(ctx context.Context, query, start, end string) (*TempoTagsResponse, error) {
	var resp TempoTagsResponse
	if err := in.getTagsAPI(ctx, "/api/v2/search/tags", query, start, end, &resp); err != nil {
		return nil, err
	}

	return &resp, nil
}

// TagValues lists values of a TraceQL attribute, e.g. `resource.service.name`.
func (in *TempoClient) TagValues(ctx context.Context, tag, query, start, end string) (*TempoTagValuesResponse, error) {
	var resp TempoTagValuesResponse
	path := "/api/v2/search/tag/" + url.PathEscape(tag) + "/values"
	if err := in.getTagsAPI(ctx, path, query, start, end, &resp); err != nil {
		return nil, err
	}

	return &resp, nil
}

func (in *TempoClient) getTagsAPI(ctx context.Context, path, query, start, end string, result any) error {
	params := url.Values{}
	if query != "" {
		params.Set("q", query)
	}
	if start != "" && end != "" {
		params.Set("start", start)
		params.Set("end", end)
	}

	response, err := in.R().
		SetContext(ctx).
		SetQueryString(params.Encode()).
		SetResult(result).
		Get(strings.TrimSuffix(in.baseUrl, "/") + path)
	if err != nil {
		return err
	}
	if response.IsError() {
		return fmt.Errorf("tempo tag search failed: status=%d body=%s", response.StatusCode(), response.String())
	}

	return nil
}

func (in *TempoClient) searchEndpoint() string {
	return strings.TrimSuffix(in.baseUrl, "/") + "/api/search"
}

func (in *TempoClient) traceEndpoint(traceID string) string {
	return strings.TrimSuffix(in.baseUrl, "/") + "/api/traces/" + traceID
}

func (in *TempoClient) searchParams(query, start, end, limit string) url.Values {
	params := url.Values{
		"q":     {query},
		"start": {start},
		"end":   {end},
	}

	if len(limit) > 0 {
		params.Add("limit", limit)
	}

	return params
}

func NewTempoClient(baseUrl, token, username, password, tenantID string) *TempoClient {
	client := resty.New()

	if len(token) > 0 {
		client.SetAuthToken(token)
		client.SetAuthScheme("Bearer")
	} else if len(username) > 0 && len(password) > 0 {
		client.SetBasicAuth(username, password)
	}

	if len(tenantID) > 0 {
		client.SetHeader("X-Scope-OrgID", tenantID)
	}

	return &TempoClient{Client: client, baseUrl: baseUrl}
}
