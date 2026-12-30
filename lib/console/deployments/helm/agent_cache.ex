defmodule Console.Deployments.Helm.AgentCache do
  alias Console.Helm.{Client, Index}
  alias Console.Deployments.Helm.Utils
  alias Console.Otel.Tracing
  require Logger

  @type t :: %__MODULE__{
    repo: Console.Helm.Repository.t(),
    client: Client.t(),
    index: Client.Index.t(),
    dir: binary,
    table: :ets.tid()
  }

  defstruct [:repo, :client, :index, :dir, :table]

  defmodule Line do
    @expiry -30
    defstruct [:file, :chart, :vsn, :digest, :internal_digest, :touched, :jitter]

    def new(file, chart, vsn, digest) do
      %__MODULE__{
        file: file,
        chart: chart,
        internal_digest: Console.sha_file(file),
        vsn: vsn,
        digest: digest,
        jitter: Console.jitter(10),
        touched: Timex.now()
      }
    end

    def touch(%__MODULE__{} = mod), do: %{mod | touched: Timex.now()}

    def expire(%__MODULE__{file: f}), do: File.rm(f)

    def expired?(%__MODULE__{touched: touched, jitter: jitter}) do
      Timex.now()
      |> Timex.shift(minutes: @expiry - jitter)
      |> Timex.after?(touched)
    end
  end

  def new(repo, table) do
    {:ok, dir} = Briefly.create(directory: true)
    %__MODULE__{repo: repo, client: Client.client(repo), dir: dir, table: table}
  end

  def new_client(cache, repo) do
    %{cache | client: Client.client(repo)}
  end

  def refresh(%__MODULE__{client: client, repo: repo, index: prev} = cache) do
    Tracing.span("helm.index", %{"helm.repository.url" => Tracing.sanitize_url(repo.url)}, fn ->
      case Client.index(client, prev) do
        {:ok, idx} -> {:ok, sweep(%{cache | index: idx}, changed?(prev, idx))}
        {:error, {:invalid_url, err}} -> {:error, err}
        _ -> {:error, "could not fetch index"}
      end
    end)
  end

  # oci repos have no index, so their tags have to be rechecked every time
  defp changed?(%Index{sha: sha}, %Index{sha: sha}) when is_binary(sha), do: false
  defp changed?(_, _), do: true

  def get(%__MODULE__{table: t}, chart, vsn),  do: get(t, chart, vsn)

  def get(tid, chart, vsn) do
    case :ets.lookup(tid, {:chart, chart, vsn}) do
      [{{:chart, ^chart, ^vsn}, line}] -> {:ok, line}
      _ -> {:error, :not_found}
    end
  end

  def fetch(%__MODULE__{index: nil} = cache, chart, vsn) do
    with {:ok, cache} <- refresh(cache),
      do: fetch(cache, chart, vsn)
  end

  def fetch(%__MODULE__{} = cache, chart, vsn) do
    case get(cache, chart, vsn) do
      {:ok, %Line{} = l} -> {:ok, l, put(cache, Line.touch(l))}
      _ -> write(cache, chart, vsn)
    end
  end

  def touch?(%{touched: t}) when not is_nil(t) do
    Timex.now()
    |> Timex.shift(seconds: -1)
    |> Timex.after?(t)
  end
  def touch?(_), do: true

  def touch(%__MODULE__{} = cache, %Line{} = line),
    do: put(cache, Line.touch(line))

  def write(%__MODULE__{client: client, repo: repo} = cache, chart, vsn) do
    Tracing.span("helm.chart.download", %{
      "helm.repository.url" => Tracing.sanitize_url(repo.url),
      "helm.chart" => chart,
      "helm.version" => vsn
    }, fn ->
      # charts and versions are user input, so files are named by their hash to always stay within the dir
      name = Console.sha("#{chart}:#{vsn}")
      path = Path.join(cache.dir, "#{name}.tgz")
      # scratch files go in the cache's own dir, not Briefly.create!(): Briefly tracks each file until its creating
      # process exits, and this runs in the long-lived agent, so every download would leave an entry (and, when the
      # chart was already cached, the file) behind for the agent's lifetime
      scratch = Path.join(cache.dir, "#{name}.#{System.unique_integer([:positive])}")
      tmp = scratch <> ".download"
      cleaned = scratch <> ".cleaned"
      try do
        with {:ok, client, url, digest} <- Client.chart(client, cache.index, chart, vsn),
            {:cache, {_, false}} <- {:cache, check_digest(cache, chart, vsn, digest)},
            {:ok, _} <- Client.download(client, url, File.stream!(tmp)),
            :ok <- validate_download(tmp),
            :ok <- Utils.clean_chart(tmp, cleaned, chart),
            :ok <- File.rename(cleaned, path),
            line <- Line.new(path, chart, vsn, digest) do
          cache = %{cache | client: client}
          {:ok, line, put(cache, line)}
        else
          {:cache, {line, true}} ->
            {:ok, line, cache}
          err ->
            Logger.warning "failed to write helm chart to cache: #{inspect(err)}"
            err
        end
      after
        File.rm(tmp)
        File.rm(cleaned)
      end
    end)
  end

  def put(%__MODULE__{table: t} = cache,  %Line{chart: c, vsn: vsn} = line) do
    :ets.insert(t, {{:chart, c, vsn}, line})
    cache
  end

  defp check_digest(%__MODULE__{table: t}, chart, vsn, digest) do
    case get(t, chart, vsn) do
      {:ok, %Line{digest: ^digest} = line} -> {line, true}
      {:ok, l} -> {l, false}
      _ -> {nil, false}
    end
  end

  defp validate_download(path) do
    case File.stat(path) do
      {:ok, %{size: size}} when size > 0 -> :ok
      {:ok, %{size: 0}} -> {:error, "downloaded helm chart was empty"}
      err -> err
    end
  end

  # cached charts are only rechecked against a changed index, an unchanged one can't have moved a version
  defp sweep(%__MODULE__{table: t, repo: repo} = cache, changed?) do
    {kept, expired} = :ets.foldl(fn {_, l}, {keep, expired} ->
      case Line.expired?(l) do
        true ->
          Line.expire(l)
          :ets.delete(t, {:chart, l.chart, l.vsn})
          {keep, expired + 1}
        false ->
          if changed?, do: send(self(), {:refresh, l.chart, l.vsn})
          {keep + 1, expired}
      end
    end, {0, 0}, t)

    Logger.info "expired #{expired} stale helm cache entries for #{repo.url}, kept #{kept}, index changed: #{changed?}"
    cache
  end
end
