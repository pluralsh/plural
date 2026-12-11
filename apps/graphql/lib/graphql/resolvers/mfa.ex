defmodule GraphQl.Resolvers.Mfa do
  use GraphQl.Resolvers.Base, model: Core.Schema.MfaDevice
  alias Core.Services.{Mfa, Users}
  alias GraphQl.Resolvers.User

  def start_login(%{email: email, password: password}, _), do: Mfa.start_login(email, password)

  def complete_login(%{challenge_id: id} = args, _) do
    Mfa.complete_login(id, args[:proof])
    |> User.with_jwt()
  end

  def challenge(_, %{context: %{current_user: user}}), do: Mfa.begin_challenge(user)

  def resend_verification(_, %{context: %{current_user: user}}) do
    with {:ok, _} <- Users.create_reset_token(%{type: :email, email: user.email}),
      do: {:ok, true}
  end

  def create_totp(args, %{context: %{current_user: user}}), do: Mfa.create_totp(args, user)

  def confirm_totp(%{id: id, code: code}, %{context: %{current_user: user}}),
    do: Mfa.confirm_totp(id, code, user)

  def begin_webauthn(_, %{context: %{current_user: user}}), do: Mfa.begin_webauthn(user)

  def finish_webauthn(%{attributes: attrs}, %{context: %{current_user: user}}),
    do: Mfa.finish_webauthn(attrs, user)

  def delete_device(%{id: id}, %{context: %{current_user: user}}), do: Mfa.delete_device(id, user)
end
