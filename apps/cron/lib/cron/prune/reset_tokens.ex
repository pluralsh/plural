defmodule Cron.Prune.ResetTokens do
  @moduledoc """
  Prunes password reset and email confirmation tokens past their expiry.
  """
  use Cron
  alias Core.Schema.ResetToken

  def run() do
    ResetToken.expired()
    |> Core.Repo.delete_all()
  end
end
