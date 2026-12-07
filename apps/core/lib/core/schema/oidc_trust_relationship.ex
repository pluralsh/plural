defmodule Core.Schema.OIDCTrustRelationship do
  use Piazza.Ecto.Schema
  alias Core.Schema.User

  schema "oidc_trust_relationships" do
    field :issuer, :string
    field :trust,  :string
    field :scopes, {:array, :string}

    belongs_to :user, User

    timestamps()
  end

  @doc """
  Trusts must match the whole subject, otherwise eg `pluralsh/.*:ref:refs/heads/master` would also
  trust `repo:evil-pluralsh/repo:ref:refs/heads/master`.
  """
  def allow?(%__MODULE__{trust: trust}, resource) when is_binary(resource) do
    case Regex.compile("\\A(?:#{trust})\\z") do
      {:ok, regex} -> String.match?(resource, regex)
      _ -> false
    end
  end
  def allow?(_, _), do: false

  def for_user(query \\ __MODULE__, user_id) do
    from(otr in query, where: otr.user_id == ^user_id)
  end

  def for_issuer(query \\ __MODULE__, iss) do
    from(otr in query, where: otr.issuer == ^iss)
  end

  @valid ~w(issuer trust user_id scopes)a

  def changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, @valid)
    |> foreign_key_constraint(:user_id)
    |> validate_required([:issuer, :trust, :user_id])
  end
end
