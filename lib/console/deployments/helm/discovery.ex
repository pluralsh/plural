defmodule Console.Deployments.Helm.Discovery do
  alias Console.SmartFile
  alias Console.Deployments.Helm.{Supervisor, Agent}
  alias Console.Deployments.Local.Server
  alias Console.Otel.Tracing

  @type error :: Console.error

  @spec fetch(binary, binary, binary) :: {:ok, SmartFile.t, binary} | error
  def fetch(url, chart, vsn) do
    Tracing.span("helm.fetch", helm_attrs(url, chart, vsn), fn ->
      with {:ok, opener, sha, digest} <- maybe_rpc(url, &Agent.fetch(&1, chart, vsn)),
           {:ok, f} <- Server.fetch(digest, opener),
        do: {:ok, f, sha}
    end)
  end

  @spec digest(binary, binary, binary) :: {:ok, binary} | error
  def digest(url, chart, vsn) do
    Tracing.span("helm.digest", helm_attrs(url, chart, vsn), fn ->
      maybe_rpc(url, &Agent.digest(&1, chart, vsn))
    end)
  end

  defp maybe_rpc(url, fun) when is_function(fun, 1) do
    me = node()
    try do
      case worker_node(url) do
        ^me -> start_and_run(url, fun)
        node ->
          :erpc.call(node, __MODULE__, :start_and_run, [url, fun], :timer.seconds(30))
          |> Console.handle_rpc()
      end
    catch
      :exit, reason -> Console.handle_rpc({:rpc, reason})
      :error, reason -> Console.handle_rpc(reason)
    end
  end

  def start_and_run(url, fun) when is_function(fun, 1) do
    case Supervisor.ensure_child(url) do
      {:ok, pid} -> fun.(pid)
      {:error, {:already_started, pid}} -> fun.(pid)
      err -> err
    end
  end
  def start_and_run(_, _), do: {:error, "no helm repository located"}

  def worker_node(url), do: Console.ClusterRing.node(url)
  def local?(url), do: worker_node(url) == node()

  defp helm_attrs(url, chart, vsn) do
    %{
      "helm.repository.url" => Tracing.sanitize_url(url),
      "helm.chart" => chart,
      "helm.version" => vsn
    }
  end
end
