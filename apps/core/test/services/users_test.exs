defmodule Core.Services.UsersTest do
  use Core.SchemaCase, async: true
  use Mimic
  alias Core.Services.Users
  alias Core.PubSub

  describe "#create_user" do
    test "Users can be created" do
      trial = trial_plan()

      {:ok, user} = Users.create_user(%{
        name: "some user",
        password: "superstrongpassword",
        email: "something@example.com"
      })

      assert user.name == "some user"
      assert user.email == "something@example.com"
      assert user.password_hash
      assert user.onboarding_checklist.status == :new
      assert Timex.after?(user.email_confirm_by, Timex.now())

      %{account: account} = Core.Repo.preload(user, [account: [subscription: :plan]])
      assert account.name == user.email
      assert account.root_user_id == user.id

      assert account.subscription.plan.id == trial.id

      assert_receive {:event, %PubSub.UserCreated{item: ^user}}
    end

    test "Users can be added to accounts with domain mappings" do
      account = insert(:account)
      insert(:domain_mapping, account: account, domain: "example.com")

      {:ok, user} = Users.create_user(%{
        name: "some user",
        password: "superstrongpassword",
        email: "something@example.com"
      })

      assert user.name == "some user"
      assert user.email == "something@example.com"
      assert user.password_hash
      assert user.onboarding_checklist.status == :new
      assert user.account_id == account.id
      assert Timex.after?(user.email_confirm_by, Timex.now())

      assert_receive {:event, %PubSub.UserCreated{item: ^user}}
    end

    test "it will ignore admin roles on signup" do
      account = insert(:account)
      insert(:domain_mapping, account: account, domain: "example.com")

      {:ok, user} = Users.create_user(%{
        name: "some user",
        password: "superstrongpassword",
        email: "something@example.com",
        roles: %{admin: true}
      })

      assert user.account_id == account.id
      refute user.roles && user.roles.admin
    end

    test "it will not create users on sso-enabled domains outside of sso" do
      account = insert(:account)
      insert(:domain_mapping, account: account, domain: "example.com", enable_sso: true, workos_connection_id: "conn_id")

      {:error, "your organization requires you to log in with sso"} = Users.create_user(%{
        name: "some user",
        password: "superstrongpassword",
        email: "something@example.com"
      })

      refute Users.get_user_by_email("something@example.com")
    end

    test "it will match sso-enabled domains case-insensitively" do
      account = insert(:account)
      insert(:domain_mapping, account: account, domain: "example.com", enable_sso: true, workos_connection_id: "conn_id")

      {:error, _} = Users.create_user(%{
        name: "some user",
        password: "superstrongpassword",
        email: "something@EXAMPLE.com"
      })

      refute Users.get_user_by_email("something@EXAMPLE.com")
    end

    test "it will not create users on sso-enabled domains with oauth" do
      insert(:domain_mapping, domain: "example.com", enable_sso: true, workos_connection_id: "conn_id")

      {:error, _} = Users.create_user(%{
        name: "some user",
        password: "superstrongpassword",
        email: "something@example.com"
      }, :google)
    end

    test "it will create users on sso-enabled domains via sso and add them to the account" do
      account = insert(:account)
      insert(:domain_mapping, account: account, domain: "example.com", enable_sso: true, workos_connection_id: "conn_id")

      {:ok, user} = Users.create_user(%{
        name: "some user",
        password: "superstrongpassword",
        email: "something@example.com"
      }, :sso)

      assert user.account_id == account.id
    end

    test "it will not add users to accounts through unverified domain mappings" do
      account = insert(:account)
      insert(:domain_mapping, account: account, domain: "example.com", verified: false)

      {:ok, user} = Users.create_user(%{
        name: "some user",
        password: "superstrongpassword",
        email: "something@example.com"
      })

      refute user.account_id == account.id
    end
  end

  describe "#create_publisher" do
    test "Users can create publishers" do
      account = insert(:account)
      user = insert(:user, account: account)
      {:ok, publisher} = Users.create_publisher(%{name: "somepublisher"}, user)

      assert publisher.name == "somepublisher"
      assert publisher.owner_id == user.id
      assert publisher.account_id == account.id
    end
  end

  describe "#authorize_refresh/1" do
    test "it rotates the refresh token and returns the user with a new one" do
      user = insert(:user)
      old = insert(:refresh_token, user: user)
      keep = insert(:refresh_token, user: user)

      {:ok, hydrated} = Users.authorize_refresh(old.token)

      assert hydrated.id == user.id
      assert hydrated.refresh_token.user_id == user.id
      assert hydrated.refresh_token.plain_token
      refute hydrated.refresh_token.plain_token == old.token

      persisted = Users.get_refresh_token(old.token)
      assert persisted
      assert persisted.expires_at
      assert Timex.after?(persisted.expires_at, Timex.now())
      assert Timex.before?(persisted.expires_at, Timex.shift(Timex.now(), hours: 2, minutes: 5))
      refute Users.get_refresh_token(hydrated.refresh_token.plain_token).expires_at
      assert refetch(keep)

      {:ok, again} = Users.authorize_refresh(hydrated.refresh_token.plain_token)
      assert again.refresh_token.plain_token != hydrated.refresh_token.plain_token
      assert Users.get_refresh_token(hydrated.refresh_token.plain_token).expires_at
    end

    test "concurrent tabs can still refresh the prior token during the grace period" do
      user = insert(:user)
      old = insert(:refresh_token, user: user)

      {:ok, first} = Users.authorize_refresh(old.token)
      {:ok, second} = Users.authorize_refresh(old.token)

      assert first.refresh_token.plain_token != old.token
      assert second.refresh_token.plain_token != old.token
      assert second.refresh_token.plain_token != first.refresh_token.plain_token

      persisted = Users.get_refresh_token(old.token)
      assert persisted.expires_at
      assert Users.get_refresh_token(first.refresh_token.plain_token)
      assert Users.get_refresh_token(second.refresh_token.plain_token)
    end

    test "reusing a rotated token does not extend its grace period" do
      user = insert(:user)
      expires_at = Timex.shift(Timex.now(), hours: 1)
      old = insert(:refresh_token, user: user, expires_at: expires_at)

      {:ok, hydrated} = Users.authorize_refresh(old.token)

      persisted = Users.get_refresh_token(old.token)
      assert Timex.equal?(persisted.expires_at, expires_at, :seconds)
      refute hydrated.refresh_token.plain_token == old.token
      assert Users.get_refresh_token(hydrated.refresh_token.plain_token)
    end

    test "it cannot refresh after the grace period expires" do
      user = insert(:user)
      old = insert(:refresh_token, user: user, expires_at: Timex.shift(Timex.now(), hours: -1))

      {:error, "could not fetch refresh token"} = Users.authorize_refresh(old.token)
    end

    test "it cannot refresh tokens past the configured lifetime" do
      user = insert(:user)
      old = insert(:refresh_token,
        user: user,
        inserted_at: Timex.shift(Timex.now(), days: -8)
      )

      {:error, "could not fetch refresh token"} = Users.authorize_refresh(old.token)
    end

    test "it fails if the token does not exist" do
      {:error, "could not fetch refresh token"} = Users.authorize_refresh("not-a-token")
    end

    test "it fails if no token is provided" do
      {:error, "no refresh token provided"} = Users.authorize_refresh(nil)
    end
  end

  describe "#logout_user/1" do
    test "it wipes refresh tokens for the user" do
      user = insert(:user)
      insert(:refresh_token, user: user)
      insert(:refresh_token, user: user)
      keep = insert(:refresh_token)

      {:ok, _} = Users.logout_user(user)

      refute Core.Schema.RefreshToken.for_user(user.id) |> Core.Repo.exists?()
      assert refetch(keep)
    end
  end

  describe "#update_user/2" do
    test "Users can update themselves" do
      {:ok, user} = Users.create_user(%{
        name: "some user",
        password: "superstrongpassword",
        email: "something@example.com"
      })

      {:ok, updated} = Users.update_user(%{name: "real user"}, user)

      assert updated.name == "real user"

      assert_receive {:event, %PubSub.UserUpdated{item: ^updated}}
    end

    test "password updates require confirmation" do
      {:ok, user} = Users.create_user(%{
        name: "some user",
        password: "superstrongpassword",
        email: "something@example.com"
      })

      {:error, _} = Users.update_user(%{password: "anewstrongpassword", confirm: "whoops"}, user)
      {:ok, _} = Users.update_user(%{password: "anewstrongpassword", confirm: "superstrongpassword"}, user)
    end

    test "password updates wipe refresh tokens" do
      {:ok, user} = Users.create_user(%{
        name: "some user",
        password: "superstrongpassword",
        email: "something@example.com"
      })
      insert(:refresh_token, user: user)
      insert(:refresh_token, user: user)

      {:ok, _} = Users.update_user(%{password: "anewstrongpassword", confirm: "superstrongpassword"}, user)

      refute Core.Schema.RefreshToken.for_user(user.id) |> Core.Repo.exists?()
    end

    test "email change is properly detected" do
      user = insert(:user)

      {:ok, updated} = Users.update_user(%{name: "changed"}, user)
      refute updated.email_changed

      {:ok, updated} = Users.update_user(%{email: user.email}, user)
      refute updated.email_changed

      {:ok, updated} = Users.update_user(%{email: "changed@example.com"}, user)
      assert updated.email_changed
      refute updated.email_confirmed
    end

    test "you cannot make yourself an admin" do
      user = build(:user)
             |> with_password("superstrongpassword")
             |> insert()

      {:error, _} = Users.update_user(%{name: "real user", roles: %{admin: true}}, user)
    end

    test "users can update their onboarding checklist" do
      onboarding_checklist = %{status: :new, dismissed: false}
      {:ok, user} = Users.create_user(%{
        name: "some user",
        password: "superstrongpassword",
        email: "something@example.com",
        onboarding_checklist: onboarding_checklist
      })

      {:ok, updated} = Users.update_user(%{onboarding_checklist: %{status: :finished}}, user)

      assert updated.onboarding_checklist.status == :finished
      assert updated.onboarding_checklist.dismissed == onboarding_checklist.dismissed

      assert_receive {:event, %PubSub.UserUpdated{item: ^updated}}
    end
  end

  describe "#update_user/3" do
    test "admins can update users" do
      {:ok, user} = Users.create_user(%{
        name: "some user",
        password: "superstrongpassword",
        email: "something@example.com"
      })
      %{account: account} = Core.Repo.preload(user, [:account])

      admin = insert(:user, account: account, roles: %{admin: true})

      {:ok, updated} = Users.update_user(%{name: "real user", roles: %{admin: true}}, user.id, admin)

      assert updated.name == "real user"
      refute updated.email_changed
      assert updated.roles.admin

      assert_receive {:event, %PubSub.UserUpdated{item: ^updated, actor: actor}}

      assert actor.id == admin.id
    end

    test "it can auto-add users to groups" do
      {:ok, user} = Users.create_user(%{
        name: "some user",
        password: "superstrongpassword",
        email: "something@example.com"
      })

      %{account: account} = Core.Repo.preload(user, [:account])
      groups = insert_list(3, :group, account: account)
      %{group: group} = insert(:group_member, user: user, group: build(:group, account: account))
      rm = insert(:group_member, user: user, group: build(:group, account: account))
      admin = insert(:user, account: account, roles: %{admin: true})

      {:ok, updated} = Users.update_user(%{
        name: "real user",
        group_ids: [group.id | Enum.map(groups, & &1.id)],
        roles: %{admin: true}
      }, user.id, admin)

      assert updated.name == "real user"
      refute updated.email_changed
      assert updated.roles.admin

      assert_receive {:event, %PubSub.UserUpdated{item: ^updated, actor: actor}}
      assert actor.id == admin.id

      for g <- [group | groups],
        do: assert member?(user, g)

      refute member?(user, rm.group)
    end

    test "nonadmins cannot update users" do
      {:ok, user} = Users.create_user(%{
        name: "some user",
        password: "superstrongpassword",
        email: "something@example.com"
      })

      %{account: account} = Core.Repo.preload(user, [:account])

      nonadmin = insert(:user, account: account)

      {:error, _} = Users.update_user(%{name: "real user", roles: %{admin: true}}, user.id, nonadmin)
    end
  end

  describe "#delete_user" do
    setup [:setup_root_user]
    test "root users can delete users in their accounts", %{account: account, user: user} do
      other_user = insert(:user, account: account)

      {:ok, del} = Users.delete_user(other_user.id, user)

      refute refetch(del)

      assert_receive {:event, %PubSub.UserDeleted{item: ^del, actor: ^user}}
    end

    test "Users with user management perms can delete users", %{account: account} do
      user = insert(:user, account: account)
      role = insert(:role, account: account, permissions: %{users: true})
      insert(:role_binding, role: role, user: user)
      other_user = insert(:user, account: account)

      user = Core.Services.Rbac.preload(user)
      {:ok, _} = Users.delete_user(other_user.id, user)
    end

    test "You cannot delete your own user", %{account: account} do
      user = insert(:user, account: account)
      role = insert(:role, account: account, permissions: %{users: true})
      insert(:role_binding, role: role, user: user)

      user = Core.Services.Rbac.preload(user)
      {:error, _} = Users.delete_user(user.id, user)
    end

    test "You cannot delete an account's root user", %{account: account, user: root} do
      user = insert(:user, account: account)
      role = insert(:role, account: account, permissions: %{users: true})
      insert(:role_binding, role: role, user: user)

      user = Core.Services.Rbac.preload(user)
      {:error, _} = Users.delete_user(root.id, user)
    end
  end

  describe "#update_publisher" do
    test "Users can update their own publisher" do
      user = insert(:user)
      publisher = insert(:publisher, owner: user)

      {:ok, updated} = Users.update_publisher(%{name: "publisher"}, user)

      assert updated.id == publisher.id
      assert updated.name == "publisher"
    end
  end

  describe "#login_method" do
    test "if the login method is passwordless, it will create a passwordless login record" do
      user = insert(:user, login_method: :passwordless)

      {:ok, %{login_method: :passwordless} = resp} = Users.login_method(user.email)

      refute Map.has_key?(resp, :token)

      assert_receive {:event, %PubSub.PasswordlessLoginCreated{item: item}}

      assert item.user_id == user.id
      assert item.token
      refute item.login_token_id
    end

    test "it ignores unverified sso domain mappings" do
      insert(:domain_mapping, domain: "example.com", enable_sso: true, workos_connection_id: "conn_id", verified: false)
      user = insert(:user, email: "someone@example.com")

      {:ok, %{login_method: :password}} = Users.login_method(user.email)
    end

    test "if the email is on an sso-enabled domain, it will return an sso login method" do
      insert(:domain_mapping, domain: "example.com", enable_sso: true, workos_connection_id: "conn_id")
      {:ok, %{login_method: :sso, authorize_url: url}} = Users.login_method("someone@example.com")

      assert is_binary(url)
    end

    test "if the user doesn't exist, it will return an error" do
      {:error, :not_found} = Users.login_method("some@email.com")
    end
  end

  describe "#login_user" do
    test "You can log in by password" do
      {:ok, user} = Users.create_user(%{
        name: "some user",
        email: "someone@example.com",
        password: "verystrongpassword"
      })

      {:ok, login} = Users.login_user(user.email, "verystrongpassword")

      assert login.id == user.id

      {:error, _} = Users.login_user(user.email, "incorrectpassword")
    end

    test "You cannot password login with a different login method" do
      {:ok, user} = Users.create_user(%{
        name: "some user",
        email: "someone@example.com",
        password: "verystrongpassword",
        login_method: :google
      })

      {:error, _} = Users.login_user(user.email, "verystrongpassword")
    end

    test "You cannot password login on an sso-enabled domain" do
      account = insert(:account)
      user = insert(:user,
        account: account,
        email: "someone@example.com",
        password_hash: Argon2.hash_pwd_salt("verystrongpassword")
      )
      insert(:domain_mapping, account: account, domain: "example.com", enable_sso: true, workos_connection_id: "conn_id")

      {:error, "your organization requires you to log in with sso"} = Users.login_user(user.email, "verystrongpassword")
    end
  end

  describe "#passwordless_login/1" do
    test "it will return the user if valid" do
      login = insert(:passwordless_login)

      {:ok, user} = Users.passwordless_login(login.token)

      assert user.id == login.user_id
      refute refetch(login)
    end

    test "it will not activate the login token of whoever requested the email" do
      token = insert(:login_token)
      login = insert(:passwordless_login, login_token: token, user: token.user)

      {:ok, _} = Users.passwordless_login(login.token)

      refute refetch(token).active
    end

    test "it will reject expired links" do
      login = insert(:passwordless_login, inserted_at: Timex.shift(Timex.now(), minutes: -16))

      {:error, :not_found} = Users.passwordless_login(login.token)
    end

    test "it will return an error if there is no login record" do
      {:error, _} = Users.passwordless_login("bogus")
    end
  end

  describe "#poll_login_token" do
    test "if the token is active, it will return the associated user" do
      token = insert(:login_token, active: true)

      {:ok, user} = Users.poll_login_token(token.token)

      assert user.id == token.user_id
    end

    test "if the token is inactive, it will error" do
      token = insert(:login_token)

      {:error, :inactive} = Users.poll_login_token(token.token)
    end

    test "if the token doesn't exist, it will error" do
      {:error, :not_found} = Users.poll_login_token("bogus")
    end

    test "if the token is expired, it will error" do
      token = insert(:login_token, active: true, inserted_at: Timex.shift(Timex.now(), minutes: -11))

      {:error, :not_found} = Users.poll_login_token(token.token)
    end
  end

  describe "#create_persisted_token/1" do
    test "A user can create a persisted token for themselves" do
      user = insert(:user)

      {:ok, %{plain_token: "plrl-" <> _ = plain, token: "sha256:" <> _ = hashed} = token} = Users.create_persisted_token(user)

      assert hashed == Core.Schema.TokenHash.hash(plain)
      assert token.user_id == user.id
      assert token.scopes == []
      assert Users.get_persisted_token(plain).id == token.id
      refute Users.get_persisted_token(hashed)
      refute refetch(token).plain_token
    end

    test "it can create scoped tokens" do
      user = insert(:user)

      {:ok, token} = Users.create_persisted_token(%{scopes: [%{api: "cluster.ping"}]}, user)

      assert Core.Schema.PersistedToken.apis(token) == ["cluster.ping"]
      {:error, _} = Users.from_token(token.plain_token)
    end

    test "it rejects unknown scopes" do
      user = insert(:user)

      {:error, %Ecto.Changeset{}} = Users.create_persisted_token(%{scopes: [%{api: "everything"}]}, user)
    end

    test "legacy plaintext tokens can still be looked up" do
      legacy = insert(:persisted_token)

      assert Users.get_persisted_token(legacy.token).id == legacy.id
      {:ok, %{id: id}} = Users.from_token(legacy.token)
      assert id == legacy.user_id
    end
  end

  describe "refresh token hashing" do
    test "new refresh tokens are hashed at rest and redeemable by their plaintext" do
      user = insert(:user)

      {:ok, %{plain_token: plain, token: "sha256:" <> _ = hashed} = rt} = Users.create_refresh_token(user)

      assert Users.get_refresh_token(plain).id == rt.id
      refute Users.get_refresh_token(hashed)
      {:ok, %{refresh_token: %{plain_token: new}}} = Users.authorize_refresh(plain)
      assert new != plain
    end
  end

  describe "#delete_persisted_token" do
    test "A user can delete their tokens" do
      user = insert(:user)
      token = insert(:persisted_token, user: user)

      {:ok, del} = Users.delete_persisted_token(token.id, user)

      assert del.id == token.id
      refute refetch(token)
    end

    test "Users cannot delete other's tokens" do
      user  = insert(:user)
      token = insert(:persisted_token)

      {:error, _} = Users.delete_persisted_token(token.id, user)
    end
  end

  describe "#upsert_webhook/2" do
    test "It can create a new webhook for a url" do
      user = insert(:user)
      url  = "https://www.example.com"

      {:ok, webhook} = Users.upsert_webhook(url, user)

      assert webhook.user_id == user.id
      assert webhook.url == url
      assert webhook.secret
    end

    test "It will echo an existing webhook" do
      %{user: user} = webhook = insert(:webhook)

      {:ok, upserted} = Users.upsert_webhook(webhook.url, user)

      assert upserted.secret == webhook.secret
      assert upserted.url == webhook.url
      assert upserted.user_id == user.id
    end
  end

  describe "#post_webhook/2" do
    test "pins the IP, preserves SNI and Host, and ignores redirects over IPv4 and IPv6" do
      subject_alt_name = {:Extension, {2, 5, 29, 17}, false, [dNSName: ~c"hooks.test"]}
      root = [key: {:rsa, 2048, 65537}, digest: :sha256]
      peer = Keyword.put(root, :extensions, [subject_alt_name])
      tls = :public_key.pkix_test_data(%{root: root, intermediates: [], peer: peer})

      # Trust the test CA only for this request, without changing the VM's trust store.
      stub(Mojito, :post, fn url, headers, body, opts ->
        opts = put_in(opts, [:transport_opts, :cacerts], tls[:cacerts])
        Mimic.call_original(Mojito, :post, [url, headers, body, opts])
      end)

      for {family, ip} <- [inet: {127, 0, 0, 1}, inet6: {0, 0, 0, 0, 0, 0, 0, 1}] do
        expect(Core.Firewall, :resolve, fn "hooks.test" -> {:ok, ip} end)
        opts = [family, :binary, ip: ip, active: false, packet: :line, cert: tls[:cert], key: tls[:key]]
        {listener, port} = listen_https(opts)
        {redirect, target_port} = listen_https(opts)
        location = URI.to_string(%URI{scheme: "https", host: to_string(:inet.ntoa(ip)), port: target_port})

        server = Task.async(fn ->
          {:ok, socket} = :ssl.transport_accept(listener, 5_000)
          {:ok, conn} = :ssl.handshake(socket, 5_000)
          {:ok, [sni_hostname: ~c"hooks.test"]} = :ssl.connection_information(conn, [:sni_hostname])
          [request | headers] = read_headers(conn)
          assert request == "POST /hook HTTP/1.1"
          assert "host: hooks.test:#{port}" in Enum.map(headers, &String.downcase/1)
          :ok = :ssl.send(conn, "HTTP/1.1 302 Found\r\nLocation: #{location}\r\nContent-Length: 0\r\n\r\n")
          :ssl.close(conn)
        end)

        webhook = build(:webhook, url: "https://hooks.test:#{port}/hook")
        assert {:ok, %{status_code: 302}} = Users.post_webhook(%{message: "ping"}, webhook)
        Task.await(server)
        assert {:error, :timeout} = :ssl.transport_accept(redirect, 100)
      end
    end

    defp listen_https(opts) do
      {:ok, listener} = :ssl.listen(0, opts)
      on_exit(fn -> :ssl.close(listener) end)
      {:ok, {_, port}} = :ssl.sockname(listener)
      {listener, port}
    end

    defp read_headers(conn) do
      case :ssl.recv(conn, 0, 5_000) do
        {:ok, "\r\n"} -> []
        {:ok, line} -> [String.trim(line) | read_headers(conn)]
      end
    end
  end

  describe "#create_reset_token/1" do
    test "it can create a pwd reset token" do
      user = insert(:user)

      {:ok, reset} = Users.create_reset_token(%{
        email: user.email,
        type: :password
      })

      assert reset.user.id == user.id
      assert reset.type == :password
      assert reset.external_id

      assert_receive {:event, %PubSub.ResetTokenCreated{item: ^reset}}
    end

    test "it will fail on invalid emails" do

      {:error, :not_found} = Users.create_reset_token(%{
        email: "invalid@email.com",
        type: :password
      })
    end
  end

  describe "#realize_reset_token/2" do
    test "it can realize a reset token" do
      token = insert(:reset_token)

      {:ok, user} = Users.realize_reset_token(token.external_id, %{password: "a long password"})

      assert user.id == token.user.id

      {:ok, _} = Users.check_password(user.email, "a long password")

      refute refetch(token)
    end

    test "it will not realize expired password reset tokens" do
      token = insert(:reset_token, inserted_at: Timex.shift(Timex.now(), hours: -2))

      assert_raise Ecto.NoResultsError, fn ->
        Users.realize_reset_token(token.external_id, %{password: "a long password"})
      end
    end

    test "email confirmation tokens outlive the password reset window" do
      user = insert(:user)
      token = insert(:reset_token, user: user, type: :email, inserted_at: Timex.shift(Timex.now(), days: -2))

      {:ok, confirmed} = Users.realize_reset_token(token.external_id, %{})

      assert confirmed.email_confirmed
    end

    test "password reset revokes persisted tokens and other reset links" do
      token = insert(:reset_token)
      other = insert(:reset_token, user: token.user)
      persisted = insert(:persisted_token, user: token.user)
      unrelated = insert(:persisted_token)

      {:ok, _} = Users.realize_reset_token(token.external_id, %{password: "a long password"})

      refute refetch(persisted)
      refute refetch(other)
      assert refetch(unrelated)
    end

    test "password reset wipes refresh tokens" do
      token = insert(:reset_token)
      insert(:refresh_token, user: token.user)
      insert(:refresh_token, user: token.user)

      {:ok, user} = Users.realize_reset_token(token.external_id, %{password: "a long password"})

      refute Core.Schema.RefreshToken.for_user(user.id) |> Core.Repo.exists?()
    end

    test "it will confirm an email for email tokens" do
      user = insert(:user)
      token = insert(:reset_token, type: :email, user: user)

      {:ok, reset} = Users.realize_reset_token(token.external_id, %{})

      assert reset.id == token.user.id
      assert reset.email_confirmed

      assert_receive {:event, %PubSub.EmailConfirmed{item: ^reset}}

      refute refetch(token)
    end
  end

  describe "#create_public_key/2" do
    test "it can create a public key for a user" do
      user = insert(:user)

      {:ok, key} = Users.create_public_key(%{content: "bogus key", name: "example"}, user)

      assert key.name == "example"
      assert key.user_id == user.id
      assert key.digest
    end
  end

  describe "#delete_public_key/2" do
    test "it can delete a user's public key" do
      user = insert(:user)
      key = insert(:public_key, user: user)

      {:ok, _} = Users.delete_public_key(key.id, user)

      refute refetch(key)
    end

    test "it cannot delete others' keys" do
      user = insert(:user)
      key = insert(:public_key)

      {:error, _} = Users.delete_public_key(key.id, user)
    end
  end

  describe "#device_login/0" do
    test "it will create a login token and print a url" do
      Core.Services.Audits.set_context(%Core.Schema.AuditContext{ip: "1.2.3.4", country: "US", city: "Boston"})
      {:ok, login} = Users.device_login()

       token = Users.get_login_token(login.device_token)
       assert token
       refute token.active
       assert token.ip == "1.2.3.4"
       assert token.city == "Boston"

       assert is_binary(login.login_url)
    end
  end

  describe "#activate_login_token/2" do
    test "it will set the login token to active" do
      token = insert(:login_token, user: nil)
      user  = insert(:user)

      {:ok, active} = Users.activate_login_token(token.token, user)

      assert active.active
      assert active.user_id == user.id
    end

    test "it will not rebind a token another user already approved" do
      token = insert(:login_token, active: true)

      {:error, :not_found} = Users.activate_login_token(token.token, insert(:user))
    end

    test "only the first of two approvals binds the token" do
      token = insert(:login_token, user: nil)
      first = insert(:user)

      {:ok, _} = Users.activate_login_token(token.token, first)
      {:error, :not_found} = Users.activate_login_token(token.token, insert(:user))

      assert refetch(token).user_id == first.id
    end

    test "it will not activate expired tokens" do
      token = insert(:login_token, user: nil, inserted_at: Timex.shift(Timex.now(), minutes: -11))

      {:error, :not_found} = Users.activate_login_token(token.token, insert(:user))
    end
  end

  describe "#get_eab_key/3" do
    test "it will generate and persist an eab keypair for a user" do
      user = insert(:user)
      expect(HTTPoison, :post, fn _, _, _, _ ->
        {:ok, %{status_code: 200, body: Jason.encode!(%{
          success: 1,
          eab_kid: "abc",
          eab_hmac_key: "123"
        })}}
      end)

      {:ok, eab} = Users.get_eab_key("cluster", :aws, user)

      assert eab.cluster == "cluster"
      assert eab.provider == :aws
      assert eab.user_id == user.id
      assert eab.key_id == "abc"
      assert eab.hmac_key == "123"
    end
  end

  describe "#delete_eab_key/2" do
    test "a user can delete their eab creds" do
      user = insert(:user)
      eab = insert(:eab_credential, user: user)

      {:ok, _} = Users.delete_eab_key(eab.id, user)

      refute refetch(eab)
    end
  end

  describe "#bootstrap_user/2" do
    test "it will create new users and set login method" do
      {:ok, user} = Users.bootstrap_user(:google, %{email: "someone@gmail.com", name: "New User"})

      assert user.email == "someone@gmail.com"
      assert user.name == "New User"
      assert user.login_method == :google
    end

    test "it will update login method for existing users" do
      user = insert(:user, login_method: :google)

      {:ok, upd} = Users.bootstrap_user(:google, %{email: user.email})

      assert upd.id == user.id
      assert upd.login_method == :google
    end

    test "it will not allow logins w/o correct login method set" do
      user = insert(:user)

      {:error, _} = Users.bootstrap_user(:google, %{email: user.email})
    end

    test "it will allow sso logins w/ whatever login method set" do
      user = insert(:user)

      {:ok, upd} = Users.bootstrap_user(:sso, %{email: user.email})

      assert upd.id == user.id
    end

    test "it will create new users on sso-enabled domains via sso" do
      account = insert(:account)
      insert(:domain_mapping, account: account, domain: "example.com", enable_sso: true, workos_connection_id: "conn_id")

      {:ok, user} = Users.bootstrap_user(:sso, %{email: "someone@example.com", name: "New User"})

      assert user.email == "someone@example.com"
      assert user.account_id == account.id
    end

    test "it will not create new users on sso-enabled domains via oauth" do
      insert(:domain_mapping, domain: "example.com", enable_sso: true, workos_connection_id: "conn_id")

      {:error, _} = Users.bootstrap_user(:google, %{email: "someone@example.com", name: "New User"})

      refute Users.get_user_by_email("someone@example.com")
    end

    test "it will not log in existing users on sso-enabled domains via oauth" do
      user = insert(:user, email: "someone@example.com", login_method: :google)
      insert(:domain_mapping, domain: "example.com", enable_sso: true, workos_connection_id: "conn_id")

      {:error, _} = Users.bootstrap_user(:google, %{email: user.email})
    end
  end

  describe "#create_trust_relationship" do
    test "a user can create a new trust relationship w/ an oidc provider" do
      user = insert(:user)

      {:ok, trust} = Users.create_trust_relationship(%{
        issuer: "https://token.actions.githubusercontent.com",
        trust: "pluralsh/.*:refs/heads/master:.*"
      }, user)

      assert trust.user_id == user.id
      assert trust.issuer == "https://token.actions.githubusercontent.com"
      assert trust.trust == "pluralsh/.*:refs/heads/master:.*"
    end
  end

  describe "#delete_trust_relationship/2" do
    test "a user can delete their trust relationship" do
      user = insert(:user)
      trust = insert(:oidc_trust_relationship, user: user)

      {:ok, deleted} = Users.delete_trust_relationship(trust.id, user)

      assert deleted.id == trust.id
      refute refetch(trust)
    end
  end

  describe "#oidc_token/3" do
    test "it can generate an oidc token from trusted claims" do
      user = insert(:user)
      insert(:oidc_trust_relationship,
        user: user,
        issuer: "https://token.actions.githubusercontent.com",
        trust: "repo:pluralsh/plural:ref:refs/tags/v.*"
      )

      {:ok, _, _} = Users.oidc_token(%{
        "iss" => "https://token.actions.githubusercontent.com",
        "sub" => "repo:pluralsh/plural:ref:refs/tags/v0.10.46",
      }, user.email)
    end

    test "trusts must match the whole subject" do
      user = insert(:user)
      insert(:oidc_trust_relationship,
        user: user,
        issuer: "https://token.actions.githubusercontent.com",
        trust: "pluralsh/.*:ref:refs/heads/master"
      )

      {:error, _} = Users.oidc_token(%{
        "iss" => "https://token.actions.githubusercontent.com",
        "sub" => "repo:evil-pluralsh/plural:ref:refs/heads/master",
      }, user.email)
    end

    test "it will fail if no claims are trusted" do
      user = insert(:user)
      insert(:oidc_trust_relationship,
        user: user,
        issuer: "https://token.actions.githubusercontent.com",
        trust: "pluralsh/.*:ref:refs/heads/master"
      )

      {:error, _} = Users.oidc_token(%{
        "iss" => "https://token.actions.githubusercontent.com",
        "sub" => "repo:pluralsh/plural:ref:refs/heads/some-pr",
      }, user.email)
    end
  end

  describe "#validate_oidc_claims/2" do
    setup do
      now = Timex.to_unix(Timex.now())
      {:ok, claims: %{
        "iss" => "https://token.actions.githubusercontent.com",
        "sub" => "repo:pluralsh/plural:ref:refs/heads/master",
        "aud" => "plural",
        "repository_owner" => "pluralsh",
        "iat" => now - 10,
        "nbf" => now - 10,
        "exp" => now + 300
      }}
    end

    test "it accepts fresh tokens for a plural audience", %{claims: claims} do
      :ok = Users.validate_oidc_claims(:github_actions, claims)
    end

    test "it accepts github's default audience for the repository owner", %{claims: claims} do
      :ok = Users.validate_oidc_claims(:github_actions, %{claims | "aud" => "https://github.com/pluralsh"})
      {:error, _} = Users.validate_oidc_claims(:github_actions, %{claims | "aud" => "https://github.com/someone-else"})
    end

    test "it rejects expired or missing exp claims", %{claims: claims} do
      {:error, "id token is expired"} = Users.validate_oidc_claims(:github_actions, %{claims | "exp" => claims["iat"] - 600})
      {:error, "id token is expired"} = Users.validate_oidc_claims(:github_actions, Map.delete(claims, "exp"))
    end

    test "it rejects tokens that aren't valid yet", %{claims: claims} do
      {:error, _} = Users.validate_oidc_claims(:github_actions, %{claims | "nbf" => claims["exp"] + 600})
    end

    test "it rejects tokens for other audiences or issuers", %{claims: claims} do
      {:error, "invalid id token audience"} = Users.validate_oidc_claims(:github_actions, %{claims | "aud" => "sts.amazonaws.com"})
      {:error, "invalid id token issuer"} = Users.validate_oidc_claims(:github_actions, %{claims | "iss" => "https://evil.example.com"})
    end
  end

  describe "#backfill_providers/0" do
    test "it will set providers based on terraform installations" do
      user = insert(:user)
      insert(:terraform_installation,
        installation: build(:installation, user: user),
        version: build(:version, dependencies: %{providers: [:gcp]})
      )

      user2 = insert(:user)
      insert(:terraform_installation,
        installation: build(:installation, user: user2),
        version: build(:version, dependencies: %{providers: [:aws]})
      )

      user3 = insert(:user)

      Users.backfill_providers()

      assert refetch(user).provider == :gcp
      assert refetch(user2).provider == :aws
      refute refetch(user3).provider
    end
  end

  describe "#destroy_cluster/2" do
    test "it can destroy all records created by the cluster" do
      me = self()
      user = insert(:user, provider: :aws)
      domain = insert(:dns_domain)
      records = insert_list(3, :dns_record, provider: :aws, cluster: "cluster", creator: user, domain: domain)
      insert(:dns_record, provider: :gcp, domain: domain, creator: user)
      q = insert(:upgrade_queue, name: "cluster", user: user)
      c = insert(:cluster, name: "cluster", provider: :aws, owner: user, account: user.account)

      expect(Core.Conduit.Broker, :publish, 3, fn %{body: r}, :cluster -> send(me, {:record, r}) end)

      :ok = Users.destroy_cluster(%{name: "cluster", domain: domain.name, provider: :aws}, user)

      for %{id: id} <- records,
        do: assert_receive {:record, %{id: ^id}}

      refute refetch(q)
      refute refetch(c)
    end
  end

  describe "google auth enforcement" do
    setup do
      account = insert(:account, enforce_google_auth: true)
      insert(:domain_mapping, account: account, domain: "acme.com", enable_sso: true, workos_connection_id: "conn_id")
      [account: account]
    end

    test "password users off the sso domain are switched to google on their first google login", %{account: account} do
      user = insert(:user, account: account, email: "switch@gmail.com", login_method: :password)

      {:ok, upd} = Users.bootstrap_user(:google, %{email: user.email})
      assert upd.id == user.id
      assert upd.login_method == :google
    end

    test "switching to google still honors domain mapping enforcement", %{account: account} do
      {:ok, _} = update_record(account, %{enforce_domain_mappings: true})
      user = insert(:user, account: account, email: "outsider@gmail.com", login_method: :password)

      {:error, "your organization only allows logins from users with an email on its verified domains"} =
        Users.bootstrap_user(:google, %{email: user.email})
      assert refetch(user).login_method == :password
    end

    test "users off the sso domain must use google", %{account: account} do
      user = insert(:user, account: account, email: "o@gmail.com", login_method: :password)
      {:error, "your organization requires you to log in with google"} = Core.Services.Accounts.allow_domain_login(user)
      :ok = Core.Services.Accounts.allow_domain_login(%{user | login_method: :google})
    end

    test "users on the sso domain are unaffected", %{account: account} do
      user = insert(:user, account: account, email: "m@acme.com")
      :ok = Core.Services.Accounts.allow_domain_login(user)
    end

    test "nothing is enforced unless opted in", %{account: account} do
      {:ok, _} = update_record(account, %{enforce_google_auth: false})
      user = insert(:user, account: account, email: "o@gmail.com")
      :ok = Core.Services.Accounts.allow_domain_login(user)
    end
  end

  describe "google auth enforcement without domain mappings" do
    test "every member must use google" do
      account = insert(:account, enforce_google_auth: true)
      user = insert(:user, account: account, email: "o@gmail.com", login_method: :password)

      {:error, "your organization requires you to log in with google"} = Core.Services.Accounts.allow_domain_login(user)
      :ok = Core.Services.Accounts.allow_domain_login(%{user | login_method: :google})
      :ok = Core.Services.Accounts.allow_domain_login(%{user | service_account: true})
    end

    test "password users are switched to google on their first google login" do
      account = insert(:account, enforce_google_auth: true)
      user = insert(:user, account: account, email: "switch@gmail.com", login_method: :password)

      {:ok, upd} = Users.bootstrap_user(:google, %{email: user.email})
      assert upd.login_method == :google
    end

    test "admins can enable it, as long as they are logged in with google" do
      account = insert(:account)
      google = insert(:user, account: account, login_method: :google, roles: %{admin: true})
      password = insert(:user, account: account, login_method: :password, roles: %{admin: true})

      {:error, _} = Core.Services.Accounts.update_account(%{enforce_google_auth: true}, password)
      {:ok, %{enforce_google_auth: true}} = Core.Services.Accounts.update_account(%{enforce_google_auth: true}, google)
    end
  end

  describe "domain mapping enforcement" do
    @error "your organization only allows logins from users with an email on its verified domains"

    setup do
      account = insert(:account, enforce_domain_mappings: true)
      insert(:domain_mapping, account: account, domain: "acme.com", enable_sso: true, workos_connection_id: "conn_id")
      insert(:domain_mapping, account: account, domain: "acme.io")
      pwd = Argon2.hash_pwd_salt("verystrongpassword")
      outsider = insert(:user, account: account, email: "outsider@gmail.com", password_hash: pwd)
      member = insert(:user, account: account, email: "member@ACME.io", password_hash: pwd)

      [account: account, outsider: outsider, member: member]
    end

    test "password logins are rejected for users off the account's domains", %{outsider: outsider} do
      {:error, @error} = Users.check_password(outsider.email, "verystrongpassword")
    end

    test "a wrong password doesn't reveal enforcement", %{outsider: outsider} do
      {:error, "invalid password"} = Users.check_password(outsider.email, "wrongpassword")
    end

    test "password logins succeed for users on a verified account domain", %{member: member} do
      {:ok, %{id: id}} = Users.check_password(member.email, "verystrongpassword")
      assert id == member.id
    end

    test "nothing is enforced unless the account opts in", %{account: account, outsider: outsider} do
      {:ok, _} = update_record(account, %{enforce_domain_mappings: false})

      {:ok, _} = Users.check_password(outsider.email, "verystrongpassword")
    end

    test "nothing is enforced without a verified sso-enabled mapping", %{account: account, outsider: outsider} do
      Core.Schema.DomainMapping.for_account(account.id)
      |> Core.Repo.update_all(set: [enable_sso: false])

      {:ok, _} = Users.check_password(outsider.email, "verystrongpassword")

      Core.Schema.DomainMapping.for_account(account.id)
      |> Core.Repo.update_all(set: [enable_sso: true, verified: false])

      {:ok, _} = Users.check_password(outsider.email, "verystrongpassword")
    end

    test "unverified mappings don't admit users", %{account: account} do
      insert(:domain_mapping, account: account, domain: "claimed.com", verified: false)
      user = insert(:user,
        account: account,
        email: "someone@claimed.com",
        password_hash: Argon2.hash_pwd_salt("verystrongpassword")
      )

      {:error, @error} = Users.check_password(user.email, "verystrongpassword")
    end

    test "other accounts are unaffected" do
      user = insert(:user, email: "someone@gmail.com", password_hash: Argon2.hash_pwd_salt("verystrongpassword"))

      {:ok, _} = Users.check_password(user.email, "verystrongpassword")
    end

    test "passwordless logins are rejected", %{outsider: outsider, member: member} do
      {:ok, outsider} = update_record(outsider, %{login_method: :passwordless})
      {:error, @error} = Users.login_method(outsider.email)
      refute Core.Repo.get_by(Core.Schema.PasswordlessLogin, user_id: outsider.id)

      login = insert(:passwordless_login, user: outsider)
      {:error, @error} = Users.passwordless_login(login.token)

      login = insert(:passwordless_login, user: member)
      {:ok, %{id: id}} = Users.passwordless_login(login.token)
      assert id == member.id
    end

    test "refresh tokens can't be redeemed", %{outsider: outsider, member: member} do
      token = insert(:refresh_token, user: outsider)
      {:error, @error} = Users.authorize_refresh(token.token)

      token = insert(:refresh_token, user: member)
      {:ok, _} = Users.authorize_refresh(token.token)
    end

    test "device login tokens can't be redeemed", %{outsider: outsider, member: member} do
      token = insert(:login_token, user: outsider, active: true)
      {:error, @error} = Users.poll_login_token(token.token)

      token = insert(:login_token, user: member, active: true)
      {:ok, _} = Users.poll_login_token(token.token)
    end

    test "oauth and sso logins are rejected for existing users", %{outsider: outsider} do
      {:ok, outsider} = update_record(outsider, %{login_method: :google})

      {:error, @error} = Users.bootstrap_user(:google, %{email: outsider.email})
      {:error, @error} = Users.bootstrap_user(:sso, %{email: outsider.email})
    end

    test "sso logins succeed for users on the sso domain", %{account: account} do
      user = insert(:user, account: account, email: "someone@acme.com")

      {:ok, %{id: id}} = Users.bootstrap_user(:sso, %{email: user.email})
      assert id == user.id
    end

    test "oidc trust relationships can't mint tokens", %{outsider: outsider, member: member} do
      claims = %{
        "iss" => "https://token.actions.githubusercontent.com",
        "sub" => "repo:pluralsh/plural:ref:refs/heads/master",
      }

      for user <- [outsider, member] do
        insert(:oidc_trust_relationship,
          user: user,
          issuer: claims["iss"],
          trust: "repo:pluralsh/plural:ref:refs/heads/master"
        )
      end

      {:error, @error} = Users.oidc_token(claims, outsider.email)
      {:error, "untrusted claims for oidc handshake"} = Users.oidc_token(%{claims | "sub" => "repo:evil/plural:ref:refs/heads/master"}, outsider.email)
      {:ok, _, _} = Users.oidc_token(claims, member.email)
    end

    test "service accounts are exempt", %{account: account} do
      sa = insert(:user, account: account, email: "sa@gmail.com", service_account: true)

      :ok = Core.Services.Accounts.allow_domain_login(sa)
    end
  end
end
