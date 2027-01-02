defmodule Console.AI.Chat.MemoryEngineTest do
  use ExUnit.Case, async: false
  use Mimic

  alias Console.AI.Chat.MemoryEngine
  alias Console.AI.Provider
  alias Console.AI.Tools.Workbench.{Codemode, Output}
  alias Console.AI.Workbench.Scratch
  alias ReqLLM.{Context, Message, Response, ToolCall}

  defmodule Echo do
    use Ecto.Schema
    import Ecto.Changeset

    embedded_schema do
      field :value, :string
    end

    def name(), do: :echo
    def description(), do: "echoes a value"
    def json_schema(), do: %{type: "object", properties: %{value: %{type: "string"}}}
    def changeset(model, attrs), do: cast(model, attrs, [:value])
    def implement(%{value: value}), do: {:ok, "echo: #{value}"}
  end

  defmodule Large do
    use Ecto.Schema
    import Ecto.Changeset

    embedded_schema do
      field :value, :string
    end

    def name(), do: "large"
    def description(), do: "returns more than fits"
    def json_schema(), do: %{type: "object", properties: %{value: %{type: "string"}}}
    def changeset(model, attrs), do: cast(model, attrs, [:value])
    def implement(%{value: value}) do
      hay = List.duplicate("hay", 10_000)
      with {:ok, content} <- Output.json(%{values: hay ++ [value | hay]}),
        do: {:ok, %{content: content, logs: [%{message: "log"}]}}
    end
  end

  defmodule DeferredResult do
    defstruct [:tool]
  end

  defmodule Deferred do
    use Ecto.Schema
    import Ecto.Changeset
    alias Console.AI.Chat.MemoryEngineTest.DeferredResult

    embedded_schema do
      field :value, :string
    end

    def name(), do: :deferred
    def description(), do: "returns a result later"
    def json_schema(), do: %{type: "object", properties: %{value: %{type: "string"}}}
    def changeset(model, attrs), do: cast(model, attrs, [:value])
    def implement(%{id: tool}), do: {:ok, %DeferredResult{tool: tool}}
  end

  setup :set_mimic_global

  test "returns the final ReqLLM context with the reduction" do
    stub(Provider, :context_window, fn :tool -> 100_000 end)

    expect(Provider, :reqllm_completion, fn context, opts ->
      assert opts[:stateless]
      {:ok, response(context, Context.assistant("done"), :stop)}
    end)

    reducer = fn
      [{:assistant, "done"}], _acc -> {:halt, :done}
    end

    context = Context.new([Context.user("start")])

    assert {:ok, {:done, %Context{} = context}} =
             MemoryEngine.new([], 1, system_prompt: "test", acc: [])
             |> MemoryEngine.reduce_with_context(context, reducer)

    assert Enum.map(context.messages, & &1.role) == [:system, :user, :assistant]
  end

  test "keeps resolved tool exchanges in a ReqLLM context" do
    stub(Provider, :context_window, fn :tool -> 100_000 end)

    expect(Provider, :reqllm_completion, fn context, opts ->
      assert opts[:preface] == :ignore
      assert Enum.map(context.messages, & &1.role) == [:system, :user]

      message =
        Context.assistant("calling echo",
          tool_calls: [ToolCall.new("call-1", "echo", ~s({"value":"hello"}))]
        )

      {:ok, response(context, message, :tool_calls)}
    end)

    expect(Provider, :reqllm_completion, fn context, _opts ->
      assert Enum.map(context.messages, & &1.role) == [
               :system,
               :user,
               :assistant,
               :tool
             ]

      assert %Message{role: :tool, tool_call_id: "call-1", name: "echo"} =
               List.last(context.messages)

      {:ok, response(context, Context.assistant("done"), :stop)}
    end)

    reducer = fn
      [{:assistant, "calling echo"}, {:tool, "echo: hello", %{call_id: "call-1"}}], acc ->
        {:cont, acc}

      [{:assistant, "done"}], _acc ->
        {:halt, :done}
    end

    assert {:ok, :done} =
             MemoryEngine.new([Echo], 2, system_prompt: "test", acc: [])
             |> MemoryEngine.reduce([{:user, "start"}], reducer)
  end

  test "large tool outputs are previewed to the model and readable from the sandbox" do
    stub(Provider, :context_window, fn :tool -> 100_000 end)
    parent = self()

    expect(Provider, :reqllm_completion, fn context, _opts ->
      call = ToolCall.new("call-1", "large", ~s({"value":"needle"}))
      {:ok, response(context, Context.assistant("", tool_calls: [call]), :tool_calls)}
    end)

    expect(Provider, :reqllm_completion, fn context, _opts ->
      preview = List.last(context.messages) |> text()
      assert byte_size(preview) < 6_000
      refute preview =~ "needle"
      [_, path] = Regex.run(~r/saved at (\S+)\]/, preview)

      python = """
      import json
      from pathlib import Path
      [v for v in json.loads(Path("#{path}").read_text())["values"] if v != "hay"]
      """
      call = ToolCall.new("call-2", "python_sandbox", Jason.encode!(%{python: python}))
      {:ok, response(context, Context.assistant("", tool_calls: [call]), :tool_calls)}
    end)

    expect(Provider, :reqllm_completion, fn context, _opts ->
      assert %{"result" => ["needle"]} = List.last(context.messages) |> text() |> Jason.decode!()
      {:ok, response(context, Context.assistant("done"), :stop)}
    end)

    reducer = fn
      [{:assistant, "done"}], _ -> {:halt, :done}
      _, acc -> {:cont, acc}
    end

    assert {:ok, :done} =
             MemoryEngine.new([Large, %Codemode{tools: [], policies: []}], 3,
               system_prompt: "test",
               acc: [],
               large_output: &Scratch.offload/2,
               callback: &send(parent, &1)
             )
             |> MemoryEngine.reduce([{:user, "start"}], reducer)

    # what's saved for the ui is what the model saw, with the tool's attributes intact
    assert_receive {:tool, content, %{name: "large", attributes: %{logs: [_]}}}
    assert content =~ "/scratch/outputs/large-"
  end

  test "waits to append unformatted tool results until the reducer returns them" do
    stub(Provider, :context_window, fn :tool -> 100_000 end)

    expect(Provider, :reqllm_completion, fn context, _opts ->
      message =
        Context.assistant("waiting",
          tool_calls: [ToolCall.new("call-1", "deferred", ~s({"value":"hello"}))]
        )

      {:ok, response(context, message, :tool_calls)}
    end)

    expect(Provider, :reqllm_completion, fn context, _opts ->
      assert Enum.map(context.messages, & &1.role) == [
               :system,
               :user,
               :assistant,
               :tool
             ]

      assert %Message{role: :tool, tool_call_id: "call-1", name: "deferred"} =
               List.last(context.messages)

      {:ok, response(context, Context.assistant("done"), :stop)}
    end)

    reducer = fn
      [{:assistant, "waiting"}, %DeferredResult{tool: %Console.AI.Tool{} = tool}], _acc ->
        {:message,
         {:tool, "finished later",
          %{call_id: tool.id, name: tool.name, arguments: tool.arguments}}}

      [{:assistant, "done"}], _acc ->
        {:halt, :done}
    end

    assert {:ok, :done} =
             MemoryEngine.new([Deferred], 2, system_prompt: "test", acc: [])
             |> MemoryEngine.reduce([{:user, "start"}], reducer)
  end

  test "compacts long threads before calling the model" do
    stub(Provider, :context_window, fn _ -> 4_000 end)

    history =
      Enum.flat_map(0..7, fn i ->
        [
          Context.assistant(String.duplicate("a", 1_500), tool_calls: [ToolCall.new("call-#{i}", "echo", "{}")]),
          Context.tool_result("call-#{i}", "echo", String.duplicate("o", 1_000))
        ]
      end)

    expect(Provider, :reqllm_completion, fn context, _opts ->
      assert [%Message{role: :system}, %Message{role: :user}, %Message{role: :user} = summary | rest] = context.messages
      assert Enum.map_join(summary.content, & &1.text) =~ "compacted summary"
      assert length(rest) < length(history)

      {:ok, response(context, Context.assistant("done"), :stop)}
    end)

    reducer = fn [{:assistant, "done"}], _ -> {:halt, :done} end

    assert {:ok, {:done, %Context{messages: messages}}} =
             MemoryEngine.new([], 1, system_prompt: "test", acc: [], summarizer: fn _ -> {:ok, "compacted summary"} end)
             |> MemoryEngine.reduce_with_context(Context.new([Context.user("start") | history]), reducer)

    assert %Message{role: :assistant} = List.last(messages)
  end

  describe "tool search" do
    test "with native tool search it sends every tool, deferring the ones not pre-enabled" do
      stub(Provider, :context_window, fn :tool -> 100_000 end)
      stub(Provider, :native_tool_search?, fn _ -> true end)

      expect(Provider, :reqllm_completion, fn context, opts ->
        assert Enum.map(opts[:plural], &Console.AI.Tool.name/1) == ["echo", "deferred"]
        assert opts[:deferred] == ["deferred"]
        {:ok, response(context, Context.assistant("done"), :stop)}
      end)

      assert {:ok, {:done, _}} =
               MemoryEngine.new([Echo, Deferred], 1, system_prompt: "test", acc: [], tool_search: true, pre_enable: [Echo])
               |> MemoryEngine.reduce_with_context(Context.new([Context.user("start")]), fn _, _ -> {:halt, :done} end)
    end

    test "without native tool search it uses the client-side tool search tools" do
      stub(Provider, :context_window, fn :tool -> 100_000 end)
      stub(Provider, :native_tool_search?, fn _ -> false end)

      expect(Provider, :reqllm_completion, fn context, opts ->
        assert Enum.map(opts[:plural], &Console.AI.Tool.name/1) == ["tool_search", "enable_tools", "echo"]
        assert opts[:deferred] == []
        {:ok, response(context, Context.assistant("done"), :stop)}
      end)

      assert {:ok, {:done, _}} =
               MemoryEngine.new([Echo, Deferred], 1, system_prompt: "test", acc: [], tool_search: true, pre_enable: [Echo])
               |> MemoryEngine.reduce_with_context(Context.new([Context.user("start")]), fn _, _ -> {:halt, :done} end)
    end

    test "it falls back to client-side tool search if the provider rejects it" do
      stub(Provider, :context_window, fn :tool -> 100_000 end)
      stub(Provider, :native_tool_search?, fn _ -> true end)

      Provider
      |> expect(:reqllm_completion, fn _, opts ->
        assert opts[:deferred] == ["deferred"]
        {:error, %ReqLLM.Error.API.Request{status: 400, reason: "tools.0: unknown type tool_search_tool_bm25_20251119"}}
      end)
      |> expect(:reqllm_completion, fn context, opts ->
        assert opts[:deferred] == []
        assert "tool_search" in Enum.map(opts[:plural], &Console.AI.Tool.name/1)
        {:ok, response(context, Context.assistant("done"), :stop)}
      end)

      assert {:ok, {:done, _}} =
               MemoryEngine.new([Echo, Deferred], 2, system_prompt: "test", acc: [], tool_search: true, pre_enable: [Echo])
               |> MemoryEngine.reduce_with_context(Context.new([Context.user("start")]), fn _, _ -> {:halt, :done} end)
    end
  end

  test "sizes canonical messages from model payloads rather than Erlang structs" do
    stub(Provider, :context_window, fn :tool -> 40 end)

    context =
      Context.new([
        Context.system("test"),
        Context.user(String.duplicate("u", 40)),
        Context.assistant(String.duplicate("a", 40))
      ])

    assert %Context{messages: messages} =
             MemoryEngine.fit_context_window(context, "ignored")

    assert Enum.map(messages, & &1.role) == [:system, :user, :assistant]
  end

  defp response(context, message, finish_reason) do
    response = %Response{
      id: Ecto.UUID.generate(),
      model: "test:model",
      context: context,
      message: message,
      finish_reason: finish_reason,
      stream?: false
    }

    Context.merge_response(context, response)
  end

  defp text(%Message{content: content}), do: Enum.map_join(content, & &1.text)
end
