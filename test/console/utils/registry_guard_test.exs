defmodule Console.Utils.RegistryGuardTest do
  use ExUnit.Case, async: false
  use Mimic
  alias Console.OCI
  alias Console.Helm
  alias Console.Schema.HelmRepository
  alias Console.Utils.{Network, RegistryGuard}

  setup do
    url = Console.conf(:url)
    forget_hosting()
    on_exit(fn ->
      Application.delete_env(:console, :private_registries)
      Application.put_env(:console, :url, url)
      forget_hosting()
    end)
  end

  describe "#check/2" do
    test "metadata and loopback addresses are refused, private and public ones aren't" do
      for host <- ~w(169.254.169.254 [fd00:ec2::254] [::ffff:169.254.169.254] 0.0.0.0 127.0.0.1 127.1 localhost),
        do: assert {:error, _} = RegistryGuard.check(host, host)

      for host <- ~w(8.8.8.8 10.0.0.1 does-not-exist.invalid),
        do: assert RegistryGuard.check(host, host) == :ok
    end

    test "only listed hosts can be internal once there's a list" do
      Application.put_env(:console, :private_registries, "10.0.0.1, localhost,.0.0.3,169.254.169.254")

      for host <- ~w(8.8.8.8 10.0.0.1 localhost 10.0.0.3),
        do: assert RegistryGuard.check(host, host) == :ok

      for host <- ~w(10.0.0.2 127.0.0.1 169.254.169.254),
        do: assert {:error, _} = RegistryGuard.check(host, host)
    end
  end

  describe "private hosts" do
    test "only a private repository can point at them" do
      assert RegistryGuard.check("10.0.0.2", "10.0.0.1") == :ok
      assert {:error, _} = RegistryGuard.check("10.0.0.2", "8.8.8.8")

      Application.put_env(:console, :private_registries, "10.0.0.2")
      assert RegistryGuard.check("10.0.0.2", "8.8.8.8") == :ok
    end

    test "it won't follow a public repository's redirect to one" do
      redirects = fn
        %{host: "10.0.0.2"} = conn -> Req.Test.json(conn, %{"name" => "repo", "tags" => ["0.1.0"]})
        conn -> redirect(conn, "http://10.0.0.2/")
      end

      assert {:error, _} = oci("oci://8.8.8.8/repo", redirects) |> OCI.Client.tags()
      assert {:ok, %{tags: ["0.1.0"]}} = oci("oci://10.0.0.1/repo", redirects) |> OCI.Client.tags()
    end
  end

  describe "#privately_hosted?/0" do
    test "a public repository can point at private hosts when console is private itself" do
      Application.put_env(:console, :url, "https://10.0.0.9")
      assert RegistryGuard.privately_hosted?()
      assert RegistryGuard.check("10.0.0.2", "8.8.8.8") == :ok
      assert {:error, _} = RegistryGuard.check("169.254.169.254", "8.8.8.8")
      assert {:error, _} = RegistryGuard.check("127.0.0.1", "8.8.8.8")

      Application.put_env(:console, :url, "https://8.8.4.4")
      refute RegistryGuard.privately_hosted?()
    end

    test "a private answer sticks, a failed lookup doesn't" do
      Application.put_env(:console, :url, "https://console.example.com")
      expect(Network, :resolve, fn "console.example.com" -> [] end)
      refute RegistryGuard.privately_hosted?()

      expect(Network, :resolve, fn "console.example.com" -> [{10, 0, 0, 1}] end)
      assert RegistryGuard.privately_hosted?()

      reject(&Network.resolve/1)
      assert RegistryGuard.privately_hosted?()
    end

    test "a host with any public address isn't private" do
      Application.put_env(:console, :url, "https://console.example.com")
      expect(Network, :resolve, fn _ -> [{10, 0, 0, 1}, {8, 8, 8, 8}] end)
      refute RegistryGuard.privately_hosted?()
    end
  end

  describe "helm repositories" do
    test "it won't fetch an index from a metadata address" do
      client = helm("http://169.254.169.254/latest", fn _ -> flunk("requested") end)

      assert {:error, _} = Helm.Client.index(client)
    end

    test "it won't fetch an index with a url that chooses its own path" do
      for url <- ["http://10.0.0.1/admin?x=", "http://10.0.0.1/admin#", "http://10.0.0.1/admin?"] do
        client = helm(url, fn _ -> flunk("requested") end)

        assert {:error, {:invalid_url, err}} = Helm.Client.index(client)
        assert err =~ "query string or fragment"
      end
    end

    test "it can still download a chart with a signed url" do
      client = helm("http://8.8.8.8", &Plug.Conn.send_resp(&1, 200, &1.query_string))

      assert {:ok, %{body: ["sig=abc"]}} = Helm.Client.download(client, "https://8.8.4.4/chart.tgz?sig=abc", [])
    end

    test "it won't download a chart from one" do
      client = helm("http://8.8.8.8", fn _ -> flunk("requested") end)

      assert {:error, %ArgumentError{}} = Helm.Client.download(client, "http://169.254.169.254/latest", [])
      assert {:error, %ArgumentError{}} = Helm.Client.download(client, "https://169.254.169.254/latest", [])
    end

    test "it won't follow a redirect to one" do
      client = helm("http://8.8.8.8", fn
        %{host: "8.8.8.8"} = conn -> redirect(conn, "http://169.254.169.254/latest/meta-data")
        _ -> flunk("followed")
      end)

      assert {:error, _} = Helm.Client.index(client)
      assert {:error, %ArgumentError{}} = Helm.Client.download(client, "/chart.tgz", [])
    end

    test "errors don't have the response in them" do
      client = helm("http://8.8.8.8", &Plug.Conn.send_resp(&1, 403, "internal details"))

      {:error, err} = Helm.Client.download(client, "/chart.tgz", [])
      assert err =~ "status=403"
      refute err =~ "internal"
    end
  end

  describe "oci repositories" do
    test "it won't call a metadata address or follow a redirect to one" do
      assert {:error, err} = oci("oci://169.254.169.254/repo", fn _ -> flunk("requested") end) |> OCI.Client.tags()
      assert err =~ "not an allowed registry host"

      client = oci("oci://8.8.8.8/repo", fn
        %{host: "8.8.8.8"} = conn -> redirect(conn, "http://169.254.169.254/latest/meta-data")
        _ -> flunk("followed")
      end)
      assert {:error, _} = OCI.Client.tags(client)
      assert {:error, _} = OCI.Client.download_blob(client, "sha256:abc", [])
    end

    test "it won't authenticate against one" do
      client = oci("oci://8.8.8.8/repo", fn conn ->
        conn
        |> Plug.Conn.put_resp_header("www-authenticate", ~s(Bearer realm="http://169.254.169.254/latest",service="svc"))
        |> Plug.Conn.send_resp(401, "")
      end)

      assert {:error, err} = OCI.Client.tags(client)
      assert err =~ "not an allowed registry host"
    end

    test "errors only have the codes of the oci spec in them" do
      client = oci("oci://8.8.8.8/repo", fn conn ->
        conn
        |> Plug.Conn.put_status(404)
        |> Req.Test.json(%{errors: [%{code: "NAME_UNKNOWN", message: "internal"}, %{code: "internal"}], other: "internal"})
      end)

      assert OCI.Client.tags(client) == {:error, "OCI error status=404: NAME_UNKNOWN"}
    end
  end

  defp helm(url, plug) do
    client = Helm.Client.client(%HelmRepository{url: url})
    %{client | client: Req.merge(client.client, plug: plug, retry: false)}
  end

  defp oci(url, plug) do
    client = OCI.Client.new(url)
    %{client | client: Req.merge(client.client, plug: plug)}
  end

  defp redirect(conn, url) do
    conn
    |> Plug.Conn.put_resp_header("location", url)
    |> Plug.Conn.send_resp(302, "")
  end

  defp forget_hosting() do
    :persistent_term.erase({RegistryGuard, :privately_hosted})
    Console.LocalCache.delete({RegistryGuard, :privately_hosted})
  end
end
