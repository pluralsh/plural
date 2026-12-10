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
end
