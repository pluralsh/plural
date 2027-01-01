defmodule Console.AI.MCP.ToolTest do
  use ExUnit.Case, async: true
  alias Console.AI.MCP.Tool

  test "it keeps the server's annotations, and tolerates missing or malformed ones" do
    assert Tool.new(%{"name" => "get", "annotations" => %{"readOnlyHint" => true}}).annotations == %{"readOnlyHint" => true}
    assert Tool.new(%{"name" => "get"}).annotations == %{}
    assert Tool.new(%{"name" => "get", "annotations" => "bogus"}).annotations == %{}
  end
end
