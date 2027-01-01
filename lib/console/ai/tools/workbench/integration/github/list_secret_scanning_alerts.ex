defmodule Console.AI.Tools.Workbench.Integration.Github.ListSecretScanningAlerts do
  @moduledoc false

  use Console.AI.Tools.Workbench.Base
  alias Console.AI.Tools.Workbench.OutputSchema

  alias Console.Schema.WorkbenchTool
  alias Console.Schema.WorkbenchTool.{Configuration, Configuration.GithubConnection}
  alias Console.AI.Tools.Workbench.Integration.Github.{Client, Response, Query}

  embedded_schema do
    field :tool,         :map, virtual: true
    field :owner,        :string
    field :repo,         :string
    field :state,        :string
    field :secret_type,  :string
    field :resolution,   :string
    field :before,       :string
    field :after,        :string
    field :per_page,     :integer
  end

  @json_schema Console.priv_file!("tools/workbench/integration/github/list_secret_scanning_alerts.json")
               |> Jason.decode!()

  def name(%__MODULE__{tool: %WorkbenchTool{name: n}}),
    do: "github_#{n}_list_secret_scanning_alerts"

  def description(%__MODULE__{tool: %WorkbenchTool{name: n}}),
    do: "List secret scanning alerts for a repository (#{n}) via GitHub REST."

  def json_schema(%__MODULE__{}), do: @json_schema

  def output_schema(_) do
    OutputSchema.object(
      [
        items: OutputSchema.list(
          OutputSchema.open(
            "Secret scanning alert",
            number: :integer,
            state: :string,
            secret_type: :string,
            html_url: :string,
            created_at: :string,
            resolution: :string
          )
        ),
        pagination: OutputSchema.object(
          has_next_page: :boolean,
          next_page: :string,
          per_page: :string,
          next_url: :string,
          link: :string
        )
      ]
    )
  end

  def changeset(m, attrs) do
    m
    |> cast(attrs, [:owner, :repo, :state, :secret_type, :resolution, :before, :after, :per_page])
    |> validate_required([:owner, :repo])
  end

  def implement(
        %__MODULE__{
          tool: %WorkbenchTool{configuration: %Configuration{github: %GithubConnection{}}}
        } = m
      ) do
    with {:ok, client} <- Client.build(m.tool) do
      %{}
      |> Query.merge_optional(m, [:state, :secret_type, :resolution, :before, :after, :per_page])
      |> Query.stringify_params()
      |> then(&Client.json_get(client, "repos/#{m.owner}/#{m.repo}/secret-scanning/alerts#{Query.qp(&1)}"))
      |> Response.json()
    end
  end

  def implement(%__MODULE__{}), do: {:error, "GitHub is not configured for this workbench tool."}
end
