defmodule Core.Services.PaymentsTest do
  use Core.SchemaCase, async: true
  use Mimic
  alias Core.PubSub
  alias Core.Services.Payments
  alias Core.Schema.{Group, Role}

  describe "#create_publisher_account" do
    test "It will fetch an account id and persist it" do
      expect(Stripe.Connect.OAuth, :token, fn "oauth_code" -> {:ok, %{stripe_user_id: "account_id"}} end)
      publisher = insert(:publisher)

      {:ok, updated} = Payments.create_publisher_account(publisher, "oauth_code")

      assert updated.billing_account_id == "account_id"
    end
  end

  # describe "#create_card" do
  #   test "It will create a customer and persist its id" do
  #     user = insert(:user, account: build(:account, root_user: build(:user), billing_address: %{
  #       line1: "line1",
  #       line2: "line2",
  #       city: "new york",
  #       state: "ny",
  #       country: "us",
  #       zip: "10023",
  #       name: "me"
  #     }))

  #     me = self()
  #     expect(Stripe.Customer, :create, fn %{email: _, name: name, address: address, source: "token"} ->
  #       send me, {:stripe, address, name}
  #       {:ok, %{id: "cus_some_id"}}
  #     end)

  #     {:ok, updated} = Payments.create_card(user, "token")

  #     assert updated.billing_customer_id == "cus_some_id"

  #     assert_receive {:stripe, address, name}
  #     assert name == "me"
  #     assert address.line1 == updated.billing_address.line1
  #     assert address.line2 == updated.billing_address.line2
  #     assert address.city == updated.billing_address.city
  #     assert address.state == updated.billing_address.state
  #     assert address.country == updated.billing_address.country
  #     assert address.postal_code == updated.billing_address.zip
  #   end

  #   test "it will fail w/o billing address" do
  #     user = insert(:user, account: build(:account, root_user: build(:user)))

  #     {:error, _} = Payments.create_card(user, "token")
  #   end

  #   test "If a customer has already been registered, it will just create a new card" do
  #     user = insert(:user, account: build(:account, billing_customer_id: "cus_id"))
  #     expect(Stripe.Card, :create, fn %{customer: "cus_id", source: "token"} -> {:ok, %{id: "something"}} end)
  #     expect(Stripe.Invoice, :list, fn %{customer: "cus_id"} ->
  #       {:ok, %Stripe.List{data: [
  #         %Stripe.Invoice{id: "inv_id", status: "uncollectible"},
  #         %Stripe.Invoice{id: "inv_id2", status: "paid"},
  #       ]}}
  #     end)
  #     expect(Stripe.Invoice, :pay, fn "inv_id", %{source: "token"} -> {:ok, %{}} end)

  #     {:ok, _} = Payments.create_card(user, "token")
  #   end
  # end

  describe "#create_card" do
    test "attaches a source to an existing Stripe customer" do
      user = insert(:user, account: build(:account, billing_customer_id: "cus_id"))

      expect(Stripe.PaymentSource, :create, fn "cus_id", %{source: "token"} ->
        {:ok, %{id: "card_id"}}
      end)

      expect(Stripe.Invoice, :list, fn %{customer: "cus_id"} ->
        {:ok, %Stripe.List{data: []}}
      end)

      assert {:ok, account} = Payments.create_card(user, "token")
      assert account.id == user.account.id
    end
  end

  describe "#delete_card" do
    test "It will delete a customer's card" do
      user = insert(:user, account: build(:account, billing_customer_id: "cus_id"))
      expect(Stripe.Source, :detach, fn "cus_id", "card" -> {:ok, %{id: "bogus"}} end)

      {:ok, updated} = Payments.delete_card("card", user)

      assert updated.id == user.account.id
    end
  end

  describe "#create_platform_plan" do
    test "Plans can have line items" do
      expect(Stripe.Plan, :create, 2, fn
        %{amount: _, currency: "USD", interval: "month", product: %{name: "pro"}} ->
          {:ok, %{id: "id_pro"}}
        %{amount: _, currency: "USD", interval: "month", product: %{name: "users"}} ->
          {:ok, %{id: "id_users"}}
      end)

      {:ok, plan} = Payments.create_platform_plan(%{
        name: "pro",
        period: :monthly,
        cost: 100,
        line_items: [
          %{dimension: "user", name: "users", cost: 100, period: :monthly},
        ]
      })

      assert plan.name == "pro"
      assert plan.period == :monthly
      assert plan.cost == 100
      assert plan.external_id == "id_pro"

      [user] = plan.line_items
      assert user.dimension == :user
      assert user.name == "users"
      assert user.cost == 100
      assert user.period == :monthly
      assert user.external_id == "id_users"
    end
  end

  describe "#create_plan" do
    test "It will create a plan for a repository" do
      expect(Stripe.Plan, :create, fn
        %{amount: 100, currency: "USD", interval: "month", product: %{name: "pro"}},
        [connect_account: "account_id"] ->
        {:ok, %{id: "id_random"}}
      end)

      %{publisher: pub} = repository = insert(:repository, publisher: build(:publisher, billing_account_id: "account_id"))

      {:ok, plan} = Payments.create_plan(%{
        name: "pro",
        period: :monthly,
        cost: 100
      }, repository, pub.owner)

      assert plan.name == "pro"
      assert plan.period == :monthly
      assert plan.cost == 100
      assert plan.external_id == "id_random"
    end

    test "Plans can have line items" do
      expect(Stripe.Plan, :create, 3, fn
        %{amount: _, currency: "USD", interval: "month", product: %{name: "pro"}},
            [connect_account: "account_id"] ->
          {:ok, %{id: "id_pro"}}
        %{amount: _, currency: "USD", interval: "month", product: %{name: "users"}},
            [connect_account: "account_id"] ->
          {:ok, %{id: "id_users"}}
        %{amount: _, currency: "USD", interval: "month", product: %{name: "storage"}},
            [connect_account: "account_id"] ->
          {:ok, %{id: "id_storage"}}
      end)
      %{publisher: pub} = repository = insert(:repository,
        publisher: build(:publisher, billing_account_id: "account_id")
      )

      {:ok, plan} = Payments.create_plan(%{
        name: "pro",
        period: :monthly,
        cost: 100,
        line_items: %{
          items: [
            %{dimension: "user", name: "users", cost: 100, period: :monthly},
            %{dimension: "storage", name: "storage", cost: 100, period: :monthly},
          ],
          included: [
            %{dimension: "user", quantity: 1},
            %{dimension: "storage", quantity: 1},
          ]
        }
      }, repository, pub.owner)

      assert plan.name == "pro"
      assert plan.period == :monthly
      assert plan.cost == 100
      assert plan.external_id == "id_pro"

      [user, storage] = plan.line_items.items
      assert user.dimension == "user"
      assert user.name == "users"
      assert user.cost == 100
      assert user.period == :monthly
      assert user.external_id == "id_users"

      assert storage.dimension == "storage"
      assert storage.name == "storage"
      assert storage.cost == 100
      assert storage.period == :monthly
      assert storage.external_id == "id_storage"

      [user, storage] = plan.line_items.included
      assert user.dimension == "user"
      assert user.quantity == 1
      assert storage.dimension == "storage"
      assert storage.quantity == 1
    end

    test "Non owners cannot create plans" do
      repository = insert(:repository, publisher: build(:publisher, billing_account_id: "account_id"))

      {:error, _} = Payments.create_plan(%{
        name: "pro",
        period: :monthly,
        cost: 100
      }, repository, insert(:user))
    end
  end

  describe "#backfill_plan_features/0" do
    test "it will backfill features for pro plans" do
      plan = insert(:platform_plan, name: "Pro", visible: true, features: %{audits: true})

      Payments.backfill_plan_features()

      plan = refetch(plan)
      for f <- Core.Schema.PlatformPlan.features(),
        do: assert Map.get(plan.features, f)
    end
  end

  describe "#update_plan_attributes" do
    test "publishers can update SLAs for a plan" do
      %{publisher: pub} = repository = insert(:repository, publisher: build(:publisher, billing_account_id: "account_id"))
      plan = insert(:plan, repository: repository)

      {:ok, plan} = Payments.update_plan_attributes(%{
        service_levels: [
          %{min_severity: 0, max_severity: 3, response_time: 30},
          %{min_severity: 4, max_severity: 5, response_time: 120}
        ]
      }, plan.id, pub.owner)

      [first, second] = plan.service_levels
      assert first.min_severity == 0
      assert first.max_severity == 3
      assert first.response_time == 30

      assert second.min_severity == 4
      assert second.max_severity == 5
      assert second.response_time == 120
    end
  end

  describe "#create_platform_susbcription" do
    test "it includes the ai credit prices on new subscriptions" do
      items = Application.get_env(:core, :ai_line_items)
      Application.put_env(:core, :ai_line_items, %{
        input: %{meter: "in", price: "price_in"},
        output: %{meter: "out", price: "price_out"},
        reasoning: %{meter: "reasoning", price: "price_reasoning"}
      })
      on_exit(fn -> Application.put_env(:core, :ai_line_items, items) end)

      account = insert(:account, billing_customer_id: "cus_id", user_count: 1, cluster_count: 0)
      user = insert(:user, roles: %{admin: true}, account: account)
      plan = insert(:platform_plan,
        external_id: "plan_id",
        service_plan: "service_plan",
        line_items: [%{name: "user", dimension: :user, external_id: "id_user", period: :monthly}]
      )

      expect(Stripe.Subscription, :create, fn %{items: items} ->
        assert %{price: "price_in"} in items
        assert %{price: "price_out"} in items
        assert %{price: "price_reasoning"} in items
        {:ok, %{
          id: "sub_id",
          items: %{data: [
            %{id: "metered_id", plan: %{id: "service_plan"}},
            %{id: "user_id", plan: %{id: "id_user"}},
            %{id: "in_id", plan: %{id: "price_in"}}
          ]}
        }}
      end)

      {:ok, subscription} = Payments.create_platform_subscription(%{}, plan, user)
      assert subscription.external_id == "sub_id"
    end

    test "A user can create a subscription for a platform plan" do
      account = insert(:account, billing_customer_id: "cus_id", user_count: 2, cluster_count: 0)
      user = insert(:user, roles: %{admin: true}, account: account)
      plan = insert(:platform_plan,
        external_id: "plan_id",
        service_plan: "service_plan",
        line_items: [
          %{name: "user", dimension: :user, external_id: "id_user", period: :monthly},
          %{name: "cluster", dimension: :cluster, external_id: "id_cluster", period: :monthly},
        ]
      )

      expect(Stripe.Subscription, :create, fn %{
        customer: "cus_id",
        items: [%{plan: "id_user", quantity: 2}, %{plan: "id_cluster", quantity: 0}, %{plan: "service_plan"}]
      } ->
        {:ok, %{
          id: "sub_id",
          items: %{
            data: [
              %{id: "metered_id", plan: %{id: "service_plan"}},
              %{id: "user_id", plan: %{id: "id_user"}},
              %{id: "cluster_id", plan: %{id: "id_cluster"}}
            ]
          }
        }}
      end)

      {:ok, subscription} = Payments.create_platform_subscription(%{}, plan, user)

      assert subscription.plan_id == plan.id
      assert subscription.metered_id == "metered_id"
      assert subscription.account_id == user.account_id
      assert subscription.external_id == "sub_id"

      %{user: user, cluster: cluster} = Enum.into(subscription.line_items, %{}, & {&1.dimension, &1})
      assert user.id
      assert user.dimension == :user
      assert user.quantity == 2
      assert user.external_id == "user_id"

      assert cluster.id
      assert cluster.dimension == :cluster
      assert cluster.quantity == 0
      assert cluster.external_id == "cluster_id"

      assert_receive {:event, %PubSub.PlatformSubscriptionCreated{item: ^subscription}}
    end

    test "A user can create a subscription for a platform plan even if on a trial" do
      account = insert(:account, billing_customer_id: "cus_id", user_count: 2, cluster_count: 0)
      sub = insert(:platform_subscription, account: account, plan: trial_plan())
      user = insert(:user, roles: %{admin: true}, account: account)
      plan = insert(:platform_plan,
        external_id: "plan_id",
        line_items: [
          %{name: "user", dimension: :user, external_id: "id_user", period: :monthly},
          %{name: "cluster", dimension: :cluster, external_id: "id_cluster", period: :monthly},
        ]
      )

      expect(Stripe.Subscription, :create, fn %{
        customer: "cus_id",
        items: [%{plan: "id_user", quantity: 2}, %{plan: "id_cluster", quantity: 0}]
      } ->
        {:ok, %{
          id: "sub_id",
          items: %{
            data: [
              %{id: "user_id", plan: %{id: "id_user"}},
              %{id: "cluster_id", plan: %{id: "id_cluster"}}
            ]
          }
        }}
      end)

      {:ok, subscription} = Payments.create_platform_subscription(%{}, plan, user)

      refute subscription.id == sub.id
      assert subscription.account_id == account.id

      refute refetch(sub)
    end

    test "It can autoprovision stripe customers" do
      account = insert(:account, user_count: 2, cluster_count: 0, root_user: build(:user))
      user = insert(:user, roles: %{admin: true}, account: account)
      plan = insert(:platform_plan,
        external_id: "plan_id",
        line_items: [
          %{name: "user", dimension: :user, external_id: "id_user", period: :monthly},
          %{name: "cluster", dimension: :cluster, external_id: "id_cluster", period: :monthly},
        ]
      )

      expect(Stripe.Customer, :create, fn _ -> {:ok, %Stripe.Customer{id: "cus_id"}} end)
      expect(Stripe.Subscription, :create, fn %{
        customer: "cus_id",
        items: [%{plan: "id_user", quantity: 2}, %{plan: "id_cluster", quantity: 0}]
      } ->
        {:ok, %{
          id: "sub_id",
          items: %{
            data: [
              %{id: "user_id", plan: %{id: "id_user"}},
              %{id: "cluster_id", plan: %{id: "id_cluster"}}
            ]
          }
        }}
      end)

      {:ok, subscription} = Payments.create_platform_subscription(%{billing_address: %{
        line1: "blah",
        line2: "blah",
        city:  "blah",
        state: "blah",
        country: "blah",
        zip:   "blah",
      }}, plan, user)

      assert refetch(account).billing_customer_id == "cus_id"
      assert subscription.plan_id == plan.id
      assert subscription.account_id == user.account_id
      assert subscription.external_id == "sub_id"

      %{user: user, cluster: cluster} = Enum.into(subscription.line_items, %{}, & {&1.dimension, &1})
      assert user.id
      assert user.dimension == :user
      assert user.quantity == 2
      assert user.external_id == "user_id"

      assert cluster.id
      assert cluster.dimension == :cluster
      assert cluster.quantity == 0
      assert cluster.external_id == "cluster_id"
    end
  end

  describe "#create_subscription" do
    test "A user can create a subscription for their installation" do
      user = insert(:user, customer_id: "cus_id")
      repository = insert(:repository, publisher: build(:publisher, billing_account_id: "account_id"))
      installation = insert(:installation, user: user, repository: repository)
      plan = insert(:plan, external_id: "plan_id", repository: installation.repository)

      expect(Stripe.Token, :create, fn %{customer: "cus_id"}, [connect_account: "account_id"] ->
        {:ok, %{id: "tok_id"}}
      end)
      expect(Stripe.Customer, :create, fn %{email: _, source: "tok_id"}, [connect_account: "account_id"] ->
        {:ok, %{id: "cus_id2"}}
      end)
      expect(Stripe.Subscription, :create, fn %{
        customer: "cus_id2",
        application_fee_percent: 5,
        items: [%{plan: "plan_id"}]
      }, [connect_account: "account_id"] ->
        {:ok, %{id: "sub_id", items: %{data: [%{id: "item_id"}]}}}
      end)
      {:ok, subscription} = Payments.create_subscription(plan, installation, user)

      assert subscription.installation_id == installation.id
      assert subscription.plan_id == plan.id
      assert subscription.customer_id == "cus_id2"
      assert subscription.external_id == "sub_id"
      assert subscription.line_items.item_id == "item_id"

      assert_receive {:event, %PubSub.SubscriptionCreated{item: ^subscription}}
    end

    test "It can create a subscription with line items" do
      user = insert(:user, customer_id: "cus_id")
      repository = insert(:repository, publisher: build(:publisher, billing_account_id: "account_id"))
      installation = insert(:installation, user: user, repository: repository)
      plan = insert(:plan,
        repository: installation.repository,
        external_id: "plan_id",
        line_items: %{
          items: [
            %{name: "stor", dimension: "storage", external_id: "id_stor", period: :monthly},
            %{name: "user", dimension: "user", external_id: "id_user", period: :monthly},
          ]
        }
      )
      expect(Stripe.Token, :create, fn %{customer: "cus_id"}, [connect_account: "account_id"] ->
        {:ok, %{id: "tok_id"}}
      end)
      expect(Stripe.Customer, :create, fn %{email: _, source: "tok_id"}, [connect_account: "account_id"] ->
        {:ok, %{id: "cus_id2"}}
      end)
      expect(Stripe.Subscription, :create, fn %{
        customer: "cus_id2",
        application_fee_percent: 5,
        items: [%{plan: "plan_id"}, %{plan: "id_stor", quantity: 1}, %{plan: "id_user", quantity: 2}]
      }, [connect_account: "account_id"] ->
        {:ok, %{
          id: "sub_id",
          items: %{
            data: [
              %{id: "item_id"},
              %{id: "stor_id", plan: %{id: "id_stor"}},
              %{id: "user_id", plan: %{id: "id_user"}}
            ]
          }
        }}
      end)

      {:ok, subscription} = Payments.create_subscription(%{
        line_items: %{
          items: [
            %{dimension: "storage", quantity: 1},
            %{dimension: "user", quantity: 2}
          ]
        }
      }, plan, installation, user)

      assert subscription.installation_id == installation.id
      assert subscription.plan_id == plan.id
      assert subscription.customer_id == "cus_id2"
      assert subscription.external_id == "sub_id"

      assert subscription.line_items.item_id == "item_id"
      [storage, user] = subscription.line_items.items
      assert storage.id
      assert storage.dimension == "storage"
      assert storage.quantity == 1
      assert storage.external_id == "stor_id"
      assert user.id
      assert user.dimension == "user"
      assert user.quantity == 2
      assert user.external_id == "user_id"
    end

    test "Mismapped plan/installations will fail" do
      plan = insert(:plan)
      %{user: user} = installation = insert(:installation, user: build(:user, customer_id: "cus_id"))

      {:error, :forbidden} = Payments.create_subscription(plan, installation, user)
    end

    test "Users without registered customers will fail" do
      user = insert(:user)
      repository = insert(:repository, publisher: build(:publisher, billing_account_id: "account_id"))
      installation = insert(:installation, user: user, repository: repository)
      plan = insert(:plan, repository: installation.repository)

      {:error, _} = Payments.create_subscription(plan, installation, user)
    end
  end


  describe "#update_line_item/3" do
    test "A subscriber can update individual line items" do
      expect(Stripe.SubscriptionItem, :update, fn "si_id", %{quantity: 2}, [connect_account: "account_id"] ->
        {:ok, %{}}
      end)
      user = insert(:user)
      repository = insert(:repository, publisher: build(:publisher, billing_account_id: "account_id"))
      installation = insert(:installation, user: user, repository: repository)
      plan = insert(:plan,
        repository: installation.repository,
        external_id: "plan_id",
        line_items: %{
          items: [
            %{name: "stor", dimension: "storage", external_id: "id_stor", period: :monthly},
            %{name: "user", dimension: "user", external_id: "id_user", period: :monthly},
          ]
        })
      subscription = insert(:subscription, installation: installation, plan: plan, line_items: %{
        item_id: "some_id",
        items: [
          %{id: Ecto.UUID.generate(), external_id: "si_id", quantity: 1, dimension: "storage"},
          %{id: Ecto.UUID.generate(), external_id: "si_id2", quantity: 1, dimension: "user"},
        ]
      })

      {:ok, subscription} = Payments.update_line_item(
        %{dimension: "storage", quantity: 2},
        subscription,
        user
      )

      assert_receive {:event, %PubSub.SubscriptionUpdated{item: ^subscription}}

      assert subscription.line_items.item_id == "some_id"
      [%{dimension: "storage"} = storage, %{dimension: "user"} = user] = subscription.line_items.items

      assert storage.id
      assert storage.external_id == "si_id"
      assert storage.quantity == 2

      assert user.id
      assert user.external_id == "si_id2"
      assert user.quantity == 1
    end

    test "Users cannot update other user's subscriptions" do
      user = insert(:user)
      repository = insert(:repository, publisher: build(:publisher, billing_account_id: "account_id"))
      installation = insert(:installation, repository: repository)
      plan = insert(:plan,
        repository: installation.repository,
        external_id: "plan_id",
        line_items: %{
          items: [
            %{name: "stor", dimension: "storage", external_id: "id_stor", period: :monthly},
            %{name: "user", dimension: "user", external_id: "id_user", period: :monthly},
          ]
        })
      subscription = insert(:subscription, installation: installation, plan: plan, line_items: %{
        item_id: "some_id",
        items: [
          %{id: Ecto.UUID.generate(), external_id: "si_id", quantity: 1, dimension: "storage"},
          %{id: Ecto.UUID.generate(), external_id: "si_id2", quantity: 1, dimension: "user"},
        ]
      })

      {:error, :forbidden} = Payments.update_line_item(
        %{dimension: "storage", quantity: 2},
        subscription,
        user
      )
    end
  end

  describe "#cancel_platform_subscription/2" do
    test "it can delete the subscription in db + stripe" do
      account = insert(:account)
      user = insert(:user, account: account, roles: %{admin: true})
      sub = insert(:platform_subscription, account: account, external_id: "sub_id")
      expect(Stripe.Subscription, :cancel, fn "sub_id" -> {:ok, %{}} end)

      {:ok, s} = Payments.cancel_platform_subscription(user)

      assert s.id == sub.id
    end
  end

  describe "#create_trial_plan/0" do
    test "it can create a trial pro-type plan" do
      {:ok, plan} = Payments.create_trial_plan()

      assert plan.trial
      refute plan.enterprise
      for f <- ~w(audit multi_cluster user_management vpn)a,
        do: assert Map.get(plan.features, f)
    end
  end

  describe "#sync_usage/1" do
    setup [:setup_root_user]
    test "if the account is on no plan, it'll just de-mark" do
      account = insert(:account, usage_updated: true)

      {:ok, up} = Payments.sync_usage(account)

      assert up.id == account.id
      refute up.usage_updated
    end

    test "if the account is on a platform plan, it will update", %{account: account} do
      {:ok, account} = Ecto.Changeset.change(account, %{cluster_count: 2, user_count: 3})
                       |> Core.Repo.update()
      subscription = insert(:platform_subscription, external_id: "ext_id", account: account, line_items: [
        %{id: Ecto.UUID.generate(), external_id: "si_1", quantity: 1, dimension: :user},
        %{id: Ecto.UUID.generate(), external_id: "si_2", quantity: 0, dimension: :cluster},
      ])

      expect(Stripe.SubscriptionItem, :update, 2, fn
        "si_1", %{quantity: 3} -> {:ok, %{}}
        "si_2", %{quantity: 2} -> {:ok, %{}}
      end)

      {:ok, updated} = Payments.sync_usage(account)

      assert updated.id == subscription.id

      %{user: user, cluster: cluster} = Enum.into(updated.line_items, %{}, & {&1.dimension, &1})

      assert user.quantity == 3
      assert cluster.quantity == 2
    end
  end

  describe "#update_platform_plan/3" do
    test "users can change platform plans" do
      expect(Stripe.Subscription, :update, fn
        "sub_id",
        %{items: [
          %{id: "si_1", deleted: true},
          %{plan: "id_user", quantity: 1},
          %{plan: "service_plan"}
        ]} -> {:ok, %{
          id: "sub_id",
          items: %{
            data: [
              %{id: "metered_id", plan: %{id: "service_plan"}},
              %{id: "user_id", plan: %{id: "id_user"}}
            ]
          }
        }}
      end)

      user = insert(:user, roles: %{admin: true})
      plan = insert(:platform_plan,
        external_id: "pl_id2",
        service_plan: "service_plan",
        line_items: [
          %{name: "user", dimension: :user, external_id: "id_user", period: :monthly},
        ]
      )

      old_plan = insert(:platform_plan,
        external_id: "pl_id",
        line_items: [
          %{name: "user", dimension: :user, external_id: "it_1", period: :monthly},
        ]
      )

      insert(:platform_subscription,
        external_id: "sub_id",
        account: user.account,
        plan: old_plan,
        line_items: [
          %{id: Ecto.UUID.generate(), external_id: "si_1", quantity: 1, dimension: :user},
        ]
      )

      {:ok, updated} = Payments.update_platform_plan(plan, user)

      assert updated.external_id == "sub_id"
      assert updated.metered_id == "metered_id"

      [%{dimension: :user} = user] = updated.line_items

      assert user.id
      assert user.external_id == "user_id"
      assert user.quantity == 1
    end
  end

  describe "#has_feature?/2" do
    test "if a user's plan has a feature, then it returns true" do
      account = insert(:account)
      enable_features(account, [:user_management])
      user = insert(:user, account: account)
      assert Payments.has_feature?(user, :user_management)
    end

    test "if a user's plan is enterprise, it get's any feature" do
      account = insert(:account)
      insert(:platform_subscription, account: account, plan: build(:platform_plan, enterprise: true, features: %{user_management: false}))
      user = insert(:user, account: account)
      assert Payments.has_feature?(user, :user_management)
    end

    test "if a user's account is grandfathered, then it returns true" do
      account = insert(:account, grandfathered_until: Timex.now() |> Timex.shift(days: 1))
      insert(:platform_subscription, account: account, plan: build(:platform_plan, features: %{user_management: false}))
      user = insert(:user, account: account)
      assert Payments.has_feature?(user, :user_management)

      account = insert(:account, grandfathered_until: Timex.now() |> Timex.shift(days: -1))
      insert(:platform_subscription, account: account, plan: build(:platform_plan, features: %{user_management: false}))
      user = insert(:user, account: account)
      refute Payments.has_feature?(user, :user_management)
    end

    test "if a user's account is delinquent then it returns false" do
      account = insert(:account, delinquent_at: Timex.now() |> Timex.shift(days: -100))
      insert(:platform_subscription, account: account, plan: build(:platform_plan, features: %{user_management: true}))
      user = insert(:user, account: account)
      refute Payments.has_feature?(user, :user_management)

      account = insert(:account, delinquent_at: Timex.now())
      insert(:platform_subscription, account: account, plan: build(:platform_plan, features: %{user_management: true}))
      user = insert(:user, account: account)
      assert Payments.has_feature?(user, :user_management)
    end

    test "if a user's account has no plan it returns false" do
      account = insert(:account)
      user = insert(:user, account: account)
      refute Payments.has_feature?(user, :user_management)
    end

    test "if a user's account is doesn't have the feature, then it returns false" do
      account = insert(:account)
      insert(:platform_subscription, account: account, plan: build(:platform_plan, features: %{user_management: false}))
      user = insert(:user, account: account)
      refute Payments.has_feature?(user, :user_management)
    end
  end

  describe "#delete_platform_subscription/1" do
    setup [:setup_root_user]

    test "it will delete in stripe and db", %{user: user, account: account} do
      sub = insert(:platform_subscription, account: account, external_id: "ext_id")
      expect(Stripe.Subscription, :cancel, fn "ext_id" -> {:ok, %{}} end)

      {:ok, deleted} = Payments.delete_platform_subscription(user)

      assert deleted.id == account.id
      refute deleted.subscription

      refute refetch(sub)
    end

    test "you cannot delete enterprise subscriptions", %{user: user, account: account} do
      insert(:platform_subscription, account: account, external_id: "ext_id", plan: build(:platform_plan, enterprise: true))

      {:error, "to remove an enterprise" <> _} = Payments.delete_platform_subscription(user)
    end

    test "users w/o perms cannot delete", %{account: account} do
      insert(:platform_subscription, account: account, external_id: "ext_id")
      user = insert(:user, account: account)

      {:error, _} = Payments.delete_platform_subscription(user)
    end
  end

  describe "#delete_payment_method/2" do
    test "it can detach a payment method from the customer" do
      account = insert(:account, billing_customer_id: "cus_id")
      user = admin_user(account)
      expect(Stripe.PaymentMethod, :detach, fn %{payment_method: "card"} -> {:ok, %Stripe.PaymentMethod{id: "card"}} end)

      {:ok, _} = Payments.delete_payment_method("card", user)
    end

    test "non admins cannot delete" do
      account = insert(:account, billing_customer_id: "cus_id")
      user    = insert(:user, account: account)

      {:error, _} = Payments.delete_payment_method("card", user)
    end
  end

  describe "#default_payment_method/2" do
    test "it can detach a payment method from the customer" do
      account = insert(:account, billing_customer_id: "cus_id")
      user = admin_user(account)
      expect(Stripe.Customer, :update, fn "cus_id", %{invoice_settings: %{default_payment_method: "card"}} ->
        {:ok, %Stripe.Customer{id: "cus_id"}}
      end)

      {:ok, _} = Payments.default_payment_method(user, "card")
    end

    test "non admins cannot delete" do
      account = insert(:account, billing_customer_id: "cus_id")
      user    = insert(:user, account: account)

      {:error, _} = Payments.default_payment_method(user, "card")
    end
  end

  describe "#limited?/2" do
    test "users under the limit are not limited" do
      account = insert(:account)
      user = insert(:user, account: account)

      refute Payments.limited?(user, :user)
    end

    test "users over the limit w/o a subscription are limited" do
      account = insert(:account, user_count: 5)
      user = insert(:user, account: account)

      assert Payments.limited?(user, :user)
    end

    test "users with a subscription over the limit are not limited" do
      account = insert(:account, user_count: 5)
      insert(:platform_subscription, account: account)
      user = insert(:user, account: account)

      refute Payments.limited?(user, :user)
    end

    test "grandfathered users are not limited" do
      account = insert(:account, user_count: 5, grandfathered_until: Timex.now() |> Timex.shift(hours: 1))
      user = insert(:user, account: account)

      refute Payments.limited?(user, :user)
    end

    test "delinquent users are always limited" do
      account = insert(:account, delinquent_at: Timex.now())
      insert(:platform_subscription, account: account)
      user = insert(:user, account: account)

      assert Payments.limited?(user, :user)
    end
  end

  describe "#setup_enterprise_plan/1" do
    test "will add an account to the current enterprise plan" do
      account = insert(:account)
      plan = insert(:platform_plan, name: "Enterprise")

      {:ok, subscription} = Payments.setup_enterprise_plan(account.id)

      assert subscription.account_id == account.id
      assert subscription.plan_id == plan.id
      refute subscription.external_id
    end

    test "it will set up a plan for a user with a trial" do
      plan = insert(:platform_plan, name: "Enterprise", enterprise: true)
      trial = insert(:platform_plan, name: "Pro Trial", trial: true)
      account = insert(:account)
      insert(:platform_subscription, account: account, plan: trial)
      user = insert(:user, account: account)

      {:ok, subscription} = Payments.setup_enterprise_plan(user)

      assert subscription.account_id == account.id
      assert subscription.plan_id == plan.id
    end
  end

  describe "#begin_trail/1" do
    setup [:setup_root_user, :setup_trial]
    test "it will start a trial plan for a fresh account", %{account: account, plan: trial} do
      {:ok, sub} = Payments.begin_trial(account)

      assert sub.account_id == account.id
      assert sub.plan_id == trial.id

      assert refetch(account).trialed

      assert Group.for_account(account.id)
             |> Core.Repo.aggregate(:count) == 3
      assert Role.for_account(account.id)
             |> Core.Repo.aggregate(:count) == 4
    end

    test "trialed accounts will not be able to trial again" do
      account = insert(:account, trialed: true)

      {:error, _} = Payments.begin_trial(account)
    end
  end

  describe "#migrate_plans/0" do
    test "it can reset the features on nonenterprise plans" do
      enterprise = insert(:platform_plan, enterprise: true)
      self_serve = insert_list(3, :platform_plan)

      {:ok, result} = Payments.migrate_plans()

      refute result[enterprise.id]

      for plan <- self_serve do
        plan = refetch(plan)
        assert Core.Schema.PlatformPlan.features()
              |> Enum.all?(&Map.get(plan.features, &1))
      end
    end
  end

  describe "#expire_trial/1" do
    test "it will remove a trial and clean up cluster dependencies" do
      sub = insert(:platform_subscription)
      user = insert(:user, account: sub.account, upgrade_to: Ecto.UUID.generate())
      deps = for _ <- 1..3, do: insert(:cluster_dependency, cluster: insert(:cluster, owner: user))
      ignore = insert(:user, upgrade_to: Ecto.UUID.generate())
      ignore_deps = for _ <- 1..3, do: insert(:cluster_dependency, cluster: insert(:cluster, owner: ignore))

      {:ok, _} = Payments.expire_trial(sub)

      refute refetch(sub)
      refute refetch(user).upgrade_to
      for dep <- deps,
        do: refute refetch(dep)

      assert refetch(ignore).upgrade_to
      for dep <- ignore_deps,
        do: assert refetch(dep)
    end
  end

  describe "#update_plan/3" do
    test "Users can change plans" do
      expect(Stripe.Subscription, :update, fn
        "sub_id",
        %{items: [
          %{id: "some_id", deleted: true},
          %{id: "si_1", deleted: true},
          %{id: "si_2", deleted: true},
          %{plan: "pl_id2"},
          %{plan: "id_stor", quantity: 1},
          %{plan: "id_user", quantity: 0}
        ]},
        [connect_account: "account_id"] -> {:ok, %{
          id: "sub_id",
          items: %{
            data: [
              %{id: "item_id"},
              %{id: "stor_id", plan: %{id: "id_stor"}},
              %{id: "user_id", plan: %{id: "id_user"}}
            ]
          }
        }}
      end)

      user = insert(:user)
      repository = insert(:repository, publisher: build(:publisher, billing_account_id: "account_id"))
      installation = insert(:installation, user: user, repository: repository)
      plan = insert(:plan,
        repository: installation.repository,
        external_id: "pl_id2",
        line_items: %{
          included: [%{dimension: "storage", quantity: 1}, %{dimension: "user", quantity: 2}],
          items: [
            %{name: "stor", dimension: "storage", external_id: "id_stor", period: :monthly},
            %{name: "user", dimension: "user", external_id: "id_user", period: :monthly},
          ]
        }
      )

      old_plan = insert(:plan,
        repository: installation.repository,
        external_id: "pl_id",
        line_items: %{
          included: [%{dimension: "storage", quantity: 1}, %{dimension: "user", quantity: 1}],
          items: [
            %{name: "stor", dimension: "storage", external_id: "it_1", period: :monthly},
            %{name: "user", dimension: "user", external_id: "it_2", period: :monthly},
          ]
        }
      )
      subscription = insert(:subscription,
        external_id: "sub_id",
        installation: installation,
        plan: old_plan,
        line_items: %{
          item_id: "some_id",
          items: [
            %{id: Ecto.UUID.generate(), external_id: "si_1", quantity: 1, dimension: "storage"},
            %{id: Ecto.UUID.generate(), external_id: "si_2", quantity: 1, dimension: "user"},
          ]
        }
      )

      {:ok, updated} = Payments.update_plan(plan, subscription, user)

      assert_receive {:event, %PubSub.SubscriptionUpdated{item: ^updated}}

      assert updated.external_id == "sub_id"
      assert updated.line_items.item_id == "item_id"
      [%{dimension: "storage"} = storage, %{dimension: "user"} = user] = updated.line_items.items

      assert storage.id
      assert storage.external_id == "stor_id"
      assert storage.quantity == 1

      assert user.id
      assert user.external_id == "user_id"
      assert user.quantity == 0
    end

    test "Users cannot change other users' plans" do
      user = insert(:user)
      repository = insert(:repository, publisher: build(:publisher, billing_account_id: "account_id"))
      installation = insert(:installation, repository: repository)
      plan = insert(:plan,
        repository: installation.repository,
        external_id: "pl_id2",
        line_items: %{
          included: [%{dimension: "storage", quantity: 1}, %{dimension: "user", quantity: 2}],
          items: [
            %{name: "stor", dimension: "storage", external_id: "id_stor", period: :monthly},
            %{name: "user", dimension: "user", external_id: "id_user", period: :monthly},
          ]
        }
      )

      old_plan = insert(:plan,
        repository: installation.repository,
        external_id: "pl_id",
        line_items: %{
          included: [%{dimension: "storage", quantity: 1}, %{dimension: "user", quantity: 1}],
          items: [
            %{name: "stor", dimension: "storage", external_id: "it_1", period: :monthly},
            %{name: "user", dimension: "user", external_id: "it_2", period: :monthly},
          ]
        }
      )
      subscription = insert(:subscription,
        external_id: "sub_id",
        installation: installation,
        plan: old_plan,
        line_items: %{
          item_id: "some_id",
          items: [
            %{id: Ecto.UUID.generate(), external_id: "it_1", quantity: 1, dimension: "storage"},
            %{id: Ecto.UUID.generate(), external_id: "it_2", quantity: 1, dimension: "user"},
          ]
        }
      )

      {:error, :forbidden} = Payments.update_plan(plan, subscription, user)
    end
  end

  describe "#initiate_checkout/1" do
    setup [:setup_root_user]
    test "it will create a checkout session", %{user: user} do
      pro_plan()
      expect(Stripe.Checkout.Session, :create, fn _ ->
        {:ok, %Stripe.Checkout.Session{url: "https://checkout.stripe.com/session_id"}}
      end)

      {:ok, session} = Payments.initiate_checkout(user)

      assert session.url == "https://checkout.stripe.com/session_id"
    end
  end

  describe "#finalize_checkout/2" do
    test "it will finalize a checkout session" do
      account = insert(:account)
      user = insert(:user, account: account)
      plan = pro_plan()
      expect(Stripe.Checkout.Session, :retrieve, fn "session_id" ->
        {:ok, %Stripe.Checkout.Session{customer: "cus_id", subscription: "sub_id"}}
      end)
      expect(Stripe.Subscription, :retrieve, fn "sub_id" -> {:ok, %Stripe.Subscription{id: "sub_id", status: "active"}} end)

      {:ok, subscription} = Payments.finalize_checkout("session_id", user)

      assert subscription.account_id == account.id
      assert subscription.external_id == "sub_id"
      assert subscription.plan_id == plan.id
      assert subscription.billing_version == 1
      assert subscription.status == :current

      %{account: account} = Repo.preload(subscription, [:account])

      assert account.billing_customer_id == "cus_id"
    end

    test "it fails rather than keep a stale status if stripe can't be reached" do
      account = insert(:account)
      user = insert(:user, account: account)
      existing = insert(:platform_subscription, account: account, external_id: "sub_old", status: :current)
      pro_plan()
      expect(Stripe.Checkout.Session, :retrieve, fn "session_id" ->
        {:ok, %Stripe.Checkout.Session{customer: "cus_id", subscription: "sub_id"}}
      end)
      expect(Stripe.Subscription, :retrieve, fn "sub_id" ->
        {:error, %Stripe.Error{source: :stripe, code: :network_error, message: "down"}}
      end)

      {:error, error} = Payments.finalize_checkout("session_id", user)

      assert is_binary(error)
      assert refetch(existing).external_id == "sub_old"
      refute refetch(account).billing_customer_id
    end

    test "it will finalize even if a subscription exists" do
      account = insert(:account)
      user = insert(:user, account: account)
      insert(:platform_subscription, account: account)
      plan = pro_plan()
      expect(Stripe.Checkout.Session, :retrieve, fn "session_id" ->
        {:ok, %Stripe.Checkout.Session{customer: "cus_id", subscription: "sub_id"}}
      end)
      expect(Stripe.Subscription, :retrieve, fn "sub_id" -> {:ok, %Stripe.Subscription{id: "sub_id", status: "active"}} end)

      {:ok, subscription} = Payments.finalize_checkout("session_id", user)

      assert subscription.account_id == account.id
      assert subscription.external_id == "sub_id"
      assert subscription.plan_id == plan.id
      assert subscription.billing_version == 1

      %{account: account} = Repo.preload(subscription, [:account])

      assert account.billing_customer_id == "cus_id"
    end
  end

  describe "#backfill_subscription/3" do
    test "it will backfill a subscription for a user" do
      account = insert(:account)
      user = insert(:user, account: account)
      plan = pro_plan()
      expect(Stripe.Subscription, :retrieve, fn "sub_id" -> {:ok, %Stripe.Subscription{id: "sub_id", status: "active"}} end)

      {:ok, subscription} = Payments.backfill_subscription(user.email, "cus_id", "sub_id")

      assert subscription.status == :current
      assert subscription.account_id == account.id
      assert subscription.external_id == "sub_id"
      assert subscription.plan_id == plan.id
      assert subscription.billing_version == 1

      assert refetch(account).billing_customer_id == "cus_id"
    end
  end

  describe "#meter_usage/4" do
    test "it reads daily buckets from stripe over whole utc days, following pagination" do
      account = insert(:account, billing_customer_id: "cus_id")
      day = 86_400
      start = DateTime.to_unix(~U[2026-10-01 00:00:00Z])
      stub(Stripe.Billing.Meter, :list, fn _, _ -> {:ok, %Stripe.List{data: mk_meters(), has_more: false}} end)
      expect(Stripe.Billing.MeterEventSummary, :list, 2, fn
        "mtr_ingest", %{customer: "cus_id", start_time: ^start, end_time: end_time, value_grouping_window: :day} = params, _ ->
          assert end_time == start + 3 * day
          case params do
            %{starting_after: "sum_2"} ->
              {:ok, %Stripe.List{has_more: false, data: [mk_summary("sum_1", start, 5)]}}
            _ ->
              {:ok, %Stripe.List{has_more: true, data: [mk_summary("sum_3", start + 2 * day, 7), mk_summary("sum_2", start + day, nil)]}}
          end
      end)

      {:ok, buckets} = Payments.meter_usage(account, :ingest, ~U[2026-10-01 13:45:00Z], ~U[2026-10-03 08:00:00Z])

      assert Enum.map(buckets, & &1.value) == [5, 0, 7]
      assert Enum.map(buckets, & &1.start_time) ==
        [~U[2026-10-01 00:00:00Z], ~U[2026-10-02 00:00:00Z], ~U[2026-10-03 00:00:00Z]]
    end

    test "accounts without a stripe customer have no usage" do
      account = insert(:account, billing_customer_id: nil)

      {:ok, []} = Payments.meter_usage(account, :ingest, ~U[2026-10-01 00:00:00Z], ~U[2026-10-02 00:00:00Z])
    end

    test "it errors when the meter doesn't exist in stripe" do
      account = insert(:account, billing_customer_id: "cus_id")
      stub(Stripe.Billing.Meter, :list, fn _, _ -> {:ok, %Stripe.List{data: [], has_more: false}} end)

      {:error, _} = Payments.meter_usage(account, :clusters, ~U[2026-10-01 00:00:00Z], ~U[2026-10-02 00:00:00Z])
    end
  end

  describe "#billing_usage/4" do
    test "billing admins can fetch usage for every meter with account counts" do
      account = insert(:account, billing_customer_id: "cus_id", cluster_count: 3, user_count: 12)
      user = insert(:user, account: account, roles: %{admin: true})
      stub(Stripe.Billing.Meter, :list, fn _, _ -> {:ok, %Stripe.List{data: mk_meters(), has_more: false}} end)
      stub(Stripe.Billing.MeterEventSummary, :list, fn
        "mtr_ingest", _, _ -> {:ok, %Stripe.List{has_more: false, data: [mk_summary("a", 0, 10), mk_summary("b", 86_400, 15)]}}
        "mtr_clusters", _, _ -> {:ok, %Stripe.List{has_more: false, data: [mk_summary("c", 0, 3)]}}
      end)

      {:ok, usage} = Payments.billing_usage(user, ~U[2026-10-01 00:00:00Z], ~U[2026-10-31 00:00:00Z], [:ingest, :clusters])

      assert usage.cluster_count == 3
      assert usage.user_count == 12
      assert [%{meter: :ingest, total: 25}, %{meter: :clusters, total: 3}] = usage.meters
    end

    test "users without billing access can't see usage" do
      account = insert(:account, billing_customer_id: "cus_id")
      user = insert(:user, account: account)
      insert(:cluster, account: account, owner: user)

      {:error, :forbidden} = Payments.billing_usage(user, ~U[2026-10-01 00:00:00Z], ~U[2026-10-31 00:00:00Z], [:ingest])
    end

    test "it rejects inverted or oversized ranges" do
      user = insert(:user, roles: %{admin: true})

      {:error, _} = Payments.billing_usage(user, ~U[2026-10-31 00:00:00Z], ~U[2026-10-01 00:00:00Z], [:ingest])
      {:error, _} = Payments.billing_usage(user, ~U[2024-01-01 00:00:00Z], ~U[2026-10-01 00:00:00Z], [:ingest])
    end
  end

  defp mk_meters() do
    [
      %Stripe.Billing.Meter{id: "mtr_ingest", event_name: "pro_data_ingested"},
      %Stripe.Billing.Meter{id: "mtr_clusters", event_name: "pro_clusters"}
    ]
  end

  defp mk_summary(id, start, value) do
    %Stripe.Billing.MeterEventSummary{id: id, start_time: start, end_time: start + 86_400, aggregated_value: value}
  end

  describe "#record_ai_usage/2" do
    test "it sends each line item's credits to its meter, keyed by the report id" do
      account = insert(:account, billing_customer_id: "cus_id")
      user = insert(:user, account: account)
      insert(:cluster, account: account, owner: user)

      expect(Stripe.API, :request, 2, fn
        %{event_name: "plural_ai_input_credits", identifier: "cus_id:report-1:input", payload: %{stripe_customer_id: "cus_id", value: 2}},
          :post, "/v1/billing/meter_events", %{}, _ -> {:ok, %{}}
        %{event_name: "plural_ai_reasoning_credits", identifier: "cus_id:report-1:reasoning", payload: %{stripe_customer_id: "cus_id", value: 3}},
          :post, "/v1/billing/meter_events", %{}, _ -> {:ok, %{}}
      end)

      {:ok, 5} = Payments.record_ai_usage(%{id: "report-1", input: 2, output: 0, reasoning: 3}, user)
    end

    test "it fails if a meter event fails, so the console retries the report" do
      account = insert(:account, billing_customer_id: "cus_id")
      user = insert(:user, account: account)
      insert(:cluster, account: account, owner: user)

      expect(Stripe.API, :request, 2, fn
        %{identifier: "cus_id:report-1:input"}, _, _, _, _ -> {:ok, %{}}
        %{identifier: "cus_id:report-1:output"}, _, _, _, _ -> {:error, %Stripe.Error{source: :stripe, code: :network_error, message: "down"}}
      end)

      {:error, _} = Payments.record_ai_usage(%{id: "report-1", input: 1, output: 1}, user)
    end

    test "it will provision a stripe customer for accounts without one" do
      root = insert(:user)
      account = insert(:account, root_user: root)
      user = insert(:user, account: account)
      insert(:cluster, account: account, owner: user)

      expect(Stripe.Customer, :create, fn %{email: _} -> {:ok, %Stripe.Customer{id: "cus_new"}} end)
      expect(Stripe.API, :request, fn %{payload: %{stripe_customer_id: "cus_new", value: 1}}, :post, _, _, _ ->
        {:ok, %{}}
      end)

      {:ok, 1} = Payments.record_ai_usage(%{id: "report-1", input: 1, output: 0}, user)

      assert refetch(account).billing_customer_id == "cus_new"
    end

    test "users without a cluster cannot report usage" do
      account = insert(:account, billing_customer_id: "cus_id")
      user = insert(:user, account: account)
      insert(:cluster, account: account, owner: insert(:user, account: account))
      reject(Stripe.API, :request, 5)

      {:error, _} = Payments.record_ai_usage(%{id: "report-1", input: 1, output: 0}, user)
    end

    test "it rejects negative credits" do
      account = insert(:account, billing_customer_id: "cus_id")
      user = insert(:user, account: account)
      insert(:cluster, account: account, owner: user)
      reject(Stripe.API, :request, 5)

      {:error, _} = Payments.record_ai_usage(%{id: "report-1", input: 2, output: -1}, user)
    end

    test "it will ignore empty reports" do
      user = insert(:user)
      reject(Stripe.API, :request, 5)

      {:ok, 0} = Payments.record_ai_usage(%{id: "report-1", input: 0, output: 0, reasoning: 0}, user)
    end
  end

  describe "#backfill_ai_items/0" do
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

      %{updated: 1, failed: 0} = Payments.backfill_ai_items()
    end
  end

  describe "#usage_alert/2" do
    setup do
      Application.put_env(:core, :ai_alert_ids, ["alrt_input", "alrt_ai"])
      on_exit(fn -> Application.put_env(:core, :ai_alert_ids, []) end)
      :ok
    end

    test "it will cut off the customer's account" do
      account = insert(:account, billing_customer_id: "cus_id")

      {:ok, updated} = Payments.usage_alert("cus_id", "alrt_ai")

      assert updated.id == account.id
      assert updated.cutoff_at
    end

    test "it will not move an existing cutoff" do
      at = Timex.now() |> Timex.shift(days: -1)
      insert(:account, billing_customer_id: "cus_id", cutoff_at: at)

      {:ok, updated} = Payments.usage_alert("cus_id", "alrt_ai")

      assert Timex.equal?(updated.cutoff_at, at)
    end

    test "it will ignore other alerts" do
      account = insert(:account, billing_customer_id: "cus_id")

      {:ok, nil} = Payments.usage_alert("cus_id", "alrt_other")

      refute refetch(account).cutoff_at
    end
  end

  describe "#cutoff_at/1" do
    test "trial or unsubscribed accounts stay cut off" do
      account = insert(:account, cutoff_at: Timex.now())
      assert Payments.cutoff_at(account)

      trial = insert(:account, cutoff_at: Timex.now())
      insert(:platform_subscription, account: trial, external_id: "sub_id", plan: build(:platform_plan, trial: true))
      assert Payments.cutoff_at(trial)
    end

    test "unfinished stripe subscriptions don't lift the cutoff" do
      account = insert(:account, cutoff_at: Timex.now())
      insert(:platform_subscription, account: account, external_id: "sub_id", status: :open)
      assert Payments.cutoff_at(account)
    end

    test "accounts with billing enabled are not cut off" do
      account = insert(:account, cutoff_at: Timex.now())
      insert(:platform_subscription, account: account, external_id: "sub_id", status: :current)
      refute Payments.cutoff_at(account)

      enterprise = insert(:account, cutoff_at: Timex.now())
      insert(:platform_subscription, account: enterprise, plan: build(:platform_plan, enterprise: true))
      refute Payments.cutoff_at(enterprise)
    end

    test "paying accounts are cut off as soon as they go delinquent" do
      delinquent_at = Timex.now() |> Timex.shift(minutes: -5)
      account = insert(:account, delinquent_at: delinquent_at)
      insert(:platform_subscription, account: account, external_id: "sub_id", status: :delinquent)

      assert Timex.equal?(Payments.cutoff_at(account), delinquent_at)
    end

    test "paying off a delinquency restores access" do
      account = insert(:account, delinquent_at: Timex.now(), billing_customer_id: "cus_id")
      insert(:platform_subscription, account: account, external_id: "sub_id", status: :delinquent)

      {:ok, account} = Payments.toggle_delinquent("cus_id", nil)

      refute Payments.cutoff_at(account)
    end
  end
end
