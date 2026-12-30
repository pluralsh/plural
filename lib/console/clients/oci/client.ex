defmodule Console.OCI.Client do
  alias Console.OCI.{Tags, Manifest, Repositories}
  alias Console.Utils.{HTTP, RegistryGuard}
  require Logger

  @manifest_types Enum.join(
    ~w(
      application/vnd.oci.image.manifest.v1+json
      application/vnd.docker.container.image.v1+json
      application/vnd.oci.image.index.v1+json
      application/vnd.docker.distribution.manifest.list.v2+json
    ),
    ", "
  )

  defstruct [:client, :auth_client, :url, :proxy]

  def new(url, proxy \\ nil) do
    {h, repo} = parse_uri(url)
    repo = String.trim_leading(repo, "/")
    %__MODULE__{
      url: url,
      client: dkr_client(h, repo, proxy),
      auth_client: :empty,
      proxy: proxy
    }
  end

  def with_proxy(%__MODULE__{} = client, nil), do: client

  def with_proxy(%__MODULE__{client: req} = client, proxy) do
    %{client | client: put_proxy(req, proxy, to_string(req.options[:base_url])), proxy: proxy}
  end

  def with_token(%{client: req} = client, token) do
    %{client | client: Req.Request.merge_options(req, auth: {:bearer, token})}
  end

  def with_credentials(client, username, password) do
    %{client | auth_client: {username, password}}
  end

  def append_repo(%{client: %Req.Request{options: %{dkr_repo: repo}}} = client, suffix) do
    put_in(client.client.options.dkr_repo, "#{repo}/#{suffix}")
  end

  def tags(client, filter \\ fn _ -> true end, query \\ "", acc \\ %Tags{}, limit \\ nil) do
    case authed_get_client(client, "/v2/:repo/tags/list?n=1000#{query}") do
      {{:ok, %Req.Response{status: status, headers: %{"link" => link}} = resp}, client} when status in 200..299 ->
        body = json_body(resp)
        new = Tags.new(body, filter)
        merged = merge_tags(acc, new)
        cond do
          limit_reached?(merged.tags, limit) -> {:ok, trim_tags(merged, limit)}
          is_nil(last(body["tags"])) -> {:ok, merged}
          true -> tags(client, filter, next_query(link, last(body["tags"])), merged, limit)
        end
      {{:ok, %Req.Response{status: status} = resp}, _} when status in 200..299 ->
        {:ok, merge_tags(acc, Tags.new(json_body(resp), filter)) |> trim_tags(limit)}
      {err, _} -> handle_error(err)
    end
  end

  @doc """
  Fetches a single page of tags.  `next_cursor` is an opaque registry cursor to pass back
  as `:cursor` to fetch the following page, and is nil once the listing is exhausted.
  """
  @spec tags_page(%__MODULE__{}, keyword) :: {:ok, %{name: binary | nil, tags: [binary], next_cursor: binary | nil}} | {:error, term}
  def tags_page(client, opts \\ []) do
    page_size = Keyword.get(opts, :page_size, 100)
    filter = Keyword.get(opts, :filter, fn _ -> true end)
    query = cursor_query(Keyword.get(opts, :cursor))

    case authed_get(client, "/v2/:repo/tags/list?n=#{page_size}#{query}") do
      {:ok, %Req.Response{status: status} = resp} when status in 200..299 ->
        body = json_body(resp)
        %Tags{name: name, tags: tags} = Tags.new(body, filter)
        {:ok, %{name: name, tags: tags, next_cursor: page_cursor(resp, body["tags"])}}
      err -> handle_error(err)
    end
  end

  defp page_cursor(%Req.Response{headers: %{"link" => link}}, [_ | _] = tags),
    do: next_cursor(link, last(tags))
  defp page_cursor(_, _), do: nil

  defp merge_tags(old, new), do: put_in(new.tags, Enum.concat(new.tags, old.tags))
  defp trim_tags(tags, nil), do: tags
  defp trim_tags(%Tags{} = tags, limit) when is_integer(limit),
    do: put_in(tags.tags, Enum.take(tags.tags, limit))

  defp trim_tags(tags, _), do: tags

  def repositories(client, filter \\ fn _ -> true end, query \\ "", acc \\ %Repositories{}, limit \\ nil) do
    case authed_get_client(client, "/v2/_catalog?n=1000#{query}") do
      {{:ok, %Req.Response{status: status, headers: %{"link" => link}} = resp}, client} when status in 200..299 ->
        body = json_body(resp)
        new = Repositories.new(body, filter)
        merged = merge_repositories(acc, new)
        cond do
          limit_reached?(merged.repositories, limit) -> {:ok, trim_repositories(merged, limit)}
          is_nil(last(body["repositories"])) -> {:ok, merged}
          true -> repositories(client, filter, next_query(link, last(body["repositories"])), merged, limit)
        end
      {{:ok, %Req.Response{status: status} = resp}, _} when status in 200..299 ->
        {:ok, merge_repositories(acc, Repositories.new(json_body(resp), filter)) |> trim_repositories(limit)}
      {err, _} -> handle_error(err)
    end
  end

  defp merge_repositories(old, new), do: put_in(new.repositories, Enum.concat(new.repositories, old.repositories))

  defp limit_reached?(_, nil), do: false
  defp limit_reached?(items, limit) when is_integer(limit), do: length(items) >= limit
  defp limit_reached?(_, _), do: false

  defp trim_repositories(repositories, nil), do: repositories
  defp trim_repositories(%Repositories{} = repositories, limit) when is_integer(limit),
    do: put_in(repositories.repositories, Enum.take(repositories.repositories, limit))
  defp trim_repositories(repositories, _), do: repositories

  defp last([_ | _] = items), do: List.last(items)
  defp last(_), do: nil

  # some registries (eg public.ecr.aws) serve json with a text/plain content type, so req won't decode it
  defp json_body(%Req.Response{body: body}) when is_binary(body) do
    case Console.JSON.decode(body) do
      {:ok, %{} = decoded} -> decoded
      _ -> %{}
    end
  end
  defp json_body(%Req.Response{body: %{} = body}), do: body
  defp json_body(_), do: %{}

  defp next_query(link, fallback), do: cursor_query(next_cursor(link, fallback))

  defp cursor_query(nil), do: ""
  defp cursor_query(cursor), do: "&" <> URI.encode_query(%{"last" => cursor})

  # the `last` pagination cursor is opaque for some registries (eg public.ecr.aws), so prefer the one in the link header
  defp next_cursor(link, fallback) do
    with [value | _] <- List.wrap(link),
         [_, path] <- Regex.run(~r/<([^>]+)>/, value),
         %URI{query: q} when is_binary(q) <- URI.parse(path),
         %{"last" => last} <- URI.decode_query(q) do
      last
    else
      _ -> fallback
    end
  end

  def manifest(%{client: req} = client, tag) do
    req = Req.Request.put_header(req, "accept", @manifest_types)

    %{client | client: req}
    |> authed_get("/v2/:repo/manifests/#{tag}")
    |> case do
      {:ok, %Req.Response{status: status, body: body}} when status in 200..299 ->
        Manifest.build(body)
      err -> handle_error(err)
    end
  end

  def blob(client, digest), do: authed_get(client, "/v2/:repo/blobs/#{digest}")

  def download_blob(client, digest, to) do
    url = "/v2/:repo/blobs/#{digest}"
    with {:ok, %{client: req}} <- prepare_blob_download(client, url),
      do: stream_blob(req, url, to)
  end

  defp dkr_client(h, repo, proxy) do
    base_url = "https://#{h}"
    Req.new(
      base_url: base_url,
      retry: &retry_rate_limited/2,
      max_retries: 3,
      redirect: true,
      decoders: [json: Console.JSON, json_api: Console.JSON]
    )
    |> put_proxy(proxy, base_url)
    |> Req.Request.register_options([:dkr_repo])
    |> Req.Request.merge_options(dkr_repo: repo)
    |> Req.Request.append_request_steps(dkr_repo: fn %{options: %{dkr_repo: repo}} = req ->
      update_in(req.url.path, fn
        nil -> nil
        p -> String.replace(p, ":repo", repo) # docker doesn't expect these to be url encoded which is weird
      end)
    end)
    |> Req.Request.prepend_response_steps(dkr_repo: & &1)
    |> RegistryGuard.attach(URI.parse(base_url).host)
  end

  # public.ecr.aws aggressively rate limits anonymous pulls
  defp retry_rate_limited(_, %Req.Response{status: 429}), do: true
  defp retry_rate_limited(_, _), do: false

  defp authed_get(client, url, opts \\ []) do
    {resp, _} = authed_get_client(client, url, opts)
    resp
  end

  # returns the (possibly re-authenticated) client alongside the response so paginated calls can reuse the token
  defp authed_get_client(%__MODULE__{client: req, auth_client: auth} = client, url, opts \\ []) do
    {no_recurse, opts} = Keyword.pop(opts, :no_recurse, false)
    case {Req.get(req, add_opts(req, [url: url], opts)), no_recurse} do
      {{:ok, %Req.Response{status: status}} = resp, true} when status in 200..299 -> {resp, client}
      {{:ok, %Req.Response{status: 401, headers: %{"www-authenticate" => [www_auth | _]}}}, false} ->
        case authenticate_challenge(client, url, www_auth, auth) do
          {:ok, client} -> authed_get_client(client, url, Keyword.put(opts, :no_recurse, true))
          err -> {err, client}
        end
      {{:ok, %Req.Response{status: 401}}, true} -> {{:error, "could not resolve authentication for #{url}"}, client}
      {res, _} -> {res, client}
    end
  end

  # don't attempt to stream unless we're authenticated
  defp add_opts(%{options: %{auth: {:bearer, _}}}, base, opts), do: base ++ opts
  defp add_opts(_, base, _), do: base

  defp prepare_blob_download(%__MODULE__{client: req, auth_client: auth} = client, url) do
    case Req.head(req, url: url, redirect: true) do
      {:ok, %Req.Response{status: status}} when status in 200..299 -> {:ok, client}
      {:ok, %Req.Response{status: 401, headers: %{"www-authenticate" => [www_auth | _]}}} ->
        authenticate_challenge(client, url, www_auth, auth)
      err -> handle_error(err)
    end
  end

  defp stream_blob(req, url, to) do
    case Req.get(req, url: url, into: to, redirect: true) do
      {:ok, %Req.Response{status: status}} = resp when status in 200..299 -> resp
      err -> handle_error(err)
    end
  end

  defp authenticate_challenge(client, url, www_auth, auth) do
    with [bearer: auth_params] <- :cow_http_hd.parse_www_authenticate(www_auth),
         %{"realm" => auth_url, "service" => svc} = params <- Map.new(auth_params),
         scope = params["scope"],
         {:ok, token} <- authenticate(auth_url, svc, scope, auth, client.proxy, URI.parse(client.client.options.base_url).host) do
      {:ok, with_token(client, token)}
    else
      {:error, _} = err -> err
      _ -> {:error, "could not resolve authentication for #{url}"}
    end
  end

  defp authenticate(url, svc, scope, auth, proxy, origin) do
    auth_client(auth, proxy, url, origin)
    |> Req.get(url: "#{url}?#{URI.encode_query(Console.drop_nils(%{service: svc, scope: scope}))}")
    |> case do
      {:ok, %Req.Response{status: 200, body: %{"token" => token}}} -> {:ok, token}
      {:ok, %Req.Response{status: 200, body: %{"access_token" => token}}} -> {:ok, token}
      {:ok, %Req.Response{status: status, body: body}} -> {:error, "authentication failure status=#{status}#{error_codes(body)}"}
      err -> err
    end
  end

  defp auth_client(:empty, proxy, url, origin), do: Req.new(retry: false) |> RegistryGuard.attach(origin) |> put_proxy(proxy, url)
  defp auth_client({u, p}, proxy, url, origin), do: Req.new(auth: {:basic, "#{u}:#{p}"}, retry: false) |> RegistryGuard.attach(origin) |> put_proxy(proxy, url)

  defp put_proxy(%Req.Request{options: options} = req, proxy, url) do
    case HTTP.proxy_options(proxy, url) do
      [] -> req
      [connect_options: connect] ->
        existing = Map.get(options, :connect_options, [])
        Req.Request.merge_options(req, connect_options: Keyword.merge(existing, connect))
    end
  end

  defp parse_uri(uri) do
    case URI.parse(uri) do
      %URI{scheme: "oci", host: h, path: p} when is_binary(h) and byte_size(p) > 1 ->
        {h, p}
      %URI{scheme: nil, host: nil, path: p} -> parse_dkr_url(p)
    end
  end

  defp parse_dkr_url(url) do
    [h | _ ] = split = String.split(url, "/")
    case {String.contains?(h, "."), split} do
      {_, [_]} -> {"registry-1.docker.io", url}
      {true, [host | rest]} -> {host, Enum.join(rest, "/")}
      {_, path} -> {"registry-1.docker.io", Enum.join(path, "/1")}
    end
  end

  defp handle_error({:ok, %Req.Response{status: status, body: body}}),
    do: {:error, "OCI error status=#{status}#{error_codes(body)}"}
  defp handle_error(err) do
    Logger.warning "oci client error: #{inspect(err)}"
    {:error, "oci client error #{format(err)}"}
  end

  # users see these errors and name the host themselves, so of a response only the codes the oci spec defines are repeated
  @codes ~w(
    BLOB_UNKNOWN BLOB_UPLOAD_INVALID BLOB_UPLOAD_UNKNOWN DIGEST_INVALID MANIFEST_BLOB_UNKNOWN MANIFEST_INVALID
    MANIFEST_UNKNOWN NAME_INVALID NAME_UNKNOWN SIZE_INVALID TAG_INVALID UNAUTHORIZED DENIED UNSUPPORTED TOOMANYREQUESTS
  )

  defp error_codes(%{"errors" => [_ | _] = errors}) do
    case for(%{"code" => code} when code in @codes <- errors, do: code) do
      [_ | _] = codes -> ": #{Enum.join(codes, ", ")}"
      _ -> ""
    end
  end
  defp error_codes(_), do: ""

  defp format({:error, err}) when is_binary(err), do: err
  defp format({:error, %ArgumentError{message: err}}), do: err
  defp format({:error, err}), do: "unknown error: #{inspect(err)}"
  defp format(_), do: "unknown error"
end
