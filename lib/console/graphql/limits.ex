defmodule Console.GraphQl.Limits do
  @moduledoc """
  The limits on how large a GraphQL document can be, the same whichever transport it arrives by.
  """
  @limits [analyze_complexity: true, max_complexity: 650, token_limit: 5_000]

  @spec limits() :: keyword
  def limits(), do: @limits

  @doc "Absinthe's document pipeline with the limits in place, for the websockets"
  @spec pipeline(module, keyword) :: Absinthe.Pipeline.t
  def pipeline(schema, options), do: Absinthe.Pipeline.for_document(schema, Keyword.merge(options, @limits))
end
