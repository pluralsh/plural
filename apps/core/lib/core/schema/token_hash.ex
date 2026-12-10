defmodule Core.Schema.TokenHash do
  @moduledoc """
  One-way hashing for bearer credentials stored at rest (persisted access tokens, refresh tokens).

  New tokens are stored as `sha256:{hex digest}`, and the plaintext is only ever available on the freshly inserted
  struct (in a virtual field), so it can be handed back to the caller exactly once.  Lookups match either the hash or,
  for rows created before hashing, the legacy plaintext value.
  """
  import Ecto.Query, only: [from: 2]

  @prefix "sha256:"

  @spec hash(binary) :: binary
  def hash(token) when is_binary(token),
    do: @prefix <> Base.encode16(:crypto.hash(:sha256, token), case: :lower)

  @spec hashed?(binary | nil) :: boolean
  def hashed?(@prefix <> _), do: true
  def hashed?(_), do: false

  @doc """
  The stored values a presented token may match.  A presented value that is itself a stored hash is never accepted,
  so a leaked database row can't be replayed as a credential.
  """
  @spec candidates(binary) :: [binary]
  def candidates(@prefix <> _), do: []
  def candidates(token) when is_binary(token), do: [token, hash(token)]
  def candidates(_), do: []

  @doc "Filters `query` to rows whose `token` column matches the presented token (hashed or legacy plaintext)"
  def by_token(query, token) do
    candidates = candidates(token)
    from(t in query, where: t.token in ^candidates)
  end
end
