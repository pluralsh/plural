defmodule ConsoleWeb.Plugs.RemoteIp do
  @moduledoc """
  Resolves the client's ip from `x-forwarded-for`, which anyone can send, so only the entries our own proxies appended
  can be believed.

  By default that's the last one, or the one before if the last is private, assuming that's a load balancer in front of an
  ingress controller.  The header is ignored when the connection itself comes from a public address.  Anything else needs
  `:proxy_hops` (`CONSOLE_PROXY_HOPS`, or `console.config.proxyHops` in the helm chart) set to the number of entries our
  proxies append to the header, 0 being none: more proxies, one with a public address, like a cdn or google's load
  balancers, or a single one appending to what clients within the network send, who'd be taken for the load balancer.
  """
  alias RemoteIp.Headers
  alias Console.Utils.Network

  @header "x-forwarded-for"

  def init(opts), do: opts

  def call(%{req_headers: headers} = conn, _) do
    ips = Headers.take(headers, [@header])
          |> Headers.parse(%{})
          |> Enum.reverse()
    %{conn | remote_ip: find_ip(ips, conn.remote_ip, Console.conf(:proxy_hops))}
  end

  defp find_ip([], peer, _), do: peer
  defp find_ip(_, peer, 0), do: peer
  defp find_ip(ips, _, hops) when is_integer(hops), do: Enum.at(ips, hops - 1) || List.last(ips)
  defp find_ip(ips, peer, _) do
    case Network.internal?(peer) do
      true -> behind_proxies(ips)
      false -> peer
    end
  end

  # never looks past the second entry, which would be the client's own to make up
  defp behind_proxies([last, before | _]) do
    case Network.internal?(last) do
      true -> before
      false -> last
    end
  end
  defp behind_proxies([ip]), do: ip
end
