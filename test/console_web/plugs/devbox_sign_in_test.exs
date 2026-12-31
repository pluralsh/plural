defmodule ConsoleWeb.Plugs.DevboxSignInTest do
  use ConsoleWeb.ConnCase, async: true
  alias Console.Devboxes

  @query ~s({"query": "query { me { id } }"})

  defp gql(conn, user, from) do
    {:ok, token, _} = Console.Guardian.encode_and_sign(user)
    conn = put_req_header(conn, "authorization", "Bearer #{token}")
    conn = if from, do: put_req_header(conn, Devboxes.sign_in_header(), from), else: conn

    conn
    |> put_req_header("content-type", "application/json")
    |> post("/gql", @query)
  end

  describe "a user's sign-in arriving from a devbox" do
    test "passes when it isn't from a devbox", %{conn: conn} do
      user = insert(:user)
      assert %{"data" => %{"me" => %{"id" => id}}} = gql(conn, user, nil) |> json_response(200)
      assert id == user.id
    end

    test "passes for the owner of an instance whose runner allows it", %{conn: conn} do
      inst = insert(:devbox_instance, status: :running, devbox: insert(:devbox, console_sign_in: true))
      assert %{"data" => %{"me" => %{"id" => _}}} = gql(conn, inst.user, inst.id) |> json_response(200)
    end

    test "is refused unless the runner allows it", %{conn: conn} do
      inst = insert(:devbox_instance, status: :running)
      assert gql(conn, inst.user, inst.id).status == 403
    end

    test "is refused for anyone but the owner", %{conn: conn} do
      inst = insert(:devbox_instance, status: :running, devbox: insert(:devbox, console_sign_in: true))
      assert gql(conn, insert(:user), inst.id).status == 403
    end
  end

  describe "sockets" do
    defp gql_ws_socket(from) do
      %Absinthe.GraphqlWS.Socket{
        absinthe: %{opts: [context: %{}]},
        connect_info: %{x_headers: if(from, do: [{Devboxes.sign_in_header(), from}], else: [])},
        endpoint: ConsoleWeb.Endpoint,
        handler: ConsoleWeb.GraphqlWSSocket,
        keepalive: 30_000,
        pubsub: Console.PubSub
      }
    end

    test "graphql-ws holds a sign-in from a devbox to its owner, if its runner allows it" do
      inst = insert(:devbox_instance, status: :running)
      {:ok, token, _} = Console.Guardian.encode_and_sign(inst.user)
      params = %{"token" => "Bearer #{token}"}

      {:error, _, _} = ConsoleWeb.GraphqlWSSocket.handle_init(params, gql_ws_socket(inst.id))
      {:ok, _, _} = ConsoleWeb.GraphqlWSSocket.handle_init(params, gql_ws_socket(nil))

      inst.devbox |> Ecto.Changeset.change(console_sign_in: true) |> Console.Repo.update!()
      {:ok, _, _} = ConsoleWeb.GraphqlWSSocket.handle_init(params, gql_ws_socket(inst.id))
    end

    test "a graphql-ws sign-in from a devbox closes when it's revoked" do
      inst = insert(:devbox_instance, status: :running, devbox: insert(:devbox, console_sign_in: true))
      {:ok, token, _} = Console.Guardian.encode_and_sign(inst.user)

      {:ok, _, socket} = ConsoleWeb.GraphqlWSSocket.handle_init(%{"token" => "Bearer #{token}"}, gql_ws_socket(inst.id))
      Devboxes.revoke_console_sign_ins(inst.id)

      assert_receive %Phoenix.Socket.Broadcast{event: "disconnect"} = msg
      assert {:stop, :normal, _} = ConsoleWeb.GraphqlWSSocket.handle_message(msg, socket)
    end

    test "a user socket from a devbox is identified by it, so revoking disconnects it" do
      inst = insert(:devbox_instance, status: :running, devbox: insert(:devbox, console_sign_in: true))
      {:ok, token, _} = Console.Guardian.encode_and_sign(inst.user)
      params = %{"token" => "Bearer #{token}"}

      {:ok, socket} = ConsoleWeb.UserSocket.connect(params, %Phoenix.Socket{}, %{x_headers: [{Devboxes.sign_in_header(), inst.id}]})
      assert ConsoleWeb.UserSocket.id(socket) == Devboxes.sign_in_topic(inst.id)

      {:ok, socket} = ConsoleWeb.UserSocket.connect(params, %Phoenix.Socket{}, %{x_headers: []})
      assert ConsoleWeb.UserSocket.id(socket) == nil
    end

    test "the user socket does too" do
      inst = insert(:devbox_instance, status: :running)
      {:ok, token, _} = Console.Guardian.encode_and_sign(inst.user)
      params = %{"token" => "Bearer #{token}"}
      socket = %Phoenix.Socket{}
      from = %{x_headers: [{Devboxes.sign_in_header(), inst.id}]}

      {:error, :unauthorized} = ConsoleWeb.UserSocket.connect(params, socket, from)
      {:ok, _} = ConsoleWeb.UserSocket.connect(params, socket, %{x_headers: []})
    end
  end
end
