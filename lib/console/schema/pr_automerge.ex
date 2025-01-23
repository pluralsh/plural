defmodule Console.Schema.PrAutomerge do
  use Piazza.Ecto.Schema
  alias Console.Schema.ScmConnection

  defenum MergeMethod, squash: 0, merge: 1

  schema "pr_automerges" do
    field :actor,        :string
    field :name,         :string
    field :labels,       {:array, :string}
    field :title_regex,  :string

    embeds_one :merge_config, MergeConfig, on_replace: :update do
      field :method, MergeMethod, default: :squash
    end

    belongs_to :connection, ScmConnection

    timestamps()
  end

  def for_provider(query \\ __MODULE__, provider) do
    from(a in query,
      join: c in assoc(a, :connection),
      where: c.provider == ^provider
    )
  end

  def ordered(query \\ __MODULE__, order \\ [asc: :name]) do
    from(a in query, order_by: ^order)
  end

  def merge_method(%__MODULE__{merge_config: %MergeConfig{method: method}}), do: method
  def merge_method(_), do: :squash

  @valid ~w(actor name labels title_regex connection_id)a

  def changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, @valid)
    |> cast_embed(:merge_config, with: &merge_changeset/2)
    |> validate_required([:connection_id])
  end

  defp merge_changeset(model, attrs) do
    model
    |> cast(attrs, [:method])
    |> validate_required([:method])
  end
end
