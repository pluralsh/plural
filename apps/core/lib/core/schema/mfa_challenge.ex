defmodule Core.Schema.MfaChallenge do
  @moduledoc """
  A short lived, single use server-side record backing an in-flight mfa ceremony (a login, or a webauthn registration).
  `state` holds whatever the ceremony needs to verify the response, eg a `Wax.Challenge`.
  """
  use Piazza.Ecto.Schema
  alias Core.Schema.User

  defenum Type, login: 0, webauthn_registration: 1

  @expiry [minutes: -5]
  @max_attempts 5

  schema "mfa_challenges" do
    field :type,     Type
    field :state,    :binary
    field :attempts, :integer, default: 0

    belongs_to :user, User

    timestamps()
  end

  def max_attempts(), do: @max_attempts

  def unexpired(query \\ __MODULE__) do
    cutoff = Timex.now() |> Timex.shift(@expiry)
    from(c in query, where: c.inserted_at >= ^cutoff)
  end

  def expired(query \\ __MODULE__) do
    cutoff = Timex.now() |> Timex.shift(@expiry)
    from(c in query, where: c.inserted_at < ^cutoff)
  end

  def locked(query \\ __MODULE__, id), do: from(c in query, where: c.id == ^id, lock: "FOR UPDATE")

  @doc "an unexpired login challenge, selecting the row itself so updates can return it"
  def live_login(query \\ __MODULE__, id) do
    from(c in unexpired(query), where: c.type == ^:login and c.id == ^id, select: c)
  end

  def for_type(query \\ __MODULE__, type), do: from(c in query, where: c.type == ^type)

  def put_state(%__MODULE__{} = challenge, term), do: %{challenge | state: :erlang.term_to_binary(term)}

  def get_state(%__MODULE__{state: state}) when is_binary(state), do: :erlang.binary_to_term(state, [:safe])
  def get_state(_), do: nil

  def changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, ~w(type state attempts user_id)a)
    |> validate_required([:type, :user_id])
  end
end
