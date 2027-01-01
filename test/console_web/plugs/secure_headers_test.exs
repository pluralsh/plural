defmodule ConsoleWeb.Plugs.SecureHeadersTest do
  use ConsoleWeb.ConnCase, async: false
  alias ConsoleWeb.Plugs.SecureHeaders

  @page """
  <head>
    <script>const theme = 'dark'
    setTheme(theme)</script>
    <script type="module" src="/assets/index.js"></script>
  </head>
  """

  test "every response has a baseline", %{conn: conn} do
    conn = get(conn, "/health")

    assert header(conn, "x-content-type-options") == "nosniff"
    assert header(conn, "content-security-policy") =~ "frame-ancestors #{Console.url("/")}"
  end

  test "a page blocks plugins, foreign base urls and foreign scripts" do
    conn = SecureHeaders.page(build_conn(), @page)
    hash = Base.encode64(:crypto.hash(:sha256, "const theme = 'dark'\n  setTheme(theme)"))

    assert header(conn, "content-security-policy") ==
             "frame-ancestors #{Console.url("/")}; object-src 'none'; base-uri 'self'; " <>
               "script-src 'self' 'unsafe-eval' 'sha256-#{hash}'; worker-src 'self' blob:"
    refute header(conn, "content-security-policy-report-only")
  end

  test "scripts can be reported on instead" do
    Application.put_env(:console, :csp_report_only, true)
    on_exit(fn -> Application.delete_env(:console, :csp_report_only) end)
    conn = SecureHeaders.page(build_conn(), @page)

    assert header(conn, "content-security-policy") =~ "object-src 'none'"
    refute header(conn, "content-security-policy") =~ "script-src"
    assert header(conn, "content-security-policy-report-only") =~ "script-src 'self'"
  end

  test "the page has its policies however it's requested, and other static files are still served" do
    static = Path.join(:code.priv_dir(:console), "static")
    created = Enum.reject([static, Path.join(static, "index.html")], &File.exists?/1)
    other = Path.join(static, "secure-headers-test.txt")
    on_exit(fn ->
      File.rm(other)
      Enum.each(created, &File.rm_rf!/1)
    end)
    File.mkdir_p!(static)
    unless File.exists?(Path.join(static, "index.html")), do: File.write!(Path.join(static, "index.html"), @page)
    File.write!(other, "static")

    for path <- ["/", "/index.html", "/%69ndex.html", "/some/screen"] do
      conn = get(build_conn(), path)

      assert html_response(conn, 200)
      assert header(conn, "content-security-policy") =~ "object-src 'none'"
      assert header(conn, "content-security-policy") =~ "script-src 'self'"
    end

    conn = get(build_conn(), "/secure-headers-test.txt")
    assert response(conn, 200) == "static"
    assert header(conn, "x-content-type-options") == "nosniff"
  end

  test "qove's scripts are only expected when it's configured" do
    Application.put_env(:console, :qove_key, "key")
    on_exit(fn -> Application.put_env(:console, :qove_key, nil) end)

    assert SecureHeaders.page(build_conn(), @page) |> header("content-security-policy") =~ "https://cdn.qove.ai"
  end

  defp header(conn, name), do: get_resp_header(conn, name) |> List.first()
end
