defmodule ConsoleWeb.GraphqlWSSocketTest do
  use Console.DataCase, async: false
  alias Absinthe.GraphqlWS.Transport
  alias Console.PubSub
  alias ConsoleWeb.GraphqlWSSocket

  defp socket() do
    %Absinthe.GraphqlWS.Socket{
      absinthe: %{
        schema: Console.GraphQl,
        pipeline: {Console.GraphQl.Limits, :pipeline},
        opts: [context: %{pubsub: ConsoleWeb.Endpoint}]
      },
      connect_info: %{},
      endpoint: ConsoleWeb.Endpoint,
      handler: GraphqlWSSocket,
      keepalive: 30_000,
      pubsub: Elixir.Console.PubSub
    }
  end

  describe "#handle_init/2" do
    test "it accepts a user jwt" do
      user = insert(:user)
      {:ok, token, _} = Console.Guardian.encode_and_sign(user)

      {:ok, %{name: email}, _} = GraphqlWSSocket.handle_init(%{"token" => "Bearer #{token}"}, socket())

      assert email == user.email
    end

    test "it accepts an access token, with or without a scheme" do
      token = insert(:access_token)

      {:ok, %{name: email}, _} = GraphqlWSSocket.handle_init(%{"token" => token.token}, socket())
      assert email == token.user.email

      {:ok, %{name: ^email}, _} = GraphqlWSSocket.handle_init(%{"Authorization" => "Token #{token.token}"}, socket())
    end

    test "it rejects unknown tokens without crashing" do
      {:error, _, _} = GraphqlWSSocket.handle_init(%{"token" => "console-bogus"}, socket())
      {:error, _, _} = GraphqlWSSocket.handle_init(%{"token" => "not-a-jwt"}, socket())
      {:error, _, _} = GraphqlWSSocket.handle_init(%{}, socket())
    end
  end

  describe "subscriptions" do
    test "deltas are pushed to subscribers" do
      {:ok, token, _} = Console.Guardian.encode_and_sign(admin_user())
      {:ok, _, socket} = GraphqlWSSocket.handle_init(%{"token" => token}, socket())
      %{id: id} = svc = insert(:service)

      {:ok, socket} = Transport.handle_inbound(%{
        "id" => "sub",
        "type" => "subscribe",
        "payload" => %{"query" => "subscription { serviceDeploymentDelta { delta payload { id } } }"}
      }, %{socket | initialized?: true})

      PubSub.Consumers.Rtc.handle_event(%PubSub.ServiceUpdated{item: svc})

      assert_receive %Phoenix.Socket.Broadcast{event: "subscription:data"} = msg, 1_000
      {:push, {:text, frame}, _} = Transport.handle_info(msg, socket)
      assert %{"id" => "sub", "type" => "next", "payload" => %{"data" => %{
        "serviceDeploymentDelta" => %{"delta" => "UPDATE", "payload" => %{"id" => ^id}}
      }}} = Jason.decode!(IO.iodata_to_binary(frame))
    end
  end
end
