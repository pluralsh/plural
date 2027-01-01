defmodule Console.AI.Workbench.MCP.Toolset.Classify do
  @moduledoc """
  Static metadata about expanded workbench tools, for surfaces that need to reason about a
  tool before running it.

  The read-only set is an allowlist on purpose.  Anything not named here is treated as
  mutating, so a tool added later cannot silently show up on a read-only surface like the
  workbench MCP server without someone deciding that it should.
  """
  alias Console.AI.Tools.Agent.{ServiceComponent, Stack}
  alias Console.AI.Tools.Workbench.{DescribeComponent, Http, Infrastructure, Observability}
  alias Console.AI.Tools.Workbench.Filesystem
  alias Console.AI.Tools.Workbench.MCP, as: MCPTool
  alias Console.AI.Tools.Workbench.Observability.Plrl
  alias Console.AI.Tools.Workbench.Integration.{
    AzureDevops,
    Bitbucket,
    BitbucketDatacenter,
    Docker,
    Github,
    Gitlab,
    Jira,
    Pagerduty,
    Sentry,
    ServiceNow,
    Slack,
    Teams
  }
  alias Console.AI.Workbench.MCP.Toolset.Proxied
  alias Console.Schema.WorkbenchTool

  @observability [
    Observability.Metrics,
    Observability.MetricsSearch,
    Observability.MetricsLabelSearch,
    Observability.Logs,
    Observability.LogAggregate,
    Observability.Traces,
    Observability.TraceFacets,
    Observability.ExternalDashboard,
    Observability.ExternalDashboards,
    Observability.ExternalMonitor,
    Observability.ExternalMonitors,
    Plrl.Logs,
    Plrl.LogsAggregate,
    Plrl.LogLabels,
    Plrl.Metrics,
    Plrl.MetricsSearch,
    Plrl.MetricsLabelSearch,
    Infrastructure.PodLogs
  ]

  @metrics [
    Observability.Metrics,
    Observability.MetricsSearch,
    Observability.MetricsLabelSearch,
    Plrl.Metrics,
    Plrl.MetricsSearch,
    Plrl.MetricsLabelSearch
  ]

  @logs [
    Observability.Logs,
    Observability.LogAggregate,
    Plrl.Logs,
    Plrl.LogsAggregate,
    Plrl.LogLabels,
    Infrastructure.PodLogs
  ]

  @traces [Observability.Traces, Observability.TraceFacets]

  @infrastructure [
    Infrastructure.ApiDiscovery,
    Infrastructure.ApiSpec,
    Infrastructure.Cluster,
    Infrastructure.ClusterList,
    Infrastructure.ClusterTags,
    Infrastructure.Projects,
    Infrastructure.ServiceInspect,
    Infrastructure.StackList,
    Infrastructure.StackInspect,
    Infrastructure.StateSearch,
    Infrastructure.RawKubeGet,
    Infrastructure.RawKubeList,
    Infrastructure.Vulns,
    Infrastructure.CloudSchemas,
    Infrastructure.CloudTables,
    Infrastructure.RawCloudQuery,
    DescribeComponent,
    ServiceComponent,
    Stack
  ]

  @integration [
    AzureDevops.PullRequestRead,
    AzureDevops.WorkItemRead,
    Bitbucket.IssueRead,
    Bitbucket.PullRequestRead,
    BitbucketDatacenter.IssueRead,
    BitbucketDatacenter.PullRequestRead,
    Docker.FetchManifest,
    Docker.SearchTags,
    Github.GetCodeScanningAlert,
    Github.GetDependabotAlert,
    Github.GetLatestRelease,
    Github.GetReleaseByTag,
    Github.GetSecretScanningAlert,
    Github.GetTag,
    Github.IssueRead,
    Github.ListBranches,
    Github.ListCodeScanningAlerts,
    Github.ListDependabotAlerts,
    Github.ListIssues,
    Github.ListPullRequests,
    Github.ListReleases,
    Github.ListSecretScanningAlerts,
    Github.ListTags,
    Github.PullRequestRead,
    Github.SearchIssues,
    Github.SearchPullRequests,
    Github.SearchRepositories,
    Gitlab.IssueRead,
    Gitlab.MergeRequestRead,
    Jira.GetIssue,
    Jira.ListComments,
    Jira.ListIssues,
    Jira.ListTransitions,
    Pagerduty.GetIncident,
    Pagerduty.ListIncidentLogEntries,
    Pagerduty.ListIncidentNotes,
    Pagerduty.ListIncidents,
    Sentry.EventRead,
    Sentry.GetLatestIssueEvent,
    Sentry.IssueRead,
    Sentry.ListIssueEvents,
    Sentry.ListIssues,
    ServiceNow.GetRecord,
    ServiceNow.GetVariables,
    ServiceNow.ListComments,
    ServiceNow.ListRecords,
    ServiceNow.ListStates,
    Slack.FindChannelByName,
    Slack.ListChannels,
    Slack.ListMessages,
    Slack.ListUserGroups,
    Teams.ListChannelMessages,
    Teams.ListChannels,
    Teams.ListTeams,
    Teams.SearchGroups,
    Teams.SearchTeams,
    Teams.SearchUsers
  ]

  # mutating, so never in the readonly set, but filterable by category like the rest of the infrastructure tools
  @infrastructure_edits [
    Infrastructure.KubeUpdate,
    Infrastructure.KubeDelete,
    Infrastructure.KubeExec,
    Infrastructure.KubeDrain
  ]

  @filesystem_reads [Filesystem.List, Filesystem.Stat, Filesystem.Read, Filesystem.Glob, Filesystem.Grep]

  @filesystem @filesystem_reads ++ [Filesystem.Write, Filesystem.Mkdir, Filesystem.Move, Filesystem.Delete]

  @readonly MapSet.new(@observability ++ @infrastructure ++ @integration ++ @filesystem_reads)

  @doc """
  Whether a tool only reads.  The generic http tool is judged by its configured method,
  an MCP-proxied one by whether it's on `Proxied`'s allowlist, everything else by module.
  """
  @spec readonly?(term) :: boolean
  def readonly?(%Http{tool: %WorkbenchTool{configuration: %{http: %{method: :get}}}}), do: true
  def readonly?(%Http{}), do: false
  def readonly?(%MCPTool{} = tool), do: Proxied.exported?(tool)
  def readonly?(%mod{}), do: MapSet.member?(@readonly, mod)
  def readonly?(mod) when is_atom(mod), do: MapSet.member?(@readonly, mod)
  def readonly?(_), do: false

  @doc """
  The workbench tool category a builtin tool belongs to.  Tools expanded from a
  `WorkbenchTool` carry their own categories and never need this.
  """
  @spec bucket(module) :: atom | nil
  def bucket(mod) when mod in @observability, do: :observability
  def bucket(mod) when mod in @infrastructure, do: :infrastructure
  def bucket(mod) when mod in @infrastructure_edits, do: :infrastructure
  def bucket(mod) when mod in @filesystem, do: :filesystem
  def bucket(_), do: nil

  @doc """
  All categories used to filter a builtin tool. Observability tools retain the
  broad bucket and also expose their granular metrics/logs/traces category.
  """
  @spec categories(module) :: [atom]
  def categories(mod) do
    [bucket(mod), observability_category(mod)]
    |> Enum.reject(&is_nil/1)
    |> Enum.uniq()
  end

  defp observability_category(mod) when mod in @metrics, do: :metrics
  defp observability_category(mod) when mod in @logs, do: :logs
  defp observability_category(mod) when mod in @traces, do: :traces
  defp observability_category(_), do: nil
end
