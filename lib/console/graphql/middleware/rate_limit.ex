defmodule Console.Middleware.RateLimit do
  @moduledoc """
  Limits failed attempts at a field guarding a credential, by the caller's ip and, if `:by` names an argument, by that
  argument's value too, since an ip is cheap to change.  Only failures count, so it never slows down anyone succeeding.

  Buckets are keyed by the schema's field, never by its alias in the document, and every aliased copy counts, so
  repeating the field in one request gets no more attempts than sending as many requests.
  """
  @behaviour Absinthe.Middleware
  alias Absinthe.Resolution
  alias Console.Schema.AuditContext
  alias Console.Services.Audits

  @time :timer.minutes(1)
  @ip_limit 60
  @arg_limit 20

  def call(%Resolution{state: :unresolved, middleware: middleware} = res, opts) do
    buckets = buckets(res, opts)
    case Enum.all?(buckets, &available?/1) do
      true -> %{res | middleware: middleware ++ [{__MODULE__, {:record, buckets}}]}
      false -> Resolution.put_result(res, {:error, "too many failed attempts, try again in a minute"})
    end
  end
  def call(%Resolution{errors: [_ | _]} = res, {:record, buckets}) do
    Enum.each(buckets, fn {key, limit} -> Hammer.check_rate(key, @time, limit) end)
    res
  end
  def call(res, _), do: res

  defp buckets(res, opts) do
    field = field(res)
    [
      {"#{field}:ip", ip(), opts[:ip_limit] || @ip_limit},
      {"#{field}:arg", argument(res, opts[:by]), opts[:arg_limit] || @arg_limit}
    ]
    |> Enum.filter(fn {_, value, _} -> is_binary(value) end)
    |> Enum.map(fn {prefix, value, limit} -> {"#{prefix}:#{value}", limit} end)
  end

  defp available?({key, limit}) do
    case Hammer.inspect_bucket(key, @time, limit) do
      {:ok, {_, remaining, _, _, _}} -> remaining > 0
      _ -> true
    end
  end

  defp field(%Resolution{definition: %{schema_node: %{identifier: field}}, parent_type: %{identifier: parent}}),
    do: "#{parent}.#{field}"

  defp ip() do
    case Audits.context() do
      %AuditContext{ip: ip} -> ip
      _ -> nil
    end
  end

  # hashed, as it's as long as the caller likes and may be sensitive
  defp argument(%Resolution{arguments: args}, arg) when is_atom(arg) and not is_nil(arg) do
    case args do
      %{^arg => value} when is_binary(value) -> value |> String.trim() |> String.downcase() |> Console.sha()
      _ -> nil
    end
  end
  defp argument(_, _), do: nil
end
