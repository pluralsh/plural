defmodule GraphQl.Middleware.Gated do
  @moduledoc """
  Locks down the api for sessions that still owe something before they're fully authenticated (see `Core.Gate`), eg
  verifying their email or registering an mfa device.  It runs on every root query, mutation and subscription field
  (see `GraphQl.middleware/3`) and is deny-by-default: a gated session can only resolve root fields that opt in with
  `meta gate: [...]`, listing the gate states they remain available in (or `meta gate: :all`, for fields that
  must work in any state, like `me` and the login entry points).  Ungated sessions are never affected.
  """
  @behaviour Absinthe.Middleware
  alias Core.Schema.User

  def call(%{context: %{current_user: %User{gate: gate}}} = res, _) when gate not in [:ok, nil] do
    case permitted?(res, gate) do
      true -> res
      false -> Absinthe.Resolution.put_result(res, {:error, message(gate)})
    end
  end
  def call(res, _), do: res

  @doc "whether the field being resolved stays available while the session is in the given gate state"
  def permitted?(%{definition: %{schema_node: %{identifier: identifier} = node}}, gate) do
    case {to_string(identifier), Absinthe.Type.meta(node, :gate)} do
      {"__" <> _, _} -> true # __typename and friends
      {_, :all} -> true
      {_, allowed} when is_list(allowed) -> gate in allowed
      _ -> false
    end
  end
  def permitted?(_, _), do: false

  defp message(:verify_email), do: "you must verify your email address before using the api"
  defp message(:setup_mfa), do: "you must set up multi-factor authentication before using the api"
  defp message(:challenge_mfa), do: "you must complete multi-factor authentication before using the api"
  defp message(_), do: "this session is not permitted to use the api yet"
end
