defmodule Console.Federation.Documents do
  @moduledoc """
  The only GraphQL documents a scoped workload (`Console.Federation.Workload`) may run.

  Scopes are checked on the root field a document asks for, but the objects that field returns have associations, and
  those are resolved for whoever is asking (a stack run's sentinel could ask `sentinelRunJob { cluster { ... } }`, the
  gateway `myCluster { service { contexts { secrets } } }`).  So a scoped workload can't send documents of its own: over
  HTTP it may only run the Go client's persisted documents, named by `documentId` or sent verbatim (KAS sends
  `MyCluster` as text), and only those whose root fields its scopes cover.  Over the websocket, which has no persisted
  documents, it may only run the exact subscriptions the operator's clients build.

  All of it is compiled from `priv/federation/workload_documents.json` (see `Console.Federation.Documents.Registry`),
  plus the Go client's current persisted documents, so checking a request never looks anything up.  The registry keeps
  every scoped document and subscription an operator has ever been built with, because operators, and the harness
  images released with them, lag the console: a document that changes shape must keep working for the operators still
  sending its old one.
  """
  alias Console.Federation.Documents.Registry

  @external_resource Registry.path()
  @external_resource Registry.queries_path()

  @config Registry.load()

  @subscriptions (
    for {field, %{"documents" => documents}} <- @config["subscriptions"],
        document <- documents,
        into: %{},
        do: {String.trim(document), field}
  )

  @subscription_scopes (
    for {field, %{"scopes" => scopes}} <- @config["subscriptions"], into: %{}, do: {field, scopes}
  )

  # the registry, and the Go client's current documents in case they haven't been registered yet (a test fails if not)
  @allowed (
    @config["documents"]
    |> Map.merge(Registry.current())
    |> Enum.map(fn {hash, body} -> {hash, Registry.scopes_for(@config, body)} end)
    |> Enum.reject(fn {_, scopes} -> scopes == [] end)
    |> Map.new()
  )

  @doc "The scopes allowed to run a persisted document, by its hash"
  @spec persisted_scopes(binary) :: [binary]
  def persisted_scopes(hash), do: Map.get(@allowed, hash, [])

  @doc "The Go client's hash of a document's text, the key of its persisted documents"
  @spec hash(binary) :: binary
  def hash(query), do: Registry.hash(query)

  @doc """
  Whether a principal with `apis` may run an HTTP request naming `document_id` or carrying `query` verbatim.  A request
  naming a document and carrying text too must carry that document's own text: approving the name mustn't let other
  text run if the document provider ever fails to resolve it (`Console.GraphQl.PersistedQuery` falls back to a
  request's text when it can't).
  """
  @spec allowed_http?([binary], binary | nil, binary | nil) :: boolean
  def allowed_http?(apis, document_id, query)
  def allowed_http?(apis, id, query) when is_binary(id) and is_binary(query),
    do: hash(query) == id and covered?(apis, persisted_scopes(id))
  def allowed_http?(apis, id, _) when is_binary(id), do: covered?(apis, persisted_scopes(id))
  def allowed_http?(apis, nil, query) when is_binary(query), do: covered?(apis, persisted_scopes(hash(query)))
  def allowed_http?(_, _, _), do: false

  @doc "Whether a principal with `apis` may run a subscription document over the websocket"
  @spec allowed_subscription?([binary], binary) :: boolean
  def allowed_subscription?(apis, document) when is_binary(document) do
    case Map.fetch(@subscriptions, String.trim(document)) do
      {:ok, field} -> covered?(apis, Map.fetch!(@subscription_scopes, field))
      :error -> false
    end
  end
  def allowed_subscription?(_, _), do: false

  defp covered?(apis, scopes), do: Enum.any?(scopes, &(&1 in apis))
end

defmodule Console.Federation.Documents.Phase do
  @moduledoc """
  Refuses any websocket document a scoped workload may not run, see `Console.Federation.Documents`.  Runs right after
  `Absinthe.Phase.Init`, while the input is still the document's text.
  """
  use Absinthe.Phase
  alias Console.Federation.Documents
  alias Console.Schema.Cluster

  @impl Absinthe.Phase
  def run(%Absinthe.Blueprint{input: input} = blueprint, opts) do
    case opts[:context] do
      %{cluster: %Cluster{scopes: [_ | _] = scopes}} ->
        case Documents.allowed_subscription?(Enum.flat_map(scopes, &List.wrap(&1.apis)), source(input)) do
          true -> {:ok, blueprint}
          false -> {:error, [%{message: "token scopes not satisfied"}]}
        end
      _ -> {:ok, blueprint}
    end
  end

  defp source(%Absinthe.Language.Source{body: body}), do: body
  defp source(body) when is_binary(body), do: body
  defp source(_), do: nil

  @doc "The external websocket's pipeline, with this phase in it"
  def pipeline(schema, options) do
    schema
    |> Console.GraphQl.Limits.pipeline(options)
    |> Absinthe.Pipeline.insert_after(Absinthe.Phase.Init, {__MODULE__, options})
  end
end
