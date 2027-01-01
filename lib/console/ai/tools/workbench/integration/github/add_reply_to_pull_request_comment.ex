defmodule Console.AI.Tools.Workbench.Integration.Github.AddReplyToPullRequestComment do
  @moduledoc false

  use Console.AI.Tools.Workbench.Base
  alias Console.AI.Tools.Workbench.OutputSchema

  import Tentacat

  alias Console.Schema.WorkbenchTool
  alias Console.Schema.WorkbenchTool.{Configuration, Configuration.GithubConnection}
  alias Console.AI.Tools.Workbench.Integration.Github.{Client, Response}

  embedded_schema do
    field :tool,          :map, virtual: true
    field :owner,         :string
    field :repo,          :string
    field :pull_number,   :integer
    field :comment_id,    :integer
    field :body,          :string
  end

  @json_schema Console.priv_file!("tools/workbench/integration/github/add_reply_to_pull_request_comment.json") |> Jason.decode!()

  def name(%__MODULE__{tool: %WorkbenchTool{name: n}}), do: "github_#{n}_add_reply_to_pull_request_comment"

  def description(%__MODULE__{tool: %WorkbenchTool{name: n}}),
    do: "Reply to an inline PR comment (#{n}) via GitHub REST."

  def json_schema(%__MODULE__{}), do: @json_schema

  def output_schema(_) do
    OutputSchema.open(
      "The created GitHub review comment",
      id: :integer,
      body: :string,
      html_url: :string,
      created_at: :string,
      user: OutputSchema.open("GitHub user", login: :string)
    )
  end

  def changeset(m, attrs) do
    m
    |> cast(attrs, [:owner, :repo, :pull_number, :comment_id, :body])
    |> validate_required([:owner, :repo, :pull_number, :comment_id, :body])
  end

  def implement(%__MODULE__{tool: %WorkbenchTool{configuration: %Configuration{github: %GithubConnection{}}}} = m) do
    with {:ok, client} <- Client.build(m.tool) do
      %{"body" => m.body}
      |> then(&post("repos/#{m.owner}/#{m.repo}/pulls/comments/#{m.comment_id}/replies", client, &1))
      |> Response.json()
    end
  end

  def implement(%__MODULE__{}), do: {:error, "GitHub is not configured for this workbench tool."}
end
