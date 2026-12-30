defmodule Console.Middleware.Deprecated do
  @moduledoc """
  Fails a field that's still in the schema for its clients' sake but no longer does anything.  Put it before any other
  middleware, so nothing else runs.
  """
  @behaviour Absinthe.Middleware

  def call(res, reason) when is_binary(reason),
    do: Absinthe.Resolution.put_result(res, {:error, "#{res.definition.name} is deprecated: #{reason}"})
end
