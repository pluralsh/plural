defmodule Cron.Task.AiBilling do
  @moduledoc """
  Backfills the ai credit metered prices (input, output and reasoning) onto every stripe-backed
  platform subscription, so ai usage reported by cloud consoles is invoiced.  Idempotent, so safe to run on a schedule.
  """
  use Cron
  alias Core.Schema.PlatformSubscription
  alias Core.Services.Payments

  def run() do
    PlatformSubscription.stripe()
    |> PlatformSubscription.ordered(asc: :id)
    |> Core.Repo.stream(method: :keyset)
    |> Core.throttle(count: 50, pause: :timer.seconds(1))
    |> Flow.from_enumerable(stages: 5, max_demand: 10)
    |> Flow.map(&ensure/1)
    |> log()
  end

  defp ensure(%PlatformSubscription{} = subscription) do
    case Payments.ensure_ai_items(subscription) do
      {:ok, _} -> :ok
      err -> Logger.error "failed to add ai line items for account #{subscription.account_id}: #{inspect(err)}"
    end
  end
end
