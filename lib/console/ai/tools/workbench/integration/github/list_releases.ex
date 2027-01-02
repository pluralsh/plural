defmodule Console.AI.Tools.Workbench.Integration.Github.ListReleases do
  @moduledoc false

  use Console.AI.Tools.Workbench.Base
  alias Console.AI.Tools.Workbench.OutputSchema

  import Tentacat

  alias Console.Schema.WorkbenchTool
  alias Console.Schema.WorkbenchTool.{Configuration, Configuration.GithubConnection}
  alias Console.AI.Tools.Workbench.Integration.Github.{Client, Response, Query}

  embedded_schema do
    field :tool,      :map, virtual: true
    field :owner,     :string
    field :repo,      :string
    field :page,      :integer
    field :per_page,  :integer
  end

  @json_schema Console.priv_file!("tools/workbench/integration/github/list_releases.json")
               |> Jason.decode!()

  def name(%__MODULE__{tool: %WorkbenchTool{name: n}}), do: "github_#{n}_list_releases"

  def description(%__MODULE__{tool: %WorkbenchTool{name: n}}),
    do: "List releases (#{n}) via GitHub REST."

  def json_schema(%__MODULE__{}), do: @json_schema

  def output_schema(_) do
    OutputSchema.object(
      [
        items: OutputSchema.list(
          OutputSchema.open(
            "GitHub release",
            id: :integer,
            tag_name: :string,
            name: :string,
            body: :string,
            draft: :boolean,
            prerelease: :boolean,
            published_at: :string,
            html_url: :string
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

  def changeset(m, attrs),
    do: m |> cast(attrs, [:owner, :repo, :page, :per_page]) |> validate_required([:owner, :repo])

  def implement(
        %__MODULE__{
          tool: %WorkbenchTool{configuration: %Configuration{github: %GithubConnection{}}}
        } = m
      ) do
    with {:ok, client} <- Client.build(m.tool) do
      m
      |> then(&Query.merge_optional(%{}, &1, [:page, :per_page]))
      |> Query.paginated()
      |> Query.stringify_params()
      |> then(
        &get(
          "repos/#{m.owner}/#{m.repo}/releases#{Query.qp(&1)}",
          client,
          [],
          Query.manual_pagination()
        )
      )
      |> Response.json()
    end
  end

  def implement(%__MODULE__{}), do: {:error, "GitHub is not configured for this workbench tool."}
end
