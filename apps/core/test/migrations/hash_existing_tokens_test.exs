defmodule Core.Migrations.HashExistingTokensTest do
  @moduledoc """
  Runs the real `HashExistingTokens` backfill against legacy plaintext rows and checks the app still accepts every
  token it hashed.
  """
  use Core.SchemaCase, async: false
  import Core.MigrationHelpers
  alias Core.Schema.{PersistedToken, RefreshToken, TokenHash}
  alias Core.Services.{Users, Cloud}
  alias Core.Services.Cloud.TokenRotation

  @migration "20261210200000_hash_existing_tokens.exs"

  describe "hash existing tokens migration" do
    test "legacy plaintext access tokens are hashed and still authenticate" do
      legacy = insert(:persisted_token, token: "plrl-#{Core.random_alphanum(40)}")
      unicode = insert(:persisted_token, token: "plrl-ünïcødé-#{Core.random_alphanum(10)}")
      {:ok, fresh} = Users.create_persisted_token(insert(:user))

      :ok = run_migration(@migration)

      for token <- [legacy, unicode] do
        stored = Core.Repo.get!(PersistedToken, token.id)
        assert stored.token == TokenHash.hash(token.token)

        # every way the app resolves a presented access token
        assert Users.get_persisted_token(token.token).id == token.id
        {:ok, %{id: user_id}} = Users.from_token(token.token)
        assert user_id == token.user_id

        # the stored hash itself is never a usable credential
        refute Users.get_persisted_token(stored.token)
      end

      # rows that were already hashed are left alone, not hashed twice
      assert Core.Repo.get!(PersistedToken, fresh.id).token == fresh.token
      assert Users.get_persisted_token(fresh.plain_token).id == fresh.id
    end

    test "legacy plaintext refresh tokens are hashed and can still be redeemed" do
      user = insert(:user)
      legacy = insert(:refresh_token, user: user, token: Core.random_alphanum(32))

      :ok = run_migration(@migration)

      assert Core.Repo.get!(RefreshToken, legacy.id).token == TokenHash.hash(legacy.token)
      assert Users.get_refresh_token(legacy.token).id == legacy.id

      {:ok, %{id: id, refresh_token: %RefreshToken{plain_token: next}}} = Users.authorize_refresh(legacy.token)
      assert id == user.id
      assert Users.get_refresh_token(next)
    end

    test "cloud consoles keep authenticating with the plaintext token saved on the instance" do
      oidc = insert(:oidc_provider)
      owner = insert(:user)
      legacy = insert(:persisted_token, user: owner, token: "plrl-#{Core.random_alphanum(40)}")
      other = insert(:persisted_token, user: owner, token: "plrl-#{Core.random_alphanum(40)}")
      %{configuration: conf} = Cloud.add_configuration(%{owner: owner}, "test", legacy.token, oidc, owner)
      inst = insert(:console_instance, type: :shared, owner: owner, configuration: conf)

      :ok = run_migration(@migration)

      %{configuration: %{plural_token: saved}} = refetch(inst)
      assert saved == legacy.token
      assert Users.get_persisted_token(saved).id == legacy.id

      # rotation can still find the instance's token by its plaintext, so it keeps it and wipes the rest
      {:ok, 1} = TokenRotation.wipe(inst)
      assert [%{id: id}] = Core.Repo.all(PersistedToken.for_user(owner.id))
      assert id == legacy.id
      refute Core.Repo.get(PersistedToken, other.id)
    end

    test "it is idempotent" do
      legacy = insert(:persisted_token, token: "plrl-#{Core.random_alphanum(40)}")

      :ok = run_migration(@migration)
      :ok = run_migration(@migration)

      assert Core.Repo.get!(PersistedToken, legacy.id).token == TokenHash.hash(legacy.token)
      assert Users.get_persisted_token(legacy.token).id == legacy.id
    end
  end
end
