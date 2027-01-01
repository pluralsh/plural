defmodule Console.Services.Audits do
  alias Console.Schema.AuditContext
  @ctx_key :audit_ctx

  def set_context(%AuditContext{} = ctx),
    do: Process.put(@ctx_key, ctx)

  def context(), do: Process.get(@ctx_key)

  @doc "The address of the client whose request this process serves, if any"
  @spec client_ip() :: binary | nil
  def client_ip() do
    case context() do
      %AuditContext{ip: ip} -> ip
      _ -> nil
    end
  end
end
