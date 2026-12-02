defmodule Core.MCP.RouterTest do
  use Core.SchemaCase, async: false
  use Mimic
  import Plug.Test
  import Plug.Conn
  alias Core.MCP.{Jwt, Router}

  @opts Router.init([])
  @protocol "2025-06-18"

  describe "authorization" do
    test "it rejects requests without a bearer token" do
      conn =
        rpc("initialize", init_params(), nil, auth: nil)
        |> Router.call(@opts)

      assert conn.status == 403
    end

    test "it rejects tokens that fail to verify" do
      expect(Jwt, :exchange, fn "token" -> {:error, :signature_error} end)

      assert Router.call(rpc("initialize", init_params()), @opts).status == 403
    end

    test "it rejects tokens without an allowed group" do
      expect(Jwt, :exchange, fn "token" -> {:ok, %{"groups" => ["eng"]}} end)

      assert Router.call(rpc("initialize", init_params()), @opts).status == 403
    end

    for claims <- [%{"admin" => true}, %{"groups" => ["ops"]}, %{"groups" => ["eng", "sales"]}] do
      test "it allows #{inspect(claims)}" do
        claims = unquote(Macro.escape(claims))
        expect(Jwt, :exchange, fn "token" -> {:ok, claims} end)

        assert Router.call(rpc("initialize", init_params()), @opts).status == 200
      end
    end

    test "unauthenticated bodies are rejected before they are parsed" do
      conn =
        conn(:post, "https://localhost/mcp", "{not json")
        |> put_req_header("content-type", "application/json")
        |> Router.call(@opts)

      assert conn.status == 403
    end

    test "every request is authorized, not just initialize" do
      session = initialize!()
      expect(Jwt, :exchange, fn "token" -> {:ok, %{"groups" => []}} end)

      assert Router.call(rpc("tools/list", %{}, session), @opts).status == 403
    end
  end

  describe "transport" do
    test "plain http is redirected to https" do
      conn =
        conn(:post, "http://mcp.plural.sh/mcp", "{}")
        |> Router.call(@opts)

      assert conn.status in [301, 307]
      assert [location] = get_resp_header(conn, "location")
      assert String.starts_with?(location, "https://mcp.plural.sh")
    end

    test "https terminated at the ingress is honored" do
      allow_sales()

      conn =
        rpc("initialize", init_params(), nil, url: "http://mcp.plural.sh/mcp")
        |> put_req_header("x-forwarded-proto", "https")
        |> Router.call(@opts)

      assert conn.status == 200
    end

    test "the legacy /sse url serves streamable http" do
      allow_sales()
      url = "https://localhost/sse"

      conn = Router.call(rpc("initialize", init_params(), nil, url: url), @opts)
      assert decode(conn)["result"]["serverInfo"]["name"] == "Plural MCP Server"
      [session] = get_resp_header(conn, "mcp-session-id")
      Router.call(rpc("notifications/initialized", nil, session, url: url), @opts)

      %{"result" => %{"tools" => tools}} =
        Router.call(rpc("tools/list", %{}, session, url: url), @opts)
        |> decode()

      assert length(tools) == 13
    end

    test "the legacy /message endpoint is gone" do
      allow_sales()

      assert Router.call(rpc("initialize", init_params(), nil, url: "https://localhost/message"), @opts).status == 404
    end
  end

  describe "protocol" do
    test "initialize negotiates the protocol and advertises tools" do
      allow_sales()

      conn = Router.call(rpc("initialize", init_params()), @opts)
      %{"result" => result} = decode(conn)

      assert result["protocolVersion"] == @protocol
      assert result["serverInfo"]["name"] == "Plural MCP Server"
      assert result["capabilities"]["tools"]
      assert [_] = get_resp_header(conn, "mcp-session-id")
    end

    test "ping works on an initialized session" do
      session = initialize!()

      assert %{"result" => %{}} = Router.call(rpc("ping", %{}, session), @opts) |> decode()
    end

    test "tools/list returns every tool with its schema intact" do
      session = initialize!()

      %{"result" => %{"tools" => tools}} =
        Router.call(rpc("tools/list", %{}, session), @opts)
        |> decode()

      by_name = Map.new(tools, & {&1["name"], &1})
      assert map_size(by_name) == 13

      for mod <- tool_modules() do
        tool = by_name[mod.name()]
        assert tool, "#{mod.name()} is not listed"
        assert tool["description"] == mod.description()
        assert tool["inputSchema"] == Jason.decode!(Jason.encode!(mod.schema()))
      end
    end

    test "tools/call returns tool output as text content" do
      user = insert(:user)
      session = initialize!()

      %{"result" => result} =
        rpc("tools/call", %{"name" => "account", "arguments" => %{"email" => user.email}}, session)
        |> Router.call(@opts)
        |> decode()

      refute result["isError"]
      [%{"type" => "text", "text" => text}] = result["content"]
      assert Jason.decode!(text)["id"] == user.id
    end

    test "tools/call passes arguments through to the tool" do
      session = initialize!()

      %{"result" => %{"content" => [%{"text" => text}]}} =
        rpc("tools/call", %{"name" => "account", "arguments" => %{"email" => "nobody@plural.sh"}}, session)
        |> Router.call(@opts)
        |> decode()

      assert text == "no user with email nobody@plural.sh"
    end

    test "tool failures come back as isError results" do
      session = initialize!()

      %{"result" => result} =
        rpc("tools/call", %{"name" => "account", "arguments" => %{}}, session)
        |> Router.call(@opts)
        |> decode()

      assert result["isError"]
      assert [%{"text" => "email is required"}] = result["content"]
    end

    test "unknown tools are json-rpc errors" do
      session = initialize!()

      %{"error" => error} =
        rpc("tools/call", %{"name" => "bogus", "arguments" => %{}}, session)
        |> Router.call(@opts)
        |> decode()

      assert error["code"] == -32602
    end

    # lookups that miss: every tool must answer with text and leave the session usable,
    # and none of these paths reach stripe or the cloud apis
    @misses [
      {"account", %{"email" => "nobody@plural.sh"}},
      {"account_users", %{"account_id" => Ecto.UUID.generate()}},
      {"add_enterprise_plan", %{"account_id" => Ecto.UUID.generate()}},
      {"console_cluster", %{"name" => "nope"}},
      {"reap_cloud_cluster", %{"name" => "nope"}},
      {"remove_enterprise_plan", %{"account_id" => Ecto.UUID.generate()}},
      {"add_oidc_binding", %{"instance_name" => "nope", "email" => "nobody@plural.sh"}},
      {"setup_trial", %{"account_id" => "not-a-uuid"}},
      {"list_plans", %{}},
      {"modify_pro_plan", %{"base_price_id" => "price_1", "metered_price_id" => "price_2"}},
      {"add_domain_mapping", %{"account_id" => Ecto.UUID.generate(), "domain" => "nope.plural.sh"}},
      {"delete_user", %{"email" => "nobody@plural.sh"}},
      {"wire_subscription", %{"email" => "nobody@plural.sh", "customer_id" => "cus_1", "subscription_id" => "sub_1"}}
    ]

    test "the miss table covers every tool" do
      assert Enum.sort(Enum.map(@misses, &elem(&1, 0))) == Enum.sort(Enum.map(tool_modules(), & &1.name()))
    end

    for {name, args} <- @misses do
      test "#{name} answers with text when nothing matches" do
        session = initialize!()

        # isError is fine here (eg bang lookups raising), a json-rpc error is not
        %{"result" => %{"content" => [%{"type" => "text", "text" => text}]}} =
          rpc("tools/call", %{"name" => unquote(name), "arguments" => unquote(Macro.escape(args))}, session)
          |> Router.call(@opts)
          |> decode()

        assert is_binary(text) and text != ""
        assert %{"result" => %{}} = Router.call(rpc("ping", %{}, session), @opts) |> decode()
      end
    end

    test "requests without a session are rejected" do
      allow_sales()

      conn = Router.call(rpc("tools/list", %{}), @opts)

      assert conn.status in 400..404
    end
  end

  defp allow_sales(), do: stub(Jwt, :exchange, fn "token" -> {:ok, %{"groups" => ["sales"]}} end)

  defp initialize!() do
    allow_sales()
    conn = Router.call(rpc("initialize", init_params()), @opts)
    assert conn.status == 200
    [session] = get_resp_header(conn, "mcp-session-id")

    assert Router.call(rpc("notifications/initialized", nil, session), @opts).status in 200..299
    session
  end

  defp init_params() do
    %{
      "protocolVersion" => @protocol,
      "capabilities" => %{},
      "clientInfo" => %{"name" => "test", "version" => "0.0.1"}
    }
  end

  defp rpc(method, params, session \\ nil, opts \\ []) do
    body = %{"jsonrpc" => "2.0", "method" => method}
    body = if params, do: Map.merge(body, %{"id" => 1, "params" => params}), else: body

    conn(:post, Keyword.get(opts, :url, "https://localhost/mcp"), Jason.encode!(body))
    |> put_req_header("content-type", "application/json")
    |> put_req_header("accept", "application/json, text/event-stream")
    |> put_req_header("mcp-protocol-version", @protocol)
    |> maybe_header("authorization", Keyword.get(opts, :auth, "Bearer token"))
    |> maybe_header("mcp-session-id", session)
  end

  defp maybe_header(conn, _, nil), do: conn
  defp maybe_header(conn, name, value), do: put_req_header(conn, name, value)

  defp tool_modules() do
    {:ok, mods} = :application.get_key(:core, :modules)
    Enum.filter(mods, fn mod ->
      match?(["Core", "MCP", "Tools", _], Module.split(mod)) and Code.ensure_loaded?(mod) and function_exported?(mod, :invoke, 1)
    end)
  end

  # responses come back as a json body or an sse stream; on a stream, skip any notifications
  # (no id) and return the json-rpc response
  defp decode(%{resp_body: "{" <> _ = body}), do: Jason.decode!(body)
  defp decode(%{resp_body: body}) do
    Regex.scan(~r/^data: (.*)$/m, body, capture: :all_but_first)
    |> Enum.map(fn [data] -> Jason.decode!(data) end)
    |> Enum.find(&Map.has_key?(&1, "id"))
  end
end
