defmodule Console.Devboxes.Threads do
  @moduledoc """
  Threads are top-level ACP sessions in an instance that console knows about.  Console allocates the thread row,
  the gateway runs the ACP call, and the agent's own state flows back through `Ingest.UpsertInstanceIndex`.  Actions
  an agent doesn't negotiate (resume, close, fork, ...) fail with a typed `UNSUPPORTED` error.
  """
  use Console.Services.Base
  import Console.Deployments.Policies
  import Console.Devboxes, only: [control_result: 2, ensure_live: 1, resolve_config_options: 2]
  alias Console.PubSub
  require Logger
  alias Console.Devboxes
  alias Console.Deployments.Agents
  alias Console.Deployments.Pr.Git
  alias Console.Devboxes.{Billing, Control, Error, Acp, Ingest, SessionArchive}
  alias Console.AI.Workbench.MCP.Approvals
  alias Console.Schema.{
    AgentRun,
    AgentRuntime,
    Devbox,
    DevboxInstance,
    DevboxInstanceSession,
    DevboxInstanceInteraction,
    User,
    WorkbenchMcpApproval
  }
  alias Console.Schema.DevboxInstanceSession.ConfigOption

  @type error :: Console.error
  @type thread_resp :: {:ok, DevboxInstanceSession.t} | error

  # the daemon enforces the same limits; KAS forwards Control frames up to 32 MiB
  @max_attachments 10
  @max_attachment_bytes 24 * 1024 * 1024

  def get_thread!(id), do: Repo.get!(DevboxInstanceSession, id)
  def get_interaction!(id), do: Repo.get!(DevboxInstanceInteraction, id)

  @doc """
  Fetches a thread, requires read access to its instance's workbench.
  """
  @spec fetch_thread(binary, User.t) :: thread_resp
  def fetch_thread(id, %User{} = user), do: get_thread!(id) |> allow(user, :read)

  @doc """
  Creates a thread (`session/new`), optionally with a first prompt.  `agent` defaults to the instance's agent and
  is validated against the box's catalog, as are `model` and `config_options`.
  """
  @spec create_thread(map, binary, User.t) :: thread_resp
  def create_thread(attrs, instance_id, %User{} = user) do
    reserve_thread(attrs, instance_id, user)
    |> open_thread(first_prompt(attrs[:prompt]), user)
    |> notify(:update)
  end

  @doc false
  def reserve_thread(attrs, instance_id, %User{id: user_id} = user) do
    start_transaction()
    |> add_operation(:instance, fn _ -> live_instance(instance_id) end)
    |> add_operation(:catalog, fn %{instance: inst} ->
      Devboxes.resolve_catalog(inst.devbox, Map.put_new(attrs, :agent, inst.agent), inst.agent_billing)
    end)
    |> add_operation(:autonomy, fn %{instance: inst, catalog: catalog} ->
      Devboxes.check_proxy_auto(inst, catalog.agent, catalog.config_options)
    end)
    |> add_operation(:budget, fn %{instance: inst, catalog: catalog} -> Billing.check(inst, catalog.agent, user) end)
    |> add_operation(:thread, fn %{instance: inst, catalog: catalog} ->
      %DevboxInstanceSession{instance_id: inst.id, user_id: user_id, kind: :thread}
      |> DevboxInstanceSession.changeset(%{
        agent: catalog.agent,
        cwd: attrs[:cwd] || "~",
        worktree_repos: attrs[:worktree_repos],
        user_title: attrs[:title],
        status: :active
      })
      |> allow(user, :create)
      |> when_ok(:insert)
    end)
    |> execute()
  end

  defp open_thread(result, first, user) do
    start_thread(result, first, fn %{instance: inst, thread: thread, catalog: catalog}, first ->
      Control.create_thread(inst, thread, %{
        model: catalog.model,
        config_options: catalog.config_options,
        prompt: first && first.content,
        prompt_id: first && first.prompt_id,
        principal: principal(user)
      })
    end)
  end

  @doc "Opens a pre-reserved run thread. Reconciliation owns this row across ambiguous gateway responses."
  def open_run_thread(inst, %{id: tid} = thread, prompt, prompt_id, %User{id: uid} = user) do
    with {:ok, %AgentRun{user_id: ^uid, devbox_instance_session_id: ^tid}} <- Devboxes.AgentRuns.gateway_binding(inst) do
      start_run_thread(inst, thread, prompt, prompt_id, user)
    else
      {:ok, _} -> {:error, "this devbox thread is not bound to the run"}
      err -> err
    end
  end

  defp start_run_thread(inst, thread, prompt, prompt_id, user) do
    first = case prompt do
      nil -> nil
      text -> %{content: Acp.prompt(text), prompt_id: prompt_id}
    end
    opts = %{model: inst.requested_model, config_options: inst.config_options || %{}, principal: principal(user),
             prompt: first && first.content, prompt_id: first && first.prompt_id}
    case Error.control_ok(Control.create_thread(inst, thread, opts)) do
      {:ok, %{prompt_error: err} = result} ->
        with {:ok, _} <- attach_session(thread, result, first), do: Error.control_ok(err)
      {:ok, result} -> attach_session(thread, result, first) |> notify(:update)
      err -> err
    end
  end

  defp first_prompt(prompt) when is_binary(prompt) or is_list(prompt) do
    case Acp.prompt(prompt) do
      [_ | _] = content -> %{content: content, prompt_id: Ecto.UUID.generate()}
      _ -> nil
    end
  end
  defp first_prompt(_), do: nil

  # A daemon that predates background starts checks out every repository and opens the session before answering,
  # which can outlast the repo's transaction timeout, so the thread is committed first and dropped again if the
  # gateway refuses it.
  defp start_thread({:ok, %{thread: thread} = res}, first, control) do
    case Error.control_ok(control.(res, first)) do
      {:ok, %{prompt_error: err} = result} ->
        with {:ok, _} <- attach_session(thread, result, first),
          do: Error.control_ok(err)
      {:ok, result} -> attach_session(thread, result, first)
      err ->
        drop_unstarted(thread)
        err
    end
  end
  defp start_thread(err, _, _), do: err

  defp start_thread(res, control), do: start_thread(res, nil, fn res, _ -> control.(res) end)

  # Ingest may already have attached the session while the gateway was answering (a timeout isn't a refusal),
  # and a thread with a session must survive.
  defp drop_unstarted(%DevboxInstanceSession{id: id}) do
    DevboxInstanceSession.with_ids([id])
    |> DevboxInstanceSession.without_session()
    |> Repo.update_all(set: [status: :deleted, updated_at: DateTime.utc_now()])
  end

  # the box decides the thread's state: its answer carries its row for the thread, which applies over the bare one
  # inserted before the call, so the thread doesn't read as idle until the box's next report
  defp attach_session(thread, result, first) do
    with {:ok, thread} <- bind_session(thread, result, first),
      do: Ingest.apply_thread_row(thread, result[:row])
  end

  defp bind_session(thread, %{session_id: id}, _) when is_binary(id) and byte_size(id) > 0 do
    thread
    |> DevboxInstanceSession.changeset(%{acp_session_id: id})
    |> Repo.update()
  end
  # the box is still starting the thread, with the first prompt queued on it: show it there until the box's report
  # of the thread replaces the queue
  defp bind_session(thread, %{background: true} = result, first) do
    thread
    |> DevboxInstanceSession.changeset(%{queued_prompts: first_queued(result, first)})
    |> Repo.update()
  end
  defp bind_session(thread, _, _) do
    thread
    |> DevboxInstanceSession.changeset(%{status: :waiting})
    |> Repo.update()
  end

  defp first_queued(%{prompt_accepted: true}, %{content: content, prompt_id: id}),
    do: [%{prompt_id: id, text: prompt_text(content), attachments: [], queued_at: DateTime.utc_now()}]
  defp first_queued(_, _), do: []

  @doc """
  Sessions the instance's agents list (`session/list`) that console has no thread for yet.
  """
  @spec importable_sessions(binary, User.t) :: {:ok, [map]} | error
  def importable_sessions(instance_id, %User{} = user) do
    with {:ok, inst} <- read_instance(instance_id, user),
         {:ok, sessions} <- Control.list_sessions(inst) |> Error.control_ok() do
      known = DevboxInstanceSession.for_instance(inst.id)
              |> Repo.all()
              |> MapSet.new(& &1.acp_session_id)
      agy_enabled = Enum.any?(sessions, &(&1[:agent] == :agy)) && compatible_agent?(inst, :agy)
      {:ok, Enum.reject(sessions, fn s ->
        MapSet.member?(known, s[:session_id]) || (s[:agent] == :agy && !agy_enabled)
      end)}
    end
  end

  @doc """
  Imports a session started outside console (`session/load` or `session/resume`) as a thread.
  """
  @spec import_thread(map, binary, User.t) :: thread_resp
  def import_thread(%{agent: agent, session_id: session_id} = attrs, instance_id, %User{id: user_id} = user) do
    start_transaction()
    |> add_operation(:instance, fn _ -> live_instance(instance_id) end)
    |> add_operation(:supported, fn %{instance: inst} -> supports(inst, agent, [:load, :resume], "import") end)
    |> add_operation(:thread, fn %{instance: inst} ->
      %DevboxInstanceSession{instance_id: inst.id, user_id: user_id, kind: :thread}
      |> DevboxInstanceSession.changeset(%{
        agent: agent,
        acp_session_id: session_id,
        title: attrs[:title],
        # ACP lists absolute paths. For nested directories the daemon recovers the exact path by session ID.
        cwd: if(agent == :agy, do: Ingest.relative_cwd(attrs[:cwd]), else: attrs[:cwd]),
        imported: true,
        status: :active
      })
      |> allow(user, :create)
      |> when_ok(:insert)
    end)
    |> add_operation(:control, fn %{instance: inst, thread: thread} ->
      Control.import_thread(inst, thread)
      |> control_result(thread)
    end)
    |> execute(extract: :thread)
    |> notify(:update)
  end

  @importable_agents ~w(claude codex opencode gemini pi)a

  @doc """
  Plants an agent run's uploaded session on a running devbox instance and imports it as a thread.
  """
  @spec import_agent_run(binary, binary, User.t) :: thread_resp
  def import_agent_run(run_id, instance_id, %User{} = user) do
    with {:ok, run} <- load_run(run_id, user),
         {:ok, agent} <- runtime_agent(run),
         {:ok, inst} <- running_instance(instance_id),
         {:ok, inst} <- allow(inst, user, :write),
         {:ok, _} <- supports(inst, agent, [:load, :resume], "import"),
         {:ok, manifest} <- SessionArchive.manifest(run),
         :ok <- provider_matches(manifest, agent) do
      seed_and_import(inst, user, agent, manifest, run)
    end
  end

  # Seeding restores the archive over the agent's files. A session that is already a thread, or one another
  # import is planting, must be rejected before that write so a later copy cannot erase newer history.
  defp seed_and_import(inst, user, agent, manifest, run) do
    Repo.transaction(fn ->
      lock_session_import(inst.id, manifest.session_id)

      case existing_session(inst.id, manifest.session_id) do
        nil ->
          case checkout_cwd(inst, run.repository, user) do
            {:ok, cwd} -> plant_session(inst, user, agent, manifest, cwd, run)
            {:error, reason} -> Repo.rollback(reason)
          end
        _ -> Repo.rollback("this session is already imported on this devbox")
      end
    end)
  end

  defp plant_session(inst, user, agent, manifest, cwd, run) do
    with {:ok, _} <- Control.seed_agent_session(inst, %{agent: agent, session_url: manifest.url, cwd: cwd}) |> control_result(:seeded),
         {:ok, thread} <- import_thread(%{
           agent: agent,
           session_id: manifest.session_id,
           title: run_title(run.prompt),
           cwd: cwd
         }, inst.id, user) do
      thread
    else
      {:error, reason} -> Repo.rollback(reason)
    end
  end

  defp lock_session_import(instance_id, session_id) do
    Ecto.Adapters.SQL.query!(
      Repo,
      "SELECT pg_advisory_xact_lock($1, $2)",
      [:erlang.phash2(instance_id), :erlang.phash2(session_id)]
    )
  end

  defp existing_session(instance_id, session_id) do
    DevboxInstanceSession.for_instance(instance_id)
    |> DevboxInstanceSession.for_acp_id(session_id)
    |> Repo.one()
  end

  @doc """
  Running instances the user can write to whose devbox agent can import this agent.
  """
  @spec compatible_instances(atom, User.t) :: {:ok, [DevboxInstance.t]} | error
  def compatible_instances(agent, %User{} = user) do
    instances =
      DevboxInstance.for_status(:running)
      |> DevboxInstance.for_writable_workbenches(user)
      |> DevboxInstance.visible_to(user)
      |> DevboxInstance.ordered()
      |> Repo.all()
      |> Repo.preload(:devbox)

    {:ok, Enum.filter(instances, &compatible_agent?(&1, agent))}
  end

  @doc """
  Resumes a closed thread (`session/resume`, or `session/load` on v1 agents).
  """
  @spec resume_thread(binary, User.t) :: thread_resp
  def resume_thread(id, %User{} = user) do
    thread_action(id, user, :prompt, [:resume, :load], "resume", fn inst, thread ->
      with {:ok, thread} <- Control.resume_thread(inst, thread) |> control_result(thread),
        do: update_thread(thread, %{status: :active})
    end)
  end

  @doc """
  Closes a thread (`session/close`), freeing its agent resources.  The transcript stays readable.
  """
  @spec close_thread(binary, User.t) :: thread_resp
  def close_thread(id, %User{} = user) do
    thread_action(id, user, :prompt, [:close], "close", fn inst, thread ->
      with {:ok, thread} <- Control.close_thread(inst, thread) |> control_result(thread),
        do: update_thread(thread, %{status: :closed, foreground_state: :idle})
    end)
  end

  @doc """
  Deletes a thread: its creator or workbench writers.  Agents without `session/delete` still lose the thread from
  console's index.
  """
  @spec delete_thread(binary, User.t) :: thread_resp
  def delete_thread(id, %User{} = user) do
    thread_action(id, user, :delete, [], "delete", fn inst, thread ->
      case Control.delete_thread(inst, thread) do
        {:error, :unsupported} -> update_thread(thread, %{status: :deleted})
        res ->
          with {:ok, thread} <- control_result(res, thread),
            do: update_thread(thread, %{status: :deleted})
      end
    end)
  end

  @doc """
  Forks a thread (`session/fork`) into a new one with the same agent and working directory.
  """
  @spec fork_thread(binary, map, User.t) :: thread_resp
  def fork_thread(id, attrs, %User{id: user_id} = user) do
    start_transaction()
    |> add_operation(:source, fn _ -> get_thread!(id) |> allow(user, :prompt) end)
    |> add_operation(:instance, fn %{source: src} -> live_instance(src.instance_id) end)
    |> add_operation(:supported, fn %{instance: inst, source: src} -> supports(inst, src.agent, [:fork], "fork") end)
    |> add_operation(:thread, fn %{source: src} ->
      %DevboxInstanceSession{instance_id: src.instance_id, user_id: user_id, kind: :thread}
      |> DevboxInstanceSession.changeset(%{
        agent: src.agent,
        cwd: src.cwd,
        worktree_repos: src.worktree_repos,
        user_title: attrs[:title] || "Fork of #{DevboxInstanceSession.display_title(src) || "thread"}",
        status: :active
      })
      |> Repo.insert()
    end)
    |> execute()
    |> start_thread(fn %{instance: inst, source: src, thread: thread} -> Control.fork_thread(inst, src, thread) end)
    |> notify(:update)
  end

  @doc """
  Renames a thread.  The user's title wins over the agent's.
  """
  @spec rename_thread(binary, binary, User.t) :: thread_resp
  def rename_thread(id, title, %User{} = user) do
    get_thread!(id)
    |> allow(user, :prompt)
    |> when_ok(&update_thread(&1, %{user_title: title}))
    |> notify(:update)
  end

  @doc """
  Sends a prompt to a thread (`session/prompt`).  Gated on the workbench budget for AI-proxy billed agents.
  `attachments` are uploaded files; the daemon writes them into the box and links them from the prompt.  A
  `prompt_id` in `opts` makes sending it again idempotent.
  """
  @spec send_prompt(binary, [map] | binary, User.t, [Plug.Upload.t] | nil, keyword) :: thread_resp
  def send_prompt(id, prompt, %User{} = user, uploads \\ [], opts \\ []) do
    with {:ok, attachments} <- attachments(uploads),
      do: send_content(id, prompt, user, attachments, opts)
  end

  @doc "Sends workbench uploads from a managed turn under the same wire limits as the native composer."
  def send_run_prompt(id, prompt, user, uploads, prompt_id) do
    with {:ok, attachments} <- run_attachments(uploads),
      do: send_content(id, prompt, user, attachments, prompt_id: prompt_id)
  end

  defp send_content(id, prompt, user, attachments, opts) do
    with {:ok, thread} <- allow(get_thread!(id), user, :prompt),
         {:ok, thread} <- active(thread),
         {:ok, content} <- prompt_content(prompt, attachments),
         {:ok, inst} <- live_instance(thread.instance_id),
         {:ok, _} <- Billing.check(inst, thread.agent, user),
      do: Control.send_prompt(inst, thread, content, attachments, opts) |> prompt_result(thread, content, attachments)
  end

  defp run_attachments(uploads) when length(uploads) > @max_attachments,
    do: {:error, "a prompt can have at most #{@max_attachments} attachments"}
  defp run_attachments(uploads) do
    Enum.reduce_while(uploads, {:ok, [], 0}, fn att, {:ok, acc, total} ->
      with :ok <- within_limit(total + (att.size || 0)),
           {:ok, data} <- Console.PseudoFS.read_bytes(att.workbench_id, att.path),
           :ok <- within_limit(total + byte_size(data)) do
        attachment = %{name: att.filename, mime_type: mime_type(att.filetype, att.filename), data: data}
        {:cont, {:ok, [attachment | acc], total + byte_size(data)}}
      else
        {:error, msg} when is_binary(msg) -> {:halt, {:error, msg}}
        {:error, _} -> {:halt, {:error, "could not read attachment #{att.filename}"}}
      end
    end)
    |> case do
      {:ok, attachments, _} -> {:ok, Enum.reverse(attachments)}
      err -> err
    end
  end

  # A prompt the box held behind the running turn goes on the thread's queue at once, so whoever sent it sees it on
  # the shelf without waiting for the box's next report of the thread, which replaces the queue with its own.
  defp prompt_result({:ok, %{disposition: :PROMPT_DISPOSITION_QUEUED, prompt_id: id}}, thread, content, attachments)
       when is_binary(id) do
    queued = Enum.map(thread.queued_prompts || [], &Map.take(&1, [:prompt_id, :text, :attachments, :queued_at]))
    case Enum.any?(queued, &(&1.prompt_id == id)) do
      true -> {:ok, thread}
      false ->
        entry = %{
          prompt_id: id,
          text: prompt_text(content),
          attachments: Enum.map(attachments, & &1.name),
          queued_at: DateTime.utc_now()
        }
        thread
        |> DevboxInstanceSession.changeset(%{queued_prompts: queued ++ [entry]})
        |> Repo.update()
        |> notify(:update)
    end
  end
  defp prompt_result(res, thread, _, _), do: control_result(res, thread)

  defp prompt_text(content), do: content |> Enum.filter(&match?(%{"type" => "text"}, &1)) |> Enum.map_join("\n\n", & &1["text"])

  defp prompt_content(prompt, attachments) do
    content = Acp.prompt(prompt) |> Enum.reject(&match?(%{"type" => "text", "text" => t} when t in [nil, ""], &1))
    case {content, attachments} do
      {[], []} -> {:error, "a prompt needs text or an attachment"}
      _ -> {:ok, content}
    end
  end

  defp attachments(empty) when empty in [nil, []], do: {:ok, []}
  defp attachments(uploads) when length(uploads) > @max_attachments,
    do: {:error, "a prompt can have at most #{@max_attachments} attachments"}
  defp attachments(uploads) when is_list(uploads) do
    Enum.reduce_while(uploads, {:ok, [], 0}, fn
      %Plug.Upload{path: path} = upload, {:ok, acc, total} ->
        with {:ok, %File.Stat{size: size}} <- File.stat(path),
             total = total + size,
             :ok <- within_limit(total),
             {:ok, data} <- File.read(path) do
          {:cont, {:ok, [attachment(upload, data) | acc], total}}
        else
          {:error, msg} when is_binary(msg) -> {:halt, {:error, msg}}
          {:error, reason} -> {:halt, {:error, "could not read attachment #{upload.filename}: #{:file.format_error(reason)}"}}
        end
      _, _ -> {:halt, {:error, "attachments must be file uploads"}}
    end)
    |> case do
      {:ok, atts, _} -> {:ok, Enum.reverse(atts)}
      err -> err
    end
  end

  defp within_limit(total) when total > @max_attachment_bytes,
    do: {:error, "attachments can total at most #{div(@max_attachment_bytes, 1024 * 1024)} MB per prompt"}
  defp within_limit(_), do: :ok

  defp attachment(%Plug.Upload{filename: name, content_type: type}, data),
    do: %{name: name || "file", mime_type: mime_type(type, name), data: data}

  defp mime_type(type, _) when is_binary(type) and type not in ["", "application/octet-stream"], do: type
  defp mime_type(_, name) when is_binary(name), do: MIME.from_path(name)
  defp mime_type(_, _), do: "application/octet-stream"

  @doc """
  Cancels a thread's running prompt turn (`session/cancel`).
  """
  @spec cancel_prompt(binary, User.t) :: thread_resp
  def cancel_prompt(id, %User{} = user) do
    with {:ok, thread} <- allow(get_thread!(id), user, :prompt),
         {:ok, inst} <- live_instance(thread.instance_id),
      do: Control.cancel_prompt(inst, thread) |> control_result(thread)
  end

  @doc """
  Edits, drops or promotes (`:send_now`, which interrupts the running turn) a prompt held in a thread's queue.  The
  thread comes back with the queue as the box reports it; a prompt that already started is left alone.
  """
  @spec update_queued_prompt(binary, binary, :edit | :cancel | :send_now, binary | nil, User.t) :: thread_resp
  def update_queued_prompt(id, prompt_id, action, text, %User{} = user) do
    with {:ok, thread} <- allow(get_thread!(id), user, :prompt),
         :ok <- queued_text(action, text),
         {:ok, inst} <- live_instance(thread.instance_id) do
      case Control.update_queued_prompt(inst, thread, prompt_id, action, text) do
        {:ok, %{queued_prompts: queued}} -> store_queue(thread, queued)
        res -> control_result(res, thread)
      end
    end
  end

  defp queued_text(:edit, text) when is_binary(text) do
    case String.trim(text) do
      "" -> {:error, "a queued prompt needs text"}
      _ -> :ok
    end
  end
  defp queued_text(:edit, _), do: {:error, "a queued prompt needs text"}
  defp queued_text(_, _), do: :ok

  defp store_queue(thread, queued) when is_list(queued) do
    thread
    |> DevboxInstanceSession.changeset(%{queued_prompts: Enum.map(queued, &Ingest.queued_prompt/1)})
    |> Repo.update()
  end
  defp store_queue(thread, _), do: {:ok, thread}

  @doc """
  Sets a session config option (model, mode, thought level, ...), validated against the thread's current options
  as reported by the agent, or the box's catalog before the agent has reported any.
  """
  @spec set_config_option(binary, binary, binary, User.t) :: thread_resp
  def set_config_option(id, config_id, value, %User{} = user) do
    with {:ok, thread} <- allow(get_thread!(id), user, :prompt),
         {:ok, inst} <- live_instance(thread.instance_id),
         catalog = offered_config_options(thread, inst),
         {:ok, opts} <- resolve_config_options(catalog, [%{config_id: config_id, value: value}]),
         {:ok, _} <- Devboxes.check_agent_options(inst.devbox, thread.agent || inst.agent, opts, catalog, Billing.for_agent(inst, thread.agent || inst.agent).billing),
         {:ok, _} <- Devboxes.check_proxy_auto(inst, thread.agent || inst.agent, opts),
      do: Control.set_config_option(inst, thread, config_id, value) |> control_result(thread)
  end

  # a proxy-billed agent's model picker offers the AI proxy's models, whatever the agent itself lists
  defp offered_config_options(%DevboxInstanceSession{} = thread, %DevboxInstance{} = inst) do
    agent = thread.agent || inst.agent
    opts = config_options(thread, inst)
    with %{billing: :proxy} <- Billing.for_agent(inst, agent),
         %Devbox.Agent{} = box_agent <- Devbox.agent(inst.devbox, agent),
         [_ | _] = models <- Devboxes.offered_models(box_agent, :proxy) do
      Enum.map(opts, &with_proxy_models(&1, models))
    else
      _ -> opts
    end
  end

  defp with_proxy_models(%ConfigOption{category: "model", options: values} = opt, models) do
    known = MapSet.new(values || [], & &1.value)
    %{opt | options: (values || []) ++ for(m <- models, !MapSet.member?(known, m), do: %ConfigOption.Value{value: m})}
  end
  defp with_proxy_models(opt, _), do: opt

  defp config_options(%DevboxInstanceSession{config_options: [_ | _] = opts}, _), do: opts
  defp config_options(%DevboxInstanceSession{agent: agent}, %DevboxInstance{devbox: devbox}) do
    case Devbox.agent(devbox, agent) do
      %Devbox.Agent{config_options: opts} -> opts
      _ -> []
    end
  end

  @doc """
  The slash commands available in a thread.  Falls back to the last indexed list if the cluster is offline.
  """
  @spec list_commands(binary, User.t) :: {:ok, [map]} | error
  def list_commands(id, %User{} = user) do
    with {:ok, thread} <- allow(get_thread!(id), user, :read),
         {:ok, inst} <- live_instance(thread.instance_id) do
      case Control.list_commands(inst, thread) do
        {:ok, commands} -> {:ok, commands}
        {:error, reason} when reason in [:not_connected, :starting] -> {:ok, thread.available_commands || []}
        err -> Error.control(err)
      end
    end
  end

  @doc """
  Answers an interaction (a permission request or elicitation).  A pending one is answered on the box; the answer is
  recorded optimistically and the daemon's next index revision is authoritative.

  An expired one asked from a process that's gone: the box restarted (an out-of-memory kill and revert, say) before
  anyone answered, and nothing waits for the reply any more.  It's still answerable: the answer goes to its thread as
  a new prompt, which wakes the box if it's suspended, so the agent picks up where it was cut off rather than the
  question being lost.

  A workbench MCP approval (`mcp_approval`, console's own) never reaches the box: answering it decides the approval.
  """
  @spec respond(binary, map, User.t) :: {:ok, DevboxInstanceInteraction.t} | error
  def respond(id, response, %User{} = user) do
    interaction = get_interaction!(id)
    with {:ok, interaction} <- allow(interaction, user, :respond),
      do: do_respond(interaction, response, user)
  end

  @doc """
  Raises a workbench MCP approval on its thread, as a console-owned `mcp_approval` interaction: it never goes
  through the box, so the agent can't answer it, and answering it decides the approval
  (see `Console.AI.Workbench.MCP.Approvals`).
  """
  @spec raise_mcp_approval(WorkbenchMcpApproval.t, binary) :: {:ok, DevboxInstanceInteraction.t} | error
  def raise_mcp_approval(%WorkbenchMcpApproval{id: id, session_id: session_id} = approval, summary) when is_binary(session_id) do
    %DevboxInstanceInteraction{}
    |> DevboxInstanceInteraction.changeset(%{
      instance_id: approval.instance_id,
      session_id: session_id,
      external_id: DevboxInstanceInteraction.console_prefix() <> "mcp-approval:" <> id,
      kind: :mcp_approval,
      state: :pending,
      title: "Approve #{approval.tool}",
      message: summary,
      expires_at: approval.expires_at,
      mcp_approval_id: id
    })
    |> Repo.insert()
    |> notify(:update)
    |> tap(fn _ -> mark_mcp_approval_pending(session_id) end)
  end

  @doc "Closes the interaction an MCP approval raised, once the approval is decided, however it was."
  @spec settle_mcp_approval(WorkbenchMcpApproval.t) :: :ok
  def settle_mcp_approval(%WorkbenchMcpApproval{id: id, status: status} = approval) do
    DevboxInstanceInteraction.for_mcp_approval(id)
    |> DevboxInstanceInteraction.pending()
    |> Repo.all()
    |> Enum.each(fn interaction ->
      interaction
      |> DevboxInstanceInteraction.changeset(settled(approval, status))
      |> Repo.update()
      |> notify(:update)
    end)

    if approval.session_id, do: mark_mcp_approval_pending(approval.session_id)
    :ok
  end

  # the thread needs review while any approval console raised on it is pending: the daemon's own state can't say so.
  # recomputed under the thread's row lock, so two approvals settling at once can't leave a stale flag behind
  defp mark_mcp_approval_pending(session_id) do
    start_transaction()
    |> add_operation(:thread, fn _ ->
      case DevboxInstanceSession.with_lock() |> Repo.get(session_id) do
        %DevboxInstanceSession{} = thread -> {:ok, thread}
        nil -> {:error, :not_found}
      end
    end)
    |> add_operation(:update, fn %{thread: thread} ->
      pending? =
        DevboxInstanceInteraction
        |> DevboxInstanceInteraction.for_session(session_id)
        |> DevboxInstanceInteraction.for_kind(:mcp_approval)
        |> DevboxInstanceInteraction.pending()
        |> Repo.exists?()

      case thread do
        %DevboxInstanceSession{mcp_approval_pending: ^pending?} -> {:ok, :unchanged}
        thread -> thread |> Ecto.Changeset.change(mcp_approval_pending: pending?) |> Repo.update()
      end
    end)
    |> execute(extract: :update)
    |> case do
      {:ok, %DevboxInstanceSession{} = thread} ->
        notify({:ok, thread}, :update)
        # the flag decides the instance's needsReview, so the instance is published as changed too
        Console.Devboxes.publish_review(thread.instance_id)
      _ -> :ok
    end
  end

  defp settled(%WorkbenchMcpApproval{approver_id: by, decided_at: at}, :approved),
    do: %{state: :answered, response: %{action: "accept", content: %{"approve" => true}}, answered_by_id: by, answered_at: at}
  defp settled(%WorkbenchMcpApproval{approver_id: by, decided_at: at}, :denied),
    do: %{state: :answered, response: %{action: "decline"}, answered_by_id: by, answered_at: at}
  defp settled(%WorkbenchMcpApproval{decided_at: at}, _), do: %{state: :expired, answered_at: at}

  # The answer is claimed first, durably, in a transaction of its own: two people answering the same expired request
  # still send one prompt (the second finds it answered), but no lock is held while the prompt waits for the box to
  # wake. Holding the row's lock across it deadlocked a wake with an index reset pending, since applying the reset
  # updates every interaction row, this one included, and the gateway only finishes the wake once it's applied.
  #
  # The claim marks the answer's prompt pending under a prompt id of its own, so the box takes it once however often
  # it's sent: if console restarts before the prompt is delivered, `deliver_late_answers/0` sends it again. If the
  # prompt fails, the claim is given back so the request can be answered again, and a new answer gets a new prompt
  # id: reusing one would have the box drop the new answer as a duplicate of an earlier one it did take.
  # console's own: deciding the approval settles the interaction, and the box never hears of either
  defp do_respond(%DevboxInstanceInteraction{kind: :mcp_approval, state: :pending, mcp_approval_id: approval_id} = interaction, response, %User{} = user)
      when is_binary(approval_id) do
    decision = case response do
      %{action: action, content: %{"approve" => true}} when action in [:accept, "accept"] -> :approved
      _ -> :denied
    end

    with {:ok, _} <- Approvals.decide(approval_id, decision, user),
      do: {:ok, get_interaction!(interaction.id)}
  end
  defp do_respond(%DevboxInstanceInteraction{kind: :mcp_approval, state: state}, _, _),
    do: {:error, "this approval was already #{state}"}
  defp do_respond(%DevboxInstanceInteraction{state: :expired, id: id}, response, %User{} = user) do
    with {:ok, %{claim: claimed, thread: thread}} <- claim_late_answer(id, response, user),
      do: deliver_late_answer(claimed, thread, user)
  end
  defp do_respond(%DevboxInstanceInteraction{} = interaction, response, %User{id: user_id} = user) do
    start_transaction()
    |> add_operation(:interaction, fn _ -> {:ok, interaction} end)
    |> add_operation(:pending, fn %{interaction: interaction} -> pending(interaction) end)
    |> add_operation(:response, fn %{interaction: interaction} -> validate_response(interaction, response) end)
    |> add_operation(:instance, fn %{interaction: interaction} -> live_instance(interaction.instance_id) end)
    |> add_operation(:control, fn %{instance: inst, interaction: interaction, response: response} ->
      Control.respond(inst, interaction, Map.put(response, :principal, principal(user)))
      |> control_result(interaction)
    end)
    |> add_operation(:update, fn %{interaction: interaction, response: response} ->
      interaction
      |> DevboxInstanceInteraction.changeset(%{
        state: :answered,
        response: response,
        answered_by_id: user_id,
        answered_at: DateTime.utc_now()
      })
      |> Repo.update()
    end)
    |> execute(extract: :update)
    |> notify(:update)
  end

  defp claim_late_answer(id, response, %User{} = user) do
    start_transaction()
    |> add_operation(:interaction, fn _ -> DevboxInstanceInteraction.with_lock() |> Repo.get!(id) |> expired() end)
    |> add_operation(:response, fn %{interaction: interaction} -> validate_response(interaction, response) end)
    |> add_operation(:thread, fn %{interaction: interaction} -> prompt_thread(interaction) end)
    |> add_operation(:claim, fn %{interaction: interaction, response: response} ->
      interaction
      |> DevboxInstanceInteraction.changeset(%{
        state: :answered,
        response: response,
        answered_by_id: user.id,
        answered_at: DateTime.utc_now(),
        late_answer_pending_at: DateTime.utc_now(),
        late_answer_prompt_id: Ecto.UUID.generate()
      })
      |> Repo.update()
    end)
    |> execute()
  end

  defp deliver_late_answer(%DevboxInstanceInteraction{} = claimed, thread, %User{} = user) do
    case send_prompt(thread.id, late_answer(claimed, stored_response(claimed.response)), user, [], prompt_id: claimed.late_answer_prompt_id) do
      {:ok, _} ->
        claimed
        |> DevboxInstanceInteraction.changeset(%{late_answer_pending_at: nil})
        |> Repo.update()
        |> notify(:update)
      err ->
        release_late_answer(claimed)
        err
    end
  end

  # how long a late answer's prompt can be pending before it's taken to be lost: longer than a wake takes
  @late_answer_grace 300

  @doc """
  Sends the prompts of late answers whose delivery was cut off (console restarted after claiming the answer, before
  the box took the prompt), as whoever answered.  Each goes with its claim's prompt id, so one the box did take isn't
  taken twice, and one that can't be sent is given back to be answered again.
  """
  @spec deliver_late_answers() :: :ok
  def deliver_late_answers() do
    DevboxInstanceInteraction.late_answer_pending(DateTime.add(DateTime.utc_now(), -@late_answer_grace, :second))
    |> Repo.all()
    |> Repo.preload([:answered_by])
    |> Enum.each(fn %DevboxInstanceInteraction{answered_by: user} = claimed ->
      with %User{} <- user,
           {:ok, thread} <- prompt_thread(claimed),
           {:ok, _} <- deliver_late_answer(claimed, thread, user) do
        :ok
      else
        err ->
          release_late_answer(claimed)
          Logger.warning("couldn't deliver the late answer to devbox interaction #{claimed.id}: #{inspect(err)}")
      end
    end)
  end

  # gives back a claim whose prompt failed, unless something has answered the request since
  defp release_late_answer(%DevboxInstanceInteraction{id: id, answered_by_id: by, answered_at: at}) do
    start_transaction()
    |> add_operation(:interaction, fn _ -> {:ok, DevboxInstanceInteraction.with_lock() |> Repo.get!(id)} end)
    |> add_operation(:release, fn
      %{interaction: %DevboxInstanceInteraction{state: :answered, answered_by_id: ^by, answered_at: ^at} = interaction} ->
        interaction
        |> DevboxInstanceInteraction.changeset(%{state: :expired, response: nil, answered_by_id: nil, answered_at: nil, late_answer_pending_at: nil, late_answer_prompt_id: nil})
        |> Repo.update()
      %{interaction: interaction} -> {:ok, interaction}
    end)
    |> execute()
  end

  # the thread a late answer goes to: a subagent's question goes to the thread that started the subagent, which is
  # the one a prompt can reach
  defp prompt_thread(%DevboxInstanceInteraction{session_id: nil}), do: {:error, "this request has no thread to answer in"}
  defp prompt_thread(%DevboxInstanceInteraction{session_id: id}), do: root_thread(get_thread!(id))

  defp root_thread(%DevboxInstanceSession{kind: :thread} = thread), do: {:ok, thread}
  defp root_thread(%DevboxInstanceSession{parent_id: nil}), do: {:error, "this request has no thread to answer in"}
  defp root_thread(%DevboxInstanceSession{parent_id: id}), do: root_thread(get_thread!(id))

  @doc false
  def late_answer(%DevboxInstanceInteraction{} = interaction, response) do
    """
    Earlier you asked: "#{asked(interaction)}". The devbox restarted before I answered, so that request was dropped \
    and you never got my reply. My answer: #{answer(interaction, response)}. Carry on from where you were with that \
    in mind.
    """
    |> String.trim()
  end

  defp asked(%DevboxInstanceInteraction{message: msg}) when is_binary(msg) and msg != "", do: msg
  defp asked(%DevboxInstanceInteraction{kind: :permission, title: title}) when is_binary(title) and title != "",
    do: "may I #{title}?"
  defp asked(%DevboxInstanceInteraction{title: title}) when is_binary(title) and title != "", do: title
  defp asked(_), do: "for my input"

  defp answer(%DevboxInstanceInteraction{kind: :permission}, %{cancelled: true}), do: "no, don't do that"
  defp answer(%DevboxInstanceInteraction{kind: :permission, options: opts}, %{option_id: id}) do
    case Enum.find(opts || [], & &1.option_id == id) do
      %{name: name} when is_binary(name) and name != "" -> name
      _ -> id
    end
  end
  defp answer(_, %{action: "decline"}), do: "I'd rather not answer that"
  defp answer(_, %{action: "cancel"}), do: "never mind, drop it"
  defp answer(%DevboxInstanceInteraction{kind: :url_elicitation}, %{action: "accept"}), do: "done, I completed it"
  defp answer(%DevboxInstanceInteraction{requested_schema: schema}, %{action: "accept", content: %{} = content})
       when map_size(content) > 0 do
    props = (schema || %{})["properties"] || %{}
    content
    |> Enum.reject(fn {_, v} -> v in [nil, ""] end)
    |> Enum.map(fn {key, value} -> field_answer(props[to_string(key)], key, value) end)
    |> Enum.join("; ")
  end
  defp answer(_, _), do: "yes"

  defp field_answer(%{"title" => title}, _, value) when is_binary(title) and title != "", do: "#{title}: #{format_value(value)}"
  defp field_answer(_, key, value), do: "#{key}: #{format_value(value)}"

  defp format_value(values) when is_list(values), do: Enum.map_join(values, ", ", &to_string/1)
  defp format_value(value), do: to_string(value)

  # a response read back from the database has string keys; the ones `answer/2` reads, as `validate_response/2` left them
  defp stored_response(%{} = resp) do
    Map.new(resp, fn
      {k, v} when k in ~w(option_id cancelled action content) -> {String.to_existing_atom(k), v}
      pair -> pair
    end)
  end
  defp stored_response(resp), do: resp

  defp expired(%DevboxInstanceInteraction{state: :expired} = i), do: {:ok, i}
  defp expired(%DevboxInstanceInteraction{state: state}), do: {:error, "this request was already #{state}"}

  defp pending(%DevboxInstanceInteraction{state: :pending} = i), do: {:ok, i}
  defp pending(%DevboxInstanceInteraction{state: state}), do: {:error, "this request was already #{state}"}

  defp validate_response(%DevboxInstanceInteraction{kind: :permission, options: opts}, %{option_id: id} = resp) do
    case Enum.any?(opts || [], & &1.option_id == id) do
      true -> {:ok, Map.take(resp, [:option_id])}
      false -> {:error, "#{id} is not one of the offered options"}
    end
  end
  defp validate_response(%DevboxInstanceInteraction{kind: :permission}, %{cancelled: true}), do: {:ok, %{cancelled: true}}
  defp validate_response(%DevboxInstanceInteraction{kind: kind}, %{action: action} = resp)
    when kind in ~w(form_elicitation url_elicitation)a and action in ~w(accept decline cancel)a do
    {:ok, %{action: Atom.to_string(action), content: resp[:content]} |> Map.reject(fn {_, v} -> is_nil(v) end)}
  end
  defp validate_response(%DevboxInstanceInteraction{kind: kind}, _),
    do: {:error, "invalid response for a #{kind} request"}

  @doc """
  Adds a repository to a running instance's workspace, if the box's allowlist permits it.
  """
  @spec add_repository(binary, binary, User.t) :: {:ok, DevboxInstance.t} | error
  def add_repository(instance_id, repository, %User{} = user) do
    with {:ok, inst} <- allow(Devboxes.get_instance!(instance_id), user, :prompt),
         {:ok, inst} <- live_instance(inst.id),
         true <- Devbox.allowed_repository?(inst.devbox, repository) || {:error, "repository #{repository} is not allowed on this devbox"},
         {:ok, inst} <- Control.add_repository(inst, repository) |> control_result(inst) do
      inst
      |> DevboxInstance.changeset(%{repositories: Enum.uniq((inst.repositories || []) ++ [repository])})
      |> Repo.update()
      |> Devboxes.notify(:update)
    end
  end

  @doc """
  The checkouts in an instance's workspace, live if the cluster is reachable, otherwise from the last index.
  """
  @spec list_repositories(binary, User.t) :: {:ok, [map]} | error
  def list_repositories(instance_id, %User{} = user) do
    with {:ok, inst} <- read_instance(instance_id, user) do
      case Control.list_repositories(inst) do
        {:ok, repos} -> {:ok, repos}
        {:error, reason} when reason in [:not_connected, :starting] -> {:ok, Enum.map(inst.checkouts || [], &Map.from_struct/1)}
        err -> Error.control(err)
      end
    end
  end

  @doc """
  A page of a session's transcript, served by the box (resuming it when suspended): settled entities merged with
  in-flight state, in position order.  Without a cursor it's the newest page; `:before` pages backwards and
  `:after` forwards, with `has_more` saying more entities lie in that direction.  Apply the session's live deltas
  from `seq` + 1 (within `stream`) on top, in seq order.
  """
  @spec timeline(binary, binary, map, User.t) :: {:ok, map} | error
  def timeline(_, _, %{before: b, after: a}, _) when is_integer(b) and is_integer(a),
    do: {:error, "pass either before or after, not both"}
  def timeline(instance_id, session_id, opts, %User{} = user) do
    with {:ok, inst} <- read_instance(instance_id, user),
         {:ok, page} <- Control.get_timeline(inst, session_id, opts) |> Error.control_ok(),
      do: {:ok, Acp.timeline(page)}
  end

  @doc """
  The live thread and subagent tree, falling back to the index when the box is suspended or its cluster offline.
  """
  @spec sessions(binary, User.t) :: {:ok, [map]} | error
  def sessions(instance_id, %User{} = user) do
    with {:ok, inst} <- read_instance(instance_id, user) do
      case Control.get_sessions(inst) do
        {:ok, sessions} -> {:ok, sessions}
        {:error, reason} when reason in [:not_connected, :suspended, :starting] ->
          {:ok, DevboxInstanceSession.for_instance(inst.id) |> DevboxInstanceSession.visible() |> Repo.all()}
        err -> Error.control(err)
      end
    end
  end

  defp thread_action(id, user, action, ops, name, fun) do
    start_transaction()
    |> add_operation(:thread, fn _ -> get_thread!(id) |> allow(user, action) end)
    |> add_operation(:instance, fn %{thread: thread} -> live_instance(thread.instance_id) end)
    |> add_operation(:supported, fn %{instance: inst, thread: thread} -> supports(inst, thread.agent, ops, name) end)
    |> add_operation(:result, fn %{instance: inst, thread: thread} -> fun.(inst, thread) end)
    |> execute(extract: :result)
    |> notify(:update)
  end

  defp supports(_, _, [], _), do: {:ok, true}
  defp supports(%DevboxInstance{devbox: devbox} = inst, agent, ops, name) do
    with %Devbox.Agent{} = agent <- Devbox.agent(devbox, agent),
         true <- Enum.any?(ops, &Devbox.Agent.supports?(agent, &1)) do
      if name == "import" do
        with :ok <- Devboxes.check_agent(devbox, agent, Billing.for_agent(inst, agent.type).billing), do: {:ok, true}
      else
        {:ok, true}
      end
    else
      _ -> Error.unsupported("the #{agent} agent doesn't support #{name} for threads")
    end
  end

  defp live_instance(id) do
    Devboxes.get_instance!(id)
    |> Repo.preload([:devbox, :workbench])
    |> ensure_live()
  end

  defp read_instance(id, user) do
    Devboxes.get_instance!(id)
    |> Repo.preload([:devbox])
    |> allow(user, :read)
  end

  defp active(%DevboxInstanceSession{status: status} = thread) when status in ~w(active waiting)a, do: {:ok, thread}
  defp active(%DevboxInstanceSession{status: status}), do: {:error, "thread is #{status}, resume it first"}

  defp update_thread(thread, attrs) do
    thread
    |> DevboxInstanceSession.changeset(attrs)
    |> Repo.update()
  end

  defp principal(%User{id: id, email: email, name: name}), do: %{user_id: id, email: email, name: name}

  defp load_run(id, user) do
    Agents.get_agent_run!(id)
    |> Repo.preload([:runtime, :upload])
    |> allow(user, :read)
  end

  defp runtime_agent(%AgentRun{runtime: %AgentRuntime{type: type}}) when type in @importable_agents, do: {:ok, type}
  defp runtime_agent(%AgentRun{runtime: %AgentRuntime{type: :custom}}),
    do: {:error, "custom agent runtimes cannot be imported into a devbox"}
  defp runtime_agent(_), do: {:error, "this agent run has no runtime"}

  defp running_instance(id) do
    with {:ok, inst} <- live_instance(id),
         :ok <- ensure_running(inst),
         do: {:ok, inst}
  end

  defp ensure_running(%DevboxInstance{status: :running}), do: :ok
  defp ensure_running(%DevboxInstance{status: status}), do: {:error, "devbox instance is #{status}"}

  defp provider_matches(%{provider: provider}, agent) do
    case String.downcase(provider) == Atom.to_string(agent) do
      true -> :ok
      false -> {:error, "session was recorded by #{provider}, this devbox import needs #{agent}"}
    end
  end

  @doc "Verifies a managed run's restored or provisioned checkout before starting its root session."
  def run_checkout(inst, %AgentRun{repository: repo} = run) do
    with {:ok, repos} <- Control.list_repositories(inst) |> Error.control_ok() do
      root = Enum.reject(repos, &(&1[:worktree_thread_id] not in [nil, ""]))
      scope = Git.repository_key(repo)
      with true <- Enum.all?(repos, fn checkout ->
             remote = checkout[:remote] || checkout[:remote_url]
             is_binary(remote) && Git.repository_key(remote) == scope
           end) || {:error, "the devbox contains a checkout outside the agent run repository"},
           %{} = checkout <- find_checkout(root, repo) do
        validate_checkout(checkout, run.head_branch || run.branch || checkout[:default_branch])
      else
        nil -> {:error, "repository #{repo} was not checked out on this devbox"}
        err -> err
      end
    end
  end

  defp validate_checkout(%{path: path}, branch) when branch in [nil, ""], do: {:ok, thread_cwd(path)}
  defp validate_checkout(%{path: path, branch: branch}, branch), do: {:ok, thread_cwd(path)}
  defp validate_checkout(checkout, branch), do: {:error, "the devbox checkout is on #{checkout[:branch]}, expected #{branch}"}

  defp checkout_cwd(_inst, repo, _user) when not is_binary(repo) or repo == "", do: {:ok, "~"}
  defp checkout_cwd(%DevboxInstance{devbox: devbox} = inst, repo, user) do
    with true <- Devbox.allowed_repository?(devbox, repo) || {:error, "repository #{repo} is not allowed on this devbox"},
         {:ok, repos} <- ensure_checkout(inst, repo, user),
         %{path: path} <- find_checkout(repos, repo) do
      {:ok, thread_cwd(path)}
    else
      nil -> {:error, "repository #{repo} was not checked out on this devbox"}
      err -> err
    end
  end

  defp ensure_checkout(inst, repo, user) do
    with {:ok, repos} <- Control.list_repositories(inst) |> Error.control_ok() do
      present_or_clone(inst, repo, user, repos)
    end
  end

  defp present_or_clone(inst, repo, user, repos) do
    case find_checkout(repos, repo) do
      %{path: _} -> {:ok, repos}
      nil -> clone_checkout(inst, repo, user)
    end
  end

  defp clone_checkout(inst, repo, user) do
    with {:ok, _} <- add_repository(inst.id, repo, user),
         {:ok, repos} <- Control.list_repositories(inst) |> Error.control_ok(),
         do: {:ok, repos}
  end

  # Threads only store "~" or "~/<repo>". The daemon resolves that under the instance home.
  defp thread_cwd("~" <> _ = cwd), do: cwd
  defp thread_cwd(path) when is_binary(path) do
    case Regex.run(~r{/([^/]+)$}, path) do
      [_, name] -> "~/" <> name
      _ -> "~"
    end
  end
  defp thread_cwd(_), do: "~"

  defp find_checkout(repos, repo) do
    wanted = Git.repository_key(repo)
    Enum.find(repos, fn checkout ->
      remote = checkout[:remote] || checkout[:remote_url]
      is_binary(remote) and is_binary(checkout[:path]) and Git.repository_key(remote) == wanted
    end)
  end

  defp compatible_agent?(%DevboxInstance{devbox: %Devbox{} = devbox} = inst, agent) do
    case Devbox.agent(devbox, agent) do
      %Devbox.Agent{} = spec ->
        Devboxes.check_agent(devbox, spec, Billing.for_agent(inst, agent).billing) == :ok && (Devbox.Agent.supports?(spec, :load) or Devbox.Agent.supports?(spec, :resume))
      _ -> false
    end
  end
  defp compatible_agent?(_, _), do: false

  def run_title(prompt) when is_binary(prompt) do
    prompt
    |> String.trim()
    |> String.split("\n", parts: 2)
    |> List.first()
    |> String.slice(0, 120)
  end
  def run_title(_), do: nil

  def notify({:ok, %DevboxInstanceSession{} = thread}, :update),
    do: Console.Devboxes.Live.notify(PubSub.DevboxThreadUpdated, thread)
  def notify({:ok, %DevboxInstanceInteraction{} = interaction}, :update) do
    Console.Devboxes.Ingest.publish_index(interaction.instance_id, %{interactions: [interaction]})
    {:ok, interaction}
  end
  def notify(pass, _), do: pass
end
