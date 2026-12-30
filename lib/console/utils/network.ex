defmodule Console.Utils.Network do
  @moduledoc """
  Classifies ip addresses, for deciding which proxies to believe and which hosts console may be asked to call.
  """
  alias RemoteIp.Block

  # link-local ranges, the metadata services living outside of them and addresses that aren't a single host.  Nothing
  # legitimate is ever served from these
  @reserved Enum.map(~w(
    0.0.0.0/8 169.254.0.0/16 168.63.129.16/32 100.100.100.200/32 192.0.0.192/32 224.0.0.0/4 240.0.0.0/4
    ::/128 fe80::/10 fd00:ec2::/32 ff00::/8
  ), &Block.parse!/1)

  @loopback Enum.map(~w(127.0.0.0/8 ::1/128), &Block.parse!/1)

  @private Enum.map(~w(10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 100.64.0.0/10 fc00::/7), &Block.parse!/1)

  @type kind :: :reserved | :loopback | :private | :public

  @spec classify(:inet.ip_address) :: kind
  def classify(ip) do
    encoded = normalize(ip) |> Block.encode()
    cond do
      in?(@reserved, encoded) -> :reserved
      in?(@loopback, encoded) -> :loopback
      in?(@private, encoded) -> :private
      true -> :public
    end
  end

  @doc "whether an address is only reachable from within a network, so can't be a client on the internet"
  @spec internal?(:inet.ip_address) :: boolean
  def internal?(ip), do: classify(ip) != :public

  @doc """
  Every address a host resolves to, which is itself if it's a literal.  Uses the resolver connections do, so spellings
  like `127.1` come out as what they'd connect to.
  """
  @spec resolve(binary) :: [:inet.ip_address]
  def resolve(host) when is_binary(host) do
    host = String.trim_leading(host, "[") |> String.trim_trailing("]") |> to_charlist()
    Enum.flat_map([:inet, :inet6], fn family ->
      case :inet.getaddrs(host, family) do
        {:ok, ips} -> ips
        _ -> []
      end
    end)
  end

  # ipv4 addresses embedded in ipv6 ones, either mapped or behind nat64
  defp normalize({0, 0, 0, 0, 0, 0xffff, hi, lo}), do: v4(hi, lo)
  defp normalize({0x64, 0xff9b, 0, 0, 0, 0, hi, lo}), do: v4(hi, lo)
  defp normalize(ip), do: ip

  defp v4(hi, lo), do: {div(hi, 256), rem(hi, 256), div(lo, 256), rem(lo, 256)}

  defp in?(blocks, ip), do: Enum.any?(blocks, &Block.contains?(&1, ip))
end
