defmodule Core.Firewall do
  @global_ipv6 InetCidr.parse_cidr!("2000::/3")
  # Exclude special-use networks inside the public ranges and Azure's platform address.
  @blocked Enum.map(~w(
    0.0.0.0/8 10.0.0.0/8 100.64.0.0/10 127.0.0.0/8 168.63.129.16/32 169.254.0.0/16 172.16.0.0/12
    192.0.0.0/24 192.0.2.0/24 192.88.99.0/24 192.168.0.0/16 198.18.0.0/15
    198.51.100.0/24 203.0.113.0/24 224.0.0.0/3
    2001::/23 2001:db8::/32 2002::/16 3fff::/20
  ), &InetCidr.parse_cidr!/1)

  @doc "Checks that a URL or hostname resolves only to public addresses."
  @spec check(binary | URI.t) :: :ok | {:error, term}
  def check(host) when is_binary(host), do: check(URI.parse(host))
  def check(%URI{host: host, path: path}) do
    with {:ok, _} <- resolve(host || path), do: :ok
  end
  def check(_), do: {:error, "invalid uri"}

  @doc "Returns an address to connect to only if every address for the host is public."
  @spec resolve(binary | nil) :: {:ok, :inet.ip_address()} | {:error, :blocked}
  def resolve(host) when is_binary(host) and host != "" do
    with {:ok, [ip | _] = ips} <- addresses(host),
         true <- Enum.all?(ips, &public?/1) do
      {:ok, ip}
    else
      _ -> {:error, :blocked}
    end
  end
  def resolve(_), do: {:error, :blocked}

  defp addresses(host) do
    case :inet.parse_address(to_charlist(host)) do
      {:ok, ip} -> {:ok, [ip]}
      _ -> lookup(host)
    end
  end

  defp lookup(host) do
    with {:ok, ipv4} <- lookup(host, :a),
         {:ok, ipv6} <- lookup(host, :aaaa) do
      # DNS.resolve also returns CNAMEs alongside the address tuples.
      {:ok, Enum.filter(ipv4 ++ ipv6, &is_tuple/1)}
    end
  end

  defp lookup(host, type) do
    case DNS.resolve(host, type, [], 5_000) do
      {:error, :not_found} -> {:ok, []}
      result -> result
    end
  end

  defp public?(ip) do
    (InetCidr.v4?(ip) or InetCidr.contains?(@global_ipv6, ip)) and
      not Enum.any?(@blocked, &InetCidr.contains?(&1, ip))
  end
end
