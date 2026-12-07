defmodule Core.Schema.LoginToken do
  use Piazza.Ecto.Schema
  alias Core.Schema.{User}

  @expiry [minutes: -10]

  schema "login_tokens" do
    field :token,   :string
    field :active,  :boolean, default: false
    field :ip,      :string
    field :country, :string
    field :city,    :string

    belongs_to :user, User

    timestamps()
  end

  def older_than(query \\ __MODULE__, days) do
    prior = Timex.now() |> Timex.shift(days: -days)
    from(l in query, where: l.inserted_at < ^prior)
  end

  def unexpired(query \\ __MODULE__) do
    cutoff = Timex.now() |> Timex.shift(@expiry)
    from(l in query, where: l.inserted_at >= ^cutoff)
  end

  @doc "device tokens that have not been approved by any user yet"
  def pending(query \\ __MODULE__) do
    from(l in unexpired(query), where: not l.active and is_nil(l.user_id))
  end

  def for_token(query \\ __MODULE__, token) do
    from(l in query, where: l.token == ^token)
  end
  @valid ~w(user_id active ip country city)a

  def changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, @valid)
    |> put_new_change(:token, &gen_token/0)
    |> validate_required([:token])
    |> foreign_key_constraint(:user_id)
    |> unique_constraint(:token)
  end

  def gen_token() do
    "lt-" <>
    (:crypto.strong_rand_bytes(64)
    |> Base.url_encode64())
  end
end
