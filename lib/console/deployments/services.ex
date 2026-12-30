defmodule Console.Deployments.Services do
  use Console.Services.Base
  use Nebulex.Caching
  import Console.Deployments.Policies
  import Console, only: [probe: 2]
  import Console.AI.Fixer.Base, only: [blacklist: 1]
  alias Console.PubSub
  alias Console.Services.Users
  alias Console.Deployments.{
    Secrets.Store,
    Settings,
    Git,
    Clusters,
    Deprecations.Checker,
    AddOns,
    Tar
  }
  alias Console.Schema.{
    Service,
    ServiceComponent,
    Revision,
    User,
    Cluster,
    ClusterProvider,
    ApiDeprecation,
    GitRepository,
    ServiceContext,
    ServiceDependency,
    ServiceComponent,
    ServiceComponentChild
  }
  alias Console.Deployments.Helm
  require Logger

  @local_adapter Console.conf(:local_cache)
  @secrets_ttl :timer.hours(24)

  @type service_resp :: {:ok, Service.t} | Console.error
  @type revision_resp :: {:ok, Revision.t} | Console.error
  @type context_resp :: {:ok, ServiceContext.t} | Console.error

  @spec count_all() :: integer
  def count_all(), do: Repo.aggregate(Service, :count)

  def get_service!(id), do: Console.Repo.get!(Service, id)

  def get_service(id), do: Console.Repo.get(Service, id)

  def get_service_by_name!(cid, name), do: Console.Repo.get_by!(Service, name: name, cluster_id: cid)
  def get_service_by_name(cid, name), do: Console.Repo.get_by(Service, name: name, cluster_id: cid)

  def get_service_by_handle!(handle, name) do
    Service.for_cluster_handle(handle)
    |> Repo.get_by!(name: name)
  end

  def get_service_by_handle(handle, name) do
    Service.for_cluster_handle(handle)
    |> Repo.get_by(name: name)
  end

  def get_revision!(id), do: Repo.get!(Revision, id)

  def get_service_component!(id), do: Repo.get!(ServiceComponent, id)

  def get_component_child!(id), do: Repo.get!(ServiceComponentChild, id)

  def get_context_by_name!(name), do: Console.Repo.get_by!(ServiceContext, name: name)
  def get_context_by_name(name), do: Console.Repo.get_by(ServiceContext, name: name)

  def tarball(%Service{id: id}), do: api_url("v1/git/tarballs?id=#{id}")

  @doc """
  Determines if a proposed update will result in a change to the given service
  """
  @spec changed?(Service.t, map) :: boolean
  def changed?(%Service{} = svc, updates) do
    Repo.preload(svc, [:context_bindings, :dependencies, :read_bindings, :write_bindings, :imports])
    |> Service.changeset(updates)
    |> case do
      %Ecto.Changeset{changes: %{} = changes} when map_size(changes) > 0 -> true
      _ -> false
    end
  end

  @doc """
  Pushes a request to the relevant agent to gather manifests for a service
  """
  @spec request_manifests(binary, User.t) :: service_resp
  def request_manifests(id, %User{} = user) do
    get_service!(id)
    |> allow(user, :write)
    |> notify(:manifests, user)
  end

  @doc """
  Saves the manifests in cache for 30 minutes to be queried by the ui
  """
  @spec save_manifests([binary], binary | Service.t, Cluster.t) :: :ok | Console.error
  def save_manifests(manifests, %Service{id: id, cluster_id: cid}, %Cluster{id: cid}),
    do: Console.Cache.put({:manifests, id}, manifests, ttl: :timer.minutes(30))
  def save_manifests(_, %Service{}, %Cluster{}),
    do: {:error, "service doesn't belong to this cluster"}
  def save_manifests(manifests, id, %Cluster{} = cluster) when is_binary(id),
    do: save_manifests(manifests, get_service!(id), cluster)

  @doc """
  Fetches the manifests from cache at query time
  """
  @spec fetch_manifests(binary, User.t) :: {:ok, [binary]} | Console.error
  def fetch_manifests(id, %User{} = user) do
    get_service!(id)
    |> allow(user, :write)
    |> when_ok(fn _ ->
      Console.Cache.get({:manifests, id})
      |> ok()
    end)
  end

  @doc """
  Coalesces a single sha to represent if the tarball for a service has changed or not.  Since manifests can be sourced from many
  locations, this can be relatively complex, and also must include details like manual helm values, values files,
  and the specific git subfolder you're fetching from.
  """
  @spec digest(Service.t) :: {:ok, binary} | Console.error
  def digest(%Service{} = svc) do
    Enum.map([
      {:repository, svc.repository_id, svc.git},
      {:git_helm, probe(svc, [:helm, :repository_id]), probe(svc, [:helm, :git])},
      {:flux, probe(svc, [:helm, :repository]), svc},
      {:helm, probe(svc, [:helm, :url]), svc.helm}
    ], &digest_filter(&1, svc))
    |> add_sources(svc)
    |> Enum.map(fn
      {_, id, %Service.Git{} = ref} when is_binary(id) ->
        Git.cached!(id) |> Git.Discovery.digest(ref)
      {:flux, _, svc} ->
        Helm.Charts.digest(svc)
      {:helm, _, %{chart: c, version: v, url: url}} when is_binary(c) and is_binary(v) and is_binary(url) ->
        Helm.Discovery.digest(url, c, v)
      _ -> nil
    end)
    |> Enum.filter(& &1)
    |> Console.all()
    |> case do
      {:ok, digests} -> {:ok, combined_sha([subdigests(svc) | digests])}
      err -> err
    end
  end

  defp add_sources(specs, %Service{sources: [_ | _] = sources}) do
    Enum.map(sources, fn %Service.Source{repository_id: id, git: ref} ->
      {:repository, id, ref}
    end)
    |> Enum.concat(specs)
  end
  defp add_sources(specs, _svc), do: specs

  defp digest_filter({_, nil, _}, _), do: false
  defp digest_filter({:repository, _, _} = res, %Service{helm: %Service.Helm{lua_file: path}})
       when is_binary(path) and path != "",
       do: res
  defp digest_filter({:repository, _, _} = res, %Service{helm: %Service.Helm{lua_folder: path}})
       when is_binary(path) and path != "",
       do: res
  defp digest_filter({:repository, _, _} = res, %Service{helm: %Service.Helm{values_files: [_ | _]}}), do: res
  defp digest_filter({:repository, _, _} = res, %Service{helm: %Service.Helm{kustomize_postrender: path}})
       when is_binary(path) and path != "",
       do: res
  defp digest_filter({:repository, _, _}, %Service{helm: %Service.Helm{url: u}}) when is_binary(u),
    do: false
  defp digest_filter({:repository, _, _}, %Service{helm: %Service.Helm{repository: %{namespace: ns, name: n}}})
    when is_binary(ns) and is_binary(n), do: false
  # a native helm url takes priority over a flux helm repository, matching `tarfile/1`
  defp digest_filter({:flux, _, _}, %Service{helm: %Service.Helm{url: u}}) when is_binary(u) and u != "", do: false
  defp digest_filter(ref, _), do: ref

  defp subdigests(%Service{helm: %Service.Helm{values_files: f, lua_script: s, lua_file: lf, lua_folder: lfo, kustomize_postrender: kp} = helm}) do
    combined_sha((f || []) ++ Enum.filter([Service.Helm.values(helm), s, lf, lfo, kp], & &1))
  end
  defp subdigests(_), do: ""

  defp combined_sha(shas) when is_list(shas) do
    Enum.join(shas, "::")
    |> Console.sha()
  end

  @doc """
  Fetches the files in the tarball for a service that will be delivered to the deployment operator

  Only allowed if the user has write access to the service
  """
  @spec service_files(binary, User.t) :: {:ok, [%{path: binary, content: binary}]} | Console.error
  def service_files(id, %User{} = user) do
    svc = get_service!(id)
    with {:ok, svc} <- allow(svc, user, :write),
         {:ok, f} <- tarstream(svc),
         {:ok, contents} <- Tar.tar_stream(f) do
      Enum.filter(contents, fn {k, _} -> !blacklist(k) end)
      |> Enum.map(fn {k, v} -> %{path: k, content: v} end)
      |> ok()
    end
  end

  @doc """
  Constructs a filestream for the tar artifact of a service, and perhaps performs some JIT modifications
  before sending it upstream to the given client.
  """
  @spec tarstream(Service.t) :: {:ok, SmartFile.t} | Console.error
  def tarstream(%Service{sources: [_ | _] = sources} = svc) do
    with {:ok, f} <- tarstream(%{svc | sources: []}) do
      repos = Enum.map(sources, & &1.repository_id)
              |> Git.get_repositories()

      Enum.reduce_while(sources, %{}, fn
        %Service.Source{path: p, repository_id: id, git: %Service.Git{} = ref}, acc ->
        with {:ok, f} <- Git.Discovery.fetch(repos[id], ref),
             {:ok, contents} <- Tar.tar_stream(f),
             contents <- Map.new(contents, fn {k, v} -> {concat_path(p, k), v} end) do
          {:cont, Map.merge(acc, contents)}
        else
          {:error, _} = err -> {:halt, err}
        end
      end)
      |> case do
        %{} = files -> Tar.splice(f, files)
        err -> err
      end
    end
  end

  def tarstream(%Service{repository_id: id, helm: %Service.Helm{repository_id: rid, chart: c, lua_script: s} = helm} = svc)
      when is_binary(id) and (is_binary(c) or is_binary(rid)) and is_binary(s) do
    with {:ok, f} <- Git.Discovery.fetch(svc),
         {:ok, contents} <- Tar.tar_stream(f),
         contents = Map.new(contents),
         {:ok, chart} <- tarfile(%{svc | norevise: true}),
         splice <- maybe_values(contents, helm),
      do: Tar.splice(chart, splice)
  end

  def tarstream(%Service{repository_id: id, helm: %Service.Helm{repository_id: rid, chart: c, values_files: [_ | _] = files} = helm} = svc)
      when is_binary(id) and (is_binary(c) or is_binary(rid)) do
    with {:ok, f} <- Git.Discovery.fetch(svc),
         {:ok, contents} <- Tar.tar_stream(f),
         contents = Map.new(contents),
         {:ok, chart} <- tarfile(%{svc | norevise: true}),
         splice <- Map.take(contents, files) |> Map.merge(git_paths(contents, helm)) |> maybe_values(helm),
      do: Tar.splice(chart, splice)
  end

  # a chart from a helm repository (or another git repository) whose post-render overlay or lua lives in the
  # service's own repository: the agent reads those paths from the tarball root, so they're spliced in with the chart
  def tarstream(%Service{repository_id: id, helm: %Service.Helm{repository_id: rid, chart: c} = helm} = svc)
      when is_binary(id) and (is_binary(c) or is_binary(rid)) and
             ((is_binary(helm.kustomize_postrender) and helm.kustomize_postrender != "") or
              (is_binary(helm.lua_folder) and helm.lua_folder != "") or
              (is_binary(helm.lua_file) and helm.lua_file != "")) do
    with {:ok, f} <- Git.Discovery.fetch(svc),
         {:ok, contents} <- Tar.tar_stream(f),
         contents = Map.new(contents),
         {:ok, chart} <- tarfile(%{svc | norevise: true}),
         splice <- git_paths(contents, helm) |> maybe_values(helm),
      do: Tar.splice(chart, splice)
  end

  def tarstream(%Service{helm: %Service.Helm{} = helm} = svc) do
    case Service.Helm.values(helm) do
      values when is_binary(values) ->
        with {:ok, tar} <- tarfile(svc),
          do: Tar.splice(tar, %{"values.yaml.static" => values})
      _ -> tarfile(svc)
    end
  end

  def tarstream(%Service{} = svc), do: tarfile(svc)

  def tarfile(%Service{helm: %Service.Helm{repository_id: id, git: %Service.Git{} = git}}) when is_binary(id) do
    Git.get_repository!(id)
    |> Git.Discovery.fetch(git)
  end

  def tarfile(%Service{helm: %Service.Helm{chart: c, version: v, url: url}} = svc)
    when is_binary(c) and is_binary(v) and is_binary(url) and url != "" do
    with {:ok, f, sha} <- Helm.Discovery.fetch(url, c, v),
         {:ok, _} <- update_sha_without_revision(svc, sha),
      do: {:ok, f}
  end

  # flux is only used when no native helm url is set, the two are mutually exclusive
  def tarfile(%Service{helm: %Service.Helm{chart: c, version: v, url: url}} = svc)
    when is_binary(c) and is_binary(v) and url in [nil, ""] do
    with {:ok, f, sha} <- Helm.Charts.artifact(svc),
         {:ok, _} <- update_sha_without_revision(svc, sha),
      do: {:ok, f}
  end
  def tarfile(%Service{} = svc), do: Git.Discovery.fetch(svc)

  # the files under the service repository's post-render overlay and lua folder, and its lua file: what the agent
  # reads from the tarball besides the chart and values files. Without them a chart from a helm repository failed
  # with e.g. "error preparing kustomize overlay: lstat .../kustomize-postrender: no such file or directory"
  @doc false
  def git_paths(contents, %Service.Helm{kustomize_postrender: kp, lua_folder: lfo, lua_file: lf}) do
    folders = Enum.map(present([kp, lfo]), &folder_prefix/1)
    files = Enum.map(present([lf]), &normalize_path/1)
    Map.filter(contents, fn {path, _} ->
      path in files or Enum.any?(folders, &(&1 == "" or String.starts_with?(path, &1)))
    end)
  end

  defp present(paths), do: Enum.filter(paths, &(is_binary(&1) and String.trim(&1) != ""))

  # "./overlay/", "overlay/" and "overlay" all name the folder "overlay/"; "." and "./" the repository root
  defp folder_prefix(path) do
    case normalize_path(path) do
      "" -> ""
      p -> p <> "/"
    end
  end

  defp normalize_path(path) do
    path
    |> String.trim()
    |> String.replace_prefix("./", "")
    |> String.trim_trailing("/")
    |> case do
      "." -> ""
      p -> p
    end
  end

  defp maybe_values(files, %Service.Helm{} = helm) do
    case Service.Helm.values(helm) do
      vals when is_binary(vals) -> Map.merge(files, %{"values.yaml.static" => vals})
      _ -> files
    end
  end
  defp maybe_values(files, _), do: files

  defp concat_path(nil, path), do: path
  defp concat_path(prefix, path), do: Path.join(prefix, path)

  def referenced?(id) do
    [Cluster.for_service(id), ClusterProvider.for_service(id)]
    |> Enum.map(&Console.Repo.exists?/1)
    |> Enum.any?(& &1)
  end

  def count() do
    Service.nonsystem()
    |> Repo.aggregate(:count, :id)
  end

  @doc """
  Creates a new service in a cluster, alongside an initial revision for the service
  """
  @spec create_service(map, binary, User.t) :: service_resp
  def create_service(attrs, cluster_id, %User{} = user) do
    start_transaction()
    |> add_operation(:check, fn _ ->
      Clusters.get_cluster(cluster_id)
      |> allow(user, :write)
      |> case do
        {:ok, %Cluster{deleted_at: nil} = cluster} -> {:ok, cluster}
        {:ok, _} -> {:error, "cannot create a service in a deleting cluster"}
        err -> err
      end
    end)
    |> add_operation(:base, fn _ ->
      svc = %Service{cluster_id: cluster_id}

      Service.changeset(svc,
        add_version(attrs, "0.0.1")
        |> backfill_dependencies(svc)
      )
      |> Console.Repo.insert()
    end)
    |> add_operation(:check_repo, fn
      %{base: %{helm: %{repository: %{namespace: ns, name: n}}}} ->
        Helm.Repository.get(ns, n)
      _ -> {:ok, true}
    end)
    |> add_operation(:revision, fn %{base: base} -> create_revision(add_version(attrs, "0.0.1"), base) end)
    |> add_revision()
    |> add_operation(:validate, fn %{base: base} -> post_validate(base, user) end)
    |> execute(extract: :service)
    |> notify(:create, user)
  end

  defp backfill_dependencies(%{dependencies: [_ | _] = deps} = attrs, %Service{cluster_id: cluster_id} = svc) do
    existing = deps(svc) |> Enum.map(& &1.name)

    Enum.filter(deps, & !Enum.member?(existing, &1[:name]))
    |> Enum.map(& &1[:name])
    |> Enum.filter(& &1)
    |> case do
      [_ | _] = names ->
        svcs  = Service.for_cluster(cluster_id)
                |> Service.for_names(names)
                |> Repo.all()
                |> Map.new(& {&1.name, &1})

        Map.put(attrs, :dependencies, Enum.map(deps, fn %{name: name} = dep ->
          case Map.get(svcs, name) do
            %Service{} = svc -> Map.merge(dep, %{status: svc.status})
            nil -> dep
          end
        end))
      _ -> attrs
    end
  end
  defp backfill_dependencies(attrs, _), do: attrs

  defp deps(%Service{dependencies: [_ | _] = deps}), do: deps
  defp deps(_), do: []

  @doc """
  modifies rbac settings for this service
  """
  @spec rbac(map, binary, User.t) :: service_resp
  def rbac(attrs, service_id, %User{} = user) do
    get_service!(service_id)
    |> Repo.preload([:write_bindings, :read_bindings])
    |> allow(user, :write)
    |> when_ok(&Service.rbac_changeset(&1, attrs))
    |> when_ok(:update)
    |> notify(:update, user)
  end

  def operator_service(%Cluster{id: cluster_id} = cluster, %User{} = user) do
    repo = Git.deploy_repo!()
    with {:ok, cluster} <- Clusters.ensure_deploy_token(cluster),
         {:ok, configuration} <- operator_configuration(cluster) do
      create_service(%{
        repository_id: repo.id,
        protect: true,
        name: "deploy-operator",
        namespace: "plrl-deploy-operator",
        git: %{ref: Settings.agent_ref(), folder: "charts/deployment-operator"},
        helm: (case Clusters.agent_helm_values(cluster) do
          nil -> nil
          vals when is_binary(vals) -> %{values: vals}
        end),
        configuration: configuration
      }, cluster_id, user)
    end
  end

  def update_operator_service(%Cluster{id: id} = cluster, %User{} = user) do
    with %Service{} = svc <- get_service_by_name(id, "deploy-operator"),
         {:ok, configuration} <- operator_configuration(cluster) do
      merge_service(configuration, svc.id, user)
    else
      nil -> {:ok, nil}
      err -> err
    end
  end

  # deploy tokens are hashed at rest, so only a cluster that just minted its token knows the plaintext.  Refuse to
  # write the operator's config without it, rather than leave the operator unable to authenticate.
  defp operator_configuration(%Cluster{id: cluster_id, plain_deploy_token: "deploy-" <> _ = token}) do
    {:ok, [
      %{name: "clusterId", value: cluster_id},
      %{name: "deployToken", value: token},
      %{name: "url", value: api_url("gql")},
      %{name: "kasAddress", value: Clusters.kas_url()}
    ]}
  end
  defp operator_configuration(_),
    do: {:error, "the cluster's deploy token isn't available in plaintext, it must be rotated to configure the deploy operator"}

  def write_authorized(%Service{} = svc, %User{} = user), do: allow(svc, user, :write)
  def write_authorized(service_id, actor) when is_binary(service_id) do
    get_service(service_id)
    |> write_authorized(actor)
  end
  def write_authorized(_, _), do: {:error, "could not find service in cluster"}

  @spec authorized(binary, Cluster.t | User.t) :: service_resp
  def authorized(%Service{} = svc, %User{} = user), do: allow(svc, user, :read)
  def authorized(%Service{cluster_id: id} = svc, %Cluster{id: id}), do: {:ok, svc}
  def authorized(service_id, actor) when is_binary(service_id) do
    get_service(service_id)
    |> authorized(actor)
  end
  def authorized(_, _), do: {:error, "could not find service in cluster"}

  @doc """
  Determines if a service component or child is parented by the given service, and if it's a Secret,
  ensure the user has write access to the service to view it.
  """
  @spec authorized(Service.t, ServiceComponent.t | ServiceComponentChild.t, User.t) :: service_resp
  def authorized(svc, %{kind: "Secret"} = component, user) do
    with {:ok, svc} <- allow(svc, user, :write),
      do: authorized(svc, %{component | kind: :ignore}, user)
  end
  def authorized(%Service{id: id} = svc, %ServiceComponent{service_id: id}, _), do: {:ok, Repo.preload(svc, [:cluster])}
  def authorized(%Service{id: id} = svc, %ServiceComponentChild{} = child, _) do
    case Repo.preload(child, [:component]) do
      %ServiceComponentChild{component: %ServiceComponent{service_id: ^id}} ->
        {:ok, Repo.preload(svc, [:cluster])}
      _ -> {:error, "could not find component for child"}
    end
  end
  def authorized(_, _, _), do: {:error, "you cannot access this resource"}

  @doc """
  Checks what a service binds that its write access doesn't cover: write on each stack it imports, and read on each
  context newly bound to it (contexts are project-owned and can hold secrets), skipping the context ids in `prev`, the
  ones it was already bound to
  """
  @spec post_validate(Service.t, User.t, [binary]) :: service_resp
  def post_validate(%Service{} = service, %User{} = user, prev \\ []) do
    with {:ok, service} <- validate_imports(service, user),
      do: validate_contexts(service, user, prev)
  end

  defp validate_contexts(%Service{} = service, %User{} = user, prev) do
    %{context_bindings: bindings} = Repo.preload(service, [context_bindings: :context])

    bindings
    |> Enum.reject(& &1.context_id in prev)
    |> Enum.reduce_while({:ok, service}, fn %{context: ctx}, acc ->
      case allow(ctx, scoped_to(user, "service.context", :read), :read) do
        {:ok, _} -> {:cont, acc}
        _ -> {:halt, {:error, "you cannot bind service context #{ctx.name} without access to it"}}
      end
    end)
  end

  defp validate_imports(%Service{} = service, %User{} = user) do
    case Repo.preload(service, [imports: [:service, :stack]]) do
      %Service{imports: [_ | _] = imports} ->
        Enum.reduce_while(imports, {:ok, service}, fn imp, acc ->
          case allow(imp, user, :write) do
            {:ok, _} -> {:cont, acc}
            _ -> {:halt, {:error, "you cannot edit this service without access to stack #{imp.stack.name}"}}
          end
        end)
      _ -> {:ok, service}
    end
  end

  @doc """
  Determines if all dependencies for a service have been satisfied
  """
  @spec dependencies_ready(Service.t) :: service_resp
  def dependencies_ready(%Service{} = svc) do
    with %{dependencies: [_ | _] = deps} <- Repo.preload(svc, [:dependencies]),
         %ServiceDependency{name: name} <- Enum.find(deps, & &1.status != :healthy) do
      {:error, {:dependencies, "dependency #{name} is not ready"}}
    else
      _ -> {:ok, svc}
    end
  end

  def add_errors(%Service{id: svc_id}, errors) do
    get_service(svc_id)
    |> Repo.preload([:errors])
    |> Service.changeset(mark_failed(%{errors: errors}))
    |> Repo.update()
  end

  defp mark_failed(%{errors: [_ | _] = errors} = attrs),
    do: Map.put(attrs, :status, status_from_errors(errors))
  defp mark_failed(attrs), do: attrs

  @doc """
  Updates a service and creates a new revision
  """
  @spec update_service(map, binary, User.t) :: service_resp
  def update_service(attrs, service_id, %User{} = user) do
    start_transaction()
    |> add_operation(:check, fn _ ->
      get_service!(service_id)
      |> Repo.preload([:context_bindings])
      |> allow(user, :write)
    end)
    |> add_operation(:update, fn %{check: svc} -> update_service(attrs, svc) end)
    |> add_operation(:validate, fn %{update: base, check: svc} ->
      post_validate(base, user, Enum.map(svc.context_bindings, & &1.context_id))
    end)
    |> execute(extract: :update)
    |> notify(:update, user)
  end

  @doc "Determine if a kubernetes resource matches a component w/in the given service"
  @spec accessible(Service.t, map) :: {:ok, map} | Console.error
  def accessible(%Service{} = svc, k8s_resource) when is_map(k8s_resource) do
    ServiceComponent.for_service(svc.id)
    |> ServiceComponent.for_identifier(Kube.Utils.identifier(k8s_resource))
    |> Repo.exists?()
    |> case do
      true -> {:ok, k8s_resource}
      false -> accessible(svc, Kube.Utils.parent(k8s_resource, Kube.Utils.ns(k8s_resource)))
    end
  end
  def accessible(_, _), do: {:error, "forbidden"}

  @doc """
  Whether a k8s resource can be reached through a service: it's in the service's namespace, or is (or descends from)
  one of its components
  """
  @spec scoped(Service.t, map) :: {:ok, map} | Console.error
  def scoped(%Service{namespace: ns}, %{metadata: %{namespace: ns}} = resource) when is_binary(ns), do: {:ok, resource}
  def scoped(%Service{} = svc, resource), do: accessible(svc, resource)

  @doc """
  It will merge in new configuration for a service (and nothing else)
  """
  @spec merge_service(list, binary, User.t) :: service_resp
  def merge_service(config, service_id, %User{} = user) do
    start_transaction()
    |> add_operation(:source, fn _ ->
      get_service!(service_id)
      |> allow(user, :write)
    end)
    |> add_operation(:config, fn %{source: source} ->
      with {:ok, secrets} <- configuration(source),
        do: {:ok, merge_configuration(secrets, config)}
    end)
    |> add_operation(:update, fn %{source: source, config: config} ->
      update_service(%{configuration: config}, source)
    end)
    |> execute(extract: :update)
    |> notify(:update, user)
  end

  @doc """
  Will copy a service, and apply any user specified attributes on top.

  This will also merge user specified configuration into the services base config (allowing you not to have to specify the full set)
  """
  @spec clone_service(map, binary, binary, User.t) :: service_resp
  def clone_service(attrs \\ %{}, service_id, cluster_id, %User{} = user) do
    start_transaction()
    |> add_operation(:source, fn _ ->
      get_service!(service_id)
      |> Repo.preload([:dependencies, :context_bindings, :imports])
      |> allow(user, :write)
    end)
    |> add_operation(:config, fn %{source: source} ->
      with {:ok, secrets} <- configuration(source),
        do: {:ok, merge_configuration(secrets, attrs[:configuration])}
    end)
    |> add_operation(:create, fn %{source: source, config: config} ->
      Map.take(source, [:repository_id, :sha, :name, :namespace, :templated])
      |> Console.dedupe(:git, Console.mapify(source.git))
      |> Console.dedupe(:helm, Console.mapify(source.helm))
      |> Console.dedupe(:kustomize, Console.mapify(source.kustomize))
      |> Console.dedupe(:imports, Enum.map(source.imports, & %{service_id: &1.service_id, stack_id: &1.stack_id}))
      |> Console.dedupe(:dependencies, Enum.map(source.dependencies, & %{name: &1.name}))
      |> Console.dedupe(:sync_config, Console.clean(source.sync_config))
      |> DeepMerge.deep_merge(attrs)
      |> Map.put(:configuration, config)
      |> create_service(cluster_id, user)
    end)
    |> execute(extract: :create)
    |> notify(:create, user)
  end

  @doc """
  Allows the console to manage its own upgrades, given the original installation values file
  """
  @spec self_manage(binary, User.t) :: service_resp
  def self_manage(values, %User{} = user) do
    start_transaction()
    |> add_operation(:values, fn _ -> Console.Utils.Yaml.decode(values) end)
    |> add_operation(:git, fn _ -> ensure_console_repo(user) end)
    |> add_operation(:settings, fn _ -> Settings.update(%{self_managed: true}, user) end)
    |> add_operation(:service, fn %{git: git} ->
      cluster = Clusters.local_cluster()
      create_service(%{
        name: "console",
        namespace: "plrl-console",
        repository_id: git.id,
        protect: true,
        git: %{ref: "master", folder: "charts/console"},
        helm: %{values: values},
      }, cluster.id, user)
    end)
    |> execute(extract: :service)
  end

  @spec kick(binary | Service.t, User.t) :: service_resp
  def kick(%Service{} = service, %User{} = user) do
    with {:ok, svc} <- allow(service, user, :write),
         svc <- Repo.preload(svc, [:repository]),
         _ <- Git.Discovery.kick(svc.repository),
      do: notify({:ok, %{svc | kick: true}}, :update, user)
  end

  def kick(service_id, user) when is_binary(service_id) do
    get_service!(service_id)
    |> kick(user)
  end

  def kick(id), do: kick(id, %{Users.get_bot!("console") | roles: %{admin: true}})

  @doc """
  Updates the sha of a service if relevant
  """
  @spec update_sha(Service.t, binary, binary) :: service_resp
  def update_sha(%Service{revision: %Revision{sha: sha}} = svc, sha, _), do: {:ok, svc}
  def update_sha(%Service{id: id}, sha, msg) do
    start_transaction()
    |> add_operation(:base, fn _ ->
      get_service!(id)
      |> Service.changeset(%{sha: sha, status: :stale, message: msg})
      |> Repo.update()
    end)
    |> add_operation(:current, fn %{base: base} ->
      case Repo.preload(base, [:revision]) do
        %{revision: %Revision{} = revision} ->
          Revision.update_changeset(revision, %{sha: sha, message: msg})
          |> Repo.update()
        _ -> {:ok, base}
      end
    end)
    |> add_operation(:revision, fn %{base: base} ->
      add_version(%{sha: sha, message: msg}, base.version)
      |> Console.dedupe(:git, base.git && %{ref: sha, folder: base.git.folder})
      |> Console.dedupe(:helm, Console.mapify(base.helm))
      |> Console.dedupe(:kustomize, Console.mapify(base.kustomize))
      |> Console.dedupe(:configuration, fn ->
        {:ok, secrets} = configuration(base)
        Enum.map(secrets, fn {k, v} -> %{name: k, value: v} end)
      end)
      |> create_revision(base)
    end)
    |> execute(extract: :base)
    |> notify(:update, :ignore)
  end

  defp update_sha_without_revision(%Service{norevise: true} = svc, _), do: {:ok, svc}
  defp update_sha_without_revision(%Service{revision: %Revision{sha: sha}} = svc, sha), do: {:ok, svc}
  defp update_sha_without_revision(%Service{id: id}, sha) do
    start_transaction()
    |> add_operation(:base, fn _ ->
      get_service!(id)
      |> Service.changeset(%{sha: sha})
      |> Repo.update()
    end)
    |> add_operation(:current, fn %{base: base} ->
      case Repo.preload(base, [:revision]) do
        %{revision: %Revision{} = revision} ->
          Revision.update_changeset(revision, %{sha: sha})
          |> Repo.update()
        _ -> {:ok, base}
      end
    end)
    |> execute(extract: :base)
  end

  def update_service(attrs, svc_id) when is_binary(svc_id),
    do: update_service(attrs, get_service!(svc_id))
  def update_service(attrs, %Service{} = svc) do
    start_transaction()
    |> add_operation(:base, fn _ ->
      svc = Repo.preload(svc, [:context_bindings, :dependencies, :read_bindings, :write_bindings, :imports])
      attrs = Map.put(attrs, :status, :stale)
      svc
      |> Service.changeset(
        stabilize_deps(attrs, svc)
        |> stabilize_contexts(svc)
        |> backfill_dependencies(svc)
      )
      |> Service.update_changeset()
      |> Console.Repo.update()
    end)
    |> add_operation(:revision, fn %{base: base} ->
      add_version(attrs, base.version)
      |> Console.dedupe(:git, Console.mapify(base.git))
      |> Console.dedupe(:helm, Console.mapify(base.helm))
      |> Console.dedupe(:kustomize, Console.mapify(base.kustomize))
      |> Console.dedupe(:configuration, fn ->
        {:ok, secrets} = configuration(base)
        Enum.map(secrets, fn {k, v} -> %{name: k, value: v} end)
      end)
      |> create_revision(base)
    end)
    |> add_revision()
    |> execute(extract: :service)
  end

  defp add_version(attrs, vsn), do: Console.dedupe(attrs, :version, vsn)

  @doc """
  fetches the docs for a given service out of git, and renders them as a list of file path/content pairs
  """
  @spec docs(Service.t) :: [%{path: binary, content: binary}]
  def docs(%Service{repository_id: id} = svc) when is_binary(id) do
    with {:ok, f} <- Git.Discovery.docs(svc),
         {:ok, res} <- AddOns.tar_stream(f) do
      {:ok, Enum.map(res, fn {name, content} -> %{path: name, content: content} end)}
    else
      err ->
        Logger.info "failed to fetch docs tarball: #{inspect(err)}"
        {:ok, []}
    end
  end
  def docs(_), do: {:ok, []}

  @doc """
  Rollbacks a service to a given revision id, all configuration will then be fetched via that revision
  and modify the sha/git pointers as well.
  """
  @spec rollback(binary, binary, User.t) :: service_resp
  def rollback(revision_id, service_id, %User{} = user) do
    start_transaction()
    |> add_operation(:service, fn _ ->
      get_service!(service_id)
      |> allow(user, :write)
    end)
    |> add_operation(:revision, fn %{service: %{id: id}} ->
      case get_revision!(revision_id) do
        %Revision{service_id: ^id} = r -> {:ok, r}
        _ -> {:error, "revision does not belong to this service"}
      end
    end)
    |> add_operation(:update, fn %{service: svc, revision: rev} ->
      Service.rollback_changeset(svc, %{
        status: :stale,
        revision_id: rev.id,
        sha: rev.sha,
        git: Console.mapify(rev.git),
        helm: Console.mapify(rev.helm),
        kustomize: Console.mapify(rev.kustomize),
      })
      |> Repo.update()
    end)
    |> execute(extract: :update)
    |> notify(:update, user)
  end

  @doc """
  Marks a service as being able to proceed to the next stage of a canary deployment
  """
  @spec proceed(:proceed | :rollback, Service.t, User.t) :: service_resp
  def proceed(promotion \\ :proceed, %Service{} = service, %User{} = user) do
    service
    |> Ecto.Changeset.change(%{promotion: promotion})
    |> allow(user, :write)
    |> when_ok(:update)
  end

  @doc """
  Determine if a canary can proceed for a service
  """
  @spec proceed?(Service.t) :: boolean
  def proceed?(%Service{promotion: :proceed}), do: true
  def proceed?(_), do: false


  @doc """
  Determine if a canary should be forcibly rolled back
  """
  @spec rollback?(Service.t) :: boolean
  def rollback?(%Service{promotion: :rollback}), do: true
  def rollback?(_), do: false

  def stale_dependencies?(%Service{cluster_id: id, name: name}) do
    ServiceDependency.for_cluster(id)
    |> ServiceDependency.for_name(name)
    |> ServiceDependency.pending()
    |> Repo.exists?()
  end

  def flush_dependencies(%Service{status: :healthy, cluster_id: id, name: name} = svc) do
    if stale_dependencies?(svc) do
      ServiceDependency.for_cluster(id)
      |> ServiceDependency.for_name(name)
      |> ServiceDependency.pending()
      |> ServiceDependency.selected()
      |> Repo.update_all(set: [status: :healthy])
      |> case do
        {_, [_ | _] = deps} ->
          handle_notify(PubSub.ServiceDependenciesUpdated, deps)
        _ -> {:ok, []}
      end
    else
      {:ok, []}
    end
  end
  def flush_dependencies(_), do: {:ok, :pending}

  @doc """
  Updates the list of service components, separate operation to avoid creating a no-op revision
  """
  @spec update_components(map, binary | Service.t) :: service_resp
  def update_components(attrs, %Service{} = service) do
    Logger.info "updating components for #{service.id}"
    start_transaction()
    |> add_operation(:service, fn _ ->
      svc = Console.Repo.preload(service, [:errors, components: [:content, :children]])

      svc
      |> Service.changeset(stabilize(attrs, svc))
      |> Console.Repo.update(allow_stale: true)
    end)
    |> add_operation(:deprecations, fn %{service: svc} -> add_deprecations(svc) end)
    |> add_operation(:updated, fn %{service: %Service{components: components} = service} ->
      num_healthy = Enum.count(components, & (&1.state == :running || is_nil(&1.state)) && &1.synced)
      component_status = "#{num_healthy} / #{length(components)}"
      case {base_status(components), latest_vsn(service, attrs), status_from_errors(service)} do
        {:failed, true, _} ->
          update_status(service, :failed, component_status)
        {_, _, status} when not is_nil(status) ->
          update_status(service, status, component_status)
        {:healthy, latest, _} ->
          update_status(service, (if latest, do: :healthy, else: :stale), component_status)
        {status, _, _} ->
          update_status(service, status, component_status)
      end
    end)
    |> add_operation(:dependencies, fn %{updated: svc} -> flush_dependencies(svc) end)
    |> execute(extract: :updated)
    |> notify(:components)
  end
  def update_components(attrs, service_id) when is_binary(service_id),
    do: update_components(attrs, get_service!(service_id))

  @spec update_components(map, binary, Cluster.t) :: service_resp
  def update_components(attrs, service_id, %Cluster{} = cluster) do
    with {:ok, svc} <- authorized(service_id, cluster),
      do: update_components(attrs, svc)
  end

  defp base_status([_ | _] = components) do
    Enum.reduce_while(components, :healthy, fn
      %ServiceComponent{state: :failed},  _ ->        {:halt, :failed}
      %ServiceComponent{state: :paused},  _ ->        {:halt, :paused}
      %ServiceComponent{state: :pending}, :healthy -> {:cont, :stale}
      %ServiceComponent{synced: false},   :healthy -> {:cont, :stale}
      _, v -> {:cont, v}
    end)
  end
  defp base_status(_), do: :healthy

  defp status_from_errors(%Service{errors: errors}),
    do: status_from_errors(errors)
  defp status_from_errors([_ | _] = errors) do
    case Enum.all?(errors, &Map.get(&1, :warning, false)) do
      true ->  :stale
      false -> :failed
    end
  end
  defp status_from_errors(_), do: nil

  defp latest_vsn(%Service{sha: sha, revision_id: rid}, %{sha: sha, revision_id: rid})
    when is_binary(sha) and is_binary(rid), do: true
  defp latest_vsn(%Service{sha: nil, revision_id: rid}, %{revision_id: rid}), do: true
  defp latest_vsn(_, %{sha: sha, revision_id: rid}) when is_binary(sha) and is_binary(rid), do: false
  defp latest_vsn(%Service{revision_id: rid}, %{revision_id: rid}), do: true
  defp latest_vsn(_, %{revision_id: rid}) when is_binary(rid) and byte_size(rid) > 0, do: false
  defp latest_vsn(_, _), do: true

  def stabilize_deps(%{dependencies: deps} = attrs, %Service{dependencies: old_deps}) when is_list(old_deps) do
    by_name = Map.new(old_deps, & {&1.name, &1.status})
    deps = Enum.map(deps, &Map.put(&1, :status, by_name[&1.name]))
    Map.put(attrs, :dependencies, deps)
  end
  def stabilize_deps(attrs, _), do: attrs

  def stabilize_contexts(%{context_bindings: deps} = attrs, %Service{context_bindings: old_deps}) when is_list(old_deps) do
    by_name = Map.new(old_deps, & {&1.context_id, &1})
    deps = Enum.map(deps, &Map.put(&1, :id, by_name[&1.context_id]))
    Map.put(attrs, :context_bindings, deps)
  end
  def stabilize_contexts(attrs, _), do: attrs

  def stabilize(%{components: new_components} = attrs, %Service{components: components} = svc) when is_list(new_components) do
    components = Map.new(components, fn  comp -> {component_key(comp), comp} end)
    new_components = Enum.map(new_components, &stabilize_component(&1, components))
    Map.put(attrs, :components, new_components)
    |> stabilize_errors(attrs[:errors], svc.errors)
  end
  def stabilize(attrs, _), do: attrs

  defp stabilize_errors(attrs, [], _), do: Map.put(attrs, :errors, [])
  defp stabilize_errors(attrs, errors, old_errors) when is_list(errors) and is_list(old_errors),
    do: Map.put(attrs, :errors, _stabilize_errors(errors, old_errors, []))
  defp stabilize_errors(attrs, _, _), do: Map.delete(attrs, :errors)

  defp _stabilize_errors([], _, acc), do: acc
  defp _stabilize_errors(res, [], acc), do: acc ++ res
  defp _stabilize_errors([%{} = l | lres], [r | rres], acc),
    do: _stabilize_errors(lres, rres, [Map.put(l, :id, r.id) | acc])
  defp _stabilize_errors([l | lres], rres, acc), do: _stabilize_errors(lres, rres, [l | acc])

  defp stabilize_component(new_component, components) do
    case components[component_key(new_component)] do
      %ServiceComponent{id: id, children: children} ->
        Map.put(new_component, :id, id)
        |> maybe_stabilize_children(children)
      _ -> new_component
    end
  end

  defp maybe_stabilize_children(%{children: [_ | _] = children} = component, old_children) when is_list(old_children) do
    old_children = Map.new(old_children, fn %ServiceComponentChild{id: id, uid: uid} -> {uid, id} end)
    Map.put(component, :children, Enum.map(children, fn
      %{} = child -> Map.put(child, :id, old_children[child[:uid]])
      child -> child
    end))
  end
  defp maybe_stabilize_children(component, _), do: Map.put(component, :children, [])

  defp component_key(%{group: g, version: v, kind: k, namespace: ns, name: n}), do: {nilify(g), v, k, nilify(ns), n}
  defp component_key(_), do: nil

  defp nilify(""), do: nil
  defp nilify(v), do: v

  @doc """
  Find and insert any deprecations for this service's components
  """
  @spec add_deprecations(Service.t) :: {:ok, map} | Console.error
  def add_deprecations(%Service{} = service) do
    %{components: components, cluster: cluster} = Repo.preload(service, [:components, :cluster])
    minor = Checker.cluster_minor(cluster)
    found_deprecations = Enum.map(components, fn component ->
      case Checker.check(component, minor) do
        {entry, blocking} ->
          Map.from_struct(entry)
          |> Map.put(:blocking, blocking)
          |> Map.put(:component_id, component.id)
          |> Map.take(ApiDeprecation.fields())
        _ -> nil
      end
    end)
    |> Enum.filter(& &1)

    case {found_deprecations, has_deprecations?(service)} do
      {[_ | _] = deprecations, _} ->
        start_transaction()
        |> add_operation(:wipe, fn _ ->
          ApiDeprecation.for_service(service.id)
          |> ApiDeprecation.without_component(Enum.map(deprecations, & &1[:component_id]))
          |> Repo.delete_all()
          |> ok()
        end)
        |> add_operation(:deps, fn _ ->
          data = Enum.map(deprecations, &timestamped/1)
          Repo.insert_all(
            ApiDeprecation,
            data,
            on_conflict: :replace_all,
            conflict_target: :component_id
          )
          |> ok()
        end)
        |> execute()
      {[], true} ->
        ApiDeprecation.for_service(service.id)
        |> Repo.delete_all()
        |> ok()
      _ -> {:ok, 0}
    end
  end

  @doc """
  Determines whether a service has any discovered api deprecations
  """
  @spec has_deprecations?(Service.t) :: boolean
  def has_deprecations?(%Service{id: id}) do
    ApiDeprecation.for_service(id)
    |> Repo.exists?()
  end

  @doc """
  Schedules a service to be cleaned up and ultimately deleted
  """
  @spec delete_service(binary, User.t) :: service_resp
  def delete_service(service_id, %User{} = user) do
    get_service!(service_id)
    |> Ecto.Changeset.change(%{deleted_at: Timex.now()})
    |> allow(user, :delete)
    |> when_ok(:update)
    |> notify(:delete, user)
  end

  @doc """
  Removes a service immediately from the database and don't bother with attempting a drain from its cluster
  """
  @spec detach_service(binary, User.t) :: service_resp
  def detach_service(service_id, %User{} = user) do
    get_service!(service_id)
    |> allow(user, :delete)
    |> when_ok(:delete)
    |> notify(:delete, user)
  end

  def force_delete_service(service_id, %User{} = user) do
    get_service!(service_id)
    |> Ecto.Changeset.change(%{deleted_at: Timex.now()})
    |> Repo.update()
    |> notify(:delete, user)
  end

  @doc """
  permissionless service delete for internal usage
  """
  @spec delete_service(binary) :: service_resp
  def delete_service(service_id) do
    get_service!(service_id)
    |> Ecto.Changeset.change(%{deleted_at: Timex.now()})
    |> Console.Repo.update()
    |> notify(:delete)
  end

  @doc """
  Permanently removes a service from the db along w/ all secrets
  """
  @spec hard_delete(Service.t) :: service_resp
  def hard_delete(%Service{} = svc) do
    Console.Repo.delete(svc)
    |> notify(:hard_delete)
  end

  @doc """
  Fetches a service's configuration from the configured store
  """
  @spec configuration(Service.t | Revision.t) :: Store.secrets_resp
  @decorate cacheable(cache: @local_adapter, key: {:secrets, id}, opts: [ttl: @secrets_ttl])
  def configuration(%Revision{id: id, configuration: [_ | _] = config}) when is_binary(id),
    do: {:ok, Map.new(config, & {&1.name, &1.value})}
  def configuration(%Revision{id: id}) when is_binary(id), do: secret_store().fetch(id)
  def configuration(%Service{revision_id: id}) when is_binary(id), do: secret_store().fetch(id)
  def configuration(%Service{revision_id: id}) when is_nil(id), do: {:ok, %{}}

  @doc """
  fetches all revisions of a service
  """
  @spec revisions(Service.t) :: [Revision.t]
  def revisions(%Service{id: id}, limit \\ :none) do
    Revision.for_service(id)
    |> Revision.ordered()
    |> add_limit(limit)
    |> Console.Repo.all()
  end

  defp add_limit(q, :none), do: q
  defp add_limit(q, limit) when is_integer(limit), do: Revision.limit(q, limit)

  @doc """
  Prunes expired revisions for a service, and guarantees current revision remains (even if older)
  """
  @spec prune_revisions(Service.t) :: {:ok, integer}
  def prune_revisions(%Service{id: id, revision_id: rid} = service) do
    to_keep = revisions(service, Console.conf(:revision_history_limit))
    to_keep = MapSet.new([rid | Enum.map(to_keep, & &1.id)])
              |> MapSet.to_list()

    Revision.ignore_ids(to_keep)
    |> Revision.for_service(id)
    |> Revision.ordered(asc: :id)
    |> Repo.stream(method: :keyset)
    |> Console.throttle(count: 1000, pause: 100)
    |> Stream.chunk_every(100)
    |> Task.async_stream(fn revisions ->
      Logger.info "pruning #{length(revisions)} stale revisions for service #{id}"
      Enum.map(revisions, & &1.id)
      |> Revision.for_ids()
      |> Repo.delete_all(timeout: 5_000)
      |> elem(0)
    end, max_concurrency: 10)
    |> Enum.reduce(0, fn
      {:ok, count}, acc -> acc + count
      _, acc -> acc
    end)
    |> ok()
  end

  @doc """
  Saves a service context for the given name, will update if its already present.

  Requires project write access as the minimum permission.
  """
  @spec save_context(map, binary, User.t) :: context_resp
  def save_context(attrs, name, %User{} = user) do
    start_transaction()
    |> add_operation(:context, fn _ ->
      case get_context_by_name(name) do
        %ServiceContext{} = ctx -> allow(ctx, user, :write) # validate have access to prior project in event of it changing
        nil -> {:ok, %ServiceContext{name: name}}
      end
    end)
    |> add_operation(:upsert, fn %{context: context} ->
      context
      |> ServiceContext.changeset(Settings.add_project_id(attrs))
      |> allow(user, :write)
      |> when_ok(&Repo.insert_or_update/1)
    end)
    |> execute(extract: :upsert)
  end

  @doc """
  Deletes a service context
  """
  @spec delete_context(binary, User.t) :: context_resp
  def delete_context(id, %User{} = user) do
    Repo.get(ServiceContext, id)
    |> allow(user, :write)
    |> when_ok(:delete)
  end

  @doc """
  Upserts a git repository pointing to the main console repo
  """
  @spec ensure_console_repo(User.t) :: service_resp
  def ensure_console_repo(user) do
    url = "https://github.com/pluralsh/console.git"
    case Git.get_by_url(url) do
      %GitRepository{} = git -> {:ok, git}
      _ -> Git.create_repository(%{url: url}, user)
    end
  end

  defp create_revision(attrs, %Service{id: id}) do
    start_transaction()
    |> add_operation(:revision, fn _ ->
      %Revision{service_id: id}
      |> Revision.changeset(attrs)
      |> Console.Repo.insert()
    end)
    |> add_operation(:secrets, fn %{revision: %{id: id}} ->
      secrets = Enum.into(attrs[:secrets] || [], %{}, & {&1.name, &1.value})
      secret_store().store(id, secrets)
    end)
    |> execute(extract: :revision)
  end

  defp add_revision(xact) do
    add_operation(xact, :service, fn %{revision: %{id: id}, base: service} ->
      Ecto.Changeset.change(service, %{revision_id: id})
      |> Console.Repo.update()
    end)
  end

  defp update_status(%Service{} = svc, status, component_status) do
    Service.status_changeset(svc, revert_proceed(%{status: status, component_status: component_status}, status))
    |> Repo.update()
  end

  defp revert_proceed(args, :paused), do: args
  defp revert_proceed(args, _), do: Map.put(args, :promotion, :ignore)

  def api_url(path) do
    Path.join([Console.conf(:ext_url), "ext", path])
  end

  def merge_configuration(secrets, [_ | _] = config) do
    Enum.reduce(config, secrets, fn
      %{name: k, value: nil}, acc -> Map.delete(acc, k)
      %{name: k, value: v}, acc -> Map.put(acc, k, v)
    end)
    |> merge_configuration(nil)
  end
  def merge_configuration(secrets, _), do: Enum.map(secrets, fn {k, v} -> %{name: k, value: v} end)

  defp secret_store(), do: Console.conf(:secret_store)

  defp notify({:ok, %Service{} = svc}, :create, user),
    do: handle_notify(PubSub.ServiceCreated, svc, actor: user)
  defp notify({:ok, %Service{} = svc}, :update, user),
    do: handle_notify(PubSub.ServiceUpdated, svc, actor: user)
  defp notify({:ok, %Service{} = svc}, :delete, user),
    do: handle_notify(PubSub.ServiceDeleted, svc, actor: user)
  defp notify({:ok, %Service{} = svc}, :manifests, user),
    do: handle_notify(PubSub.ServiceManifestsRequested, svc, actor: user)
  defp notify(pass, _, _), do: pass

  defp notify({:ok, %Service{} = svc}, :components),
    do: handle_notify(PubSub.ServiceComponentsUpdated, svc)
  defp notify({:ok, %Service{} = svc}, :hard_delete),
    do: handle_notify(PubSub.ServiceHardDeleted, svc)
  defp notify(pass, _), do: pass
end
