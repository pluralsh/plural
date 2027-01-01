defmodule ConsoleWeb.Plugs.WorkbenchMCPTest do
  use ConsoleWeb.ConnCase, async: false
  use Mimic
  alias Console.PseudoFS
  alias Console.Schema.WorkbenchTool.Configuration
  alias Console.Schema.WorkbenchTool.Configuration.HttpConfiguration
  alias Pseudofs.V1.StatResponse

  # anubis runs tool calls in its own process, so stubs have to be global to reach them
  setup :set_mimic_global

  @version "2025-06-18"

  @input_schema %{
    "type" => "object",
    "properties" => %{"query" => %{"type" => "string", "description" => "the search query"}},
    "required" => ["query"]
  }

  describe "authorization" do
    test "it will 401 without credentials" do
      bench = insert(:workbench)

      build_conn()
      |> mcp_headers()
      |> post("/mcp/workbench/#{bench.id}", Jason.encode!(initialize()))
      |> response(401)
    end

    test "the external host doesn't serve a workbench to a user token by its id" do
      bench = insert(:workbench)

      build_conn()
      |> add_auth_headers(admin())
      |> mcp_headers()
      |> post("/ext/mcp/workbench/#{bench.id}", Jason.encode!(initialize()))
      |> response(403)

      build_conn()
      |> mcp_headers()
      |> post("/ext/mcp/workbench/#{bench.id}", Jason.encode!(initialize()))
      |> response(401)
    end

    test "the external host still serves a devbox instance its own workbench by id, for older gateways" do
      inst = insert(:devbox_instance, user: admin())
      {:ok, token, _} = Console.Devboxes.Credentials.console_token(inst)

      conn = scoped_request(token, "/ext/mcp/workbench/#{inst.workbench_id}")
      assert %{"result" => %{"serverInfo" => _}} = json_response(conn, 200)

      scoped_request(token, "/ext/mcp/workbench/#{insert(:workbench).id}")
      |> response(403)
    end

    test "it will 403 for a user without read access" do
      bench = insert(:workbench)

      request(insert(:user), bench, initialize())
      |> response(403)
    end

    test "it will 404 for an unknown workbench" do
      request(admin(), %{id: Ecto.UUID.generate()}, initialize())
      |> response(404)
    end

    test "it will 404 for a malformed workbench id" do
      request(admin(), %{id: "not-a-uuid"}, initialize())
      |> response(404)
    end

  end

  describe "devbox console tokens" do
    test "they reach the instance's own workbench as its owner" do
      inst = insert(:devbox_instance, user: admin())
      {:ok, token, _} = Console.Devboxes.Credentials.console_token(inst)

      devbox_request(token, inst.workbench_id)
      |> response(200)
    end

    test "they can't reach other workbenches, even ones the owner can read" do
      inst = insert(:devbox_instance, user: admin())
      {:ok, token, _} = Console.Devboxes.Credentials.console_token(inst)

      devbox_request(token, insert(:workbench).id)
      |> response(403)
    end

    test "they stop working once the instance ends" do
      inst = insert(:devbox_instance, user: admin())
      {:ok, token, _} = Console.Devboxes.Credentials.console_token(inst)
      {:ok, _} = Console.Devboxes.end_instance(inst, :cancelled, "test")

      devbox_request(token, inst.workbench_id)
      |> response(401)
    end

    test "they need the workbench_mcp scope" do
      inst = insert(:devbox_instance, user: admin())
      {:ok, token, _} = Console.Devboxes.Credentials.mint_ai_proxy_token(inst)

      devbox_request(token, inst.workbench_id)
      |> response(401)
    end

    test "they aren't a console login" do
      inst = insert(:devbox_instance, user: admin())
      {:ok, token, _} = Console.Devboxes.Credentials.console_token(inst)

      build_conn()
      |> put_req_header("authorization", "Bearer #{token}")
      |> put_req_header("content-type", "application/json")
      |> post("/gql", Jason.encode!(%{query: "query { me { id } }"}))
      |> json_response(200)
      |> case do
        %{"data" => %{"me" => nil}, "errors" => [%{"message" => "unauthenticated"}]} -> :ok
        resp -> flunk("devbox token authenticated /gql: #{inspect(resp)}")
      end
    end
  end

  describe "agent run tools" do
    test "only the bound root thread can update the run and another thread cannot replay its MCP session" do
      owner = admin()
      inst = insert(:devbox_instance, user: owner)
      thread = insert(:devbox_instance_session, instance: inst)
      sibling = insert(:devbox_instance_session, instance: inst)
      run = insert_devbox_run( runner_type: :devbox, devbox_instance: inst, devbox_instance_session: thread, user: owner, mode: :analyze)
      {:ok, token, _} = Console.Devboxes.Credentials.console_token(inst)
      session = devbox_handshake(token, inst.workbench_id, thread.id)
      call = fn id, name, args -> devbox_call(token, inst.workbench_id, session, id, "tools/call", %{name: name, arguments: args}) end

      assert %{"result" => %{"tools" => tools}} = devbox_call(token, inst.workbench_id, session, thread.id, "tools/list", %{})
      assert Enum.any?(tools, &(&1["name"] == "updateAgentRunAnalysis"))
      refute Enum.any?(tools, &(&1["name"] == "agentPrReview"))
      assert %{"error" => _} = call.(sibling.id, "updateAgentRunAnalysis", %{summary: "wrong", analysis: "wrong"})
      assert %{"error" => _} = call.(thread.id, "fetchAgentRunTodos", %{runId: run.id})
      assert %{"result" => %{"content" => _}} = call.(thread.id, "updateAgentRunAnalysis", %{summary: "result", analysis: "details"})
      assert Console.Repo.reload!(run).analysis.summary == "result"

      todo = %{title: "Read checkout", description: "Inspect the files", done: true}
      assert %{"result" => _} = call.(thread.id, "updateAgentRunTodos", %{todos: [todo]})
      assert %{"result" => %{"content" => [%{"text" => result}]}} = call.(thread.id, "fetchAgentRunTodos", %{})
      assert %{"todos" => [%{"title" => "Read checkout", "done" => true}]} = Jason.decode!(result)

      other = devbox_handshake(token, inst.workbench_id, sibling.id)
      assert %{"result" => %{"tools" => tools}} = devbox_call(token, inst.workbench_id, other, sibling.id, "tools/list", %{})
      refute Enum.any?(tools, &(&1["name"] == "updateAgentRunAnalysis"))
      Console.Repo.update!(Ecto.Changeset.change(run, status: :cancelled))
      assert %{"result" => %{"isError" => true}} = call.(thread.id, "updateAgentRunAnalysis", %{summary: "after", analysis: "done"})
      assert Console.Repo.reload!(run).analysis.summary == "result"
    end

    test "review publication validates the bound PR and uses the managed run's SCM connection" do
      owner = admin()
      inst = insert(:devbox_instance, user: owner)
      thread = insert(:devbox_instance_session, instance: inst)
      conn = insert(:scm_connection, default: true)
      pr = insert(:pull_request, url: "https://github.com/pluralsh/console/pull/42")
      insert_devbox_run( runner_type: :devbox, devbox_instance: inst, devbox_instance_session: thread,
        user: owner, mode: :review, followup_pr_url: pr.url)
      {:ok, token, _} = Console.Devboxes.Credentials.console_token(inst)
      session = devbox_handshake(token, inst.workbench_id, thread.id)
      args = %{url: pr.url, confidence: "B", summary: "Ready after a minor fix", confidenceComment: "Coverage is good.",
        files: [%{filename: "lib/a.ex", summary: "Adds a check"}],
        comments: [%{filename: "lib/a.ex", line: 2, endLine: 3, title: "Handle missing value", body: "Return an error.", priority: "P2"}]}
      call = fn attrs -> devbox_call(token, inst.workbench_id, session, thread.id, "tools/call", %{name: "agentPrReview", arguments: attrs}) end
      assert %{"result" => %{"isError" => true}} = call.(%{args | url: "https://github.com/pluralsh/console/pull/41"})
      expect(Console.Deployments.Pr.Dispatcher, :agent_review, fn connection, target, review ->
        assert connection.id == conn.id and target.id == pr.id
        assert review.confidence == :b
        assert [%{priority: :p2, line: 2, end_line: 3}] = review.comments
        {:ok, "review-comment"}
      end)
      assert %{"result" => _} = call.(args)
      assert Console.Repo.reload!(pr).review_comment_id == "review-comment"
    end
  end

  describe "tools/list" do
    test "it exposes read-only tools with their schemas intact" do
      user = admin()
      bench = insert(:workbench)
      get = http_tool(bench, :get)
      post = http_tool(bench, :post)

      {user, bench, session} = handshake(user, bench)
      %{"result" => %{"tools" => tools}} = call(user, bench, session, "tools/list", %{})

      names = Enum.map(tools, & &1["name"])
      assert "http_integration_#{get.name}" in names
      refute "http_integration_#{post.name}" in names

      tool = Enum.find(tools, & &1["name"] == "http_integration_#{get.name}")
      # the configured schema is advertised verbatim under the wrapper the changeset casts
      # off.  anubis would otherwise run this through Peri and mangle it into nested garbage
      assert tool["inputSchema"] == %{
        "type" => "object",
        "properties" => %{"input" => @input_schema},
        "required" => ["input"]
      }
      assert tool["annotations"]["readOnlyHint"]
    end

    test "it won't expose function tools, which are gated behind an approval flow" do
      user = admin()
      bench = insert(:workbench)
      plain = http_tool(bench, :get)
      fun = http_tool(bench, :get, function: true)

      {user, bench, session} = handshake(user, bench)
      %{"result" => %{"tools" => tools}} = call(user, bench, session, "tools/list", %{})

      names = Enum.map(tools, & &1["name"])
      assert "http_integration_#{plain.name}" in names
      refute "http_integration_#{fun.name}" in names
    end

    test "it can be narrowed by tool name" do
      user = admin()
      bench = insert(:workbench)
      first = http_tool(bench, :get)
      second = http_tool(bench, :get)

      {user, bench, session} = handshake(user, bench, "?tools=http_integration_#{first.name}")
      %{"result" => %{"tools" => tools}} =
        call(user, bench, session, "tools/list", %{}, "?tools=http_integration_#{first.name}")

      assert Enum.map(tools, & &1["name"]) == ["http_integration_#{first.name}"]
      refute "http_integration_#{second.name}" in Enum.map(tools, & &1["name"])
    end

    test "it can be narrowed by the advertised MCP name when the tool name contains dots" do
      user = admin()
      bench = insert(:workbench)
      dotted = http_tool(bench, :get, name: "search.prod")
      other = http_tool(bench, :get)

      query = "?tools=http_integration_search_prod"
      {user, bench, session} = handshake(user, bench, query)
      %{"result" => %{"tools" => tools}} = call(user, bench, session, "tools/list", %{}, query)

      assert Enum.map(tools, & &1["name"]) == ["http_integration_search_prod"]
      refute "http_integration_#{other.name}" in Enum.map(tools, & &1["name"])
      assert dotted.name == "search.prod"
    end

    test "it errors when distinct tool names sanitize to the same MCP name" do
      user = admin()
      bench = insert(:workbench)
      http_tool(bench, :get, name: "my.tool")
      http_tool(bench, :get, name: "my_tool")

      {user, bench, session} = handshake(user, bench)
      %{"error" => error} = call(user, bench, session, "tools/list", %{})

      assert error["message"] =~ "collision"
      assert error["message"] =~ "http_integration_my_tool"
    end

    test "it rejects an unknown category filter" do
      bench = insert(:workbench)

      request(admin(), bench, initialize(), query: "?categories=bogus")
      |> response(400)
    end

    test "it won't list tools as a different user of the same workbench" do
      owner = admin()
      other = admin()
      bench = insert(:workbench)
      http_tool(bench, :get)

      {_owner, bench, session} = handshake(owner, bench)

      %{"error" => error} = call(other, bench, session, "tools/list", %{})

      assert error["message"] =~ "not bound"
      refute owner.id == other.id
    end
  end

  describe "tools/call" do
    test "it dispatches through the tool's implementation" do
      user = admin()
      bench = insert(:workbench)
      tool = http_tool(bench, :get)

      me = self()
      expect(Req, :request, fn opts ->
        send(me, {:req, opts})
        {:ok, %Req.Response{status: 200, body: "some results"}}
      end)

      {user, bench, session} = handshake(user, bench)

      %{"result" => result} =
        call(user, bench, session, "tools/call", %{
          "name" => "http_integration_#{tool.name}",
          "arguments" => %{"input" => %{"query" => "postgres"}}
        })

      refute result["isError"]
      assert hd(result["content"])["text"] =~ "some results"

      assert_receive {:req, opts}
      assert opts[:method] == :get
      assert opts[:url] == "https://example.com/search"
      # the body template renders off `input`, so this pins down the wrapper semantics too
      assert opts[:body] =~ "postgres"
    end

    test "it lists and calls an attached exa's tools" do
      user = admin()
      bench = insert(:workbench)
      exa = insert(:workbench_tool, tool: :exa, name: "web", categories: [:search])
      insert(:workbench_tool_association, workbench: bench, tool: exa)
      schema = %{"type" => "object", "properties" => %{"query" => %{"type" => "string"}}, "required" => ["query"]}

      stub(Console.AI.Workbench.MCP, :list_tools, fn _ ->
        {:ok, [%Console.AI.MCP.Tool{name: "web_search_exa", description: "searches", input_schema: schema}]}
      end)
      expect(Console.AI.Workbench.MCP, :invoke, fn _, "web_search_exa", %{"query" => "elixir"} -> {:ok, "found"} end)

      {user, bench, session} = handshake(user, bench, "?categories=search")
      %{"result" => %{"tools" => [tool]}} = call(user, bench, session, "tools/list", %{}, "?categories=search")

      assert tool["name"] == "exa_web_web_search_exa"
      assert tool["inputSchema"] == schema
      assert tool["annotations"]["readOnlyHint"]

      %{"result" => result} = call(user, bench, session, "tools/call", %{
        "name" => tool["name"],
        "arguments" => %{"query" => "elixir"}
      }, "?categories=search")

      refute result["isError"]
      assert hd(result["content"])["text"] == "found"
    end

    test "a tool's upstream error comes back as its message, not a crash" do
      user = admin()
      bench = insert(:workbench)
      tool = http_tool(bench, :get)

      # the shape kazan returns for a kube 404, which Jason can't encode
      expect(Console.AI.Tools.Workbench.Http, :implement, fn _ ->
        {:error, {:http_error, 404, %{
          "apiVersion" => "v1", "code" => 404, "kind" => "Status", "reason" => "NotFound",
          "message" => "pods \"devbox-gateway-6994f9f967-2q2qv\" not found"
        }}}
      end)

      {user, bench, session} = handshake(user, bench)

      %{"result" => result} =
        call(user, bench, session, "tools/call", %{
          "name" => "http_integration_#{tool.name}",
          "arguments" => %{"input" => %{"query" => "postgres"}}
        })

      assert result["isError"]
      assert hd(result["content"])["text"] == ~s(pods "devbox-gateway-6994f9f967-2q2qv" not found)
    end

    test "it returns a structured result's content, not the persisted rows beside it" do
      user = admin()
      bench = insert(:workbench)
      tool = http_tool(bench, :get)
      # what the observability tools return: content for the model, rows the UI persists
      content = ~s({"logs":[{"message":"poll success"}]})
      expect(Console.AI.Tool, :implement, fn _, _ ->
        {:ok, %{content: content, logs: [%{message: "poll success", labels: %{"pod" => "console-0"}}]}}
      end)

      {user, bench, session} = handshake(user, bench)

      %{"result" => result} =
        call(user, bench, session, "tools/call", %{
          "name" => "http_integration_#{tool.name}",
          "arguments" => %{"input" => %{"query" => "postgres"}}
        })

      refute result["isError"]
      assert [%{"type" => "text", "text" => ^content}] = result["content"]
    end

    test "other structured results come back as JSON" do
      user = admin()
      bench = insert(:workbench)
      tool = http_tool(bench, :get)
      expect(Console.AI.Tool, :implement, fn _, _ -> {:ok, %{series: [%{name: "cpu", values: [1, 2]}]}} end)

      {user, bench, session} = handshake(user, bench)

      %{"result" => result} =
        call(user, bench, session, "tools/call", %{
          "name" => "http_integration_#{tool.name}",
          "arguments" => %{"input" => %{"query" => "postgres"}}
        })

      [%{"text" => text}] = result["content"]
      assert Jason.decode!(text) == %{"series" => [%{"name" => "cpu", "values" => [1, 2]}]}
    end

    test "it rejects arguments that fail the tool's changeset" do
      user = admin()
      bench = insert(:workbench)
      tool = http_tool(bench, :get)

      {user, bench, session} = handshake(user, bench)

      %{"error" => error} =
        call(user, bench, session, "tools/call", %{
          "name" => "http_integration_#{tool.name}",
          "arguments" => %{}
        })

      assert error["code"] == -32602
    end

    test "it enforces workbench admission policies on tool calls" do
      user = admin()
      bench = insert(:workbench)
      tool = http_tool(bench, :get)
      policy = insert(:policy, policy: """
      package plrl.wb.admission

      sample := 0

      deny[{"message": "blocked"}] if {
        true
      }
      """)
      insert(:workbench_policy, workbench: bench, policy: policy, matches: %{regexes: [".*"]})

      {user, bench, session} = handshake(user, bench)

      %{"error" => error} =
        call(user, bench, session, "tools/call", %{
          "name" => "http_integration_#{tool.name}",
          "arguments" => %{"input" => %{"query" => "postgres"}}
        })

      assert error["message"] =~ "Policy denied"
    end

    test "it won't run a session against a workbench it wasn't bound to" do
      user = admin()
      bound = insert(:workbench)
      other = insert(:workbench)
      tool = http_tool(bound, :get)
      http_tool(other, :get)

      {user, bound, session} = handshake(user, bound)

      %{"error" => error} =
        call(user, other, session, "tools/call", %{
          "name" => "http_integration_#{tool.name}",
          "arguments" => %{"input" => %{"query" => "postgres"}}
        })

      assert error["message"] =~ "not bound"
      refute bound.id == other.id
    end

    test "it won't run a session as a different user of the same workbench" do
      owner = admin()
      other = admin()
      bench = insert(:workbench)
      tool = http_tool(bench, :get)

      {_owner, bench, session} = handshake(owner, bench)

      %{"error" => error} =
        call(other, bench, session, "tools/call", %{
          "name" => "http_integration_#{tool.name}",
          "arguments" => %{"input" => %{"query" => "postgres"}}
        })

      assert error["message"] =~ "not bound"
      refute owner.id == other.id
    end
  end

  describe "filesystem tools" do
    setup do
      stub(PseudoFS, :enabled?, fn -> true end)
      :ok
    end

    @read_tools ~w(workbench_list_files workbench_stat_file workbench_read_file workbench_glob_files workbench_grep_files)
    @write_tools ~w(workbench_write_file workbench_mkdir workbench_move_file workbench_delete_file)

    test "readers can list and read, and do not see write tools" do
      user = insert(:user)
      bench = insert(:workbench, read_bindings: [%{user_id: user.id}])
      post = http_tool(bench, :post)
      wid = bench.id

      expect(PseudoFS, :iterdir, fn ^wid, "/reports" ->
        {:ok, [%{path: "/reports/a.md", name: "a.md", kind: :file}]}
      end)
      expect(PseudoFS, :stat, fn ^wid, "/reports/a.md" ->
        {:ok, %StatResponse{kind: :FILE, size: 5}}
      end)
      expect(PseudoFS, :read_text, fn ^wid, "/reports/a.md" -> {:ok, "hello"} end)
      expect(PseudoFS, :glob, fn ^wid, "/**/*.md", 0 ->
        {:ok, [%{path: "/reports/a.md", name: "a.md", kind: :file}]}
      end)
      expect(PseudoFS, :grep, fn ^wid, "/", "hello", _ ->
        {:ok, [%{
          path: "/reports/a.md",
          line_number: 2,
          line: "hello",
          before: [%{line_number: 1, text: "prev"}],
          after: [%{line_number: 3, text: "next"}]
        }]}
      end)

      {user, bench, session} = handshake(user, bench)
      %{"result" => %{"tools" => tools}} = call(user, bench, session, "tools/list", %{})
      names = Enum.map(tools, & &1["name"])

      assert Enum.all?(@read_tools, &(&1 in names))
      refute Enum.any?(@write_tools, &(&1 in names))
      refute "http_integration_#{post.name}" in names
      assert Enum.find(tools, & &1["name"] == "workbench_read_file")["annotations"]["readOnlyHint"]

      %{"result" => list} = call(user, bench, session, "tools/call", %{
        "name" => "workbench_list_files",
        "arguments" => %{"path" => "/workbench/reports"}
      })
      refute list["isError"]
      assert hd(list["content"])["text"] =~ "/workbench/reports/a.md"

      %{"result" => read} = call(user, bench, session, "tools/call", %{
        "name" => "workbench_read_file",
        "arguments" => %{"path" => "/workbench/reports/a.md"}
      })
      refute read["isError"]
      assert hd(read["content"])["text"] == "hello"

      %{"result" => glob} = call(user, bench, session, "tools/call", %{
        "name" => "workbench_glob_files",
        "arguments" => %{"pattern" => "/workbench/**/*.md"}
      })
      assert hd(glob["content"])["text"] =~ "/workbench/reports/a.md"

      %{"result" => grep} = call(user, bench, session, "tools/call", %{
        "name" => "workbench_grep_files",
        "arguments" => %{"pattern" => "hello"}
      })
      assert hd(grep["content"])["text"] ==
        "/workbench/reports/a.md-1-prev\n/workbench/reports/a.md:2:hello\n/workbench/reports/a.md-3-next"
    end

    test "a file larger than the inline cap returns a download url" do
      user = insert(:user)
      bench = insert(:workbench, read_bindings: [%{user_id: user.id}])
      wid = bench.id

      expect(PseudoFS, :stat, fn ^wid, "/reports/big.txt" ->
        {:ok, %StatResponse{kind: :FILE, size: 60_000}}
      end)

      {user, bench, session} = handshake(user, bench)
      %{"result" => read} = call(user, bench, session, "tools/call", %{
        "name" => "workbench_read_file",
        "arguments" => %{"path" => "/workbench/reports/big.txt"}
      })

      refute read["isError"]
      assert hd(read["content"])["text"] =~ "/v1/workbenches/files/download?token="
    end

    test "writers can create a file and readers cannot call write tools" do
      writer = insert(:user)
      reader = insert(:user)
      bench = insert(:workbench,
        write_bindings: [%{user_id: writer.id}],
        read_bindings: [%{user_id: reader.id}],
        modes: %{filesystem: %{delete: true}}
      )
      post = http_tool(bench, :post)
      wid = bench.id

      expect(PseudoFS, :write_file, fn ^wid, "/notes/a.md", ["hello"] -> {:ok, 5} end)
      expect(PseudoFS, :write_file, fn ^wid, "/notes/empty.md", [""] -> {:ok, 0} end)
      expect(PseudoFS, :mkdir, fn ^wid, "/notes", [parents: true, exist_ok: true] -> :ok end)
      expect(PseudoFS, :rename, fn ^wid, "/notes/a.md", "/notes/b.md" -> {:ok, "/notes/b.md"} end)
      expect(PseudoFS, :delete, fn ^wid, "/notes/b.md" -> :ok end)
      stub(PseudoFS, :stat, fn
        ^wid, "/notes/a.md" -> {:ok, %StatResponse{kind: :FILE, size: 5}}
        ^wid, "/notes/empty.md" -> {:ok, %StatResponse{kind: :FILE, size: 0}}
        ^wid, "/notes" -> {:ok, %StatResponse{kind: :DIRECTORY, size: 0}}
        ^wid, "/notes/b.md" -> {:ok, %StatResponse{kind: :FILE, size: 5}}
      end)

      {writer, bench, session} = handshake(writer, bench)
      %{"result" => %{"tools" => tools}} = call(writer, bench, session, "tools/list", %{})
      names = Enum.map(tools, & &1["name"])
      assert Enum.all?(@write_tools, &(&1 in names))
      refute "http_integration_#{post.name}" in names
      refute Enum.find(tools, & &1["name"] == "workbench_write_file")["annotations"]["readOnlyHint"]

      %{"result" => written} = call(writer, bench, session, "tools/call", %{
        "name" => "workbench_write_file",
        "arguments" => %{"path" => "/workbench/notes/a.md", "content" => "hello"}
      })
      refute written["isError"]
      assert hd(written["content"])["text"] =~ "/workbench/notes/a.md"

      %{"result" => cleared} = call(writer, bench, session, "tools/call", %{
        "name" => "workbench_write_file",
        "arguments" => %{"path" => "/workbench/notes/empty.md", "content" => ""}
      })
      refute cleared["isError"]
      assert hd(cleared["content"])["text"] =~ "/workbench/notes/empty.md"

      for {name, args} <- [
        {"workbench_mkdir", %{"path" => "/workbench/notes"}},
        {"workbench_move_file", %{"source" => "/workbench/notes/a.md", "target" => "/workbench/notes/b.md"}},
        {"workbench_delete_file", %{"path" => "/workbench/notes/b.md"}}
      ] do
        %{"result" => result} = call(writer, bench, session, "tools/call", %{"name" => name, "arguments" => args})
        refute result["isError"]
      end

      {reader, bench, reader_session} = handshake(reader, bench)
      %{"result" => %{"tools" => reader_tools}} = call(reader, bench, reader_session, "tools/list", %{})
      refute "workbench_write_file" in Enum.map(reader_tools, & &1["name"])

      %{"error" => error} = call(reader, bench, reader_session, "tools/call", %{
        "name" => "workbench_write_file",
        "arguments" => %{"path" => "/workbench/notes/a.md", "content" => "nope"}
      })
      assert error["message"] == "Invalid params"
      assert String.downcase(error["data"]["message"]) =~ "tool not found"
    end

    test "the filesystem category returns only file tools" do
      user = admin()
      bench = insert(:workbench, modes: %{filesystem: %{delete: true}})
      http = http_tool(bench, :get)

      {user, bench, session} = handshake(user, bench, "?categories=filesystem")
      %{"result" => %{"tools" => tools}} =
        call(user, bench, session, "tools/list", %{}, "?categories=filesystem")

      names = Enum.map(tools, & &1["name"])
      assert Enum.all?(@read_tools ++ @write_tools, &(&1 in names))
      refute "http_integration_#{http.name}" in names
    end

    test "an open session loses file actions the workbench turns off" do
      user = admin()
      bench = insert(:workbench, modes: %{filesystem: %{delete: true}})
      reject(PseudoFS, :delete, 2)
      reject(PseudoFS, :write_file, 3)

      {user, bench, session} = handshake(user, bench)
      %{"result" => %{"tools" => tools}} = call(user, bench, session, "tools/list", %{})
      assert "workbench_delete_file" in Enum.map(tools, & &1["name"])

      Console.Repo.get!(Console.Schema.Workbench, bench.id)
      |> Ecto.Changeset.change()
      |> Ecto.Changeset.put_embed(:modes, %{filesystem: %{update: false, delete: false}})
      |> Console.Repo.update!()

      for {name, args, message} <- [
        {"workbench_delete_file", %{"path" => "/workbench/notes/a.md"}, "file deletes are turned off"},
        {"workbench_write_file", %{"path" => "/workbench/notes/a.md", "content" => "x"}, "file updates are turned off"}
      ] do
        response = call(user, bench, session, "tools/call", %{"name" => name, "arguments" => args})
        assert inspect(response) =~ message, inspect(response)
        refute get_in(response, ["result", "isError"]) == false
      end
    end

    test "write tools follow the workbench's file action modes" do
      user = admin()

      for {modes, expected} <- [
        {nil, ~w(workbench_write_file workbench_mkdir workbench_move_file)},
        {%{filesystem: %{delete: true}}, @write_tools},
        {%{filesystem: %{update: false}}, []},
        {%{filesystem: %{update: false, delete: true}}, ["workbench_delete_file"]}
      ] do
        bench = insert(:workbench, modes: modes)
        {user, bench, session} = handshake(user, bench, "?categories=filesystem")
        %{"result" => %{"tools" => tools}} =
          call(user, bench, session, "tools/list", %{}, "?categories=filesystem")

        names = Enum.map(tools, & &1["name"])
        assert Enum.all?(@read_tools, &(&1 in names))
        assert Enum.filter(@write_tools, &(&1 in names)) == expected, inspect(modes)
      end
    end
  end

  defp admin(), do: insert(:user, roles: %{admin: true})

  describe "edit tools" do
    @elicits %{"elicitation" => %{}}

    test "clients that can't elicit never see them" do
      user = admin()
      bench = insert(:workbench, modes: %{kubernetes: %{update: true, delete: true, exec: true, drain: true}})
      fun = http_tool(bench, :post, function: true)

      {user, bench, session} = handshake(user, bench)
      %{"result" => %{"tools" => tools}} = call(user, bench, session, "tools/list", %{})

      names = Enum.map(tools, & &1["name"])
      refute "http_function_call_#{fun.name}" in names
      refute "exec_k8s_pod" in names
      refute "update_k8s_resource" in names
    end

    test "clients that can elicit see function tools and the kubernetes actions the workbench enables" do
      user = admin()
      bench = insert(:workbench, modes: %{kubernetes: %{update: true, delete: false, exec: true, drain: true}})
      fun = http_tool(bench, :post, function: true)

      {user, bench, session} = handshake(user, bench, "", @elicits)
      %{"result" => %{"tools" => tools}} = call(user, bench, session, "tools/list", %{})

      names = Enum.map(tools, & &1["name"])
      assert "http_function_call_#{fun.name}" in names
      assert "update_k8s_resource" in names
      assert "exec_k8s_pod" in names
      assert "drain_k8s_node" in names
      refute "delete_k8s_resource" in names

      exec = Enum.find(tools, & &1["name"] == "exec_k8s_pod")
      refute exec["annotations"]["readOnlyHint"]
      assert exec["annotations"]["destructiveHint"]
    end

    test "readers never see them" do
      user = insert(:user)
      bench = insert(:workbench, read_bindings: [%{user_id: user.id}], modes: %{kubernetes: %{exec: true}})
      fun = http_tool(bench, :post, function: true)

      {user, bench, session} = handshake(user, bench, "", @elicits)
      %{"result" => %{"tools" => tools}} = call(user, bench, session, "tools/list", %{})

      names = Enum.map(tools, & &1["name"])
      refute "http_function_call_#{fun.name}" in names
      refute "exec_k8s_pod" in names
    end

    test "kubernetes actions keep the workbench's namespace restrictions" do
      user = admin()
      bench = insert(:workbench, modes: %{kubernetes: %{update: true, exclude_namespaces: ["kube-system"]}})

      {user, bench, session} = handshake(user, bench, "", @elicits)

      %{"error" => error} =
        call(user, bench, session, "tools/call", %{
          "name" => "update_k8s_resource",
          "arguments" => %{
            "cluster" => "mgmt",
            "version" => "v1",
            "kind" => "ConfigMap",
            "name" => "foo",
            "namespace" => "kube-system",
            "json" => "{}",
            "explanation" => "testing"
          }
        })

      assert error["code"] == -32602
      assert inspect(error["data"]) =~ "excluded"
      refute Console.Repo.exists?(Console.Schema.WorkbenchMcpApproval)
    end

    test "a devbox thread gets the edit tools without eliciting, a devbox without one doesn't" do
      inst = insert(:devbox_instance, user: admin(), workbench: build(:workbench, modes: %{kubernetes: %{exec: true}}))
      thread = insert(:devbox_instance_session, instance: inst, user: inst.user)
      {:ok, token, _} = Console.Devboxes.Credentials.console_token(inst)

      session = devbox_handshake(token, inst.workbench_id, thread.id)
      %{"result" => %{"tools" => tools}} = devbox_call(token, inst.workbench_id, session, thread.id, "tools/list", %{})
      assert "exec_k8s_pod" in Enum.map(tools, & &1["name"])

      session = devbox_handshake(token, inst.workbench_id, nil, @elicits)
      %{"result" => %{"tools" => tools}} = devbox_call(token, inst.workbench_id, session, nil, "tools/list", %{})
      refute "exec_k8s_pod" in Enum.map(tools, & &1["name"])
    end

    test "a devbox can't name another instance's thread" do
      inst = insert(:devbox_instance, user: admin())
      other = insert(:devbox_instance_session, instance: insert(:devbox_instance, user: inst.user, workbench: inst.workbench))
      {:ok, token, _} = Console.Devboxes.Credentials.console_token(inst)

      devbox_conn(token, inst.workbench_id, nil, other.id)
      |> post("/mcp/workbench/#{inst.workbench_id}", Jason.encode!(initialize()))
      |> response(403)
    end

    test "a devbox call raises an interaction on its thread, comes back pending, and the outcome is sent to the thread" do
      inst = insert(:devbox_instance, user: admin(), workbench: build(:workbench))
      thread = insert(:devbox_instance_session, instance: inst, user: inst.user)
      fun = http_tool(inst.workbench, :post, function: true)
      {:ok, token, _} = Console.Devboxes.Credentials.console_token(inst)

      me = self()
      expect(Req, :request, fn _ -> {:ok, %Req.Response{status: 200, body: "done"}} end)
      expect(Console.Devboxes.Control.Test, :send_prompt, fn _, %{id: id}, [%{"type" => "text", "text" => text}], [], _ ->
        send(me, {:prompt, id, text})
        :ok
      end)

      session = devbox_handshake(token, inst.workbench_id, thread.id)
      %{"result" => result} = devbox_call(token, inst.workbench_id, session, thread.id, "tools/call", %{
        "name" => "http_function_call_#{fun.name}",
        "arguments" => %{"input" => %{"query" => "postgres"}, "explanation" => "needs doing"}
      })

      refute result["isError"]
      assert hd(result["content"])["text"] =~ "waiting for the user's approval"

      [interaction] = Console.Repo.all(Console.Schema.DevboxInstanceInteraction)
      assert interaction.kind == :mcp_approval
      assert interaction.session_id == thread.id

      {:ok, _} = Console.Devboxes.Threads.respond(interaction.id, %{action: :accept, content: %{"approve" => true}}, inst.user)

      assert_receive {:prompt, id, text}, 5_000
      assert id == thread.id
      assert text =~ "done"
    end

    test "a mutating MCP tool call isn't sent until it's approved" do
      inst = insert(:devbox_instance, user: admin(), workbench: build(:workbench))
      thread = insert(:devbox_instance_session, instance: inst, user: inst.user)
      linear = insert(:workbench_tool, tool: :linear, name: "eng", categories: [:ticketing])
      insert(:workbench_tool_association, workbench: inst.workbench, tool: linear)
      stub(Console.AI.Workbench.MCP, :list_tools, fn _ -> {:ok, [%Console.AI.MCP.Tool{name: "save_issue", input_schema: %{}}]} end)
      reject(&Console.AI.Workbench.MCP.invoke/3)
      {:ok, token, _} = Console.Devboxes.Credentials.console_token(inst)

      session = devbox_handshake(token, inst.workbench_id, thread.id)
      %{"result" => result} = devbox_call(token, inst.workbench_id, session, thread.id, "tools/call", %{
        "name" => "linear_eng_save_issue",
        "arguments" => %{"title" => "broken"}
      })

      assert hd(result["content"])["text"] =~ "waiting for the user's approval"
      [approval] = Console.Repo.all(Console.Schema.WorkbenchMcpApproval)
      assert approval.status == :pending
      assert approval.arguments == %{"title" => "broken"}
      assert approval.workbench_tool_id == linear.id
    end

    test "a client's reply to the elicitation decides the approval" do
      user = admin()
      bench = insert(:workbench)
      fun = http_tool(bench, :post, function: true)
      expect(Req, :request, fn _ -> {:ok, %Req.Response{status: 200, body: "done"}} end)

      {user, bench, session} = handshake(user, bench, "", @elicits)

      task = Task.async(fn ->
        call(user, bench, session, "tools/call", %{
          "name" => "http_function_call_#{fun.name}",
          "arguments" => %{"input" => %{"query" => "postgres"}, "explanation" => "needs doing"}
        })
      end)

      approval = await_pending(bench)
      assert approval.mcp_session_id == session

      request(user, bench, %{
        "jsonrpc" => "2.0",
        "id" => Console.AI.Workbench.MCP.Approvals.elicitation_id(approval),
        "result" => %{"action" => "accept", "content" => %{"approve" => true}}
      }, session: session)
      |> response(202)

      %{"result" => result} = Task.await(task, :timer.seconds(10))
      refute result["isError"]
      assert hd(result["content"])["text"] =~ "done"
    end

    test "a reply from another session doesn't count" do
      user = admin()
      bench = insert(:workbench)
      fun = http_tool(bench, :post, function: true)

      {user, bench, session} = handshake(user, bench, "", @elicits)
      {_, _, other} = handshake(user, bench, "", @elicits)

      task = Task.async(fn ->
        call(user, bench, session, "tools/call", %{
          "name" => "http_function_call_#{fun.name}",
          "arguments" => %{"input" => %{"query" => "postgres"}, "explanation" => "needs doing"}
        })
      end)

      approval = await_pending(bench)

      request(user, bench, %{
        "jsonrpc" => "2.0",
        "id" => Console.AI.Workbench.MCP.Approvals.elicitation_id(approval),
        "result" => %{"action" => "accept", "content" => %{"approve" => true}}
      }, session: other)
      |> response(409)

      assert Console.Repo.get!(Console.Schema.WorkbenchMcpApproval, approval.id).status == :pending
      {:ok, _} = Console.AI.Workbench.MCP.Approvals.deny(approval.id, admin())
      Task.await(task, :timer.seconds(10))
    end

    test "a call waits for a user to approve it in console, then runs" do
      user = admin()
      bench = insert(:workbench)
      fun = http_tool(bench, :post, function: true)

      me = self()
      expect(Req, :request, fn opts ->
        send(me, {:req, opts})
        {:ok, %Req.Response{status: 200, body: "done"}}
      end)

      {user, bench, session} = handshake(user, bench, "", @elicits)

      task = Task.async(fn ->
        call(user, bench, session, "tools/call", %{
          "name" => "http_function_call_#{fun.name}",
          "arguments" => %{"input" => %{"query" => "postgres"}, "explanation" => "needs doing"}
        })
      end)

      approval = await_pending(bench)
      assert approval.tool == "http_function_call_#{fun.name}"
      assert approval.user_id == user.id
      assert approval.explanation == "needs doing"
      assert approval.arguments == %{"input" => %{"query" => "postgres"}, "explanation" => "needs doing"}
      refute_received {:req, _}

      {:ok, _} = Console.AI.Workbench.MCP.Approvals.approve(approval.id, admin())

      %{"result" => result} = Task.await(task, :timer.seconds(10))
      refute result["isError"]
      assert hd(result["content"])["text"] =~ "done"
      assert_receive {:req, opts}
      assert opts[:body] =~ "postgres"
    end

    test "a denied call doesn't run" do
      user = admin()
      bench = insert(:workbench)
      fun = http_tool(bench, :post, function: true)
      reject(Req, :request, 1)

      {user, bench, session} = handshake(user, bench, "", @elicits)

      task = Task.async(fn ->
        call(user, bench, session, "tools/call", %{
          "name" => "http_function_call_#{fun.name}",
          "arguments" => %{"input" => %{"query" => "postgres"}, "explanation" => "needs doing"}
        })
      end)

      approval = await_pending(bench)
      {:ok, _} = Console.AI.Workbench.MCP.Approvals.deny(approval.id, admin())

      %{"result" => result} = Task.await(task, :timer.seconds(10))
      assert result["isError"]
      assert hd(result["content"])["text"] =~ "denied"
    end

    test "a call waiting on approval doesn't hold up the session's other calls" do
      user = admin()
      bench = insert(:workbench)
      fun = http_tool(bench, :post, function: true)
      tool = http_tool(bench, :get)
      stub(Req, :request, fn _ -> {:ok, %Req.Response{status: 200, body: "some results"}} end)

      {user, bench, session} = handshake(user, bench, "", @elicits)

      waiting = Task.async(fn ->
        call(user, bench, session, "tools/call", %{
          "name" => "http_function_call_#{fun.name}",
          "arguments" => %{"input" => %{"query" => "postgres"}, "explanation" => "needs doing"}
        })
      end)
      approval = await_pending(bench)

      read = Task.async(fn ->
        call(user, bench, session, "tools/call", %{
          "name" => "http_integration_#{tool.name}",
          "arguments" => %{"input" => %{"query" => "postgres"}}
        })
      end)

      result = Task.yield(read, :timer.seconds(5))
      {:ok, _} = Console.AI.Workbench.MCP.Approvals.deny(approval.id, admin())
      assert {:ok, %{"result" => read_result}} = result
      refute read_result["isError"]
      assert hd(read_result["content"])["text"] =~ "some results"

      %{"result" => %{"isError" => true}} = Task.await(waiting, :timer.seconds(10))
    end

    test "a client's cancellation stops a call waiting on approval" do
      user = admin()
      bench = insert(:workbench)
      fun = http_tool(bench, :post, function: true)
      reject(Req, :request, 1)

      {user, bench, session} = handshake(user, bench, "", @elicits)

      waiting = Task.async(fn ->
        request(user, bench, %{
          "jsonrpc" => "2.0",
          "id" => 4242,
          "method" => "tools/call",
          "params" => %{
            "name" => "http_function_call_#{fun.name}",
            "arguments" => %{"input" => %{"query" => "postgres"}, "explanation" => "needs doing"}
          }
        }, session: session)
        |> json_response(200)
      end)
      _ = await_pending(bench)

      request(user, bench, %{
        "jsonrpc" => "2.0",
        "method" => "notifications/cancelled",
        "params" => %{"requestId" => 4242, "reason" => "user aborted"}
      }, session: session)
      |> response(202)

      assert %{"id" => 4242, "error" => %{"message" => message}} = Task.await(waiting, :timer.seconds(5))
      assert message =~ "cancelled"
    end

    test "policy approvals don't skip the human" do
      user = admin()
      bench = insert(:workbench)
      fun = http_tool(bench, :post, function: true)
      policy = insert(:policy, policy: """
      package plrl.wb.admission

      sample := 0

      approve[{"reason": "always fine"}] if {
        true
      }
      """)
      insert(:workbench_policy, workbench: bench, policy: policy, matches: %{regexes: [".*"]})
      reject(Req, :request, 1)

      {user, bench, session} = handshake(user, bench, "", @elicits)

      task = Task.async(fn ->
        call(user, bench, session, "tools/call", %{
          "name" => "http_function_call_#{fun.name}",
          "arguments" => %{"input" => %{"query" => "postgres"}, "explanation" => "needs doing"}
        })
      end)

      approval = await_pending(bench)
      {:ok, _} = Console.AI.Workbench.MCP.Approvals.deny(approval.id, admin())
      %{"result" => %{"isError" => true}} = Task.await(task, :timer.seconds(10))
    end
  end

  describe "stateless clients (2026-07-28)" do
    test "server/discover offers the stateless era" do
      user = admin()
      bench = insert(:workbench)

      %{"result" => result} = stateless(user, bench, "server/discover", nil, %{}) |> json_response(200)
      assert "2026-07-28" in result["supportedVersions"]
    end

    test "an edit tool call asks for approval with an input request, and the retry's answer runs it" do
      user = admin()
      bench = insert(:workbench)
      fun = http_tool(bench, :post, function: true)
      expect(Req, :request, fn _ -> {:ok, %Req.Response{status: 200, body: "ran it"}} end)
      name = "http_function_call_#{fun.name}"
      args = %{"input" => %{"query" => "postgres"}, "explanation" => "needs doing"}

      %{"result" => asked} = stateless(user, bench, "tools/call", name, %{"name" => name, "arguments" => args}) |> json_response(200)
      assert asked["resultType"] == "input_required"
      assert asked["inputRequests"]["approve"]["method"] == "elicitation/create"
      assert is_binary(asked["requestState"])
      approval = await_pending(bench)
      assert approval.user_id == user.id

      %{"result" => result} =
        stateless(user, bench, "tools/call", name, %{
          "name" => name,
          "arguments" => args,
          "requestState" => asked["requestState"],
          "inputResponses" => %{"approve" => %{"action" => "accept", "content" => %{"approve" => true}}}
        })
        |> json_response(200)

      refute result["isError"]
      assert hd(result["content"])["text"] =~ "ran it"
      assert Console.Repo.reload(approval).status == :approved
    end

    test "a retry after the call finished gets the stored outcome, without running it again" do
      user = admin()
      bench = insert(:workbench)
      fun = http_tool(bench, :post, function: true)
      expect(Req, :request, 1, fn _ -> {:ok, %Req.Response{status: 200, body: "ran it"}} end)
      name = "http_function_call_#{fun.name}"
      args = %{"input" => %{"query" => "postgres"}, "explanation" => "needs doing"}

      %{"result" => asked} = stateless(user, bench, "tools/call", name, %{"name" => name, "arguments" => args}) |> json_response(200)
      retry = %{
        "name" => name,
        "arguments" => args,
        "requestState" => asked["requestState"],
        "inputResponses" => %{"approve" => %{"action" => "accept", "content" => %{"approve" => true}}}
      }

      %{"result" => first} = stateless(user, bench, "tools/call", name, retry) |> json_response(200)
      %{"result" => again} = stateless(user, bench, "tools/call", name, retry) |> json_response(200)

      for result <- [first, again] do
        refute result["isError"]
        assert hd(result["content"])["text"] =~ "ran it"
      end
    end

    test "racing retries both get the outcome of one run" do
      user = admin()
      bench = insert(:workbench)
      fun = http_tool(bench, :post, function: true)
      expect(Req, :request, 1, fn _ -> {:ok, %Req.Response{status: 200, body: "ran it"}} end)
      name = "http_function_call_#{fun.name}"
      args = %{"input" => %{"query" => "postgres"}, "explanation" => "needs doing"}

      %{"result" => asked} = stateless(user, bench, "tools/call", name, %{"name" => name, "arguments" => args}) |> json_response(200)
      retry = %{
        "name" => name,
        "arguments" => args,
        "requestState" => asked["requestState"],
        "inputResponses" => %{"approve" => %{"action" => "accept", "content" => %{"approve" => true}}}
      }

      [a, b] =
        for _ <- 1..2 do
          Task.async(fn -> stateless(user, bench, "tools/call", name, retry) |> json_response(200) end)
        end
        |> Task.await_many(:timer.seconds(15))

      for %{"result" => result} <- [a, b] do
        refute result["isError"]
        assert hd(result["content"])["text"] =~ "ran it"
      end
    end

    test "an approval decided on its page first is honored on the retry" do
      user = admin()
      bench = insert(:workbench)
      fun = http_tool(bench, :post, function: true)
      reject(Req, :request, 1)
      name = "http_function_call_#{fun.name}"
      args = %{"input" => %{"query" => "postgres"}, "explanation" => "needs doing"}

      %{"result" => asked} = stateless(user, bench, "tools/call", name, %{"name" => name, "arguments" => args}) |> json_response(200)
      approval = await_pending(bench)
      {:ok, _} = Console.AI.Workbench.MCP.Approvals.deny(approval.id, admin())

      %{"result" => result} =
        stateless(user, bench, "tools/call", name, %{
          "name" => name,
          "arguments" => args,
          "requestState" => asked["requestState"],
          "inputResponses" => %{"approve" => %{"action" => "accept", "content" => %{"approve" => true}}}
        })
        |> json_response(200)

      assert result["isError"]
      assert hd(result["content"])["text"] =~ "denied"
    end

    test "a declined input request denies the call" do
      user = admin()
      bench = insert(:workbench)
      fun = http_tool(bench, :post, function: true)
      reject(Req, :request, 1)
      name = "http_function_call_#{fun.name}"
      args = %{"input" => %{"query" => "postgres"}, "explanation" => "needs doing"}

      %{"result" => asked} = stateless(user, bench, "tools/call", name, %{"name" => name, "arguments" => args}) |> json_response(200)

      %{"result" => result} =
        stateless(user, bench, "tools/call", name, %{
          "name" => name,
          "arguments" => args,
          "requestState" => asked["requestState"],
          "inputResponses" => %{"approve" => %{"action" => "decline"}}
        })
        |> json_response(200)

      assert result["isError"]
      assert hd(result["content"])["text"] =~ "denied"
      assert Console.Repo.reload(await_decided(bench)).status == :denied
    end

    test "a retry without an answer asks again for the same approval" do
      user = admin()
      bench = insert(:workbench)
      fun = http_tool(bench, :post, function: true)
      name = "http_function_call_#{fun.name}"
      args = %{"input" => %{"query" => "postgres"}, "explanation" => "needs doing"}

      %{"result" => asked} = stateless(user, bench, "tools/call", name, %{"name" => name, "arguments" => args}) |> json_response(200)
      approval = await_pending(bench)

      %{"result" => again} =
        stateless(user, bench, "tools/call", name, %{"name" => name, "arguments" => args, "requestState" => asked["requestState"]})
        |> json_response(200)

      assert again["resultType"] == "input_required"
      assert again["inputRequests"]["approve"]["params"]["message"] =~ approval.id
      assert Console.Repo.reload(approval).status == :pending
    end

    test "another user can't answer with someone else's state" do
      user = admin()
      other = admin()
      bench = insert(:workbench)
      fun = http_tool(bench, :post, function: true)
      reject(Req, :request, 1)
      name = "http_function_call_#{fun.name}"
      args = %{"input" => %{"query" => "postgres"}, "explanation" => "needs doing"}

      %{"result" => asked} = stateless(user, bench, "tools/call", name, %{"name" => name, "arguments" => args}) |> json_response(200)
      approval = await_pending(bench)

      %{"result" => result} =
        stateless(other, bench, "tools/call", name, %{
          "name" => name,
          "arguments" => args,
          "requestState" => asked["requestState"],
          "inputResponses" => %{"approve" => %{"action" => "accept", "content" => %{"approve" => true}}}
        })
        |> json_response(200)

      assert result["isError"]
      assert Console.Repo.reload(approval).status == :pending
    end
  end

  defp stateless(user, bench, method, name, params) do
    meta = %{
      "io.modelcontextprotocol/protocolVersion" => "2026-07-28",
      "io.modelcontextprotocol/clientInfo" => %{"name" => "test-client", "version" => "1.0.0"},
      "io.modelcontextprotocol/clientCapabilities" => @elicits
    }

    build_conn()
    |> add_auth_headers(user)
    |> mcp_headers()
    |> put_req_header("mcp-protocol-version", "2026-07-28")
    |> put_req_header("mcp-method", method)
    |> then(fn conn -> if name, do: put_req_header(conn, "mcp-name", name), else: conn end)
    |> post("/mcp/workbench/#{bench.id}", Jason.encode!(%{
      "jsonrpc" => "2.0",
      "id" => System.unique_integer([:positive]),
      "method" => method,
      "params" => Map.put(params, "_meta", meta)
    }))
  end

  defp await_decided(bench) do
    Console.Schema.WorkbenchMcpApproval.for_workbench(bench.id)
    |> Console.Repo.one!()
  end

  defp await_pending(bench, tries \\ 50) do
    Console.Schema.WorkbenchMcpApproval.for_workbench(bench.id)
    |> Console.Schema.WorkbenchMcpApproval.pending()
    |> Console.Repo.one()
    |> case do
      nil when tries > 0 ->
        Process.sleep(100)
        await_pending(bench, tries - 1)
      nil -> flunk("no approval was requested")
      approval -> approval
    end
  end

  defp http_tool(bench, method, opts \\ []) do
    attrs =
      [
        tool: :http,
        configuration: %Configuration{
          http: %HttpConfiguration{
            url: "https://example.com/search",
            method: method,
            function: Keyword.get(opts, :function, false),
            body: ~s({"q": "{{ input.query }}"}),
            input_schema: @input_schema
          }
        }
      ]
      |> Keyword.merge(Keyword.take(opts, [:name]))

    tool = insert(:workbench_tool, attrs)

    insert(:workbench_tool_association, workbench: bench, tool: tool)
    tool
  end

  # runs the initialize/initialized handshake and hands back the session id
  defp handshake(user, bench, query \\ "", capabilities \\ %{}) do
    conn = request(user, bench, initialize(capabilities), query: query)
    assert json_response(conn, 200)
    [session] = get_resp_header(conn, "mcp-session-id")

    request(user, bench, %{
      "jsonrpc" => "2.0",
      "method" => "notifications/initialized",
      "params" => %{}
    }, session: session, query: query)

    {user, bench, session}
  end

  defp call(user, bench, session, method, params, query \\ "") do
    request(user, bench, %{
      "jsonrpc" => "2.0",
      "id" => System.unique_integer([:positive]),
      "method" => method,
      "params" => params
    }, session: session, query: query)
    |> json_response(200)
  end

  defp initialize(capabilities \\ %{}) do
    %{
      "jsonrpc" => "2.0",
      "id" => 1,
      "method" => "initialize",
      "params" => %{
        "protocolVersion" => @version,
        "capabilities" => capabilities,
        "clientInfo" => %{"name" => "test-client", "version" => "1.0.0"}
      }
    }
  end

  describe "agent run scope" do
    test "it serves a live run's workbench to the run's user, on either host" do
      user = admin()
      {run, _} = agent_run_with_workbench(user)

      for path <- ["/mcp/workbench", "/ext/mcp/workbench"] do
        conn = scoped_request(user, "#{path}/agent-runs/#{run.id}")
        assert %{"result" => %{"serverInfo" => _}} = json_response(conn, 200)
      end
    end

    test "it stops serving once the run has finished" do
      user = admin()
      {run, _} = agent_run_with_workbench(user)

      for status <- ~w(successful failed cancelled)a do
        {:ok, _} = run |> Ecto.Changeset.change(%{status: status}) |> Console.Repo.update()

        scoped_request(user, "/ext/mcp/workbench/agent-runs/#{run.id}")
        |> response(410)
      end
    end

    test "it is only served to the run's own user" do
      {run, _} = agent_run_with_workbench(admin())

      scoped_request(admin(), "/ext/mcp/workbench/agent-runs/#{run.id}")
      |> response(403)
    end

    test "it 404s for a run without a workbench, or an unknown run" do
      user = admin()
      run = insert(:agent_run, user: user)

      scoped_request(user, "/ext/mcp/workbench/agent-runs/#{run.id}")
      |> response(404)

      scoped_request(user, "/ext/mcp/workbench/agent-runs/#{Ecto.UUID.generate()}")
      |> response(404)
    end

    test "a devbox token can't reach another workbench's run" do
      inst = insert(:devbox_instance, user: admin())
      {run, _} = agent_run_with_workbench(inst.user)
      {:ok, token, _} = Console.Devboxes.Credentials.console_token(inst)

      scoped_request(token, "/ext/mcp/workbench/agent-runs/#{run.id}")
      |> response(403)
    end
  end

  describe "devbox scope" do
    test "it serves an instance's workbench to its own token, on either host" do
      inst = insert(:devbox_instance, user: admin())
      {:ok, token, _} = Console.Devboxes.Credentials.console_token(inst)

      for path <- ["/mcp/workbench", "/ext/mcp/workbench"] do
        conn = scoped_request(token, "#{path}/devboxes/#{inst.id}")
        assert %{"result" => %{"serverInfo" => _}} = json_response(conn, 200)
      end
    end

    test "it won't serve another instance's workbench" do
      inst = insert(:devbox_instance, user: admin())
      other = insert(:devbox_instance, user: inst.user)
      {:ok, token, _} = Console.Devboxes.Credentials.console_token(inst)

      scoped_request(token, "/ext/mcp/workbench/devboxes/#{other.id}")
      |> response(403)
    end

    test "a user token can't reach it" do
      inst = insert(:devbox_instance, user: admin())

      scoped_request(inst.user, "/ext/mcp/workbench/devboxes/#{inst.id}")
      |> response(403)
    end

    test "it stops serving once the instance has ended" do
      inst = insert(:devbox_instance, user: admin())
      {:ok, token, _} = Console.Devboxes.Credentials.console_token(inst)
      {:ok, _} = inst |> Ecto.Changeset.change(%{status: :completed}) |> Console.Repo.update()

      scoped_request(token, "/ext/mcp/workbench/devboxes/#{inst.id}")
      |> response(401)
    end
  end

  defp agent_run_with_workbench(user, bench \\ nil) do
    bench = bench || insert(:workbench)
    job = insert(:workbench_job, workbench: bench)
    activity = insert(:workbench_job_activity, workbench_job: job, type: :coding)
    run = insert(:agent_run, user: user)
    {:ok, _} = Console.Deployments.Workbenches.associate_agent_run(activity, run.id)
    {run, bench}
  end

  defp scoped_request(token, path) when is_binary(token) do
    build_conn()
    |> put_req_header("authorization", "Bearer #{token}")
    |> mcp_headers()
    |> post(path, Jason.encode!(initialize()))
  end
  defp scoped_request(user, path) do
    build_conn()
    |> add_auth_headers(user)
    |> mcp_headers()
    |> post(path, Jason.encode!(initialize()))
  end

  defp request(user, bench, body, opts \\ []) do
    build_conn()
    |> add_auth_headers(user)
    |> mcp_headers()
    |> session_header(opts[:session])
    |> post("/mcp/workbench/#{bench.id}#{opts[:query]}", Jason.encode!(body))
  end

  defp devbox_request(token, workbench_id) do
    build_conn()
    |> put_req_header("authorization", "Bearer #{token}")
    |> mcp_headers()
    |> post("/mcp/workbench/#{workbench_id}", Jason.encode!(initialize()))
  end

  defp devbox_conn(token, _workbench_id, session, thread_id) do
    build_conn()
    |> put_req_header("authorization", "Bearer #{token}")
    |> mcp_headers()
    |> session_header(session)
    |> then(fn conn -> if thread_id, do: put_req_header(conn, "x-devbox-thread", thread_id), else: conn end)
  end

  defp devbox_handshake(token, workbench_id, thread_id, capabilities \\ %{}) do
    conn =
      devbox_conn(token, workbench_id, nil, thread_id)
      |> post("/mcp/workbench/#{workbench_id}", Jason.encode!(initialize(capabilities)))
    assert json_response(conn, 200)
    [session] = get_resp_header(conn, "mcp-session-id")

    devbox_conn(token, workbench_id, session, thread_id)
    |> post("/mcp/workbench/#{workbench_id}", Jason.encode!(%{"jsonrpc" => "2.0", "method" => "notifications/initialized", "params" => %{}}))

    session
  end

  defp devbox_call(token, workbench_id, session, thread_id, method, params) do
    devbox_conn(token, workbench_id, session, thread_id)
    |> post("/mcp/workbench/#{workbench_id}", Jason.encode!(%{
      "jsonrpc" => "2.0",
      "id" => System.unique_integer([:positive]),
      "method" => method,
      "params" => params
    }))
    |> json_response(200)
  end

  defp mcp_headers(conn) do
    conn
    |> put_req_header("content-type", "application/json")
    # anubis streams the reply back over sse if the client will take it, so ask for plain json
    |> put_req_header("accept", "application/json")
  end

  defp session_header(conn, nil), do: conn
  defp session_header(conn, session), do: put_req_header(conn, "mcp-session-id", session)
end
