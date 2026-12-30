defmodule ConsoleWeb.Plugs.GraphQLBatch do
  @moduledoc """
  Caps how many documents one batched (json array) GraphQL request can hold, as document limits apply to each on its own
  """
  import Plug.Conn

  @max 25

  def init(opts), do: opts

  def call(%Plug.Conn{params: %{"_json" => [_ | _] = batch}} = conn, _) when length(batch) > @max do
    conn
    |> put_resp_content_type("application/json")
    |> send_resp(400, Jason.encode!(%{errors: [%{message: "at most #{@max} documents can be batched in one request"}]}))
    |> halt()
  end
  def call(conn, _), do: conn
end
