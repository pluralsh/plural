defmodule ConsoleWeb.Plugs.SecureHeaders do
  @moduledoc """
  Headers for every response except static files, which are served before this plug (see `ConsoleWeb.Endpoint`).

  `page/2` has the stricter content security policy of the console's own page.
  """
  import Plug.Conn

  @csp "content-security-policy"
  @inline_script ~r|<script(?![^>]*\ssrc=)[^>]*>(.*?)</script>|s

  def init(opts), do: opts

  def call(conn, _opts) do
    conn
    |> put_resp_header("x-frame-options", "ALLOW-FROM #{Console.url("/")}")
    |> put_resp_header("x-content-type-options", "nosniff")
    |> put_resp_header(@csp, "#{frame_ancestors()};")
  end

  @doc """
  The content security policy of a page of the console.  Violations show in the browser's console, and go to sentry if
  that's enabled.  With `CONSOLE_CSP_REPORT_ONLY` scripts are only reported on rather than blocked, eg for a proxy that
  adds its own to the page.
  """
  @spec page(Plug.Conn.t, binary) :: Plug.Conn.t
  def page(conn, html) do
    base = "#{frame_ancestors()}; object-src 'none'; base-uri 'self'"
    scripts = "script-src #{Enum.join(script_sources(html), " ")}; worker-src 'self' blob:"

    case Console.conf(:csp_report_only, false) do
      true ->
        conn
        |> put_resp_header(@csp, base)
        |> put_resp_header("#{@csp}-report-only", scripts)
      _ -> put_resp_header(conn, @csp, "#{base}; #{scripts}")
    end
  end

  defp frame_ancestors(), do: "frame-ancestors #{Console.url("/")}"

  # our ejs templates, like workbench prompts, are compiled with eval
  defp script_sources(html), do: ["'self'", "'unsafe-eval'"] ++ inline_hashes(html) ++ qove()

  # the scripts within the page itself, hashed as they're served so there's nothing to keep in sync
  defp inline_hashes(html) do
    Regex.scan(@inline_script, html, capture: :all_but_first)
    |> Enum.map(fn [script] -> "'sha256-#{Base.encode64(:crypto.hash(:sha256, script))}'" end)
  end

  defp qove() do
    case Console.conf(:qove_key) do
      key when is_binary(key) and key != "" -> ["https://cdn.qove.ai"]
      _ -> []
    end
  end
end
