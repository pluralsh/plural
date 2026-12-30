defmodule Console.Utils.NetworkTest do
  use ExUnit.Case, async: true
  alias Console.Utils.Network

  describe "#classify/1" do
    test "it sorts addresses by where they can be reached from" do
      for {ip, kind} <- [
        {"8.8.8.8", :public},
        {"2606:4700::1111", :public},
        {"10.1.2.3", :private},
        {"172.31.0.1", :private},
        {"172.32.0.1", :public},
        {"192.168.1.1", :private},
        {"100.64.0.1", :private},
        {"fd12::1", :private},
        {"127.0.0.2", :loopback},
        {"::1", :loopback},
        {"0.0.0.0", :reserved},
        {"169.254.169.254", :reserved},
        {"168.63.129.16", :reserved},
        {"fd00:ec2::254", :reserved},
        {"fe80::1", :reserved},
        {"::ffff:169.254.169.254", :reserved},
        {"::ffff:10.0.0.1", :private},
        {"64:ff9b::a9fe:a9fe", :reserved}
      ] do
        {:ok, addr} = :inet.parse_address(to_charlist(ip))
        assert {ip, Network.classify(addr)} == {ip, kind}
      end
    end
  end

  describe "#resolve/1" do
    test "it resolves alternate spellings of an address" do
      for host <- ~w(127.0.0.1 127.1 localhost), do: assert {127, 0, 0, 1} in Network.resolve(host)
      assert Network.resolve("[::1]") == [{0, 0, 0, 0, 0, 0, 0, 1}]
    end
  end
end
