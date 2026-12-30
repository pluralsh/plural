defmodule Console.GraphQl.LimitsTest do
  use Console.DataCase, async: true
  import Plug.Test, only: [conn: 3]
  alias Console.GraphQl.Limits

  test "websocket documents are held to the same limits as http ones" do
    fields = Enum.map_join(1..700, " ", & "a#{&1}: loginInfo { oidcUri }")
    {:ok, %{result: %{errors: [%{message: msg} | _]}}, _} =
      Absinthe.Pipeline.run("{ #{fields} }", Limits.pipeline(Console.GraphQl, []))
    assert msg =~ "too complex"

    fields = Enum.map_join(1..3_000, " ", & "a#{&1}: loginInfo { oidcUri }")
    {:ok, %{result: %{errors: [%{message: msg} | _]}}, _} =
      Absinthe.Pipeline.run("{ #{fields} }", Limits.pipeline(Console.GraphQl, []))
    assert msg =~ "Token limit"
  end

  test "batches are capped" do
    call = fn size ->
      conn(:post, "/gql", "")
      |> Map.put(:params, %{"_json" => List.duplicate(%{"query" => "{ loginInfo { oidcUri } }"}, size)})
      |> ConsoleWeb.Plugs.GraphQLBatch.call([])
    end

    refute call.(25).halted
    assert %{halted: true, status: 400} = call.(26)
  end
end
