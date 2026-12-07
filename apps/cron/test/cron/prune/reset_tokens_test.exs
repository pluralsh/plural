defmodule Cron.Prune.ResetTokensTest do
  use Core.SchemaCase
  alias Cron.Prune.ResetTokens

  describe "#run/0" do
    test "it will prune expired reset tokens" do
      user = insert(:user)
      old_pwd = insert(:reset_token, user: user, type: :password, inserted_at: Timex.shift(Timex.now(), hours: -2))
      old_email = insert(:reset_token, user: user, type: :email, inserted_at: Timex.shift(Timex.now(), days: -8))
      fresh_pwd = insert(:reset_token, user: user, type: :password)
      fresh_email = insert(:reset_token, user: user, type: :email, inserted_at: Timex.shift(Timex.now(), days: -2))

      {2, _} = ResetTokens.run()

      refute refetch(old_pwd)
      refute refetch(old_email)
      assert refetch(fresh_pwd)
      assert refetch(fresh_email)
    end
  end
end
