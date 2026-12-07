defmodule Core.Schema.PasswordlessLogin do
  use Piazza.Ecto.Schema
  alias Core.Schema.{User, LoginToken}

  schema "passwordless_logins" do
    field :token, :string

    belongs_to :login_token, LoginToken
    belongs_to :user, User

    timestamps()
  end

  @expiry [minutes: -15]

  def older_than(query \\ __MODULE__, days) do
    prior = Timex.now() |> Timex.shift(days: -days)
    from(l in query, where: l.inserted_at < ^prior)
  end

  def unexpired(query \\ __MODULE__) do
    cutoff = Timex.now() |> Timex.shift(@expiry)
    from(l in query, where: l.inserted_at >= ^cutoff)
  end

  @valid ~w(user_id login_token_id)a

  def changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, @valid)
    |> put_new_change(:token, &gen_token/0)
    |> validate_required([:token, :user_id])
    |> foreign_key_constraint(:user_id)
    |> foreign_key_constraint(:login_token_id)
    |> unique_constraint(:token)
  end

  def gen_token() do
    "login-" <>
    (:crypto.strong_rand_bytes(64)
    |> Base.url_encode64())
  end
end
