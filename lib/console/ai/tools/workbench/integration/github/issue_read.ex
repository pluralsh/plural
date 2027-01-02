defmodule Console.AI.Tools.Workbench.Integration.Github.IssueRead do
  @moduledoc false

  use Console.AI.Tools.Workbench.Base
  alias Console.AI.Tools.Workbench.OutputSchema

  import EctoEnum
  import Tentacat

  alias Console.Schema.WorkbenchTool
  alias Console.Schema.WorkbenchTool.{Configuration, Configuration.GithubConnection}
  alias Console.AI.Tools.Workbench.Integration.Github.{Response, Query}
  alias Console.AI.Tools.Workbench.Integration.Github.Client, as: GhClient

  defenum Method,
    get: 0,
    get_comments: 1,
    get_labels: 2,
    get_sub_issues: 3

  embedded_schema do
    field :tool,          :map, virtual: true
    field :owner,         :string
    field :repo,          :string
    field :issue_number,  :integer
    field :method,        Method
    field :page,          :integer
    field :per_page,      :integer
    field :after,         :string
  end

  @json_schema Console.priv_file!("tools/workbench/integration/github/issue_read.json")
               |> Jason.decode!()

  def name(%__MODULE__{tool: %WorkbenchTool{name: n}}), do: "github_#{n}_issue_read"

  def description(%__MODULE__{tool: %WorkbenchTool{name: n}}),
    do: "Read issue details, comments, labels, or sub-issues (#{n}) via GitHub REST."

  def json_schema(%__MODULE__{}), do: @json_schema

  def output_schema(_) do
    OutputSchema.any_of(
      [
        OutputSchema.open(
          "The issue",
          number: :integer,
          title: :string,
          state: :string,
          html_url: :string,
          body: :string,
          user: OutputSchema.open("GitHub user", login: :string),
          labels: OutputSchema.list(OutputSchema.open("Label", name: :string)),
          comments: :integer,
          created_at: :string,
          updated_at: :string,
          closed_at: :string
        ),
        OutputSchema.open(
          "Anything listed for the issue",
          items: OutputSchema.list(OutputSchema.open("GitHub comment or issue")),
          pagination: OutputSchema.object(
            has_next_page: :boolean,
            next_page: :string,
            per_page: :string,
            next_url: :string,
            link: :string
          )
        ),
        OutputSchema.open(
          "The labels of the issue",
          labels: OutputSchema.list(OutputSchema.open("Label", name: :string))
        )
      ],
      "Depends on the method"
    )
  end

  def changeset(m, attrs) do
    m
    |> cast(attrs, [:owner, :repo, :issue_number, :method, :page, :per_page, :after])
    |> validate_required([:owner, :repo, :issue_number, :method])
  end

  def implement(
        %__MODULE__{
          tool: %WorkbenchTool{configuration: %Configuration{github: %GithubConnection{}}},
          method: :get
        } = m
      ) do
    with {:ok, client} <- GhClient.build(m.tool) do
      Tentacat.Issues.find(client, m.owner, m.repo, m.issue_number)
      |> Response.json()
    end
  end

  def implement(
        %__MODULE__{
          tool: %WorkbenchTool{configuration: %Configuration{github: %GithubConnection{}}},
          method: :get_comments
        } = m
      ) do
    with {:ok, client} <- GhClient.build(m.tool) do
      m
      |> then(&Query.merge_optional(%{}, &1, [:page, :per_page]))
      |> Query.paginated()
      |> Query.stringify_params()
      |> then(
        &get(
          "repos/#{m.owner}/#{m.repo}/issues/#{m.issue_number}/comments#{Query.qp(&1)}",
          client,
          [],
          Query.manual_pagination()
        )
      )
      |> Response.json()
    end
  end

  def implement(
        %__MODULE__{
          tool: %WorkbenchTool{configuration: %Configuration{github: %GithubConnection{}}},
          method: :get_labels
        } = m
      ) do
    with {:ok, client} <- GhClient.build(m.tool) do
      case Tentacat.Issues.find(client, m.owner, m.repo, m.issue_number) do
        {s, %{"labels" => _} = issue, _} when s >= 200 and s < 300 ->
          Jason.encode(Map.take(issue, ["labels"]))

        other ->
          Response.json(other)
      end
    end
  end

  def implement(
        %__MODULE__{
          tool: %WorkbenchTool{configuration: %Configuration{github: %GithubConnection{}}},
          method: :get_sub_issues
        } = m
      ) do
    with {:ok, client} <- GhClient.build(m.tool) do
      m
      |> then(&Query.merge_optional(%{}, &1, [:page, :per_page, :after]))
      |> Query.paginated()
      |> Query.stringify_params()
      |> then(&"repos/#{m.owner}/#{m.repo}/issues/#{m.issue_number}/sub_issues#{Query.qp(&1)}")
      |> then(&fetch_sub_issues(client, &1))
    end
  end

  def implement(%__MODULE__{
        tool: %WorkbenchTool{configuration: %Configuration{github: %GithubConnection{}}}
      }) do
    {:error, "issue_read: unsupported method or missing fields"}
  end

  def implement(%__MODULE__{}), do: {:error, "GitHub is not configured for this workbench tool."}

  defp fetch_sub_issues(client, path) do
    url = client.endpoint <> path

    headers =
      authorization_header(client.auth, [
        {"Accept", "application/vnd.github+json"},
        {"X-GitHub-Api-Version", "2022-11-28"},
        {"User-agent", "tentacat"}
      ])

    req_headers = Application.get_env(:tentacat, :extra_headers, []) ++ headers

    case raw_request(:get, url, "", req_headers, client.request_options || []) do
      {s, body, _} when s >= 200 and s < 300 ->
        Jason.encode(body)

      {s, body, _} ->
        {:error, "GitHub API #{s}: #{inspect(body)}"}

      other ->
        {:error, inspect(other)}
    end
  end
end
