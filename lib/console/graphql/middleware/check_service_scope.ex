defmodule Console.Middleware.CheckServiceScope do
  @moduledoc """
  Restricts a resolved kubernetes resource to the service it was requested through, see `Services.scoped/2`
  """
  @behaviour Absinthe.Middleware
  alias Console.Deployments.Services
  alias Console.Schema.Service

  def call(%{value: %{metadata: _} = value, context: %{service: %Service{} = svc}} = res, _opts) do
    case Services.scoped(svc, value) do
      {:ok, _} -> res
      err -> Absinthe.Resolution.put_result(res, err)
    end
  end
  def call(res, _), do: res
end
