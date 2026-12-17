defmodule Core.FirewallTest do
  use ExUnit.Case, async: true
  use Mimic
  alias Core.Firewall

  describe "#check/1" do
    test "allows public IPv4 and IPv6 destinations" do
      assert :ok = Firewall.check("1.1.1.1")
      assert :ok = Firewall.check("https://[2606:4700:4700::1111]/")
    end

    test "blocks private, loopback, link-local and special-purpose addresses" do
      for host <- ~w(0.0.0.0 10.0.1.124 100.64.0.1 127.0.0.1 168.63.129.16 169.254.169.254 172.16.0.1
                     192.168.0.1 198.18.0.1 224.0.0.1 [::] [::1] [::ffff:127.0.0.1]
                     [fc00::1] [fd00::1] [fe80::1] [ff02::1] [2001:db8::1] [2002::1]) do
        assert {:error, :blocked} = Firewall.check("https://#{host}/")
      end
    end

    test "rejects a host if any A or AAAA answer is private" do
      stub(DNS, :resolve, fn
        "mixed.test", :a, _, _ -> {:ok, [{1, 1, 1, 1}, {10, 0, 0, 1}]}
        "mixed.test", :aaaa, _, _ -> {:error, :not_found}
        "dual.test", :a, _, _ -> {:ok, [{1, 1, 1, 1}]}
        "dual.test", :aaaa, _, _ -> {:ok, [{0, 0, 0, 0, 0, 0, 0, 1}]}
      end)

      assert {:error, :blocked} = Firewall.check("mixed.test")
      assert {:error, :blocked} = Firewall.check("https://dual.test")
    end

    test "fails closed on empty answers or lookup failures" do
      stub(DNS, :resolve, fn
        "empty.test", _, _, _ -> {:error, :not_found}
        "timeout.test", :a, _, _ -> {:ok, [{1, 1, 1, 1}]}
        "timeout.test", :aaaa, _, _ -> {:error, :timeout}
      end)

      assert {:error, _} = Firewall.check("empty.test")
      assert {:error, _} = Firewall.check("timeout.test")
    end
  end
end
