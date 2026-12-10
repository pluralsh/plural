defmodule Core.Schema.TokenHashTest do
  use Core.SchemaCase, async: true
  alias Core.Schema.TokenHash

  describe "#hash/1" do
    test "it matches the sql used to backfill existing tokens" do
      for token <- ["plrl-#{Core.random_alphanum(30)}", Core.random_alphanum(32), "cmt-ünïcode"] do
        %{rows: [[sql_hash]]} = Core.Repo.query!(
          "SELECT 'sha256:' || encode(sha256(convert_to($1, 'UTF8')), 'hex')",
          [token]
        )

        assert sql_hash == TokenHash.hash(token)
      end
    end
  end

  describe "#candidates/1" do
    test "a stored hash is never accepted as a presented token" do
      assert TokenHash.candidates(TokenHash.hash("plrl-abc")) == []
      assert TokenHash.candidates("plrl-abc") == ["plrl-abc", TokenHash.hash("plrl-abc")]
    end
  end

  describe "backfill" do
    test "backfilled legacy tokens still resolve by their plaintext" do
      legacy = insert(:persisted_token)
      rt = insert(:refresh_token)

      for table <- ~w(persisted_tokens refresh_tokens) do
        Core.Repo.query!("""
        UPDATE #{table}
        SET token = 'sha256:' || encode(sha256(convert_to(token, 'UTF8')), 'hex')
        WHERE token IS NOT NULL AND token NOT LIKE 'sha256:%'
        """)
      end

      assert "sha256:" <> _ = refetch(legacy).token
      assert Core.Services.Users.get_persisted_token(legacy.token).id == legacy.id
      assert Core.Services.Users.get_refresh_token(rt.token).id == rt.id
    end
  end
end
