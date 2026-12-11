defmodule Cron.Prune.Mfa do
  @moduledoc """
  Prunes expired mfa challenges and authenticator apps that were never confirmed.
  """
  use Cron
  alias Core.Schema.{MfaChallenge, MfaDevice}

  def run() do
    MfaChallenge.expired()
    |> Core.Repo.delete_all()

    MfaDevice.unconfirmed_before(Timex.now() |> Timex.shift(hours: -1))
    |> Core.Repo.delete_all()
  end
end
