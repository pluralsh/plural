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

  test "a page blocks plugins and foreign base urls, and reports on scripts" do
    conn = SecureHeaders.page(build_conn(), @page)
    hash = Base.encode64(:crypto.hash(:sha256, "const theme = 'dark'\n  setTheme(theme)"))

    assert header(conn, "content-security-policy") ==
             "frame-ancestors #{Console.url("/")}; object-src 'none'; base-uri 'self'"
    assert header(conn, "content-security-policy-report-only") ==
             "script-src 'self' 'unsafe-eval' 'sha256-#{hash}'; worker-src 'self' blob:"
  end

  test "qove's scripts are only expected when it's configured" do
    Application.put_env(:console, :qove_key, "key")
    on_exit(fn -> Application.put_env(:console, :qove_key, nil) end)

    assert SecureHeaders.page(build_conn(), @page) |> header("content-security-policy-report-only") =~ "https://cdn.qove.ai"
  end

  defp header(conn, name), do: get_resp_header(conn, name) |> List.first()
end
