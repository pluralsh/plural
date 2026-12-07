defmodule Core.Clients.Dns do
  @moduledoc """
  Thin wrapper around erlang's resolver for public dns lookups
  """

  @timeout :timer.seconds(5)

  @spec txt_records(binary) :: [binary]
  def txt_records(name) when is_binary(name) do
    name
    |> String.to_charlist()
    |> :inet_res.lookup(:in, :txt, [], @timeout)
    |> Enum.map(fn chunks -> chunks |> Enum.map(&to_string/1) |> Enum.join() end)
  end
end
