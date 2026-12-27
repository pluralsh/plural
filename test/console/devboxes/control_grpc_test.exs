defmodule Console.Devboxes.Control.GrpcTest do
  use Console.DataCase, async: false
  alias Console.Devboxes.Control.Grpc
  alias Console.GRPC.Devbox.Auth
  alias Devbox.V1

  defmodule FakeControl do
    use GRPC.Server, service: Devbox.V1.Control.Service

    def suspend_instance(%V1.InstanceActionRequest{instance_id: id}, stream) do
      send(:persistent_term.get({__MODULE__, :test}), {:headers, GRPC.Stream.get_headers(stream)})
      %V1.InstanceActionResponse{instance_id: id, status: :INSTANCE_STATUS_SUSPENDED}
    end

    def cancel_instance(_, _), do: raise(GRPC.RPCError, status: :unavailable, message: "no tunnel")

    def resume_instance(_, _), do: raise(GRPC.RPCError, status: :unimplemented, message: "nope")

    def get_timeline(%V1.GetTimelineRequest{} = req, _) do
      send(:persistent_term.get({__MODULE__, :test}), {:timeline, req})
      %V1.GetTimelineResponse{}
    end

    def create_instance(%V1.CreateInstanceRequest{} = req, _) do
      send(:persistent_term.get({__MODULE__, :test}), {:create, req})
      %V1.CreateInstanceResponse{}
    end

    # a thread titled "old" is created by a daemon that predates background starts: it ignores them and the prompt
    def create_thread(%V1.CreateThreadRequest{} = req, _) do
      send(:persistent_term.get({__MODULE__, :test}), {:create_thread, req})
      case req.title do
        "old" -> %V1.ThreadResponse{session: %V1.Session{thread_id: req.thread_id, session_id: "sess-old"}}
        _ -> %V1.ThreadResponse{session: %V1.Session{thread_id: req.thread_id}, background: true, prompt_accepted: req.prompt != []}
      end
    end

    def prompt(%V1.PromptRequest{} = req, stream) do
      send(:persistent_term.get({__MODULE__, :test}), {:prompt, req})
      maybe_drop(stream)
      %V1.PromptResponse{prompt_id: req.prompt_id, disposition: :PROMPT_DISPOSITION_SENT}
    end

    def open_stream(%V1.OpenStreamRequest{} = req, _) do
      send(:persistent_term.get({__MODULE__, :test}), {:open_stream, req})
      %V1.OpenStreamResponse{stream_id: "s1", kind: req.kind}
    end

    def get_sessions(%V1.GetSessionsRequest{}, stream) do
      send(:persistent_term.get({__MODULE__, :test}), :get_sessions)
      maybe_drop(stream)
      %V1.GetSessionsResponse{}
    end

    # kills the http2 connection under the in-flight call, as a GOAWAY'd or reset connection would
    defp maybe_drop(%GRPC.Server.Stream{payload: %{pid: request}}) do
      case :persistent_term.get({__MODULE__, :drops}, 0) do
        0 -> :ok
        n ->
          :persistent_term.put({__MODULE__, :drops}, n - 1)
          # cowboy's request process is a child of the connection process
          {:dictionary, dict} = Process.info(request, :dictionary)
          [conn | _] = Keyword.fetch!(dict, :"$ancestors")
          Process.exit(conn, :kill)
          Process.sleep(:infinity)
      end
    end
  end

  # the errors FakeControl raises on purpose are its answers, not crashes: logging them only litters the test output
  def log_exception?(%GRPC.Server.Adapters.ReportException{reason: %GRPC.RPCError{}}), do: false
  def log_exception?(_), do: true

  setup do
    :persistent_term.put({FakeControl, :test}, self())
    {:ok, sock} = :gen_tcp.listen(0, [])
    {:ok, port} = :inet.port(sock)
    :ok = :gen_tcp.close(sock)

    start_supervised!({GRPC.Server.Supervisor, servers: [FakeControl], port: port, start_server: true, max_body_size: 32 * 1024 * 1024,
                                               exception_log_filter: {__MODULE__, :log_exception?}})
    start_supervised!({GRPC.Client.Connection, name: Grpc, target: "ipv4:127.0.0.1:#{port}", adapter: Grpc.adapter()}, id: :kas)

    cluster = insert(:cluster)
    inst = insert(:devbox_instance, devbox: build(:devbox, cluster: cluster))
    {:ok, inst: inst, cluster: cluster}
  end

  test "calls are signed for kas and name their cluster", %{inst: inst, cluster: cluster} do
    {:ok, resp} = Grpc.suspend_instance(inst)

    assert resp.instance_id == inst.id
    assert_receive {:headers, headers}
    assert headers["devbox-cluster-id"] == cluster.id
    "Bearer " <> token = headers["authorization"]
    signer = Joken.Signer.create("HS256", Base.decode64!(Console.conf(:kas_devbox_secret)))
    assert {:ok, %{"aud" => "gitlab-kas"}} = Joken.verify(token, signer)
  end

  test "every agent launches, and proxy-billed ones carry the proxy's models", %{inst: inst} do
    deployment_settings(ai: %{
      enabled: true,
      provider: :anthropic,
      anthropic: %{access_token: "key", model: "claude-haiku-4-5", tool_model: "claude-sonnet-4-5", proxy_models: ["claude-sonnet-4-5"]}
    })
    codex = %Console.Schema.Devbox.Agent{type: :codex}
    devbox = %{inst.devbox | agents: inst.devbox.agents ++ [codex]}
    inst = %{inst | agent_billing: %{"codex" => %{"billing" => "subscription", "credential_id" => "cred", "credential_kind" => "codex_chatgpt_auth"}}}

    {:ok, _} = Grpc.create_instance(inst, devbox: devbox)

    assert_receive {:create, %V1.CreateInstanceRequest{agents: [claude, codex]}}
    assert claude.agent == :AGENT_TYPE_CLAUDE
    assert claude.billing == :BILLING_MODE_PROXY
    assert claude.proxy_models.default_model == "anthropic/claude-sonnet-4-5"
    assert claude.proxy_models.aliases == %{
             "opus" => "anthropic/claude-sonnet-4-5",
             "sonnet" => "anthropic/claude-sonnet-4-5",
             "haiku" => "anthropic/claude-haiku-4-5"
           }
    assert codex.billing == :BILLING_MODE_SUBSCRIPTION
    assert codex.proxy_models == nil
  end

  test "Antigravity launches with the runner's default and only allowed proxy models", %{inst: inst} do
    deployment_settings(ai: %{
      enabled: true,
      provider: :vertex,
      vertex: %{project: "project", location: "us-central1", model: "gemini-a", tool_model: "gemini-b", proxy_models: ["gemini-c"]}
    })
    agent = %Console.Schema.Devbox.Agent{
      type: :agy, probe_status: :ok, default_model: "gemini-a", allowed_models: ["gemini-a", "vertex/gemini-b"]
    }
    box = %{inst.devbox | agents: [agent], autonomy: %{default: :full, max: :full}}
    {:ok, _} = Grpc.create_instance(%{inst | agent: :agy}, devbox: box)
    assert_receive {:create, %V1.CreateInstanceRequest{agents: [agy]}}
    assert agy.agent == :AGENT_TYPE_AGY
    assert agy.billing == :BILLING_MODE_PROXY
    assert agy.proxy_models.default_model == "vertex/gemini-a"
    assert agy.proxy_models.models == ["vertex/gemini-a", "vertex/gemini-b"]
  end

  test "Antigravity personal billing carries native IDs and only a reference to the selected credential", %{inst: inst} do
    agent = %Console.Schema.Devbox.Agent{type: :agy, probe_status: :ok, allowed_models: ["gemini-3.1-pro"]}
    box = %{inst.devbox | agents: [agent], autonomy: %{default: :full, max: :full}}
    for {mode, kind, id, expected} <- [
      {"subscription", "agy_oauth", "", :BILLING_MODE_SUBSCRIPTION},
      {"api_key", "gemini_api_key", Ecto.UUID.generate(), :BILLING_MODE_API_KEY}
    ] do
      billing = %{"agy" => %{"billing" => mode, "credential_kind" => kind, "credential_id" => id}}
      {:ok, _} = Grpc.create_instance(%{inst | agent: :agy, agent_billing: billing}, devbox: box)
      assert_receive {:create, %V1.CreateInstanceRequest{agents: [agy]}}
      assert agy.billing == expected
      assert agy.credential_kind == kind
      assert agy.credential_id == id
      refute agy.allow_collaborators
      assert agy.proxy_models.models == ["gemini-3.1-pro"]
    end
  end

  test "prompts carry their attachments", %{inst: inst} do
    thread = insert(:devbox_instance_session, instance: inst, user: inst.user)
    data = :binary.copy("x", 6 * 1024 * 1024)

    {:ok, _} = Grpc.send_prompt(inst, thread, [%{"type" => "text", "text" => "hi"}], [%{name: "big.log", mime_type: "text/plain", data: data}], [])

    assert_receive {:prompt, %V1.PromptRequest{attachments: [%V1.PromptAttachment{name: "big.log", mime_type: "text/plain", data: ^data}]}}
  end

  describe "create_thread/3" do
    test "starts the thread in the background with its first prompt", %{inst: inst} do
      thread = insert(:devbox_instance_session, instance: inst, user: inst.user)

      {:ok, %{session_id: nil, background: true, prompt_accepted: true, row: row}} =
        Grpc.create_thread(inst, thread, %{prompt: [%{"type" => "text", "text" => "hi"}], prompt_id: "p1"})

      # the box's row for the thread comes back for the thread to start from
      assert row.thread_id == thread.id

      assert_receive {:create_thread, %V1.CreateThreadRequest{background: true, prompt_id: "p1", prompt: [prompt]}}
      assert %V1.ContentBlock{block: {:text, %V1.TextContent{text: "hi"}}} = prompt
      refute_receive {:prompt, _}
    end

    test "sends the first prompt itself to a daemon that didn't take it", %{inst: inst} do
      thread = insert(:devbox_instance_session, instance: inst, user: inst.user, user_title: "old")

      {:ok, %{session_id: "sess-old", prompt_accepted: false}} =
        Grpc.create_thread(inst, thread, %{prompt: [%{"type" => "text", "text" => "hi"}], prompt_id: "p1"})

      assert_receive {:prompt, %V1.PromptRequest{prompt_id: "p1", thread: %V1.ThreadRef{session_id: "sess-old"}}}
    end
  end

  test "a new terminal is created at the client's size", %{inst: inst} do
    {:ok, _} = Grpc.open_stream(inst, :terminal, %{cols: 97, rows: 41})
    assert_receive {:open_stream, %V1.OpenStreamRequest{create_terminal: %V1.CreateTerminalRequest{cols: 97, rows: 41}}}

    # a nonsense size leaves the daemon's default
    {:ok, _} = Grpc.open_stream(inst, :terminal, %{cols: -1})
    assert_receive {:open_stream, %V1.OpenStreamRequest{create_terminal: %V1.CreateTerminalRequest{cols: 0, rows: 0}}}

    # reattaching names the terminal, and still carries the size for the shell that replaces one the box lost
    {:ok, _} = Grpc.open_stream(inst, :terminal, %{terminal_id: "t1", cols: 97, rows: 41})
    assert_receive {:open_stream, %V1.OpenStreamRequest{terminal_id: "t1", create_terminal: %V1.CreateTerminalRequest{cols: 97, rows: 41}}}
  end

  test "timelines resume a suspended box and carry their cursor", %{inst: inst} do
    {:ok, _} = Grpc.get_timeline(inst, "s1", %{limit: 10})
    assert_receive {:timeline, %V1.GetTimelineRequest{session_id: "s1", limit: 10, resume_if_suspended: true, cursor: nil}}

    {:ok, _} = Grpc.get_timeline(inst, "s1", %{before: 40})
    assert_receive {:timeline, %V1.GetTimelineRequest{cursor: {:before_position, 40}}}

    {:ok, _} = Grpc.get_timeline(inst, "s1", %{after: 0})
    assert_receive {:timeline, %V1.GetTimelineRequest{cursor: {:after_position, 0}}}
  end

  @tag :capture_log
  test "unavailable maps to not connected", %{inst: inst} do
    assert Grpc.cancel_instance(inst) == {:error, :not_connected}
  end

  @tag :capture_log
  test "unimplemented maps to unsupported, with the reason it came with", %{inst: inst} do
    assert {:error, {:unsupported, msg}} = Grpc.resume_instance(inst)
    assert msg =~ "may need upgrading: nope"
  end

  describe "a connection dropped under a call" do
    setup do
      on_exit(fn -> :persistent_term.erase({FakeControl, :drops}) end)
    end

    @tag :capture_log
    test "is retried once for calls that are safe to repeat", %{inst: inst} do
      :persistent_term.put({FakeControl, :drops}, 1)
      assert {:ok, _} = Grpc.get_sessions(inst)
      assert_receive :get_sessions
      assert_receive :get_sessions
    end

    @tag :capture_log
    test "is interrupted when the retry drops too", %{inst: inst} do
      :persistent_term.put({FakeControl, :drops}, 2)
      assert Grpc.get_sessions(inst) == {:error, :interrupted}
    end

    @tag :capture_log
    test "isn't retried for calls that aren't safe to repeat", %{inst: inst} do
      :persistent_term.put({FakeControl, :drops}, 1)
      thread = insert(:devbox_instance_session, instance: inst, user: inst.user)
      assert Grpc.send_prompt(inst, thread, [%{"type" => "text", "text" => "hi"}], [], []) == {:error, :interrupted}
      assert_receive {:prompt, _}
      refute_receive {:prompt, _}, 200
    end
  end

  test "push_credential is unsupported until the proto has a control rpc for it", %{inst: inst} do
    assert Grpc.push_credential(inst, %{}) == {:error, :unsupported}
  end

  describe "result/1" do
    test "error details win over the status code" do
      offline = detail(:ERROR_REASON_CLUSTER_OFFLINE, "")
      unsupported = detail(:ERROR_REASON_UNSUPPORTED, "fork isn't supported")
      suspended = detail(:ERROR_REASON_INSTANCE_SUSPENDED, "instance inst-1 is suspended")

      assert Grpc.result({:error, %GRPC.RPCError{status: GRPC.Status.failed_precondition(), message: "x", details: [offline]}}) ==
        {:error, :not_connected}
      assert Grpc.result({:error, %GRPC.RPCError{status: GRPC.Status.failed_precondition(), message: "x", details: [unsupported]}}) ==
        {:error, {:unsupported, "fork isn't supported"}}
      assert Grpc.result({:error, %GRPC.RPCError{status: GRPC.Status.failed_precondition(), message: "x", details: [suspended]}}) ==
        {:error, :suspended}
      assert Grpc.result({:error, %GRPC.RPCError{status: GRPC.Status.internal(), message: "boom"}}) == {:error, "boom"}
    end

    test "only an unexplained or offline UNAVAILABLE means the cluster is unreachable" do
      starting = detail(:ERROR_REASON_INSTANCE_STARTING, "instance inst-1 is still starting")
      creds = detail(:ERROR_REASON_CREDENTIALS_UNAVAILABLE, "fetching the scm token: timeout")
      unavailable = GRPC.Status.unavailable()

      assert Grpc.result({:error, %GRPC.RPCError{status: unavailable, message: "x", details: [starting]}}) == {:error, :starting}
      assert Grpc.result({:error, %GRPC.RPCError{status: unavailable, message: "x", details: [creds]}}) ==
        {:error, "fetching the scm token: timeout"}
      assert Grpc.result({:error, %GRPC.RPCError{status: unavailable, message: "no route"}}) == {:error, :not_connected}
    end

    test "a call that ran out of time on the way is a timeout" do
      deadline = GRPC.Status.deadline_exceeded()
      assert Grpc.result({:error, %GRPC.RPCError{status: deadline, message: "context deadline exceeded"}}) == {:error, :timeout}
    end

    test "a connection closed under the call is an interruption" do
      internal = GRPC.Status.internal()
      for msg <- ["stream_error: :closed", "stream_error: {:closed, :einval}", ~s(stream_error: {:goaway, :no_error, ~c"The connection is going away."}),
                  ~s(stream_error: {:stream_error, :cancel, :"Stream reset by server."}), "stream_error: {:stream_error, :refused_stream, :x}"] do
        assert Grpc.result({:error, %GRPC.RPCError{status: internal, message: msg}}) == {:error, :interrupted}
      end
      assert Grpc.result({:error, %GRPC.RPCError{status: GRPC.Status.unavailable(), message: "connection_error: :closed"}}) == {:error, :interrupted}
      assert Grpc.result({:error, %GRPC.RPCError{status: internal, message: "stream_error: {:stream_error, :internal_error}"}}) ==
        {:error, "stream_error: {:stream_error, :internal_error}"}
      assert {:error, %{extensions: %{code: "CONNECTION_INTERRUPTED"}}} = Console.Devboxes.Error.control({:error, :interrupted})
    end
  end

  test "without a connection calls are not connected" do
    stop_supervised!(:kas)
    inst = insert(:devbox_instance)
    assert Grpc.suspend_instance(inst) == {:error, :not_connected}
  end

  test "control metadata needs a configured secret" do
    secret = Console.conf(:kas_devbox_secret)
    Application.put_env(:console, :kas_devbox_secret, nil)
    on_exit(fn -> Application.put_env(:console, :kas_devbox_secret, secret) end)

    assert {:error, _} = Auth.control_metadata("cid")
  end

  defp detail(reason, msg) do
    %Google.Protobuf.Any{
      type_url: "type.googleapis.com/devbox.v1.ErrorDetail",
      value: V1.ErrorDetail.encode(%V1.ErrorDetail{reason: reason, message: msg})
    }
  end
end
