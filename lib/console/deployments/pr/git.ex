defmodule Console.Deployments.Pr.Git do
  alias Console.Jwt.Github
  alias Console.Schema.{ScmConnection, User, PrAutomation}

  @type git_resp :: {:ok, binary} | Console.error

  @spec setup(ScmConnection.t, binary, binary) :: {:ok, ScmConnection.t} | Console.error
  def setup(%ScmConnection{} = conn, identifier, branch) do
    with {:ok, dir} <- Briefly.create(directory: true),
         conn = %{conn | dir: dir},
         :ok <- trusted_repo(conn, identifier),
         {:ok, conn} <- backfill_token(conn),
         {:ok, _} <- git(conn, "clone", branch_args(conn) ++ [url(conn, identifier), dir]),
         {:ok, b} <- branch(conn),
         {:ok, _} <- git(conn, "config", ["user.email", conn.author.email]),
         {:ok, _} <- git(conn, "config", ["user.name", conn.author.name]),
         :ok <- configure_signing(conn),
         {:ok, _} <- git(conn, "checkout", ["-b", branch]),
      do: {:ok, %{conn | branch: b}}
  end

  # git answers whichever server it clones from with the connection's credentials, so a full url has to be on the
  # connection's own scm.  Anything else is a slug, which url/2 puts under the connection's base url.
  defp trusted_repo(%ScmConnection{} = conn, "https://" <> _ = url) do
    case same_authority?(conn, url) or serves?(conn, url) do
      true -> :ok
      false -> {:error, "repository #{url} is not hosted by the scm connection #{conn.name}"}
    end
  end
  defp trusted_repo(_, _), do: :ok

  # the api url is sent the same credentials, and can be all that names a self hosted scm
  defp same_authority?(%ScmConnection{api_url: api_url} = conn, url) do
    authority = https_authority(URI.parse(url))
    is_binary(authority) and authority in [scm_authority(conn), scm_authority(%{conn | base_url: api_url || conn.base_url})]
  end

  def clone_branch(%ScmConnection{} = conn, identifier, branch) do
    with {:ok, dir} <- Briefly.create(directory: true),
         conn = %{conn | dir: dir, branch: branch},
         :ok <- trusted_repo(conn, identifier),
         {:ok, conn} <- backfill_token(conn),
         {:ok, _} <- git(conn, "clone", branch_args(conn) ++ [url(conn, identifier), dir]),
         {:ok, _} <- git(conn, "config", ["user.email", conn.author.email]),
         {:ok, _} <- git(conn, "config", ["user.name", conn.author.name]),
         :ok <- configure_signing(conn),
      do: {:ok, conn}
  end

  @spec commit(ScmConnection.t, binary) :: git_resp
  def commit(%ScmConnection{} = conn, msg) do
    with {:ok, _} <- git(conn, "add", ["."]),
      do: git(conn, "commit", ["-m", msg])
  end

  @spec patch(ScmConnection.t, binary) :: git_resp
  def patch(%ScmConnection{} = conn, f), do: git(conn, "apply", [f])

  @spec branch(ScmConnection.t) :: {:ok, binary} | Console.error
  def branch(conn), do: git(conn, "rev-parse", ["--abbrev-ref", "HEAD"])

  @spec push(ScmConnection.t, binary) :: git_resp
  def push(%ScmConnection{} = conn, branch),
    do: git(conn, "push", ["--set-upstream", "origin", branch])

  @spec push(ScmConnection.t) :: git_resp
  def push(%ScmConnection{} = conn),
    do: git(conn, "push", [])

  @spec sha(ScmConnection.t | PrAutomation.t, binary) :: git_resp
  def sha(%PrAutomation{connection: %ScmConnection{} = conn}, branch), do: sha(conn, branch)
  def sha(%ScmConnection{commit_shas: %{} = shas}, branch) when map_size(shas) > 0,
    do: {:ok, Map.get(shas, branch)}
  def sha(%ScmConnection{} = conn, branch), do: git(conn, "rev-parse", ["#{branch}"])
  def sha(_, _), do: {:error, "no connection or pr automation provided"}

  def git(%ScmConnection{} = conn, cmd, args) when is_list(args) do
    case System.cmd("git", [cmd | args], opts(conn)) do
      {out, 0} -> {:ok, String.trim(out)}
      {out, _} -> {:error, out}
    end
  end

  def commit_patch(%ScmConnection{} = conn), do: git(conn, "--no-pager", ["format-patch", "-1", "HEAD", "--stdout"])

  def slug(%ScmConnection{} = conn, url) do
    case Regex.scan(~r[^#{url(conn)}/(.*)\.git$], url) do
      [[_, slug] | _] -> {:ok, slug}
      _ -> {:error, "could not determine repo slug from #{url}"}
    end
  end

  def normalize_url(url) do
    url
    |> String.trim_trailing(".git")
    |> do_normalize()
  end

  defp do_normalize("git@" <> rest) do
    case String.split(rest, ":", parts: 2) do
      [host, path] -> "#{host}/#{path}"
      _ -> rest
    end
  end
  defp do_normalize(url) do
    case URI.parse(url) do
      %URI{host: host, path: path} when is_binary(host) -> "#{host}#{path}"
      _ -> url
    end
  end

  # Devbox repository allowlists compare the git path and the effective HTTPS authority.
  # An SSH port selects an SSH transport and does not change the HTTPS origin.
  def repository_key(url) do
    case repository_uri(url) do
      %URI{path: path} = uri ->
        path = path |> String.trim_trailing("/") |> String.replace_suffix(".git", "")
        https_authority(uri) <> path
      _ -> String.replace_suffix(url, ".git", "")
    end
  end

  def repository_uri("git@" <> rest) do
    case String.split(rest, ":", parts: 2) do
      [host, path] -> repository_uri("https://#{host}/#{path}")
      _ -> nil
    end
  end
  def repository_uri(url) when is_binary(url) do
    raw = if String.contains?(url, "://"), do: url, else: "https://#{url}"
    case URI.new(raw) do
      {:ok, %URI{scheme: "ssh", userinfo: user, path: "/" <> path, query: nil, fragment: nil} = uri}
          when path != "" and user in [nil, "git"] and is_binary(uri.host) and byte_size(uri.host) > 0 ->
        %{uri | scheme: "https", userinfo: nil, port: 443}
      {:ok, %URI{scheme: "https", userinfo: nil, path: "/" <> path, query: nil, fragment: nil} = uri}
          when path != "" and is_binary(uri.host) and byte_size(uri.host) > 0 and uri.port in 1..65535 -> uri
      _ -> nil
    end
  end
  def repository_uri(_), do: nil

  def https_authority(%URI{scheme: "https", host: host, port: port})
      when is_binary(host) and byte_size(host) > 0 and port in 1..65535 do
    %URI{scheme: "https", host: String.downcase(host), port: port}
    |> URI.to_string()
    |> String.trim_leading("https://")
  end
  def https_authority(_), do: nil

  # Only the registered connection determines the HTTPS authority of its SCM credential.
  def scm_authority(%ScmConnection{base_url: url}) when is_binary(url) and byte_size(url) > 0 do
    case URI.new(url) do
      {:ok, %URI{userinfo: nil, query: nil, fragment: nil} = uri} -> https_authority(uri)
      _ -> nil
    end
  end
  def scm_authority(%ScmConnection{type: :bitbucket_datacenter, api_url: url} = conn) when is_binary(url) and byte_size(url) > 0,
    do: scm_authority(%{conn | base_url: url})
  def scm_authority(%ScmConnection{type: :github}), do: "github.com"
  def scm_authority(%ScmConnection{type: :gitlab}), do: "gitlab.com"
  def scm_authority(%ScmConnection{type: :bitbucket}), do: "bitbucket.org"
  def scm_authority(%ScmConnection{type: :azure_devops}), do: "dev.azure.com"
  def scm_authority(_), do: nil

  @doc """
  Whether a repository url belongs to the scm this connection talks to: it sits under the connection's base url
  (github.com, gitlab.com etc. for the hosted ones), in any of http, ssh or scp form.
  """
  @spec serves?(ScmConnection.t, binary) :: boolean
  def serves?(%ScmConnection{} = conn, repo) when is_binary(repo) do
    case served_url(conn) do
      base when is_binary(base) and base != "" ->
        base = comparable(base)
        target = comparable(repo)
        base != "" and (target == base or String.starts_with?(target, base <> "/"))
      _ -> false
    end
  end
  def serves?(_, _), do: false

  # bitbucket datacenter clones over https under /scm, but over ssh from the root
  defp served_url(%ScmConnection{type: :bitbucket_datacenter, base_url: base}) when is_binary(base),
    do: base |> String.trim_trailing("/") |> String.trim_trailing("/scm")
  defp served_url(%ScmConnection{type: :azure_devops, azure: nil}), do: nil
  defp served_url(%ScmConnection{} = conn), do: url(conn)

  defp comparable(url) do
    url
    |> String.trim()
    |> String.trim_trailing("/")
    |> normalize_url()
    |> String.trim_trailing("/")
    |> drop_port()
    |> String.downcase()
  end

  # ssh and https urls for the same server differ by port (7999 vs 443 for bitbucket datacenter, say)
  defp drop_port(url) do
    case String.split(url, "/", parts: 2) do
      [host, path] -> "#{String.replace(host, ~r/:\d+$/, "")}/#{path}"
      [host] -> String.replace(host, ~r/:\d+$/, "")
    end
  end

  def to_http(%ScmConnection{type: :azure_devops} = conn, url), do: String.trim_trailing(_to_http(conn, url), ".git")
  def to_http(conn, url), do: "#{String.trim_trailing(_to_http(conn, url), ".git")}.git"

  def backfill_token(%ScmConnection{} = conn) do
    with {:ok, conn, _} <- backfill_token_with_expiry(conn),
      do: {:ok, conn}
  end

  @doc """
  `backfill_token/1`, also answering when the token expires: github's expiry for app installation tokens, nil for
  static tokens.
  """
  @spec backfill_token_with_expiry(ScmConnection.t) :: {:ok, ScmConnection.t, DateTime.t | nil} | Console.error
  def backfill_token_with_expiry(%ScmConnection{api_url: api_url, base_url: url, github: %{app_id: app_id, installation_id: inst_id, private_key: pk}} = conn) when is_binary(pk) do
    with {:ok, token, exp} <- Github.app_token_with_expiry(api_url || url, app_id, inst_id, pk, request_options(conn)),
      do: {:ok, %{conn | token: token}, exp}
  end
  def backfill_token_with_expiry(%ScmConnection{} = conn), do: {:ok, conn, nil}

  def request_options(%ScmConnection{proxy: %ScmConnection.Proxy{enabled: enabled, url: url}})
    when enabled != false and is_binary(url),
    do: [proxy: url]
  def request_options(_), do: []

  defp _to_http(conn, "ssh://" <> rest), do: _to_http(conn, rest)
  defp _to_http(_, "https://" <> _ = url), do: url
  defp _to_http(%ScmConnection{} = conn, url) do
    case String.split(url, "@") do
      [_ | rest] -> parse_ssh_url(conn, Enum.join(rest, "@"))
      _ -> url
    end
  end

  defp parse_ssh_url(conn, url) do
    case String.split(url, ":") do
      [_ | rest] -> Path.join(url(conn), Enum.join(rest, ""))
      _ -> url
    end
  end

  defp url(%ScmConnection{type: :bitbucket_datacenter, base_url: base_url} = conn, id)
    when is_binary(id) and is_binary(base_url) do
    url = String.trim_trailing(base_url, "/scm")
    url(%{conn | type: :bitbucket, base_url: Path.join([url, "scm"])}, id)
  end
  defp url(%ScmConnection{} = conn, id), do: userinfo_url(%{conn | username: git_username(conn)}, id)

  defp userinfo_url(%ScmConnection{username: username}, "https://" <> _ = url) do
    uri = URI.parse(url)
    URI.to_string(%{uri | userinfo: username})
  end
  defp userinfo_url(%ScmConnection{username: username} = conn, id) do
    URI.parse("#{url(conn)}/#{id}#{if conn.type == :azure_devops, do: "", else: ".git"}")
    |> Map.put(:userinfo, username)
    |> URI.to_string()
  end

  defp url(%ScmConnection{base_url: base}) when is_binary(base), do: base
  defp url(%ScmConnection{type: :github}), do: "https://github.com"
  defp url(%ScmConnection{type: :gitlab}), do: "https://gitlab.com"
  defp url(%ScmConnection{type: :bitbucket}), do: "https://bitbucket.org"
  defp url(%ScmConnection{type: :azure_devops, azure: %ScmConnection.Azure{organization: org, project: project}}),
    do: "https://dev.azure.com/#{org}/#{project}/_git"

  defp opts(%ScmConnection{dir: dir} = conn), do: [env: env(conn), cd: dir, stderr_to_stdout: true]

  defp env(%ScmConnection{proxy: %ScmConnection.Proxy{enabled: enabled, url: url}} = conn)
    when enabled != false and is_binary(url),
    do: [{"HTTP_PROXY", url}, {"HTTPS_PROXY", url} | env(%{conn | proxy: nil})]
  defp env(%ScmConnection{token: password} = conn) when is_binary(password),
    do: [{"GIT_ACCESS_TOKEN", password}, {"GIT_USERNAME", git_username(conn)}, {"GIT_ASKPASS", git_askpass()}]
  defp env(_), do: []

  defp branch_args(%ScmConnection{branch: b}) when is_binary(b), do: ["-b", b]
  defp branch_args(_), do: []

  defp configure_signing(%ScmConnection{author: %User{signing_private_key: pk}} = conn) when is_binary(pk),
    do: configure_signing(%{conn | signing_private_key: pk, author: nil})
  defp configure_signing(%ScmConnection{signing_private_key: pk} = conn) when is_binary(pk) do
    with {:ok, f} <- Briefly.create(),
         :ok <- File.write(f, pk),
         :ok <- File.chmod(f, 0o400),
         {:ok, _} <- git(conn, "config", ["user.signingKey", f]),
         {:ok, _} <- git(conn, "config", ["commit.gpgsign", "true"]),
         {:ok, _} <- git(conn, "config", ["gpg.format", "ssh"]),
      do: :ok
  end
  defp configure_signing(_), do: :ok

  # the username in the clone url, which askpass also has to answer with since newer git re-prompts for it after a 401
  defp git_username(%ScmConnection{azure: %ScmConnection.Azure{organization: org}}) when is_binary(org), do: org
  defp git_username(%ScmConnection{username: nil}), do: "apikey"
  defp git_username(%ScmConnection{username: username}), do: username

  defp git_askpass(), do: Console.conf(:git_askpass)
end
