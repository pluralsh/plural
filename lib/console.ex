defmodule Console do
  require Logger

  @ttl :timer.minutes(30)

  @type error :: {:error, term}
  @cache Application.compile_env(:console, :cache_adapter)
  @local_cache Application.compile_env(:console, :local_cache)

  def version(), do: conf(:version)

  def clamp(val, min \\ 5, max \\ 50) do
    max(val, min)
    |> min(max)
  end

  def coalesce(nil, val), do: val
  def coalesce(val, _), do: val

  def debounce(scope, fun, opts \\ []) do
    opts = opts ++ [ttl: @ttl]
    key = {:plrl_debounce, scope}
    with {:local, nil} <- {:local, @local_cache.get(key)},
         {:remote, nil} <- {:remote, @cache.get(key)} do
      @cache.put(key, opts[:placeholder] || :ok, opts)
      @local_cache.put(key, opts[:placeholder] || :ok, opts)
      fun.()
    else
      {:local, res} -> res
      {:remote, res} ->
        @local_cache.put(key, res, opts)
        res
    end
  end

  @doc """
  Executes a function only once, even if the function is called multiple times, within a given time frame.

  If ignored, just returns ok
  """
  @spec nonce(term, term, (() -> term), keyword()) :: term | :ok
  def nonce(scope, input, fun, opts \\ []) when is_function(fun, 0) do
    sha = :erlang.phash2(input)
    case @cache.get({:plrl_nonce, scope}) do
      ^sha -> :ok
      _ ->
        @cache.put({:plrl_nonce, scope}, sha, opts ++ [ttl: @ttl])
        fun.()
    end
  end

  def rate_limit(), do: {"global", :timer.seconds(1), Console.conf(:qps)}
  def tarball_rate_limit(), do: {"tarball", :timer.seconds(1), Console.conf(:tarball_qps, 100)}
  def tarball_rate_limit_key(_conn), do: "global"
  # the federation endpoints are open to the internet and authenticate themselves, so they're limited per caller
  def federation_rate_limit(), do: {"federation", :timer.seconds(1), Console.conf(:federation_qps, 20)}
  def federation_rate_limit_key(%Plug.Conn{remote_ip: ip}), do: "federation:#{:inet.ntoa(ip)}"

  def provider(), do: Console.conf(:provider)

  def plrl_assets_url(url), do: "#{Console.conf(:plrl_assets_url)}#{url}"

  def github_raw_url(url), do: "#{Console.conf(:github_raw_url)}#{url}"

  def cloud?(), do: !!Console.conf(:cloud)

  def cloud_instance(), do: Console.conf(:cloud_instance)

  def es_creds() do
    case {Console.conf(:es_url), Console.conf(:es_password)} do
      {url, pass} when is_binary(url) and is_binary(pass) -> {:ok, url, pass}
      _ -> :error
    end
  end

  def vmetrics_creds() do
    case {Console.conf(:vmetrics_url), Console.conf(:vmetrics_tenant)} do
      {url, tenant} when is_binary(url) and is_binary(tenant) -> {:ok, url, tenant}
      _ -> :error
    end
  end

  def plural_o11y?(), do: !!Console.conf(:plural_o11y)

  def telemetry_user(), do: "plrl"

  @doc """
  Namespace-scoped url for a plural telemetry product api, eg `telemetry_url(:logs, :read)`
  resolves to `{telemetry_url}/logs/read/ns/{cloud_instance}`.
  """
  @spec telemetry_url(:metrics | :logs | :traces, :read | :write) :: {:ok, binary} | :error
  def telemetry_url(product, mode) when product in ~w(metrics logs traces)a and mode in ~w(read write)a do
    with true <- plural_o11y?(),
         url when is_binary(url) <- Console.conf(:telemetry_url),
         ns when is_binary(ns) <- cloud_instance() do
      {:ok, Path.join(url, "#{product}/#{mode}/ns/#{ns}")}
    else
      _ -> :error
    end
  end

  @doc """
  Base url of the plural telemetry vector api, `{telemetry_url}/vector`.  The vector api takes its
  namespace in each request's path, so unlike `telemetry_url/2` it isn't namespace-scoped.
  """
  @spec telemetry_vector_url() :: {:ok, binary} | :error
  def telemetry_vector_url() do
    with true <- plural_o11y?(),
         url when is_binary(url) <- Console.conf(:telemetry_url) do
      {:ok, Path.join(url, "vector")}
    else
      _ -> :error
    end
  end

  def truncate(str, len, suffix \\ "...")
  def truncate(str, len, suffix) when byte_size(str) > len,
    do: "#{String.slice(str, 0, len - byte_size(suffix))}#{suffix}"
  def truncate(str, _, _), do: str

  def byok?() do
    case {provider(), Console.conf(:byok)} do
      {_, true} -> true
      {prov, _} when prov in ~w(aws gcp azure generic)a -> false
      _ -> true
    end
  end

  def keypair(email) do
    with private <- :public_key.generate_key({:rsa, 2048, 65537}),
         %ExPublicKey.RSAPrivateKey{} = pk <- ExPublicKey.RSAPrivateKey.from_sequence(private),
         pub <- ExPublicKey.RSAPrivateKey.get_public(pk),
         entry <- :public_key.pem_entry_encode(:RSAPrivateKey, private),
         pem_private <- :public_key.pem_encode([entry]),
         {:ok, public} <- ExPublicKey.RSAPublicKey.as_sequence(pub),
         ssh_public <- :ssh_file.encode([{public, [{:comment, email}]}], :openssh_key),
      do: {:ok, pem_private, ssh_public}
  end

  @chars String.codepoints("abcdefghijklmnopqrstuvwxyz0123456789")

  def authed_user("deploy-" <> _ = deploy) do
    with %Console.Schema.Cluster{} = cluster <- Console.Deployments.Clusters.get_by_deploy_token(deploy),
      do: Console.Federation.narrow(cluster)
  end
  def authed_user("console-" <> _ = access), do: Console.Services.Users.get_by_token(access)
  def authed_user("plrl-edge" <> _ = bootstrap), do: Console.Services.Users.get_by_bootstrap_token(bootstrap)
  def authed_user(jwt) do
    case Console.Federation.Workload.workload_token?(jwt) do
      true -> workload_cluster(jwt)
      false ->
        case Console.Guardian.resource_from_token(jwt) do
          {:ok, user, _} -> user
          _ -> :error
        end
    end
  end

  defp workload_cluster(jwt) do
    case Console.Federation.Workload.principal(jwt) do
      {:ok, cluster} -> cluster
      _ -> :error
    end
  end

  @allowed_structs [DateTime, Time, Date, NaiveDateTime]

  def mapify(l) when is_list(l), do: Enum.map(l, &mapify/1)
  def mapify(%type{} = struct) when type in @allowed_structs, do: struct
  def mapify(%{__schema__: _} = schema) do
    Piazza.Ecto.Schema.mapify(schema)
    |> mapify()
  end
  def mapify(%{__struct__: _} = struct) do
    Map.from_struct(struct)
    |> mapify()
  end
  def mapify(%{} = map) do
    Enum.map(map, fn {k, v} -> {k, mapify(v)} end)
    |> Map.new()
  end
  def mapify(v), do: v

  def remove_ids(%{id: _} = map) do
    Map.delete(map, :id)
    |> remove_ids()
  end
  def remove_ids(%type{} = struct) when type in @allowed_structs, do: struct
  def remove_ids(%{} = map), do: Map.new(map, fn {k, v} -> {k, remove_ids(v)} end)
  def remove_ids(l) when is_list(l), do: Enum.map(l, &remove_ids/1)
  def remove_ids(v), do: v

  def move(map, from, to) do
    {val, map} = pop_in(map, from)
    put_in(map, to, val)
  end

  def drop_nils(%{} = map) do
    Enum.filter(map, fn {_, v} -> not is_nil(v) end)
    |> Map.new()
  end

  def clean(val) do
    mapify(val)
    |> remove_ids()
  end

  def string_map(value) when is_list(value) or is_map(value) do
    Poison.encode!(value)
    |> Poison.decode!()
  end

  def url(path), do: Path.join(Console.conf(:url), path)

  def graphql_endpoint(), do: url("/gql")

  def socket_endpoint(), do: "wss://#{conf(:hostname)}/socket"

  def is_set(var) do
    case System.get_env(var) do
      "" -> false
      nil -> false
      _ -> true
    end
  end

  @doc """
  The endpoint's secret_key_base, which signs Phoenix tokens (eg file download links) and session cookies.
  Uses SECRET_KEY_BASE if given, otherwise derives one from the install's JWT secret so it's never a public default.
  """
  @spec secret_key_base(binary | nil, binary | nil) :: binary
  def secret_key_base(base, _) when is_binary(base) and byte_size(base) >= 64, do: base
  def secret_key_base(base, _) when is_binary(base) and byte_size(base) > 0,
    do: raise(ArgumentError, "SECRET_KEY_BASE must be at least 64 bytes")
  def secret_key_base(_, jwt) when is_binary(jwt) and byte_size(jwt) > 0,
    do: :crypto.mac(:hmac, :sha512, jwt, "console-secret-key-base") |> Base.encode64()
  def secret_key_base(_, _), do: raise(ArgumentError, "one of SECRET_KEY_BASE or JWT_SECRET must be set")

  def identity(v), do: v

  def dedupe(attrs, key, val) do
    as_string = Atom.to_string(key)
    case attrs do
      %{^key => orig} -> Map.put(attrs, key, maybe_merge(orig, val))
      %{^as_string => orig} -> Map.put(attrs, key, maybe_merge(orig, val))
      _ -> put_new(attrs, key, val)
    end
  end

  defp maybe_merge(%{} = orig, %{} = val), do: Map.merge(val, orig)
  defp maybe_merge(orig, _), do: orig

  @doc """
  Recursively lists the files under a path.  `follow?` decides whether a symlinked directory found in it is entered, it
  isn't called for real ones since they can't lead out of the path.
  """
  def ls_r(path \\ ".", follow? \\ fn _ -> true end), do: ls_r(file_type(path), path, follow?)

  defp ls_r(:regular, path, _), do: [path]
  defp ls_r(:directory, path, follow?) do
    File.ls!(path)
    |> Enum.flat_map(fn name ->
      child = Path.join(path, name)
      ls_r(link_type(child), child, follow?)
    end)
  end
  defp ls_r(:symlink, path, follow?) do
    case file_type(path) do
      :directory -> if follow?.(path), do: ls_r(:directory, path, follow?), else: []
      type -> ls_r(type, path, follow?)
    end
  end
  defp ls_r(_, _, _), do: []

  # raw calls skip the file server, and posix times skip converting every timestamp to local time
  @stat_opts [:raw, time: :posix]

  defp file_type(path), do: :file.read_file_info(path, @stat_opts) |> stat_type()
  defp link_type(path), do: :file.read_link_info(path, @stat_opts) |> stat_type()

  defp stat_type({:ok, info}), do: File.Stat.from_record(info).type
  defp stat_type(_), do: :other

  def df(path \\ ".", acc \\ {0, 0})
  def df(path, {count, size}) do
    cond do
      File.regular?(path) ->
        stat = File.stat!(path)
        {count + 1, size + stat.size}
      File.dir?(path) ->
        File.ls!(path)
        |> Enum.map(&Path.join(path, &1))
        |> Enum.reduce({count, size}, fn p, {c, s} ->
          {c2, s2} = df(p)
          {c + c2, s + s2}
        end)
      true -> {count, size}
    end
  end

  def dump_folder(path, contents) do
    Enum.reduce_while(contents, :ok, fn {p, data}, _ ->
      fullpath = Path.join(path, p)
      with :ok <- File.mkdir_p(Path.dirname(fullpath)),
           :ok <- File.write(fullpath, data) do
        {:cont, :ok}
      else
        err -> {:halt, err}
      end
    end)
  end

  def put_new(attrs, key, val) when is_function(val), do: Map.put_new_lazy(attrs, key, val)
  def put_new(attrs, key, val), do: Map.put_new(attrs, key, val)

  def merge(list) when is_list(list) do
    Enum.reduce(list, %{}, &Map.merge(&2, &1))
  end

  def conf(key, default \\ nil), do: Application.get_env(:console, key, default)

  def sandbox?(), do: conf(:is_sandbox, false)

  def demo_project?(), do: conf(:is_demo_project, false)

  def conditional_merge(%{} = base, overlay) do
    Enum.reduce(overlay, base, fn {k, v}, acc ->
      case Map.get(acc, k) do
        nil -> Map.put(acc, k, v)
        _ -> acc
      end
    end)
  end

  def deep_get(map, keys, def \\ nil)
  def deep_get(map, [key], def), do: Map.get(map, key, def)
  def deep_get(map, [key | keys], def) do
    case Map.fetch(map, key) do
      {:ok, %{} = val} -> deep_get(val, keys, def)
      _ -> def
    end
  end

  def rand_str(size \\ 32) do
    :crypto.strong_rand_bytes(size)
    |> Base.url_encode64()
    |> String.replace("/", "")
  end

  def rand_alphanum(len) do
    Enum.map((1..len), fn _ -> Enum.random(@chars) end)
    |> Enum.join("")
  end

  def stream_result(enum) do
    Enum.reduce_while(enum, [], fn
      {:ok, val}, acc -> {:cont, [val | acc]}
      {:error, } = err, _ -> {:halt, {:error, err}}
    end)
    |> case do
      {:error, _} = err -> err
      result -> {:ok, result}
    end
  end

  def namespaces(), do: Console.Cached.Namespace.fetch()

  def namespace(namespace) do
    case Console.Plural.Config.fetch_file() do
      %{"namespacePrefix" => pref} when is_binary(pref) -> "#{pref}#{namespace}"
      _ -> namespace
    end
  end

  def from_namespace(namespace) do
    case Console.Plural.Config.fetch_file() do
      %{"namespacePrefix" => pref} when byte_size(pref) > 0 -> String.trim_leading(namespace, pref)
      _ -> namespace
    end
  end

  def await(pid, timeout \\ :timer.seconds(60)) when is_pid(pid) do
    ref = Process.monitor(pid)
    receive do
      {:DOWN, ^ref, :process, ^pid, :normal} -> :ok
    after
      timeout -> :timeout
    end
  end

  def workspace(), do: Path.join(conf(:workspace_root), conf(:repo_root))

  def sha_file(f) do
    File.stream!(f, [], 2048)
    |> Enum.reduce(:crypto.hash_init(:sha256), &:crypto.hash_update(&2, &1))
    |> :crypto.hash_final()
    |> Base.encode16(case: :lower)
  end

  def safely(fun, fallback) when is_function(fun, 0) and is_function(fallback, 1) do
    try do
      fun.()
    catch
      _, err ->
        Logger.error(Exception.format(:error, err, __STACKTRACE__))
        fallback.(err)
    end
  end

  def async_retry(fun, tries \\ 0, res \\ :error)
  def async_retry(_, 3, res), do: res
  def async_retry(fun, tries, _) do
    try do
      Task.async(fun)
      |> Task.await(65_000)
      |> case do
        {:error, _} = err -> async_retry(fun, tries + 1, err)
        :error -> async_retry(fun, tries + 1, :error)
        res -> res
      end
    rescue
      err ->
        Logger.error(Exception.format(:error, err, __STACKTRACE__))
        async_retry(fun, tries + 1, {:error, :exception})
    end
  end

  def hmac(secret, payload) do
    :crypto.mac(:hmac, :sha1, secret, payload)
    |> Base.encode16(case: :lower)
  end

  def sha(body) do
    :crypto.hash(:sha, body)
    |> Base.url_encode64()
  end

  def shab16(body) do
    :crypto.hash(:sha, body)
    |> Base.encode16(case: :lower)
  end

  def all(items, res \\ [])
  def all([{:error, _} = err | _], _), do: err
  def all([{:ok, next} | rest], res), do: all(rest, [next | res])
  def all([v | rest], res), do: all(rest, [v | res])
  def all([], res), do: {:ok, res}

  def probe(map, [k]), do: Map.get(map, k)
  def probe(map, [k | rest]) do
    case map do
      %{^k => next} when is_map(next) -> probe(next, rest)
      _ -> nil
    end
  end

  def put_path(map, [k], value), do: Map.put(map, k, value)
  def put_path(map, [k | rest], value) do
    case map do
      %{^k => next} -> Map.put(map, k, put_path(next, rest, value))
      _ -> Map.put(map, k, put_path(%{}, rest, value))
    end
  end

  def lines(str), do: String.split(str, ~r/\R/)

  def throttle(enum, opts \\ %{count: 30, pause: 1})
  def throttle(enum, opts) when is_list(opts), do: throttle(enum, Map.new(opts))
  def throttle(enum, %{count: count, pause: pause}) do
    Stream.with_index(enum)
    |> Stream.map(fn {r, ind} ->
      if rem(ind, count) == 0 && ind != 0 do
        :timer.sleep(pause)
      end

      r
    end)
  end

  def project(%{} = resource, schema) do
    Enum.map(schema, fn
      field when is_atom(field) -> {field, Map.get(resource, field)}
      {field, subtype} -> {field, project(Map.get(resource, field), subtype)}
    end)
    |> Map.new()
  end
  def project(l, schema) when is_list(l), do: Enum.map(l, &project(&1, schema))
  def project(v, _), do: v

  @duration_regex ~r/^(?<d>([0-9]+)d)?(?<h>([0-9]+)h)?(?<ms>([0-9]+)ms)?(?<m>([0-9]+)m)?(?<s>([0-9]+)s)?$/i

  def convert_duration!(str) do
    case convert_duration(str) do
      {:ok, val} -> val
      {:error, err} -> raise err
    end
  end

  def convert_duration(str) do
    case Regex.run(@duration_regex, str, capture: :all_names) do
      [d, h, m, ms, s] ->
        Timex.Duration.from_days(parse_dur_str(d))
        |> Timex.Duration.add(Timex.Duration.from_hours(parse_dur_str(h)))
        |> Timex.Duration.add(Timex.Duration.from_minutes(parse_dur_str(m)))
        |> Timex.Duration.add(Timex.Duration.from_seconds(parse_dur_str(s)))
        |> Timex.Duration.add(Timex.Duration.from_milliseconds(parse_dur_str(ms)))
        |> then(& {:ok, &1})
      _ -> {:error, "invalid duration: #{str}"}
    end
  end

  @duration_parts [{86_400, "d"}, {3_600, "h"}, {60, "m"}, {1, "s"}]


  def format_duration(seconds) when is_float(seconds) and seconds >= 0,
    do: format_duration(round(seconds))
  def format_duration(0), do: "0s"
  def format_duration(seconds) when is_integer(seconds) and seconds > 0 do
    Enum.reduce(@duration_parts, {seconds, []}, fn {unit, suffix}, {remaining, parts} ->
      case {div(remaining, unit), rem(remaining, unit)} do
        {0, remaining} -> {remaining, parts}
        {count, rem} -> {rem, ["#{count}#{suffix}" | parts]}
      end
    end)
    |> elem(1)
    |> Enum.reverse()
    |> Enum.join()
  end

  defp parse_dur_str(""), do: 0
  defp parse_dur_str(str) do
    case Integer.parse(str) do
      {val, _} when is_integer(val) -> val
      _ -> 0
    end
  end

  def handle_rpc(reason) do
    if recovering_rpc?(reason),
      do: {:error, :agent_bootstrapping},
      else: wrap_rpc(reason)
  end

  def rpc_error_message(:agent_bootstrapping), do: "Git or Helm agent is not ready"
  def rpc_error_message(:rate_limited), do: "Rate limited"
  def rpc_error_message(reason) do
    case handle_rpc(reason) do
      {:error, :agent_bootstrapping} -> "Git or Helm agent is not ready"
      {:error, :rate_limited} -> "Rate limited"
      {:error, {:rpc, _}} -> "Git or Helm agent request failed"
      _ -> nil
    end
  end

  # Timeouts and missing processes during git/helm agent RPC are symptoms of a
  # node or genserver recovering from restart. Keep them distinct from actual
  # rate limits so callers can retry them without exposing a 429 externally.
  defp recovering_rpc?(reason) when reason in ~w(timeout noproc norproc)a, do: true
  defp recovering_rpc?({:timeout, _}), do: true
  defp recovering_rpc?({:noproc, _}), do: true
  defp recovering_rpc?({:norproc, _}), do: true
  defp recovering_rpc?({:shutdown, _}), do: true
  defp recovering_rpc?({:exception, reason}), do: recovering_rpc?(reason)
  defp recovering_rpc?({:exception, reason, _}), do: recovering_rpc?(reason)
  defp recovering_rpc?({:erpc, reason}), do: recovering_rpc?(reason)
  defp recovering_rpc?({:rpc, reason}), do: recovering_rpc?(reason)
  defp recovering_rpc?({:error, reason}), do: recovering_rpc?(reason)
  defp recovering_rpc?(_), do: false

  defp wrap_rpc(r) when r in ~w(exception badarg noconnection timeout system_limit notsup)a,
    do: {:error, {:rpc, r}}
  defp wrap_rpc({:exception, reason, _}), do: {:error, {:rpc, reason}}
  defp wrap_rpc({:erpc, reason}), do: {:error, {:rpc, reason}}
  defp wrap_rpc({:rpc, reason}), do: {:error, {:rpc, reason}}
  defp wrap_rpc(res), do: res

  @doc """
  `GenServer`/`GenStage` start options for long-lived processes that sit idle between bursts of work: after 15s
  without a message they hibernate, a full GC that shrinks the heap to what's live. An idle process otherwise never
  collects, so the garbage of its last burst (a parsed index, a fetched file) stays on its heap until its next one.
  """
  def idle_opts(opts \\ []), do: Keyword.put_new(opts, :hibernate_after, :timer.seconds(15))

  def jitter(seconds), do: :rand.uniform(seconds * 2) - seconds

  def priv_file!(name), do: Path.join([:code.priv_dir(:console), name]) |> File.read!()

  def priv_filename(name) when is_binary(name), do: Path.join([:code.priv_dir(:console), name])
  def priv_filename(path) when is_list(path), do: Path.join([:code.priv_dir(:console) | path])

  def storage, do: Console.Storage.Git
end
