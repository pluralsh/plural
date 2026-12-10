defmodule Core.Schema.PersistedToken do
  use Piazza.Ecto.Schema
  alias Core.Schema.{User, TokenHash}

  @scopes ~w(cluster.ping)

  @doc "every api scope a persisted token can be restricted to"
  def scopes(), do: @scopes

  schema "persisted_tokens" do
    # stored as `sha256:{digest}`, older rows may still hold the plaintext token
    field :token,       :string
    # only set on a freshly created token, it is never persisted
    field :plain_token, :string, virtual: true

    embeds_many :scopes, Scope, on_replace: :delete do
      field :api, :string
    end

    belongs_to :user, User

    timestamps()
  end

  def for_user(query \\ __MODULE__, user_id) do
    from(t in query,
      where: t.user_id == ^user_id)
  end

  def excluding(query \\ __MODULE__, id) do
    from(t in query, where: t.id != ^id)
  end

  def by_token(query \\ __MODULE__, token), do: TokenHash.by_token(query, token)

  def ordered(query \\ __MODULE__, order \\ [desc: :inserted_at]) do
    from(t in query,
      order_by: ^order)
  end

  @doc "the api scopes this token is restricted to, an empty list means it is unrestricted"
  @spec apis(t) :: [binary]
  def apis(%__MODULE__{scopes: [_ | _] = scopes}), do: Enum.map(scopes, & &1.api)
  def apis(_), do: []

  @valid ~w(user_id)a

  def changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, @valid)
    |> cast_embed(:scopes, with: &scope_changeset/2)
    |> put_token()
    |> validate_required([:token, :user_id])
    |> foreign_key_constraint(:user_id)
    |> unique_constraint(:token)
  end

  def scope_changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, [:api])
    |> validate_required([:api])
    |> validate_inclusion(:api, @scopes)
  end

  defp put_token(cs) do
    case get_field(cs, :token) do
      nil ->
        token = gen_token()
        cs
        |> put_change(:plain_token, token)
        |> put_change(:token, TokenHash.hash(token))
      _ -> cs
    end
  end

  def gen_token() do
    "plrl-" <>
    (:crypto.strong_rand_bytes(64)
    |> Base.url_encode64())
  end
end
