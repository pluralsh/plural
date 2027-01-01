defmodule ConsoleWeb.PageController do
  use ConsoleWeb, :controller

  def index(conn, _params) do
    page = File.read!(Path.join(:code.priv_dir(:console), "static/index.html"))

    conn
    |> ConsoleWeb.Plugs.SecureHeaders.page(page)
    |> html(page)
  end
end
