defmodule ConsoleWeb.GitController do
  use ConsoleWeb, :controller
  use Nebulex.Caching
  alias Console.SmartFile
  alias Console.Deployments.{Services, Settings, Stacks, Sentinels}
  alias Console.Schema.{Cluster, Service}
  alias Console.Deployments.Local.Server, as: FileServer
  require Logger

  @local_cache Console.conf(:local_cache)

  plug ConsoleWeb.Plugs.Scope, [resource: :stack_run, action: :read] when action in [:stack_tarball]
  plug ConsoleWeb.Plugs.Scope, [resource: :sentinel_run_job, action: :read] when action in [:sentinel_tarball]

  @agent_ref Settings.agent_ref()
  @agent_vsn Settings.agent_vsn()

  def proceed(conn, params) do
    with %Service{} = svc <- get_service(params),
         true <- Services.proceed?(svc) do
      json(conn, %{open: true})
    else
      _ -> send_resp(conn, 402, "closed")
    end
  end

  def rollback(conn, params) do
    with %Service{} = svc <- get_service(params),
         true <- Services.rollback?(svc) do
      json(conn, %{open: true})
    else
      _ -> send_resp(conn, 402, "closed")
    end
  end

  def agent_chart(conn, _) do
    path = Console.Deployments.Settings.agent_chart()
    chunk_send_tar(conn, File.open!(path, [:raw]))
  end

  def stack_tarball(conn, %{"id" => run_id}) do
    with %Cluster{} = cluster <- ConsoleWeb.Plugs.Token.get_cluster(conn),
         {:ok, run} <- Stacks.authorized(run_id, cluster),
         run <- Console.Repo.preload(run, [:repository]),
         {{:ok, f}, _} <- {Stacks.tarstream(run), run} do
      chunk_send_tar(conn, f)
    else
      {{:error, :agent_bootstrapping}, run} ->
        Stacks.add_errors(run, [%{source: "git", message: "Git or Helm agent is bootstrapping"}])
        agent_bootstrapping(conn)
      {{:error, :rate_limited}, run} ->
        Stacks.add_errors(run, [%{source: "git", message: "Rate limited"}])
        rate_limited(conn)
      {{:error, err}, run} ->
        Stacks.add_errors(run, [%{source: "git", message: stringify(err)}])
        send_resp(conn, 402, stringify(err))
      _err -> send_resp(conn, 403, "Forbidden")
    end
  end

  def sentinel_tarball(conn, %{"id" => job_id}) do
    with %Cluster{} = cluster <- ConsoleWeb.Plugs.Token.get_cluster(conn),
         {:ok, job} <- Sentinels.authorized_job(job_id, cluster),
         {:ok, f} <- Sentinels.tarstream(job) do
      chunk_send_tar(conn, f)
    else
      {:error, :agent_bootstrapping} -> agent_bootstrapping(conn)
      {:error, :rate_limited} -> rate_limited(conn)
      _ -> send_resp(conn, 403, "Forbidden")
    end
  end

  def digest(conn, %{"id" => service_id}) do
    with %Cluster{} = cluster <- ConsoleWeb.Plugs.Token.get_cluster(conn),
         {:ok, svc} <- Services.authorized(service_id, cluster),
         {{:ok, sha}, _} <- {fetch_digest(svc), svc} do
      send_resp(conn, 200, sha)
    else
      {{:error, :agent_bootstrapping}, svc} ->
        Services.add_errors(svc, [
          %{source: "git", message: "Git or Helm agent is bootstrapping", warning: true}
        ])
        agent_bootstrapping(conn)
      {{:error, :rate_limited}, svc} ->
        Services.add_errors(svc, [%{source: "git", message: "Rate limited", warning: true}])
        rate_limited(conn)
      {{:error, err}, svc} ->
        Services.add_errors(svc, [%{source: "git", message: stringify(err)}])
        send_resp(conn, 402, stringify(err))
      _err -> send_resp(conn, 403, "Forbidden")
    end
  end

  def tarball(conn, %{"id" => service_id} = params) do
    with %Cluster{} = cluster <- ConsoleWeb.Plugs.Token.get_cluster(conn),
         {:ok, svc} <- Services.authorized(service_id, cluster),
         svc <- Console.Repo.preload(svc, [:revision, :dependencies]),
         {{:ok, svc}, _} <- {Services.dependencies_ready(svc), svc},
         {{:ok, path, sha}, _} <- {fetch_tarball(params, svc), svc} do
      put_resp_header(conn, "x-plrl-digest", sha)
      |> chunk_send_tar(path)
    else
      {{:error, :agent_bootstrapping}, svc} ->
        Services.add_errors(svc, [
          %{source: "git", message: "Git or Helm agent is bootstrapping", warning: true}
        ])
        agent_bootstrapping(conn)
      {{:error, :rate_limited}, svc} ->
        Services.add_errors(svc, [%{source: "git", message: "Rate limited", warning: true}])
        rate_limited(conn)
      {{:error, {:dependencies, err}}, svc} ->
        Services.add_errors(svc, [%{source: "git", message: stringify(err), warning: true}])
        send_resp(conn, 402, stringify(err))
      {{:error, err}, svc} ->
        Services.add_errors(svc, [%{source: "git", message: stringify(err)}])
        send_resp(conn, 402, stringify(err))
      _ -> send_resp(conn, 403, "Forbidden")
    end
  end

  defp fetch_digest(%Service{name: "deploy-operator", git: %Service.Git{ref: @agent_ref}}),
    do: {:ok, agent_chart_digest()}
  defp fetch_digest(%Service{} = svc), do: Services.digest(svc)

  defp stringify(err) when is_binary(err), do: err
  defp stringify(err), do: Console.rpc_error_message(err) || inspect(err)

  defp get_digest(%{"digest" => digest}, _), do: {:ok, digest}
  defp get_digest(_, %Service{} = svc), do: fetch_digest(svc)

  defp fetch_tarball(_, %Service{name: "deploy-operator", git: %Service.Git{ref: @agent_ref}}),
    do: {:ok, Settings.agent_service_chart(), agent_chart_digest()}
  defp fetch_tarball(params, svc) do
    with {:ok, sha} <- get_digest(params, svc),
      do: FileServer.fetch_with_sha(sha, fn -> Services.digest(svc) end, fn -> Services.tarstream(svc) end)
  end

  @decorate cacheable(
              cache: @local_cache,
              key: {:agent_chart_digest, @agent_vsn},
              opts: [ttl: :timer.hours(24)]
            )
  defp agent_chart_digest(), do: Console.sha_file(Settings.agent_service_chart())

  defp agent_bootstrapping(conn),
    do: send_resp(conn, 425, Console.rpc_error_message(:agent_bootstrapping))

  defp rate_limited(conn), do: send_resp(conn, 429, Console.rpc_error_message(:rate_limited))

  defp chunk_send_tar(conn, f) do
    smart = SmartFile.new(f)
    with {:ok, f} <- SmartFile.convert(smart) do
      try do
        conn =
          conn
          |> put_resp_content_type("application/gzip")
          |> send_chunked(200)

        IO.binstream(f, Console.conf(:chunk_size))
        |> Enum.reduce_while(conn, fn line, conn ->
          case chunk(conn, line) do
            {:ok, conn} -> {:cont, conn}
            {:error, :closed} -> {:halt, conn}
          end
        end)
      after
        File.close(f)
      end
    end
  end

  defp get_service(%{"id" => id}), do: Services.get_service(id)
  defp get_service(%{"cluster" => cluster, "name" => name}), do: Services.get_service_by_handle(cluster, name)
  defp get_service(_), do: nil
end
