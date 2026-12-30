defmodule ConsoleWeb.Plugs.RemoteIpTest do
  use ExUnit.Case, async: false
  import Plug.Test
  import Plug.Conn
  alias ConsoleWeb.Plugs.RemoteIp

  @proxy {10, 0, 0, 1}

  setup do
    on_exit(fn -> Application.delete_env(:console, :proxy_hops) end)
  end

  test "it finds the client behind private proxies" do
    assert remote_ip(@proxy, "1.1.1.1") == {1, 1, 1, 1}
    assert remote_ip(@proxy, "1.1.1.1, 10.0.0.2") == {1, 1, 1, 1}
    assert remote_ip(@proxy, nil) == @proxy
  end

  test "entries the client sent itself are ignored" do
    assert remote_ip(@proxy, "6.6.6.6, 1.1.1.1") == {1, 1, 1, 1}
    assert remote_ip(@proxy, "6.6.6.6, 1.1.1.1, 10.0.0.2") == {1, 1, 1, 1}
    assert remote_ip({1, 1, 1, 1}, "6.6.6.6") == {1, 1, 1, 1}
  end

  test "other headers are ignored" do
    conn = conn(:get, "/")
           |> Map.put(:remote_ip, @proxy)
           |> put_req_header("x-forwarded-for", "1.1.1.1")

    for header <- ~w(x-client-ip x-real-ip) do
      assert put_req_header(conn, header, "6.6.6.6") |> RemoteIp.call([]) |> Map.get(:remote_ip) == {1, 1, 1, 1}
    end
    assert put_req_header(conn, "forwarded", "for=6.6.6.6") |> RemoteIp.call([]) |> Map.get(:remote_ip) == {1, 1, 1, 1}
  end

  test "clients within the network are still found" do
    assert remote_ip(@proxy, "10.1.1.1") == {10, 1, 1, 1}
    assert remote_ip(@proxy, "10.1.1.1, 10.0.0.2") == {10, 1, 1, 1}
    assert remote_ip(@proxy, "6.6.6.6, 10.1.1.1, 10.0.0.2") == {10, 1, 1, 1}
  end

  test "it can count proxies instead" do
    Application.put_env(:console, :proxy_hops, 2)

    assert remote_ip(@proxy, "1.1.1.1, 35.0.0.1") == {1, 1, 1, 1}
    assert remote_ip(@proxy, "6.6.6.6, 1.1.1.1, 35.0.0.1") == {1, 1, 1, 1}
    assert remote_ip(@proxy, "1.1.1.1") == {1, 1, 1, 1}

    Application.put_env(:console, :proxy_hops, 3)
    assert remote_ip(@proxy, "6.6.6.6, 1.1.1.1, 10.0.0.3, 10.0.0.2") == {1, 1, 1, 1}

    Application.put_env(:console, :proxy_hops, 1)
    assert remote_ip(@proxy, "6.6.6.6, 10.1.1.1") == {10, 1, 1, 1}

    Application.put_env(:console, :proxy_hops, 0)
    assert remote_ip(@proxy, "1.1.1.1") == @proxy
  end

  defp remote_ip(peer, forwarded) do
    conn(:get, "/")
    |> Map.put(:remote_ip, peer)
    |> forward(forwarded)
    |> RemoteIp.call(RemoteIp.init([]))
    |> Map.get(:remote_ip)
  end

  defp forward(conn, nil), do: conn
  defp forward(conn, value), do: put_req_header(conn, "x-forwarded-for", value)
end
