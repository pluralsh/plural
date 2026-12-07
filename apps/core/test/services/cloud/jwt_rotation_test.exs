defmodule Core.Services.Cloud.JwtRotationTest do
  use Core.SchemaCase, async: false
  use Mimic
  alias Core.Clients.Console
  alias Core.Services.Cloud
  alias Core.Services.Cloud.JwtRotation

  setup do
    oidc = insert(:oidc_provider)
    owner = insert(:user)
    %{configuration: conf} = Cloud.add_configuration(%{owner: owner}, "test", "token", oidc, owner)
    {:ok, conf: conf}
  end

  describe "#run/1" do
    test "it rotates shared instances by updating their service deployment", %{conf: conf} do
      %{external_id: svc_id} = inst = insert(:console_instance, type: :shared, configuration: conf)

      expect(Req, :post, fn _, [graphql: {_, %{id: ^svc_id, attributes: %{configuration: config}}}] ->
        send self(), {:config, config}
        {:ok, %Req.Response{status: 200, body: %{"data" => %{"updateServiceDeployment" => %{"id" => svc_id}}}}}
      end)

      %{ok: [_], error: []} = JwtRotation.run()

      %{configuration: %{jwt_secret: secret}} = refetch(inst)
      refute secret == conf.jwt_secret

      assert_receive {:config, config}
      assert Enum.find(config, & &1.name == :jwt_secret).value == secret
    end

    test "it rotates dedicated instances by updating their stack", %{conf: conf} do
      %{external_id: stack_id} = inst = insert(:console_instance, type: :dedicated, configuration: conf)
      me_q = Console.queries(:me_q)

      expect(Core.Services.Cloud.Poller, :repository, fn -> {:ok, "repo-id"} end)
      expect(Core.Services.Cloud.Poller, :project, fn -> {:ok, "proj-id"} end)
      expect(Req, :post, 2, fn
        _, [graphql: {^me_q, _}] -> {:ok, %Req.Response{status: 200, body: %{"data" => %{"me" => %{"id" => "me-id"}}}}}
        _, [graphql: {_, %{id: ^stack_id, attributes: attrs}}] ->
          send self(), {:attrs, attrs}
          {:ok, %Req.Response{status: 200, body: %{"data" => %{"updateStack" => %{"id" => stack_id}}}}}
      end)

      %{ok: [_], error: []} = JwtRotation.run(type: :dedicated)

      %{configuration: %{jwt_secret: secret}} = refetch(inst)
      refute secret == conf.jwt_secret

      assert_receive {:attrs, attrs}
      %{value: secrets} = Enum.find(attrs.environment, & &1.name == "TF_VAR_service_secrets")
      assert Jason.decode!(secrets)["jwt_secret"] == secret
    end

    test "it reports sync failures but keeps the new secret", %{conf: conf} do
      inst = insert(:console_instance, type: :shared, configuration: conf)

      expect(Req, :post, fn _, _ -> {:error, :timeout} end)

      %{ok: [], error: [{name, _}]} = JwtRotation.run()

      assert name == inst.name
      refute refetch(inst).configuration.jwt_secret == conf.jwt_secret
    end

    test "it can filter by type and dry run", %{conf: conf} do
      shared = insert(:console_instance, type: :shared, configuration: conf)
      dedicated = insert(:console_instance, type: :dedicated, configuration: conf)
      undeployed = insert(:console_instance, type: :shared, configuration: conf, external_id: nil)

      %{ok: ok} = JwtRotation.run(dry_run: true)
      assert length(ok) == 3

      for inst <- [shared, dedicated, undeployed],
        do: assert refetch(inst).configuration.jwt_secret == conf.jwt_secret
    end
  end
end
