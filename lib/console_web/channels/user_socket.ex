defmodule ConsoleWeb.UserSocket do
  use Phoenix.Socket, log: false
  use Absinthe.Phoenix.Socket,
    schema: Console.GraphQl

  channel "pod:*", ConsoleWeb.ShellChannel
  channel "ai:*", ConsoleWeb.AIChannel

  # a sign-in arriving from a devbox is held to its owner and its runner's setting (see Console.Devboxes.console_sign_in_allowed?/2)
  def connect(params, socket, connect_info \\ %{}) do
    from = Console.Devboxes.sign_in_instance(connect_info[:x_headers])
    with {:ok, context} <- build_context(params),
         true <- Console.Devboxes.console_sign_in_allowed?(from, context.current_user) do
      socket = assign(socket, :user_id, context.current_user.id)
      socket = assign(socket, :user, context.current_user)
      socket = assign(socket, :devbox_instance_id, from)
      socket = assign(socket, :__absinthe_pipeline__, {Console.GraphQl.Limits, :pipeline})
      {:ok, Absinthe.Phoenix.Socket.put_options(socket, context: context)}
    else
      _ -> {:error, :unauthorized}
    end
  end

  def build_context(params) do
    with {:ok, token} <- fetch_token(params),
         {:ok, current_user, claims} <- Console.Guardian.resource_from_token(token) do
      {:ok, %{
        current_user: Console.Services.Rbac.preload(current_user),
        session_sudo: Console.Sudo.session_required?(claims)
      }}
    end
  end

  def fetch_token(%{"Authorization" => "Bearer " <> token}), do: {:ok, token}
  def fetch_token(%{"token" => "Bearer " <> token}), do: {:ok, token}
  def fetch_token(_), do: {:error, :notoken}

  # a sign-in from a devbox closes when its owner blocks sign-ins from it or it ends (see
  # Console.Devboxes.revoke_console_sign_ins/1)
  def id(%{assigns: %{devbox_instance_id: id}}) when is_binary(id), do: Console.Devboxes.sign_in_topic(id)
  def id(_socket), do: nil
end
