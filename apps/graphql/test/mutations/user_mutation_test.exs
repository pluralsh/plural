defmodule GraphQl.UserMutationTest do
  use Core.SchemaCase, async: true
  import GraphQl.TestHelpers
  alias Core.Services.Users
  use Mimic

  describe "login" do
    test "A user can log in with a password" do
      {:ok, user} = Users.create_user(%{
        name: "Michael Guarino",
        email: "mjg@plural.sh",
        password: "super strong password"
      })

      {:ok, %{data: %{"login" => found}}} = run_query("""
        mutation Login($email: String!, $password: String!, $captcha: String!) {
          login(email: $email, password: $password, captcha: $captcha) {
            id
            jwt
            refreshToken { id token }
          }
        }
      """, %{
        "email" => "mjg@plural.sh",
        "password" => "super strong password",
        "captcha" => "valid_response"
      }, %{origin: "https://app.plural.sh"})

      assert found["id"] == user.id
      assert found["jwt"]
      assert found["refreshToken"]["token"]
      assert Core.Schema.RefreshToken.for_user(user.id) |> Core.Repo.exists?()
    end

    test "it will validate captchas" do
      {:ok, user} = Users.create_user(%{
        name: "Michael Guarino",
        email: "mjg@plural.sh",
        password: "super strong password"
      })

      {:ok, %{data: %{"login" => found}}} = run_query("""
        mutation Login($email: String!, $password: String!, $captcha: String!) {
          login(email: $email, password: $password, captcha: $captcha) {
            id
            jwt
          }
        }
      """, %{
        "email" => "mjg@plural.sh",
        "password" => "super strong password",
        "captcha" => "valid_response"
      }, %{origin: "https://app.plural.sh"})

      assert found["id"] == user.id
      assert found["jwt"]
    end

    test "it will fail on invalid captchas" do
      {:ok, _} = Users.create_user(%{
        name: "Michael Guarino",
        email: "mjg@plural.sh",
        password: "super strong password"
      })

      {:ok, %{errors: [_ | _]}} = run_query("""
        mutation Login($email: String!, $password: String!, $captcha: String!) {
          login(email: $email, password: $password, captcha: $captcha) {
            id
            jwt
          }
        }
      """, %{
        "email" => "mjg@plural.sh",
        "password" => "super strong password",
        "captcha" => "invalid_response"
      }, %{origin: "https://app.plural.sh"})
    end

    test "invalid origins fail" do
      {:ok, _} = Users.create_user(%{
        name: "Michael Guarino",
        email: "mjg@plural.sh",
        password: "super strong password"
      })

      {:ok, %{errors: [_ | _]}} = run_query("""
        mutation Login($email: String!, $password: String!) {
          login(email: $email, password: $password) {
            id
            jwt
          }
        }
      """, %{"email" => "mjg@plural.sh", "password" => "super strong password"}, %{origin: "https://notapp.plural.sh"})
    end

    test "Incorrect passwords fail" do
      {:ok, _} = Users.create_user(%{
        name: "Michael Guarino",
        email: "mjg@plural.sh",
        password: "super strong password"
      })

      {:ok, %{errors: [_ | _]}} = run_query("""
        mutation Login($email: String!, $password: String!) {
          login(email: $email, password: $password) {
            id
          }
        }
      """, %{"email" => "mjg@plural.sh", "password" => "incorrect password"})
    end

    test "it will not approve device tokens without explicit consent" do
      {:ok, user} = Users.create_user(%{
        name: "Michael Guarino",
        email: "mjg@plural.sh",
        password: "super strong password"
      })
      token = insert(:login_token, user: nil)

      {:ok, %{data: %{"login" => found}}} = run_query("""
        mutation Login($email: String!, $password: String!, $deviceToken: String, $captcha: String!) {
          login(email: $email, password: $password, deviceToken: $deviceToken, captcha: $captcha) {
            id
            jwt
          }
        }
      """, %{
        "email" => "mjg@plural.sh",
        "password" => "super strong password",
        "deviceToken" => token.token,
        "captcha" => "valid_response"
      })

      assert found["id"] == user.id
      refute refetch(token).active
    end
  end

  describe "logout" do
    test "it wipes refresh tokens for the current user" do
      user = insert(:user)
      insert(:refresh_token, user: user)
      insert(:refresh_token, user: user)

      {:ok, %{data: %{"logout" => logged_out}}} = run_query("""
        mutation {
          logout { id }
        }
      """, %{}, %{current_user: user})

      assert logged_out["id"] == user.id
      refute Core.Schema.RefreshToken.for_user(user.id) |> Core.Repo.exists?()
    end
  end

  describe "passwordlessLogin" do
    test "it will login based on a pwdless login token" do
      login = insert(:passwordless_login)

      {:ok, %{data: %{"passwordlessLogin" => user}}} = run_query("""
        mutation Login($token: String!) {
          passwordlessLogin(token: $token) { id jwt }
        }
      """, %{"token" => login.token})

      assert user["id"] == login.user_id
      assert user["jwt"]
    end
  end

  describe "loginToken" do
    test "it can poll a user's login token" do
      token = insert(:login_token, active: true)

      {:ok, %{data: %{"loginToken" => user}}} = run_query("""
        mutation Poll($token: String!) {
          loginToken(token: $token) { id jwt }
        }
      """, %{"token" => token.token})

      assert user["id"] == token.user.id
      assert user["jwt"]
    end

    test "it will not approve ancillary device tokens" do
      token = insert(:login_token, active: true)
      device = insert(:login_token, user: nil)

      {:ok, %{data: %{"loginToken" => user}}} = run_query("""
        mutation Poll($token: String!, $deviceToken: String) {
          loginToken(token: $token, deviceToken: $deviceToken) { id jwt }
        }
      """, %{"token" => token.token, "deviceToken" => device.token})

      assert user["id"] == token.user.id
      assert user["jwt"]

      refute refetch(device).active
    end
  end

  describe "signup" do
    test "it can create a new user" do
      token = insert(:login_token, user: nil)
      {:ok, %{data: %{"signup" => signup}}} = run_query("""
        mutation Signup($attributes: UserAttributes!, $deviceToken: String) {
          signup(attributes: $attributes, deviceToken: $deviceToken) {
            id name email jwt
          }
        }
      """, %{
        "attributes" => %{
          "email" => "mjg@plural.sh",
          "password" => "super strong password",
          "name" => "Michael Guarino"
        },
        "deviceToken" => token.token
      }, %{origin: "https://app.plural.sh"})

      assert signup["id"]
      assert signup["name"] == "Michael Guarino"
      assert signup["email"] == "mjg@plural.sh"
      assert signup["jwt"]

      refute refetch(token).active
    end

    test "incorrect origins fail" do
      token = insert(:login_token)
      {:ok, %{errors: [_ | _]}} = run_query("""
        mutation Signup($attributes: UserAttributes!, $deviceToken: String) {
          signup(attributes: $attributes, deviceToken: $deviceToken) {
            id name email jwt
          }
        }
      """, %{
        "attributes" => %{
          "email" => "mjg@plural.sh",
          "password" => "super strong password",
          "name" => "Michael Guarino"
        },
        "deviceToken" => token.token
      }, %{origin: "https://notapp.plural.sh"})
    end

    test "it can set account name" do
      {:ok, %{data: %{"signup" => signup}}} = run_query("""
        mutation Signup($attributes: UserAttributes!, $account: AccountAttributes!) {
          signup(attributes: $attributes, account: $account) {
            id
            name
            email
            jwt
            account { name }
          }
        }
      """, %{"attributes" => %{
        "email" => "mjg@plural.sh",
        "password" => "super strong password",
        "name" => "Michael Guarino"
      }, "account" => %{"name" => "account"}})

      assert signup["id"]
      assert signup["name"] == "Michael Guarino"
      assert signup["email"] == "mjg@plural.sh"
      assert signup["jwt"]
      assert signup["account"]["name"] == "account"
    end

    test "it will not grant admin on signup" do
      Core.Services.Audits.set_context(%Core.Schema.AuditContext{ip: "10.0.0.1"})
      account = insert(:account)
      insert(:domain_mapping, account: account, domain: "example.com")

      {:ok, %{data: %{"signup" => signup}}} = run_query("""
        mutation Signup($attributes: UserAttributes!) {
          signup(attributes: $attributes) { id }
        }
      """, %{"attributes" => %{
        "email" => "someone@example.com",
        "password" => "super strong password",
        "name" => "Some User",
        "roles" => %{"admin" => true}
      }})

      user = Core.Services.Users.get_user!(signup["id"])
      assert user.account_id == account.id
      refute user.roles && user.roles.admin
    end

    test "it will not sign up users on sso-enabled domains" do
      Core.Services.Audits.set_context(%Core.Schema.AuditContext{ip: "10.0.0.2"})
      insert(:domain_mapping, domain: "example.com", enable_sso: true, workos_connection_id: "conn_id")

      {:ok, %{errors: [%{message: "your organization requires you to log in with sso"}]}} = run_query("""
        mutation Signup($attributes: UserAttributes!) {
          signup(attributes: $attributes) { id }
        }
      """, %{"attributes" => %{
        "email" => "someone@example.com",
        "password" => "super strong password",
        "name" => "Some User"
      }})

      refute Core.Services.Users.get_user_by_email("someone@example.com")
    end

    test "it can create a user by invite" do
      invite = insert(:invite, email: "mjg@plural.sh")
      {:ok, %{data: %{"signup" => signup}}} = run_query("""
        mutation Signup($attributes: UserAttributes!, $id: String) {
          signup(attributes: $attributes, inviteId: $id) {
            id name email jwt
          }
        }
      """, %{"attributes" => %{
        "email" => "mjg@plural.sh",
        "password" => "super strong password",
        "name" => "Michael Guarino"
      }, "id" => invite.secure_id})

      assert signup["id"]
      assert signup["name"] == "Michael Guarino"
      assert signup["email"] == "mjg@plural.sh"
      assert signup["jwt"]
    end

    test "it cannot sign up as a user that already exists by invite" do
      Core.Services.Audits.set_context(%Core.Schema.AuditContext{ip: "10.0.0.3"})
      victim = insert(:user, email: "victim@example.com")
      invite = insert(:invite, email: victim.email)

      {:ok, %{errors: [%{message: "log in as " <> _}]}} = run_query("""
        mutation Signup($attributes: UserAttributes!, $id: String) {
          signup(attributes: $attributes, inviteId: $id) { id jwt }
        }
      """, %{"attributes" => %{
        "password" => "attackers long password",
        "name" => "Attacker"
      }, "id" => invite.secure_id})

      found = refetch(victim)
      assert found.account_id == victim.account_id
      assert found.name == victim.name
    end
  end

  describe "updateUser" do
    test "Users can update themselves" do
      {:ok, user} = Users.create_user(%{
        name: "Michael Guarino",
        email: "mjg@plural.sh",
        password: "super strong password"
      })

      {:ok, %{data: %{"updateUser" => updated}}} = run_query("""
        mutation UpdateUser($name: String, $loginMethod: LoginMethod) {
          updateUser(attributes: {name: $name, loginMethod: $loginMethod}) {
            id
            name
            loginMethod
          }
        }
      """, %{"name" => "Updated User", "loginMethod" => "GOOGLE"}, %{current_user: user})

      assert updated["id"] == user.id
      assert updated["name"] == "Updated User"
      assert updated["loginMethod"] == "GOOGLE"
    end

    test "it will block invalid avatar urls" do
      {:ok, user} = Users.create_user(%{
        name: "Michael Guarino",
        email: "mjg@plural.sh",
        password: "super strong password"
      })

      {:ok, %{errors: [_ | _]}} = run_query("""
        mutation UpdateUser($avatar: UploadOrUrl) {
          updateUser(attributes: {avatar: $avatar}) {
            id
          }
        }
      """, %{"avatar" => "https://10.0.1.0/hacking"}, %{current_user: user})
    end
  end

  describe "createPublisher" do
    test "A user can create a publisher" do
      user = insert(:user)

      {:ok, %{data: %{"createPublisher" => publisher}}} = run_query("""
        mutation CreatePublisher($attrs: PublisherAttributes!) {
          createPublisher(attributes: $attrs) {
            id
            name
            owner {
              id
            }
          }
        }
      """, %{"attrs" => %{"name" => "my publisher"}}, %{current_user: user})

      assert publisher["id"]
      assert publisher["name"] == "my publisher"
      assert publisher["owner"]["id"] == user.id
    end
  end

  describe "updatePublisher" do
    test "A user can update their publisher" do
      %{owner: user} = pub = insert(:publisher)

      {:ok, %{data: %{"updatePublisher" => update}}} = run_query("""
        mutation UpdatePublisher($name: String) {
          updatePublisher(attributes: {name: $name}) {
            id
            name
          }
        }
      """, %{"name" => "updated publisher"}, %{current_user: user})

      assert update["id"] == pub.id
      assert update["name"] == "updated publisher"
    end
  end

  describe "createToken" do
    test "A user can create a token for themself" do
      user = insert(:user)

      {:ok, %{data: %{"createToken" => token}}} = run_query("""
        mutation {
          createToken {
            id
            token
          }
        }
      """, %{}, %{current_user: user})

      assert token["id"]
      assert token["token"]
    end

    test "a null scopes argument creates a full access token" do
      user = insert(:user)

      {:ok, %{data: %{"createToken" => token}}} = run_query("""
        mutation Create($scopes: [AccessTokenScopeAttributes]) {
          createToken(scopes: $scopes) { id token scopes { api } }
        }
      """, %{"scopes" => nil}, %{current_user: user})

      assert token["token"]
      assert token["scopes"] == []
    end

    test "tokens can be scoped, and their plaintext is only readable on creation" do
      user = insert(:user)

      {:ok, %{data: %{"createToken" => token}}} = run_query("""
        mutation {
          createToken(scopes: [{api: CLUSTER_PING}]) {
            id
            token
            scopes { api }
          }
        }
      """, %{}, %{current_user: user})

      assert "plrl-" <> _ = token["token"]
      assert token["scopes"] == [%{"api" => "cluster.ping"}]

      {:ok, %{data: %{"token" => found}}} = run_query("""
        query Token($id: ID!) {
          token(id: $id) { id token }
        }
      """, %{"id" => token["id"]}, %{current_user: user})

      assert found["id"] == token["id"]
      refute found["token"]
    end
  end

  describe "deleteToken" do
    test "A user can delete a persisted token" do
      user = insert(:user)
      token = insert(:persisted_token, user: user)

      {:ok, %{data: %{"deleteToken" => deleted}}} = run_query("""
        mutation DeleteToken($id: ID!) {
          deleteToken(id: $id) {
            id
          }
        }
      """, %{"id" => token.id}, %{current_user: user})

      assert deleted["id"] == token.id
    end
  end

  describe "createWebhook" do
    test "A user can create a webhook" do
      user = insert(:user)

      {:ok, %{data: %{"createWebhook" => created}}} = run_query("""
        mutation createWebhook($url: String!) {
          createWebhook(attributes: {url: $url}) {
            id
            url
          }
        }
      """, %{"url" => "https://example.com"}, %{current_user: user})

      assert created["url"] == "https://example.com"
    end
  end

  describe "pingWebhook" do
    @ping ~S|mutation Ping($id: ID!) { pingWebhook(repo: "repo", id: $id) }|

    test "pins the public address for the signed POST and returns only a success flag" do
      webhook = insert(:webhook, url: "http://hooks.test:8443/hook?format=json")
      expect(DNS, :resolve, fn "hooks.test", :a, _, _ -> {:ok, [~c"alias.test", {1, 1, 1, 1}]} end)
      expect(DNS, :resolve, fn "hooks.test", :aaaa, _, _ -> {:error, :not_found} end)
      expect(Mojito, :post, fn url, headers, payload, opts ->
        assert url == "https://1.1.1.1:8443/hook?format=json"
        assert opts[:hostname] == "hooks.test"
        assert opts[:pool] == false
        assert Jason.decode!(payload) == %{"repository" => "repo", "message" => "webhook ping"}
        assert {"x-watchman-signature", "sha1=" <> _} = List.keyfind(headers, "x-watchman-signature", 0)
        {:ok, %Mojito.Response{status_code: 201, body: "private", headers: [{"x-private", "value"}]}}
      end)

      assert {:ok, %{data: %{"pingWebhook" => true}}} =
        run_query(@ping, %{"id" => webhook.id}, %{current_user: webhook.user})
    end

    test "returns false for redirects, HTTP failures and transport errors" do
      webhook = insert(:webhook, url: "https://1.1.1.1/hook")
      for result <- [
        {:ok, %Mojito.Response{status_code: 302, headers: [{"location", "https://localhost"}]}},
        {:ok, %Mojito.Response{status_code: 500, body: "private"}},
        {:error, %Mojito.Error{message: "private"}}
      ] do
        expect(Mojito, :post, fn _, _, _, _ -> result end)
        assert {:ok, %{data: %{"pingWebhook" => false}}} =
          run_query(@ping, %{"id" => webhook.id}, %{current_user: webhook.user})
      end
    end

    test "rejects unsafe stored destinations before sending any request" do
      expect(DNS, :resolve, fn "hooks.test", :a, _, _ -> {:ok, [{169, 254, 169, 254}]} end)
      expect(DNS, :resolve, fn "hooks.test", :aaaa, _, _ -> {:error, :not_found} end)
      reject(&Mojito.post/4)

      for url <- ~w(https://hooks.test https://127.0.0.1 https://[::1] https://user@1.1.1.1 https://1.1.1.1:0) do
        webhook = insert(:webhook, url: url)
        assert {:ok, %{data: %{"pingWebhook" => false}}} =
          run_query(@ping, %{"id" => webhook.id}, %{current_user: webhook.user})
      end
    end

    test "cannot ping another user's webhook" do
      webhook = insert(:webhook, url: "https://1.1.1.1/hook")
      reject(&Mojito.post/4)

      assert {:ok, %{data: %{"pingWebhook" => false}}} =
        run_query(@ping, %{"id" => webhook.id}, %{current_user: insert(:user)})
    end
  end

  describe "externalToken" do
    test "it will issue a limited token for the user" do
      user = insert(:user)
      {:ok, %{data: %{"externalToken" => token}}} = run_query("""
        mutation { externalToken }
      """, %{}, %{current_user: user})

      {:ok, found, _} = Core.Guardian.resource_from_token(token)

      assert found.id == user.id
      assert found.external
    end
  end

  describe "createResetToken" do
    test "it will create a reset token for a user" do
      user = insert(:user)

      {:ok, %{data: %{"createResetToken" => token}}} = run_query("""
        mutation Create($attrs: ResetTokenAttributes!) {
          createResetToken(attributes: $attrs)
        }
      """, %{"attrs" => %{"email" => user.email, "type" => "PASSWORD"}})

      assert token
    end
  end

  describe "realizeResetToken" do
    test "it will realize a pwd reset token" do
      token = insert(:reset_token)

      {:ok, %{data: %{"realizeResetToken" => res}}} = run_query("""
        mutation Realize($id: ID!, $attrs: ResetTokenRealization!) {
          realizeResetToken(id: $id, attributes: $attrs)
        }
      """, %{"id" => token.external_id, "attrs" => %{"password" => "a long password"}})

      assert res
    end
  end

  describe "createPublicKey" do
    test "it can create a key for a user" do
      user = insert(:user)

      {:ok, %{data: %{"createPublicKey" => res}}} = run_query("""
        mutation Create($attributes: PublicKeyAttributes!) {
          createPublicKey(attributes: $attributes) {
            id
            name
            digest
          }
        }
      """, %{"attributes" => %{"content" => "a bogus key", "name" => "example"}}, %{current_user: user})

      assert res["id"]
      assert res["name"] == "example"
      assert res["digest"]
    end
  end

  describe "deletePublicKey" do
    test "it can create a key for a user" do
      user = insert(:user)
      key  = insert(:public_key, user: user)

      {:ok, %{data: %{"deletePublicKey" => res}}} = run_query("""
        mutation Delete($id: ID!) {
          deletePublicKey(id: $id) { id }
        }
      """, %{"id" => key.id}, %{current_user: user})

      assert res["id"] == key.id
      refute refetch(key)
    end
  end

  describe "deviceLogin" do
    test "it will fetch a deviceToken and loginUrl" do
      {:ok, %{data: %{"deviceLogin" => login}}} = run_query("""
        mutation {
          deviceLogin { deviceToken loginUrl }
        }
      """, %{})

      assert login["deviceToken"]
      assert login["loginUrl"]
    end
  end

  describe "approveDeviceLogin" do
    test "the current user can approve a pending device login" do
      user = insert(:user)
      token = insert(:login_token, user: nil)

      {:ok, %{data: %{"approveDeviceLogin" => true}}} = run_query("""
        mutation Approve($token: String!) {
          approveDeviceLogin(deviceToken: $token)
        }
      """, %{"token" => token.token}, %{current_user: user})

      token = refetch(token)
      assert token.active
      assert token.user_id == user.id
    end

    test "it requires authentication" do
      token = insert(:login_token, user: nil)

      {:ok, %{errors: [_ | _]}} = run_query("""
        mutation Approve($token: String!) {
          approveDeviceLogin(deviceToken: $token)
        }
      """, %{"token" => token.token})

      refute refetch(token).active
    end

    test "it cannot steal a device login another user already approved" do
      token = insert(:login_token, active: true)

      {:ok, %{errors: [_ | _]}} = run_query("""
        mutation Approve($token: String!) {
          approveDeviceLogin(deviceToken: $token)
        }
      """, %{"token" => token.token}, %{current_user: insert(:user)})

      assert refetch(token).user_id == token.user_id
    end
  end

  describe "deleteEabKey" do
    test "it will delete an eab key for a user" do
      eab = insert(:eab_credential)

      {:ok, %{data: %{"deleteEabKey" => del}}} = run_query("""
        mutation Delete($id: ID!) {
          deleteEabKey(id: $id) { id }
        }
      """, %{"id" => eab.id}, %{current_user: eab.user})

      assert del["id"] == eab.id
      refute refetch(eab)
    end
  end

  describe "deleteUser" do
    setup [:setup_root_user]
    test "it can delete a user", %{account: account, user: admin} do
      user = insert(:user, account: account)

      {:ok, %{data: %{"deleteUser" => del}}} = run_query("""
        mutation Delete($id: ID!) {
          deleteUser(id: $id) { id }
        }
      """, %{"id" => user.id}, %{current_user: admin})

      assert del["id"] == user.id
      refute refetch(user)
    end
  end

  describe "createUserEvent" do
    test "it can create an event for a user" do
      user = insert(:user)

      {:ok, %{data: %{"createUserEvent" => true}}} = run_query("""
        mutation Event($attrs: UserEventAttributes!) {
          createUserEvent(attributes: $attrs)
        }
      """, %{"attrs" => %{"event" => "an.event"}}, %{current_user: user})
    end
  end

  describe "destroyCluster" do
    test "it can trigger a cluster cleanup" do
      user = insert(:user)
      domain = insert(:dns_domain)
      insert_list(3, :dns_record, provider: :aws, cluster: "cluster", creator: user, domain: domain)
      insert(:dns_record, provider: :gcp, domain: domain, creator: user)

      expect(Core.Conduit.Broker, :publish, 3, fn _, _ -> :ok end)

      {:ok, %{data: %{"destroyCluster" => true}}} = run_query("""
        mutation Destroy($name: String!, $domain: String!, $provider: Provider!) {
          destroyCluster(name: $name, domain: $domain, provider: $provider)
        }
      """, %{"name" => "cluster", "domain" => domain.name, "provider" => "AWS"}, %{current_user: user})
    end
  end

  describe "createKeyBackup" do
    test "it will create a new backup" do
      user = insert(:user)

      expect(Core.Clients.Vault, :write, fn _, %{secret: "encryptionkey"} -> {:ok, "yay"} end)

      {:ok, %{data: %{"createKeyBackup" => created}}} = run_query("""
        mutation Create($attrs: KeyBackupAttributes!) {
          createKeyBackup(attributes: $attrs) {
            id
            name
            repositories
          }
        }
      """, %{"attrs" => %{
        "name" => "backup",
        "repositories" => ["repo"],
        "key" => "encryptionkey"
      }}, %{current_user: user})

      assert created["id"]
      assert created["name"] == "backup"
      assert created["repositories"] == ["repo"]
    end
  end

  describe "deleteKeyBackup" do
    test "it will allow deletion of key backups" do
      user = insert(:user)
      backup = insert(:key_backup, user: user)

      expect(Core.Clients.Vault, :delete, fn _ -> {:ok, %{}} end)

      {:ok, %{data: %{"deleteKeyBackup" => del}}} = run_query("""
        mutation Delete($name: String!) {
          deleteKeyBackup(name: $name) {
            id
          }
        }
      """, %{"name" => backup.name}, %{current_user: user})

      assert del["id"] == backup.id
      refute refetch(backup)
    end
  end

  describe "createTrustRelationship" do
    test "it can register a new oidc trust relationship" do
      user = insert(:user)

      {:ok, %{data: %{"createTrustRelationship" => trust}}} = run_query("""
        mutation Create($attrs: TrustRelationshipAttributes!) {
          createTrustRelationship(attributes: $attrs) {
            issuer
            trust
          }
        }
      """, %{"attrs" => %{"issuer" => "test", "trust" => "some-regex"}}, %{current_user: user})

      assert trust["issuer"] == "test"
      assert trust["trust"] == "some-regex"
    end
  end

  describe "deleteTrustRelationship" do
    test "it can register a new oidc trust relationship" do
      user = insert(:user)
      trust = insert(:oidc_trust_relationship, user: user)

      {:ok, %{data: %{"deleteTrustRelationship" => del}}} = run_query("""
        mutation Delete($id: ID!) {
          deleteTrustRelationship(id: $id) {
            id
          }
        }
      """, %{"id" => trust.id}, %{current_user: user})

      assert del["id"] == trust.id
      refute refetch(trust)
    end
  end
end
