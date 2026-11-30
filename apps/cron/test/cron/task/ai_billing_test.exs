defmodule Cron.Task.AiBillingTest do
  use Core.SchemaCase, async: false
  use Mimic
  alias Cron.Task.AiBilling

  setup :set_mimic_global

  describe "#run/0" do
    test "it will add missing ai line items to stripe subscriptions" do
      items = Application.get_env(:core, :ai_line_items)
      Application.put_env(:core, :ai_line_items, %{
        input: %{meter: "in", price: "price_in"},
        output: %{meter: "out", price: "price_out"},
        reasoning: %{meter: "reasoning", price: "price_reasoning"}
      })
      on_exit(fn -> Application.put_env(:core, :ai_line_items, items) end)

      insert(:platform_subscription, external_id: "sub_missing")
      insert(:platform_subscription, external_id: "sub_present")
      insert(:platform_subscription)

      expect(Stripe.SubscriptionItem, :list, 2, fn
        %{subscription: "sub_missing"} ->
          {:ok, %Stripe.List{data: [
            %Stripe.SubscriptionItem{id: "si_1", price: %Stripe.Price{id: "price_base"}},
            %Stripe.SubscriptionItem{id: "si_2", price: %Stripe.Price{id: "price_in"}}
          ]}}
        %{subscription: "sub_present"} ->
          {:ok, %Stripe.List{data: Enum.map(~w(price_in price_out price_reasoning), &%Stripe.SubscriptionItem{price: %Stripe.Price{id: &1}})}}
      end)
      expect(Stripe.SubscriptionItem, :create, 2, fn
        %{subscription: "sub_missing", price: "price_out"} -> {:ok, %Stripe.SubscriptionItem{id: "si_3"}}
        %{subscription: "sub_missing", price: "price_reasoning"} -> {:ok, %Stripe.SubscriptionItem{id: "si_4"}}
      end)

      2 = AiBilling.run()
    end
  end
end
