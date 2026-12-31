package scm

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/pluralsh/plural/go/deployment-operator/internal/utils"
	"golang.org/x/net/http/httpproxy"
)

// PRState is the state of a pull request.
type PRState string

const (
	PRStateOpen   PRState = "open"
	PRStateClosed PRState = "closed"
	PRStateMerged PRState = "merged"
)

// PRDetails is the live state of a pull request fetched directly from the SCM provider.
type PRDetails struct {
	Title    string
	Body     string
	HeadRef  string  // source branch of the PR (e.g. "feat/my-branch")
	State    PRState // PRStateOpen, PRStateClosed, PRStateMerged
	Comments []PRComment
	CIChecks []CICheck
}

// PRCommentType distinguishes top-level issue comments, inline review comments,
// and pull request review summaries.
type PRCommentType string

const (
	PRCommentTypeIssue         PRCommentType = "issue"
	PRCommentTypeReview        PRCommentType = "review"
	PRCommentTypeReviewSummary PRCommentType = "review_summary"
)

// PRComment is a single review or issue comment on the PR.
type PRComment struct {
	// ID is the numeric provider comment ID
	ID string
	// Type routes react API calls for comments that support reactions. Review
	// summaries are included for context but are not reactable through GitHub's
	// comment reaction endpoints.
	Type      PRCommentType
	Author    string
	Body      string
	CreatedAt time.Time
	// FilePath and line fields normalize the location of an inline review
	// comment across SCM providers. Line is the last line of the comment range;
	// StartLine is zero for a single-line comment.
	FilePath  string
	StartLine int
	Line      int
}

// ReactableID returns a composite key that encodes both the comment type and
// numeric ID e.g. "issue:123456" or "review:789012".
// This is the value the agent should pass to the reactToComment MCP tool.
func (c PRComment) ReactableID() string {
	return string(c.Type) + ":" + c.ID
}

func (c PRComment) Reactable() bool {
	switch c.Type {
	case PRCommentTypeIssue, PRCommentTypeReview:
		return true
	default:
		return false
	}
}

// Location returns a concise, human-readable location for an inline comment.
// It is empty for top-level comments and for providers that do not return a
// usable diff location.
func (c PRComment) Location() string {
	if c.FilePath == "" || c.Line <= 0 {
		return ""
	}
	if c.StartLine > 0 && c.StartLine < c.Line {
		return fmt.Sprintf("%s:%d-%d", c.FilePath, c.StartLine, c.Line)
	}
	return fmt.Sprintf("%s:%d", c.FilePath, c.Line)
}

// CICheckStatus values for CICheck.Status.
const (
	CICheckStatusQueued     = "queued"
	CICheckStatusInProgress = "in_progress"
	CICheckStatusCompleted  = "completed"
)

// CICheckConclusion values for CICheck.Conclusion.
const (
	CICheckConclusionSuccess   = "success"
	CICheckConclusionFailure   = "failure"
	CICheckConclusionNeutral   = "neutral"
	CICheckConclusionCancelled = "cancelled"
	CICheckConclusionSkipped   = "skipped"
)

// CICheck is a single CI check run or commit status.
type CICheck struct {
	Name       string
	Status     string // "queued", "in_progress", "completed"
	Conclusion string // "success", "failure", "neutral", "cancelled", "skipped", "timed_out", ""
	// CheckRunID is the provider-specific ID used to fetch logs (GitHub check run ID).
	CheckRunID int64
}

// Pollable reports whether the PR is still open and should keep the babysit loop running.
func (d *PRDetails) Pollable() bool {
	return d != nil && d.State == PRStateOpen
}

// CommentReactState is the agent's work state conveyed as a GitHub reaction.
type CommentReactState string

const (
	// CommentReactStateWorking maps to (eyes) — agent is looking at it.
	CommentReactStateWorking CommentReactState = "working"
	// CommentReactStateComplete maps to (+1) — agent finished.
	CommentReactStateComplete CommentReactState = "complete"
)

// Client fetches live PR state directly from the SCM provider.
type Client interface {
	GetPRDetails(ctx context.Context, prURL string) (*PRDetails, error)
	// GetPRSummary fetches only PR metadata without sideloading comments or CI checks.
	GetPRSummary(ctx context.Context, prURL string) (*PRDetails, error)
	// GetCILogs fetches the log output for a single failed check run.
	// prURL is used to resolve owner/repo; checkRunID is from CICheck.CheckRunID.
	GetCILogs(ctx context.Context, prURL string, checkRunID int64) (string, error)
	// ReactToComment adds a reaction emoji to a PR comment.
	// reactableID is in the format "<type>:<numericID>" (from PRComment.ReactableID()).
	ReactToComment(ctx context.Context, prURL string, reactableID string, state CommentReactState) error
}

type ClientOption func(*clientOptions)

type clientOptions struct {
	proxyURL string
	noProxy  string
}

// WithHTTPProxy configures an HTTP proxy on the SCM provider clients without
// modifying process-wide proxy environment variables.
func WithHTTPProxy(proxyURL, noProxy string) ClientOption {
	return func(options *clientOptions) {
		options.proxyURL = strings.TrimSpace(proxyURL)
		options.noProxy = strings.TrimSpace(noProxy)
	}
}

// NewClient returns a provider-dispatching SCM client using token auth.
// The provider is inferred from the PR URL host.
func NewClient(token string, options ...ClientOption) Client {
	config := &clientOptions{}
	for _, option := range options {
		option(config)
	}

	return &dispatchClient{
		token:      token,
		httpClient: newHTTPClient(config),
	}
}

type dispatchClient struct {
	token      string
	httpClient *http.Client
}

func (d *dispatchClient) GetPRDetails(ctx context.Context, prURL string) (*PRDetails, error) {
	c, err := d.clientFor(prURL)
	if err != nil {
		return nil, err
	}
	return c.GetPRDetails(ctx, prURL)
}

func (d *dispatchClient) GetPRSummary(ctx context.Context, prURL string) (*PRDetails, error) {
	c, err := d.clientFor(prURL)
	if err != nil {
		return nil, err
	}
	return c.GetPRSummary(ctx, prURL)
}

func (d *dispatchClient) GetCILogs(ctx context.Context, prURL string, checkRunID int64) (string, error) {
	c, err := d.clientFor(prURL)
	if err != nil {
		return "", err
	}
	return c.GetCILogs(ctx, prURL, checkRunID)
}

func (d *dispatchClient) ReactToComment(ctx context.Context, prURL string, reactableID string, state CommentReactState) error {
	c, err := d.clientFor(prURL)
	if err != nil {
		return err
	}
	return c.ReactToComment(ctx, prURL, reactableID, state)
}

func (d *dispatchClient) clientFor(prURL string) (Client, error) {
	u, err := url.Parse(prURL)
	if err != nil {
		return nil, fmt.Errorf("invalid PR URL %q: %w", prURL, err)
	}
	httpClient := d.httpClient
	if httpClient == nil {
		httpClient = newHTTPClient(&clientOptions{})
	}
	host := strings.ToLower(u.Host)
	switch {
	case parseOK(func() error { _, _, err := parseGitLabMRURL(prURL); return err }):
		return newGitLabClient(d.token, host, httpClient), nil
	case parseOK(func() error { _, err := parseADOPRURL(prURL); return err }):
		return newAzureDevOpsClient(d.token, httpClient), nil
	case parseOK(func() error { _, _, _, err := parseDCPRURL(prURL); return err }):
		return newBitBucketClient(d.token, host, httpClient), nil
	case parseOK(func() error { _, _, _, err := parseCloudPRURL(prURL); return err }):
		return newBitBucketClient(d.token, host, httpClient), nil
	case parseOK(func() error { _, _, _, err := parseGitHubPRURL(prURL); return err }):
		return newGitHubClient(d.token, host, httpClient), nil
	default:
		return nil, fmt.Errorf("unsupported SCM host %q: only GitHub, GitLab, Bitbucket and Azure DevOps are supported", host)
	}
}

func newHTTPClient(options *clientOptions) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	if options.proxyURL != "" {
		proxy := (&httpproxy.Config{
			HTTPProxy:  options.proxyURL,
			HTTPSProxy: options.proxyURL,
			NoProxy:    options.noProxy,
		}).ProxyFunc()
		transport.Proxy = func(request *http.Request) (*url.URL, error) {
			return proxy(request.URL)
		}
	}

	return &http.Client{Transport: transport}
}

func parseOK(fn func() error) bool {
	return fn() == nil
}

// PRStateHash produces a stable dedup hash over one or more PRDetails.
// Comments are keyed "id:body" (edits are detected), CI checks by "name:conclusion".
// Both are sorted before hashing so insertion order never causes false positives.
func PRStateHash(details ...*PRDetails) (string, error) {
	type hashable struct {
		Title    string
		Body     string
		Comments []string
		CIChecks []string
	}
	all := make([]hashable, 0, len(details))
	for _, d := range details {
		if d == nil {
			continue
		}
		h := hashable{Title: d.Title, Body: d.Body}
		for _, c := range d.Comments {
			h.Comments = append(h.Comments, c.ReactableID()+":"+c.Body)
		}
		for _, ci := range d.CIChecks {
			h.CIChecks = append(h.CIChecks, ci.Name+":"+ci.Conclusion)
		}
		sort.Strings(h.Comments)
		sort.Strings(h.CIChecks)
		all = append(all, h)
	}
	return utils.HashObject(all)
}
