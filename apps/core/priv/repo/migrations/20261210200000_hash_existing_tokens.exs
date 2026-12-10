defmodule Core.Repo.Migrations.HashExistingTokens do
  use Ecto.Migration

  @moduledoc """
  Backfills `sha256:{hex digest}` hashes for every persisted access token and refresh token still stored in plaintext,
  matching `Core.Schema.TokenHash.hash/1`.  Clients keep presenting the same plaintext tokens, which are hashed on lookup.

  This is one-way: the plaintext can't be recovered, so `down` is a no-op.  Cloud console instances keep working since
  their `plural_token` is stored (encrypted) on the instance and is hashed when presented.
  """

  @tables ~w(persisted_tokens refresh_tokens)

  def up do
    for table <- @tables do
      execute """
      UPDATE #{table}
      SET token = 'sha256:' || encode(sha256(convert_to(token, 'UTF8')), 'hex')
      WHERE token IS NOT NULL AND token NOT LIKE 'sha256:%'
      """
    end
  end

  def down, do: :ok
end
