defmodule Console.Utils.RegistryGuard do
  @moduledoc """
  Keeps requests for helm and oci repositories, whose urls are user input, away from hosts they have no business calling.

  It's a `Req` request step, so it also applies to every redirect followed.  Cloud metadata and other link-local
  addresses are always refused.  Repositories within private networks are fine by default, since registries are often
  in-cluster, but a public one can only point at a private host, with a redirect, chart url or token realm, if console is
  hosted privately itself, where mixing both is expected.  Once
  `:private_registries` (`CONSOLE_PRIVATE_REGISTRIES`, or `console.config.privateRegistries` in the helm chart) is set only
  the hosts listed there can be private.  Loopback always has to be listed.

  The connection resolves the host again after this has, so a dns server alternating its answers isn't covered, for which
  a network policy is needed.
  """
  alias Console.LocalCache
  alias Console.Utils.Network

  @doc "Guards a request made on behalf of the repository hosted at `origin`"
  @spec attach(Req.Request.t, binary) :: Req.Request.t
  def attach(%Req.Request{} = req, origin),
    do: Req.Request.append_request_steps(req, registry_guard: &guard(&1, origin))

  defp guard(%Req.Request{url: %URI{host: host}} = req, origin) when is_binary(host) do
    case check(host, origin) do
      :ok -> req
      {:error, err} -> Req.Request.halt(req, %ArgumentError{message: err})
    end
  end
  defp guard(req, _), do: req

  @doc "Whether a host can be called for a repository, one that doesn't resolve is left for the connection to fail on"
  @spec check(binary, binary) :: :ok | {:error, binary}
  def check(host, origin) do
    allowed = private_registries()
    case Enum.all?(kinds(host), &allowed?(&1, host, origin, allowed)) do
      true -> :ok
      false -> {:error, "#{host} is not an allowed registry host"}
    end
  end

  @hosting {__MODULE__, :privately_hosted}
  @public_ttl :timer.minutes(5)

  @doc """
  Whether console's own hostname resolves to private addresses only.  Looked up on boot, and only a private answer is kept
  for good: a public one is looked up again every few minutes, and a failed lookup, which isn't an answer, right away.
  """
  @spec privately_hosted?() :: boolean
  def privately_hosted?() do
    host = URI.parse(Console.conf(:url) || "").host
    case :persistent_term.get(@hosting, nil) || LocalCache.get(@hosting) do
      {^host, private?} -> private?
      _ -> lookup_hosting(host)
    end
  end

  defp lookup_hosting(host) when is_binary(host) do
    case kinds(host) do
      [] -> false
      kinds -> cache_hosting(host, Enum.all?(kinds, & &1 == :private))
    end
  end
  defp lookup_hosting(_), do: false

  defp cache_hosting(host, true) do
    :persistent_term.put(@hosting, {host, true})
    true
  end
  defp cache_hosting(host, false) do
    LocalCache.put(@hosting, {host, false}, ttl: @public_ttl)
    false
  end

  defp kinds(host), do: Network.resolve(host) |> Enum.map(&Network.classify/1)

  defp allowed?(:public, _, _, _), do: true
  defp allowed?(:reserved, _, _, _), do: false
  defp allowed?(:private, host, host, nil), do: true
  defp allowed?(:private, _, origin, nil), do: privately_hosted?() or (is_binary(origin) and :private in kinds(origin))
  defp allowed?(_, _, _, nil), do: false
  defp allowed?(_, host, _, hosts), do: Enum.any?(hosts, &matches?(host, &1))

  defp matches?(host, "." <> _ = suffix), do: String.ends_with?(host, suffix)
  defp matches?(host, host), do: true
  defp matches?(_, _), do: false

  defp private_registries() do
    case Console.conf(:private_registries) do
      hosts when is_binary(hosts) and hosts != "" ->
        String.split(hosts, ",", trim: true) |> Enum.map(&String.trim/1)
      _ -> nil
    end
  end
end
