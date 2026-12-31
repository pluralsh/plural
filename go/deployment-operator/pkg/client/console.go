package client

import (
	"context"
	"math/rand"
	"net/http"
	"sync/atomic"
	"time"

	console "github.com/pluralsh/plural/go/client"
	pollycache "github.com/pluralsh/plural/go/polly/cache"

	"github.com/pluralsh/plural/go/deployment-operator/api/v1alpha1"
	"github.com/pluralsh/plural/go/deployment-operator/internal/helpers"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/federation"
	v1 "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/stackrun/v1"
)

const (
	myClusterCacheKey    = "my-cluster"
	myClusterCacheTTL    = time.Hour
	myClusterCacheJitter = 20 * time.Minute
)

type NamespaceVersion struct {
	Namespace string
	Version   string
	PartOf    string
}

type client struct {
	ctx            context.Context
	consoleClient  console.ConsoleClient
	url            string
	tokens         federation.TokenSource
	myClusterCache pollycache.Store[console.MyCluster]
	// set once the console is found not to have the REST ingest endpoints
	legacyIngest atomic.Bool
}

func (c *client) GetCredentials() (url, token string) {
	token, _ = c.tokens.Token(c.ctx)
	return c.url, token
}

// New creates a client which authenticates with a static token, ie a deploy token.
func New(url, token string) Client {
	return NewWithSource(url, federation.StaticToken(token))
}

// NewWithSource creates a client which authenticates with the current token of a source, so tokens which are renewed
// (see the federation package) never go stale.
func NewWithSource(url string, tokens federation.TokenSource) Client {
	client := &client{
		consoleClient: console.New(&http.Client{
			Transport: helpers.NewTokenSourceTransport(tokens),
		}, url, nil, console.PersistedQueryInterceptor),
		ctx:    context.Background(),
		url:    url,
		tokens: tokens,
	}

	client.myClusterCache = pollycache.NewCache[console.MyCluster](
		myClusterCacheTTL+time.Duration(rand.Int63n(int64(myClusterCacheJitter))),
		func(string) (*console.MyCluster, error) {
			return client.consoleClient.MyCluster(client.ctx)
		},
	)

	return client
}

type Client interface {
	GetCredentials() (url, token string)
	PingCluster(attributes console.ClusterPing) error
	Ping(vsn string) error
	// RegisterWorkloadIdentity tells the console the identity the operator gave a workload it is about to create
	RegisterWorkloadIdentity(attributes console.WorkloadIdentityAttributes) error
	RegisterRuntimeServices(svcs map[string]NamespaceVersion, deprecated []console.DeprecatedCustomResourceAttributes, serviceId *string, serviceMesh *console.ServiceMesh) error
	UpsertVirtualCluster(parentID string, attributes console.ClusterAttributes) (*console.GetClusterWithToken_Cluster, error)
	IsClusterExists(id string) (bool, error)
	GetCluster(id string) (*console.TinyClusterFragment, error)
	MyCluster() (*console.MyCluster, error)
	DetachCluster(id string) error
	GetClusterRestore(id string) (*console.ClusterRestoreFragment, error)
	UpdateClusterRestore(id string, attrs console.RestoreAttributes) (*console.ClusterRestoreFragment, error)
	SaveClusterBackup(attrs console.BackupAttributes) (*console.ClusterBackupFragment, error)
	GetClusterBackup(clusterID, namespace, name string) (*console.ClusterBackupFragment, error)
	GetServices(after *string, first *int64) (*console.PagedClusterServicesForAgent, error)
	GetService(id string) (*console.ServiceDeploymentForAgent, error)
	GetServiceDeploymentByHandle(cluster, name string) (*console.ServiceDeploymentExtended, error)
	GetServiceTarball(id string) ([]*console.GetServiceTarball_ServiceTarball, error)
	GetServiceDeploymentComponents(id string) (*console.GetServiceDeploymentComponents_ServiceDeployment, error)
	UpdateComponents(id, revisionID string, sha *string, components []*console.ComponentAttributes, errs []*console.ServiceErrorAttributes, metadata *console.ServiceMetadataAttributes) error
	UpdateServiceErrors(id string, errs []*console.ServiceErrorAttributes) error
	ParsePipelineGateCR(pgFragment *console.PipelineGateFragment, operatorNamespace string) (*v1alpha1.PipelineGate, error)
	GateExists(id string) bool
	GetClusterGate(id string) (*console.PipelineGateFragment, error)
	GetClusterGates(after *string, first *int64) (*console.PagedClusterGateIDs, error)
	UpdateGate(id string, attributes console.GateUpdateAttributes) error
	UpsertConstraints(constraints []console.PolicyConstraintAttributes) (*console.UpsertPolicyConstraints, error)
	GetNamespace(id string) (*console.ManagedNamespaceFragment, error)
	ListNamespaces(after *string, first *int64) (*console.ListClusterNamespaces_ClusterManagedNamespaces, error)
	GetStackRunBase(id string) (*v1.StackRun, error)
	GetStackRun(id string) (*console.StackRunMinimalFragment, error)
	GetStackRunApprovedAt(id string) (*console.GetStackRunApprovedAt_StackRun, error)
	GetStackRunStatus(id string) (*console.GetStackRunStatus_StackRun, error)
	AddStackRunLogs(id, logs string) error
	CompleteStackRun(id string, attributes console.StackRunAttributes) error
	UpdateStackRun(id string, attributes console.StackRunAttributes) error
	UpdateStackRunStep(id string, attributes console.RunStepAttributes) error
	ListClusterStackRuns(after *string, first *int64) (*console.ListClusterMinimalStacks_ClusterStackRuns, error)
	GetUser(email string) (*console.UserFragment, error)
	GetGroup(name string) (*console.GroupFragment, error)
	SaveUpgradeInsights(attributes []*console.UpgradeInsightAttributes, addons []*console.CloudAddonAttributes) (*console.SaveUpgradeInsights, error)
	UpsertVulnerabilityReports(vulnerabilities []*console.VulnerabilityReportAttributes) (*console.UpsertVulnerabilities, error)
	IngestClusterCost(attr console.CostIngestAttributes) (*console.IngestClusterCost, error)
	GetAgentRuntime(ctx context.Context, id string) (*console.AgentRuntimeFragment, error)
	IsAgentRuntimeExists(ctx context.Context, name, clusterID string) (bool, error)
	GetAgentRuntimeByName(ctx context.Context, name, clusterID string) (*console.AgentRuntimeFragment, error)
	UpsertAgentRuntime(ctx context.Context, attrs console.AgentRuntimeAttributes) (*console.AgentRuntimeFragment, error)
	DeleteAgentRuntime(ctx context.Context, id string) error
	ListAgentRuntime(ctx context.Context, after *string, first *int64, q *string, typeArg *console.AgentRuntimeType) (*console.ListAgentRuntimes_AgentRuntimes, error)
	ListAgentRuntimePendingRuns(ctx context.Context, id string, after *string, first *int64) (*console.ListAgentRuntimePendingRuns_AgentRuntime_PendingRuns, error)
	IsAgentRunExists(ctx context.Context, id string) (bool, error)
	GetAgentRun(ctx context.Context, id string) (*console.AgentRunFragment, error)
	DevboxAgentRunTurn(ctx context.Context, id, key, prompt string) (*console.ReconcileDevboxAgentRunTurn_DevboxAgentRunTurn, error)
	GetDevboxAgentRunSCM(ctx context.Context, id string) (*console.ScmCredentialFragment, error)
	GetAgentRunStatus(ctx context.Context, id string) (*console.AgentRunStatusFragment, error)
	GetAgentRunPending(ctx context.Context, id string) (*console.AgentRunPendingFragment, error)
	GetAgentRunCredentials(ctx context.Context, id string) (*console.AgentRunCredentialsFragment, error)
	GetAgentRunTodos(ctx context.Context, id string) ([]*console.AgentTodoFragment, error)
	CancelAgentRun(ctx context.Context, id string) error
	CreateAgentRun(ctx context.Context, runtimeID string, attrs console.AgentRunAttributes) (*console.AgentRunFragment, error)
	UpdateAgentRun(ctx context.Context, id string, attrs console.AgentRunStatusAttributes) (*console.AgentRunUpdateFragment, error)
	UpdateAgentRunAnalysis(ctx context.Context, runtimeID string, attrs console.AgentAnalysisAttributes) (*console.AgentRunBaseFragment, error)
	UpdateAgentRunTodos(ctx context.Context, id string, attrs []*console.AgentTodoAttributes) (*console.AgentRunBaseFragment, error)
	CreateAgentPullRequest(ctx context.Context, runID string, attrs console.AgentPullRequestAttributes) (*console.PullRequestFragment, error)
	AgentPrReview(ctx context.Context, runID string, attrs console.AgentPrReviewAttributes) (*console.PullRequestFragment, error)
	CreateAgentRunUpload(ctx context.Context, runID string, attrs console.AgentRunUploadAttributes) (*console.AgentRunUploadFragment, error)
	GetSentinelRunJob(id string) (*console.SentinelRunJobFragment, error)
	ListClusterSentinelRunJobs(after *string, first *int64) (*console.ListClusterSentinelRunJobs_ClusterSentinelRunJobs, error)
	UpdateSentinelRunJobStatus(id string, attr *console.SentinelRunJobUpdateAttributes) error
	CreateAgentMessage(ctx context.Context, runID string, attrs console.AgentMessageAttributes) (*console.CreateAgentMessage_CreateAgentMessage, error)
	UpdateAgentMessage(ctx context.Context, id string, attrs console.AgentMessageAttributes) (*console.UpdateAgentMessage_UpdateAgentMessage, error)
	AgentMessageOutput(ctx context.Context, attrs console.AgentMessageOutputAttributes) error
	Me() (*console.Me_Me, error)
	GetClusterByHandle(name string) (*console.TinyClusterFragment, error)
	CreateCluster(attrs console.ClusterAttributes) (*console.CreateCluster, error)
	GetDeployToken(clusterId, clusterName *string) (string, error)
	GetUserId(email string) (string, error)
	GetGroupId(name string) (string, error)
	UpdateCluster(id string, attrs console.ClusterUpdateAttributes) error
}
