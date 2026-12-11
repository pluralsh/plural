defmodule Core.Schema.MfaDevice do
  use Piazza.Ecto.Schema
  alias Core.Schema.User

  defenum Type, totp: 0, webauthn: 1

  schema "mfa_devices" do
    field :type,          Type
    field :name,          :string
    # base32 encoded totp shared secret, encrypted at rest
    field :secret,        Piazza.Ecto.EncryptedString
    # webauthn credential id and its (erlang term encoded) cose public key
    field :credential_id, :binary
    field :public_key,    :binary
    field :sign_count,    :integer, default: 0
    # devices only count once their owner has proven possession of them
    field :confirmed,     :boolean, default: false
    # also the replay guard for totp, a code is rejected unless its time step is after this
    field :last_used_at,  :utc_datetime_usec

    belongs_to :user, User

    timestamps()
  end

  def for_user(query \\ __MODULE__, user_id), do: from(d in query, where: d.user_id == ^user_id)

  def confirmed(query \\ __MODULE__), do: from(d in query, where: d.confirmed)

  def unconfirmed_before(query \\ __MODULE__, cutoff),
    do: from(d in query, where: not d.confirmed and d.inserted_at < ^cutoff)

  @doc "matches the device only if it was last used at exactly `last`, an optimistic lock for redeeming totp codes"
  def last_used_at(query \\ __MODULE__, id, last)
  def last_used_at(query, id, nil), do: from(d in query, where: d.id == ^id and is_nil(d.last_used_at))
  def last_used_at(query, id, last), do: from(d in query, where: d.id == ^id and d.last_used_at == ^last)

  def ordered(query \\ __MODULE__, order \\ [asc: :inserted_at]), do: from(d in query, order_by: ^order)

  @valid ~w(type name secret credential_id public_key sign_count confirmed last_used_at)a

  def changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, @valid)
    |> unique_constraint(:credential_id)
    |> validate_length(:name, max: 255)
    |> validate_required([:type, :user_id])
  end
end
