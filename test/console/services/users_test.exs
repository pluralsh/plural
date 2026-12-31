defmodule Console.Services.UsersTest do
  use Console.DataCase, async: false
  alias Console.PubSub
  alias Console.Schema.User
  alias Console.Services.{Users}

  describe "#login_user/2" do
    test "It will log in a user by email/pwd" do
      {:ok, user} = Users.create_user(%{
        name: "Some user",
        email: "user@example.com",
        password: "bogus password"
      })

      {:ok, _} = Users.login_user("user@example.com", "bogus password")

      assert Console.Schema.RefreshToken.for_user(user.id) |> Console.Repo.exists?()

      {:error, _} = Users.login_user("user@example.com", "incorrect")
    end

    test "Disabled users are not allowed to log in" do
      {:ok, _user} = Users.create_user(%{
        name: "Some user",
        email: "user@example.com",
        password: "bogus password",
        deleted_at: Timex.now()
      })

      {:error, _} = Users.login_user("user@example.com", "bogus password")
    end
  end

  describe "#login_user/2 with sso enabled" do
    test "password login is blocked when plural login is enabled" do
      {:ok, _} = Users.create_user(%{name: "Some user", email: "user@example.com", password: "bogus password"})

      old = Console.conf(:plural_login)
      Application.put_env(:console, :plural_login, true)
      on_exit(fn -> Application.put_env(:console, :plural_login, old) end)

      {:error, _} = Users.login_user("user@example.com", "bogus password")
    end

    test "password login is blocked when oidc login is enabled" do
      {:ok, _} = Users.create_user(%{name: "Some user", email: "user@example.com", password: "bogus password"})

      old = Console.conf(:oidc_login)
      Application.put_env(:console, :oidc_login, true)
      on_exit(fn -> Application.put_env(:console, :oidc_login, old) end)

      {:error, _} = Users.login_user("user@example.com", "bogus password")
    end
  end

  describe "#create_user/2 with sso enabled" do
    test "invite signup is blocked when plural login is enabled" do
      invite = insert(:invite)

      old = Console.conf(:plural_login)
      Application.put_env(:console, :plural_login, true)
      on_exit(fn -> Application.put_env(:console, :plural_login, old) end)

      {:error, _} = Users.create_user(%{name: "Some user", password: "bogus password"}, invite)
      refute Users.get_user_by_email(invite.email)
    end

    test "invite signup is blocked when oidc login is enabled" do
      invite = insert(:invite)

      old = Console.conf(:oidc_login)
      Application.put_env(:console, :oidc_login, true)
      on_exit(fn -> Application.put_env(:console, :oidc_login, old) end)

      {:error, _} = Users.create_user(%{name: "Some user", password: "bogus password"}, invite)
      refute Users.get_user_by_email(invite.email)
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
      # only the hash is stored
      assert hydrated.refresh_token.token == Console.Schema.TokenHash.hash(hydrated.refresh_token.plain_token)
      refute Users.get_refresh_token(hydrated.refresh_token.token)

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

    test "it fails if the token does not exist" do
      {:error, "could not fetch refresh token"} = Users.authorize_refresh("not-a-token")
    end

    test "it fails if no token is provided" do
      {:error, "no refresh token provided"} = Users.authorize_refresh(nil)
    end
  end

  describe "create_invite/1" do
    test "it can create an invite link" do
      {:ok, invite} = Users.create_invite(%{email: "someone@example.com"})

      assert invite.secure_id
    end
  end

  describe "#create_user/2" do
    test "A user can be created by invite token" do
      invite = insert(:invite)

      {:ok, user} = Users.create_user(%{
        password: "strong password",
        name: "some user"
      }, invite.secure_id)

      assert user.email == invite.email
    end
  end

  describe "the console's own user" do
    setup do
      bot = insert(:user, email: "console@plural.sh", bot_name: "console", password_hash: Argon2.hash_pwd_salt("a password"))
      {:ok, bot: bot}
    end

    test "never signs in with a password, even the right one", %{bot: bot} do
      assert {:error, _} = Users.login_user("console@plural.sh", "a password")
      refute Console.Schema.RefreshToken.for_user(bot.id) |> Console.Repo.exists?()
    end

    test "never signs in through an identity provider, nor is taken over by one", %{bot: bot} do
      for email <- ["console@plural.sh", "Console@Plural.sh", "CONSOLE@PLURAL.SH"] do
        assert {:error, _} = Users.bootstrap_user(%{"email" => email, "name" => "an attacker"})
      end

      assert %{name: name} = Console.Repo.reload(bot)
      refute name == "an attacker"
      refute Console.Schema.RefreshToken.for_user(bot.id) |> Console.Repo.exists?()
    end

    test "can't have access tokens made for it through the api", %{bot: bot} do
      assert {:error, _} = Users.create_api_access_token(%{}, bot)
      assert {:error, _} = Users.create_api_access_token(%{scopes: [%{api: "clusters"}]}, bot)
      refute Console.Schema.AccessToken.for_user(bot.id) |> Console.Repo.exists?()
    end

    test "other users are unaffected" do
      user = insert(:user)
      assert {:ok, _} = Users.create_api_access_token(%{}, user)
    end
  end

  describe "#bootstrap_user/2" do
    setup do
      on_exit(fn ->
        Application.put_env(:console, :org_email_suffix, "")
        Application.put_env(:console, :oidc_sync, :upsert)
        Application.put_env(:console, :groups_whitelist, nil)
      end)
    end

    test "keeps email unchanged when no suffix is configured" do
      Application.put_env(:console, :org_email_suffix, "")

      {:ok, user} = Users.bootstrap_user(%{
        "email" => "someone@example.com",
        "name" => "Some User"
      })

      assert user.email == "someone@example.com"
    end

    test "removes org suffix from email when ORG_EMAIL_SUFFIX is set" do
      Application.put_env(:console, :org_email_suffix, "+testorg")

      {:ok, user} = Users.bootstrap_user(%{
        "email" => "someone+testorg@example.com",
        "name" => "Some User"
      })

      assert user.email == "someone@example.com"
    end

    test "it can full sync user groups based on oidc" do
      Application.put_env(:console, :oidc_sync, :full)
      user = insert(:user, email: "someone@example.com")
      group = insert(:group, name: "wipe")
      member = insert(:group_member, user: user, group: group)

      {:ok, bootstrapped} = Users.bootstrap_user(%{
        "email" => "someone@example.com",
        "name" => "Some User",
        "profile" => "https://some.image.com",
        "groups" => ["general"],
      })

      assert bootstrapped.id == user.id
      refute refetch(member)
    end

    test "if the user doesn't exist, it will create one" do
      {:ok, user} = Users.bootstrap_user(%{
        "email" => "someone@example.com",
        "name" => "Some User",
        "profile" => "https://some.image.com",
        "groups" => ["general"],
        "admin" => true,
        "plural_id" => "abcdef-123456789-ghijkl"
      })

      assert user.name == "Some User"
      assert user.email == "someone@example.com"
      assert user.profile == "https://some.image.com"
      assert user.plural_id == "abcdef-123456789-ghijkl"
      assert user.roles.admin

      group = Users.get_group_by_name("general")
      assert group.description == "synced from your OpenId Connect provider by Plural"

      assert Users.get_group_member(group.id, user.id)
    end

    test "if the user is in the admin list, they'll become an admin" do
      {:ok, user} = Users.bootstrap_user(%{
        "email" => "admin@example.com",
        "name" => "Some User",
        "profile" => "https://some.image.com",
        "groups" => ["general"],
      })

      assert user.name == "Some User"
      assert user.email == "admin@example.com"
      assert user.profile == "https://some.image.com"
      assert user.roles.admin

      group = Users.get_group_by_name("general")
      assert group.description == "synced from your OpenId Connect provider by Plural"

      assert Users.get_group_member(group.id, user.id)

      {:ok, user} = Users.bootstrap_user(%{
        "email" => "regular@example.com",
        "name" => "Some User",
        "profile" => "https://some.image.com",
        "groups" => ["general"],
      })

      assert user.name == "Some User"
      assert user.email == "regular@example.com"
      assert user.profile == "https://some.image.com"
      refute user.roles
    end

    test "it is robust to duplicate group names" do
      {:ok, user} = Users.bootstrap_user(%{
        "email" => "someone@example.com",
        "name" => "Some User",
        "profile" => "https://some.image.com",
        "groups" => ["general", "general"],
        "admin" => true,
        "plural_id" => "abcdef-123456789-ghijkl"
      })

      assert user.name == "Some User"
      assert user.email == "someone@example.com"
      assert user.profile == "https://some.image.com"
      assert user.plural_id == "abcdef-123456789-ghijkl"
      assert user.roles.admin

      group = Users.get_group_by_name("general")
      assert group.description == "synced from your OpenId Connect provider by Plural"

      assert Users.get_group_member(group.id, user.id)
    end

    test "If the user already exists, they will be returned" do
      user = insert(:user, email: "existing@example.com")

      {:ok, found} = Users.bootstrap_user(%{
        "email" => "existing@example.com",
        "name" => user.name,
        "profile" => "some.profile.com",
        "plural_id" => "abcdef-123456789-ghijkl"
      })

      assert found.id == user.id
      assert found.profile == "some.profile.com"
      assert found.plural_id == "abcdef-123456789-ghijkl"
    end

    test "it prefers the picture claim over the profile page url for the avatar" do
      {:ok, user} = Users.bootstrap_user(%{
        "email" => "gitlab@example.com",
        "name" => "Git Lab",
        "profile" => "https://gitlab.example.com/gitlab-user",
        "picture" => "https://gitlab.example.com/uploads/avatar.png",
      })

      assert user.profile == "https://gitlab.example.com/uploads/avatar.png"
    end

    test "it uses the picture claim when no profile claim is present" do
      {:ok, user} = Users.bootstrap_user(%{
        "email" => "picture@example.com",
        "name" => "Picture",
        "picture" => "https://some.image.com/avatar.png",
      })

      assert user.profile == "https://some.image.com/avatar.png"
    end

    test "it replaces a stale profile page url with the picture claim on re-login" do
      user = insert(:user, email: "stale@example.com", profile: "https://gitlab.example.com/stale")

      {:ok, found} = Users.bootstrap_user(%{
        "email" => "stale@example.com",
        "name" => user.name,
        "profile" => "https://gitlab.example.com/stale",
        "picture" => "https://gitlab.example.com/uploads/avatar.png",
      })

      assert found.id == user.id
      assert found.profile == "https://gitlab.example.com/uploads/avatar.png"
    end

    test "it does not clobber an existing profile when no avatar claims are present" do
      user = insert(:user, email: "keep@example.com", profile: "https://some.image.com")

      {:ok, found} = Users.bootstrap_user(%{
        "email" => "keep@example.com",
        "name" => user.name,
      })

      assert found.id == user.id
      assert found.profile == "https://some.image.com"
    end

    test "it can infer a valid email from the sub claim" do
      {:ok, user} = Users.bootstrap_user(%{
        "sub" => "Some User",
        "profile" => "https://some.image.com",
      })

      assert user.email == "some-user@srv.plural.sh"

      {:ok, again} = Users.bootstrap_user(%{
        "sub" => "Some User",
        "profile" => "https://some.image.com",
      })

      assert again.id == user.id
    end

    test "only syncs whitelisted groups when groups_whitelist is set" do
      Application.put_env(:console, :groups_whitelist, ["general"])

      {:ok, user} = Users.bootstrap_user(%{
        "email" => "someone@example.com",
        "name" => "Some User",
        "groups" => ["general", "restricted"],
      })

      general = Users.get_group_by_name("general")
      assert Users.get_group_member(general.id, user.id)

      refute Users.get_group_by_name("restricted")
    end

    for ignorable <- [nil, []] do
      test "syncs all groups when groups_whitelist is #{inspect(ignorable)}" do
        Application.put_env(:console, :groups_whitelist, unquote(Macro.escape(ignorable)))

        {:ok, user} = Users.bootstrap_user(%{
          "email" => "someone@example.com",
          "name" => "Some User",
          "groups" => ["general", "restricted"],
        })

        for name <- ["general", "restricted"] do
          group = Users.get_group_by_name(name)
          assert Users.get_group_member(group.id, user.id)
        end
      end
    end

    test "it skips groups imitating kubernetes built-ins without failing the login" do
      {:ok, user} = Users.bootstrap_user(%{
        "email" => "someone@example.com",
        "name" => "Some User",
        "groups" => ["general", "system:masters", " system:masters"],
      })

      assert Users.get_group_member(Users.get_group_by_name("general").id, user.id)
      refute Users.get_group_by_name("system:masters")
      refute Users.get_group_by_name(" system:masters")
    end

    test "it doesn't add members to a reserved group which already exists" do
      group = insert(:group, name: "system:masters")
      {:ok, user} = Users.bootstrap_user(%{
        "email" => "someone@example.com",
        "name" => "Some User",
        "groups" => ["system:masters"],
      })

      refute Users.get_group_member(group.id, user.id)
    end

    test "does not sync groups when the groups claim is empty" do
      {:ok, user} = Users.bootstrap_user(%{
        "email" => "someone@example.com",
        "name" => "Some User",
        "groups" => [],
      })

      refute Users.get_group_by_name("general")
      refute Console.Schema.GroupMember.for_user(user.id) |> Console.Repo.exists?()
    end
  end

  describe "update_user/2" do
    test "It can update a user" do
      user = insert(:user)

      {:ok, updated} = Users.update_user(%{password: "bogus password"}, user)

      assert updated.password_hash
    end

    test "admins can update other users" do
      admin = insert(:user, roles: %{admin: true})
      user  = insert(:user)

      {:ok, updated} = Users.update_user(%{roles: %{admin: true}}, user.id, admin)

      assert updated.id == user.id
    end

    test "users cannot make themselves admins" do
      user = insert(:user)

      {:error, _} = Users.update_user(%{roles: %{admin: true}}, user.id, user)
    end

    test "nonadmins cannot update other users" do
      actor = insert(:user)
      user  = insert(:user)

      {:error, :forbidden} = Users.update_user(%{roles: %{admin: true}}, user.id, actor)
    end
  end

  describe "create_user/2" do
    test "It can create a new user" do
      {:ok, user} = Users.create_user(%{
        name: "Some user",
        email: "user@example.com",
        password: "bogus password"
      })

      assert user.name == "Some user"
      assert user.email == "user@example.com"
      assert user.homepage == :workbenches

      assert_receive {:event, %PubSub.UserCreated{item: ^user}}
    end
  end

  describe "#create_group/2" do
    test "it can create a new group" do
      {:ok, group} = Users.create_group(%{name: "group", description: "description"})

      assert group.name == "group"
      assert group.description == "description"
    end

    test "it will backfill users in global groups" do
      users = insert_list(3, :user)

      {:ok, group} = Users.create_group(%{name: "global", global: true})

      assert group.global
      for user <- users,
        do: assert Users.get_group_member(group.id, user.id)
    end

    test "it can create a group with initial user ids" do
      users = insert_list(2, :user)
      other = insert(:user)

      {:ok, group} = Users.create_group(%{name: "with-users"}, Enum.map(users, & &1.id))

      assert group.name == "with-users"
      for user <- users,
        do: assert Users.get_group_member(group.id, user.id)
      refute Users.get_group_member(group.id, other.id)
    end

    test "it fails if any user id does not exist" do
      user = insert(:user)

      assert_raise Ecto.NoResultsError, fn ->
        Users.create_group(%{name: "missing"}, [user.id, Ecto.UUID.generate()])
      end

      refute Users.get_group_by_name("missing")
    end

    test "it fails if any user id is not a UUID" do
      user = insert(:user)

      assert_raise Ecto.Query.CastError, fn ->
        Users.create_group(%{name: "invalid"}, [user.id, "bad"])
      end

      refute Users.get_group_by_name("invalid")
    end

    test "it handles empty user_ids list" do
      {:ok, group} = Users.create_group(%{name: "empty"}, [])

      assert group.name == "empty"
    end

    test "it handles nil user_ids" do
      {:ok, group} = Users.create_group(%{name: "nil"}, nil)

      assert group.name == "nil"
    end

    test "global groups add all users plus any specified user_ids" do
      users = insert_list(3, :user)

      {:ok, group} = Users.create_group(%{name: "global-with-ids", global: true}, [hd(users).id])

      assert group.global
      for user <- users,
        do: assert Users.get_group_member(group.id, user.id)
    end
  end

  describe "reserved group names" do
    @reserved [
      "system:masters",
      "system:nodes",
      "system:monitoring",
      "system:authenticated",
      "system:unauthenticated",
      "system:serviceaccounts",
      "system:serviceaccounts:kube-system",
      "system:bootstrappers:kubeadm:default-node-token",
      "system:cluster-admins",
      "kubeadm:cluster-admins",
      "eks:kube-proxy-windows",
      "aws:admin",
      "amazon:admin",
      "iam:admin",
      "SYSTEM:masters",
      " system:masters",
      "\t\r\nsystem:masters ",
      " plrl:jit:admin"
    ]

    for name <- @reserved do
      test "it cannot create, upsert or rename a group to #{inspect(name)}" do
        name  = unquote(name)
        group = insert(:group)

        {:error, %Ecto.Changeset{errors: [name: _]}} = Users.create_group(%{name: name})
        {:error, _} = Users.upsert_group(name)
        {:error, %Ecto.Changeset{errors: [name: _]}} = Users.update_group(%{name: name}, group.id)

        refute Users.get_group_by_name(name)
        assert refetch(group).name == group.name
      end
    end

    test "it allows names which only resemble reserved ones" do
      for name <- ["system", "systems:masters", "my-system:masters", "org:team", "awsadmins", "cluster-admins", "dedicated-admins"] do
        {:ok, group} = Users.create_group(%{name: name})
        assert group.name == name
      end
    end

    test "a reserved group which already exists can still be edited and renamed" do
      group = insert(:group, name: "system:masters")

      {:ok, updated} = Users.update_group(%{name: "system:masters", description: "legacy"}, group.id)
      assert updated.description == "legacy"

      {:ok, renamed} = Users.update_group(%{name: "admins"}, group.id)
      assert renamed.name == "admins"
    end
  end

  describe "#delete_group/2" do
    test "it can create a new group" do
      group = insert(:group)
      {:ok, del} = Users.delete_group(group.id)

      assert del.id == group.id
      refute refetch(del)
    end
  end

  describe "#update_group/2" do
    test "it can update a group's name" do
      group = insert(:group)
      {:ok, updated} = Users.update_group(%{name: "update"}, group.id)

      assert updated.name == "update"
    end

    test "it adds all users when a group becomes global" do
      group = insert(:group, global: false)
      user1 = insert(:user)
      user2 = insert(:user)

      refute Users.get_group_member(group.id, user1.id)
      refute Users.get_group_member(group.id, user2.id)

      {:ok, updated} = Users.update_group(%{global: true}, group.id)

      assert updated.global
      assert Users.get_group_member(group.id, user1.id)
      assert Users.get_group_member(group.id, user2.id)
    end

    test "it does not duplicate members when a group with existing members becomes global" do
      group = insert(:group, global: false)
      users = insert_list(2, :user)
      {:ok, _} = Users.create_group_member(%{user_id: hd(users).id}, group.id)

      {:ok, updated} = Users.update_group(%{global: true}, group.id)

      assert updated.global
      for user <- users,
        do: assert Users.get_group_member(group.id, user.id)

      member_count = Console.Schema.GroupMember
                    |> Console.Schema.GroupMember.for_group(group.id)
                    |> Console.Repo.aggregate(:count)
      assert member_count == 2
    end

    test "it does nothing when updating a group that is already global" do
      users = insert_list(2, :user)
      {:ok, group} = Users.create_group(%{name: "already-global", global: true})

      for user <- users,
        do: assert Users.get_group_member(group.id, user.id)

      {:ok, updated} = Users.update_group(%{description: "updated"}, group.id)

      assert updated.description == "updated"
      assert updated.global
    end


  end

  describe "#create_group_member/2" do
    test "it can create a group member" do
      group = insert(:group)
      user = insert(:user)
      {:ok, member} = Users.create_group_member(%{user_id: user.id}, group.id)

      assert member.user_id == user.id
      assert member.group_id == group.id
    end

    test "it is idempotent" do
      group = insert(:group)
      user = insert(:user)

      {:ok, member1} = Users.create_group_member(%{user_id: user.id}, group.id)
      {:ok, member2} = Users.create_group_member(%{user_id: user.id}, group.id)

      assert member1.id == member2.id
    end
  end

  describe "#delete_group_member/2" do
    test "it can delete a group member" do
      member = insert(:group_member)
      {:ok, del} = Users.delete_group_member(member.group_id, member.user_id)

      assert del.id == member.id
      refute refetch(del)
    end
  end

  describe "#disable_user/2" do
    test "It can disable a user if specified" do
      {:ok, user} = Users.create_user(%{
        name: "Some user",
        email: "user@example.com",
        password: "bogus password"
      })

      {:ok, disabled} = Users.disable_user(user.id, true, user)

      assert disabled.deleted_at
    end

    test "It can wipe disabled state" do
      {:ok, user} = Users.create_user(%{
        name: "Some user",
        email: "user@example.com",
        password: "bogus password",
        deleted_at: Timex.now()
      })

      {:ok, enabled} = Users.disable_user(user.id, false, user)

      refute enabled.deleted_at
    end
  end

  describe "#create_role/1" do
    test "it can create a role" do
      group = insert(:group)
      user = insert(:user)

      {:ok, role} = Users.create_role(%{
        name: "role",
        repositories: ["*"],
        permissions: %{read: true},
        role_bindings: [%{user_id: user.id}, %{group_id: group.id}]
      })

      assert role.name == "role"
      assert role.repositories == ["*"]

      [first, second] = role.role_bindings
      assert first.user_id == user.id
      assert second.group_id == group.id
    end
  end

  describe "#update_role/2" do
    test "It can update a role" do
      user  = insert(:user)
      group = insert(:group)
      role  = insert(:role, permissions: %{read: true})
      insert(:role_binding, role: role, user: user)

      {:ok, %{role_bindings: [binding]} = updated} = Users.update_role(%{
        permissions: %{operate: true},
        role_bindings: [%{group_id: group.id}]
      }, role.id)

      assert updated.id == role.id
      assert updated.permissions.operate
      assert binding.group_id == group.id
    end
  end

  describe "#delete_role/1" do
    test "deletes a role" do
      role = insert(:role)

      {:ok, deleted} = Users.delete_role(role.id)

      assert deleted.id == role.id
      refute refetch(deleted)
    end
  end

  describe "#mark_read/1" do
    test "it will set a users read timestamp" do
      user = insert(:user)

      {:ok, updated} = Users.mark_read(user)

      assert updated.id == user.id
      assert updated.read_timestamp
    end
  end

  describe "#create_access_token/1" do
    test "a user can create an access token for themselves" do
      user = insert(:user)

      {:ok, token} = Users.create_access_token(user)

      assert token.token
      assert token.user_id == user.id

      # only the hash is stored, and the plaintext is usable
      assert "console-" <> _ = token.plain_token
      assert token.token == Console.Schema.TokenHash.hash(token.plain_token)
      assert Users.get_by_token(token.plain_token).id == user.id
      refute Users.get_by_token(token.token)
      {:ok, introspected} = Users.introspect_access_token(token.plain_token, user)
      assert introspected.id == token.id
    end

    test "a user can create an access token with scopes" do
      user = insert(:user)

      {:ok, token} = Users.create_access_token(%{
        scopes: [%{api: "updateServiceDeployment", identifier: Ecto.UUID.generate()}],
        expiry: "1h"
      }, user)

      assert token.token
      assert token.user_id == user.id
      assert token.expires_at

      [scope] = token.scopes
      assert scope.api == "updateServiceDeployment"
    end

    test "a service account can create an access token with an allowed scope subset" do
      service_account =
        insert(:user,
          service_account: true,
          allowed_scopes: ["service.read", "service.write", "cluster.read"]
        )

      assert {:ok, token} =
        Users.create_access_token(%{
          scopes: [
            %{api: "service.read"},
            %{apis: ["service.write", "cluster.read"]}
          ]
        }, service_account)

      assert length(token.scopes) == 2
    end

    test "a service account cannot create an access token outside its allowed scopes" do
      service_account =
        insert(:user,
          service_account: true,
          allowed_scopes: ["service.read"]
        )

      assert {:error, changeset} =
        Users.create_access_token(%{
          scopes: [%{apis: ["service.read", "service.write"]}]
        }, service_account)

      assert %{scopes: ["must be a subset of the service account's allowed scopes"]} =
        errors_on(changeset)
    end

    test "a service account with allowed scopes cannot create an unscoped access token" do
      service_account =
        insert(:user,
          service_account: true,
          allowed_scopes: ["service.read"]
        )

      for args <- [%{}, %{scopes: []}, %{scopes: [%{identifier: "*"}]}, %{scopes: [%{api: "service.read"}, %{ids: ["*"]}]}] do
        assert {:error, changeset} = Users.create_access_token(args, service_account)
        assert %{scopes: ["must be a subset of the service account's allowed scopes"]} = errors_on(changeset)
      end

      assert {:ok, %{scopes: [_]}} = Users.create_access_token(%{scopes: [%{api: "service.read", identifier: "*"}]}, service_account)
    end

    test "an empty allowed scope list does not restrict access token scopes" do
      service_account = insert(:user, service_account: true, allowed_scopes: [])

      assert {:ok, token} =
        Users.create_access_token(%{
          scopes: [%{api: "service.write"}]
        }, service_account)

      assert [%{api: "service.write"}] = token.scopes
    end

    test "nil allowed scopes remain distinct and do not restrict access token scopes" do
      service_account = insert(:user, service_account: true)

      assert is_nil(service_account.allowed_scopes)

      assert {:ok, token} =
        Users.create_access_token(%{
          scopes: [%{api: "service.write"}]
        }, service_account)

      assert [%{api: "service.write"}] = token.scopes
    end
  end

  describe "#create_service_account_token/4" do
    test "a user can create an access token for a service account" do
      user = insert(:user)
      sa = insert(:user, service_account: true, assume_bindings: [%{user_id: user.id}])

      {:ok, token} = Users.create_service_account_token(%{
        scopes: [%{api: "updateServiceDeployment", identifier: Ecto.UUID.generate()}],
        expiry: "1h"
      }, false, sa.id, user)

      assert token.token
      assert token.user_id == sa.id
      assert token.expires_at

      [scope] = token.scopes
      assert scope.api == "updateServiceDeployment"
    end

    test "it can wipe old access tokens if refresh is true" do
      user = insert(:user)
      sa = insert(:user, service_account: true, assume_bindings: [%{user_id: user.id}])
      token = insert(:access_token, user: sa)

      {:ok, new_token} = Users.create_service_account_token(%{
        scopes: [%{api: "updateServiceDeployment", identifier: Ecto.UUID.generate()}],
        expiry: "1h"
      }, true, sa.id, user)

      assert new_token.token
      assert new_token.user_id == sa.id
      assert new_token.expires_at

      [scope] = new_token.scopes
      assert scope.api == "updateServiceDeployment"

      refute refetch(token)
    end

    test "admins can create an access token for a service account" do
      admin = admin_user()
      sa = insert(:user, service_account: true)

      {:ok, token} = Users.create_service_account_token(%{
        scopes: [%{api: "updateServiceDeployment", identifier: Ecto.UUID.generate()}],
        expiry: "1h"
      }, false, sa.id, admin)

      assert token.token
      assert token.user_id == sa.id
      assert token.expires_at

      [scope] = token.scopes
      assert scope.api == "updateServiceDeployment"
    end

    test "nonadmins cannot create an access token for a service account" do
      user = insert(:user)
      sa = insert(:user, service_account: true)

      {:error, _} = Users.create_service_account_token(%{
        scopes: [%{api: "updateServiceDeployment", identifier: Ecto.UUID.generate()}],
        expiry: "1h"
      }, false, sa.id, user)
    end
  end

  describe "#delete_access_token/2" do
    test "a user can delete their token" do
      token = insert(:access_token)

      {:ok, deleted} = Users.delete_access_token(token.token, token.user)

      assert deleted.id == token.id
      refute refetch(token)
    end

    test "you cannot delete others tokens" do
      token = insert(:access_token)

      {:error, _} = Users.delete_access_token(token.token, insert(:user))
    end

    test "a user can delete a hashed token, evicting it from the cache" do
      user = insert(:user)
      {:ok, token} = Users.create_access_token(user)
      assert Users.get_by_token(token.plain_token)

      {:ok, deleted} = Users.delete_access_token(token.plain_token, user)

      assert deleted.id == token.id
      refute refetch(token)
      refute Users.get_by_token(token.plain_token)
    end

    test "the stored hash can't be used to address a token" do
      user = insert(:user)
      {:ok, token} = Users.create_access_token(user)

      assert_raise Ecto.NoResultsError, fn -> Users.delete_access_token(token.token, user) end
      assert refetch(token)
    end
  end

  describe "#delete_access_token_by_id/2" do
    test "a user can delete a hashed token by id, evicting it from the cache" do
      user = insert(:user)
      {:ok, token} = Users.create_access_token(user)
      assert Users.get_by_token(token.plain_token)

      {:ok, deleted} = Users.delete_access_token_by_id(token.id, user)

      assert deleted.id == token.id
      refute refetch(token)
      refute Users.get_by_token(token.plain_token)
    end

    test "you cannot delete others tokens by id" do
      {:ok, token} = Users.create_access_token(insert(:user))

      {:error, "not found"} = Users.delete_access_token_by_id(token.id, insert(:user))
      assert refetch(token)
    end
  end

  describe "#create_bootstrap_token/2 hashing" do
    test "only the hash is stored, and the plaintext authenticates" do
      user = admin_user()
      project = insert(:project)

      {:ok, token} = Users.create_bootstrap_token(%{project_id: project.id}, user)

      assert "plrl-edge-" <> _ = token.plain_token
      assert token.token == Console.Schema.TokenHash.hash(token.plain_token)
      assert Users.get_by_bootstrap_token(token.plain_token).id == user.id
      refute Users.get_by_bootstrap_token(token.token)
    end
  end

  describe "delete_access_token_by_id/2" do
    test "a user can delete their token by id" do
      token = insert(:access_token)

      {:ok, deleted} = Users.delete_access_token_by_id(token.id, token.user)

      assert deleted.id == token.id
      refute refetch(token)
    end

    test "you cannot delete others tokens by id" do
      token = insert(:access_token)

      {:error, _} = Users.delete_access_token_by_id(token.id, insert(:user))
    end
  end

  describe "#create_bootstrap_token/2" do
    test "admins can create bootstrap tokens" do
      admin = admin_user()
      project = insert(:project)

      {:ok, token} = Users.create_bootstrap_token(%{project_id: project.id}, admin)

      assert token.token
      assert token.project_id == project.id
      assert token.user_id == admin.id
    end

    test "project writers can create bootstrap tokens" do
      user = insert(:user)
      project = insert(:project, write_bindings: [%{user_id: user.id}])

      {:ok, token} = Users.create_bootstrap_token(%{project_id: project.id}, user)

      assert token.token
      assert token.project_id == project.id
      assert token.user_id == user.id
    end

    test "non writers cannot create" do
      user = insert(:user)
      project = insert(:project)

      {:error, _} = Users.create_bootstrap_token(%{project_id: project.id}, user)
    end
  end

  describe "#delete_bootstrap_token/2" do
    test "admins can delete bootstrap tokens" do
      admin = admin_user()
      bootstrap = insert(:bootstrap_token)

      {:ok, token} = Users.delete_bootstrap_token(bootstrap.id, admin)

      assert token.id == bootstrap.id
      refute refetch(bootstrap)
    end

    test "project writers can delete bootstrap tokens" do
      user = insert(:user)
      project = insert(:project, write_bindings: [%{user_id: user.id}])
      bootstrap = insert(:bootstrap_token, project: project)

      {:ok, token} = Users.delete_bootstrap_token(bootstrap.id, user)

      assert token.id == bootstrap.id
      refute refetch(bootstrap)
    end

    test "non writers cannot delete" do
      user = insert(:user)
      project = insert(:project)
      bootstrap = insert(:bootstrap_token, project: project)

      {:error, _} = Users.delete_bootstrap_token(bootstrap.id, user)
    end
  end

  describe "#introspect_access_token/2" do
    test "a user can introspect their own token" do
      user = insert(:user)
      token = insert(:access_token, user: user)

      {:ok, introspected} = Users.introspect_access_token(token.token, user)

      assert introspected.id == token.id
    end

    test "a service account can introspect a token" do
      user  = insert(:user)
      sa    = insert(:user, service_account: true, assume_bindings: [%{user_id: user.id}])
      token = insert(:access_token, user: sa)

      {:ok, introspected} = Users.introspect_access_token(token.token, user)

      assert introspected.id == token.id
    end

    test "users cannot introspect other users tokens" do
      user  = insert(:user)
      other = insert(:user)
      token = insert(:access_token, user: other)

      {:error, _} = Users.introspect_access_token(token.token, user)
    end

    test "users cannot introspect tokens from service accoutns they cannot impersonate" do
      user  = insert(:user)
      sa    = insert(:user, service_account: true)
      token = insert(:access_token, user: sa)

      {:error, _} = Users.introspect_access_token(token.token, user)
    end
  end

  describe "access token expiry" do
    test "a cached token stops working once it expires" do
      token = insert(:access_token, expires_at: Timex.now() |> Timex.shift(milliseconds: 300))

      assert Users.get_by_token(token.token)
      Process.sleep(350)
      refute Users.get_by_token(token.token)
      {:error, _} = Users.introspect_access_token(token.token, token.user)
    end

    test "refreshing a service account's tokens evicts the old ones" do
      sa = insert(:user, service_account: true)
      old = insert(:access_token, user: sa)
      assert Users.get_by_token(old.token)

      {:ok, _} = Users.create_service_account_token(%{}, true, sa.id, insert(:user, roles: %{admin: true}))

      refute Users.get_by_token(old.token)
    end
  end

  describe "User.not_in_group/1" do
    test "returns each user at most once when multiple groups exist" do
      user = insert(:user)
      {:ok, group1} = Users.create_group(%{name: "g1"}, nil)
      {:ok, _} = Users.create_group(%{name: "g2"}, nil)
      {:ok, _} = Users.create_group(%{name: "g3"}, nil)

      result = User.not_in_group(group1.id) |> Repo.all()

      assert length(result) == 1
      assert hd(result).id == user.id
    end

    test "returns users who are in other groups but not the given group" do
      user = insert(:user)
      insert(:user)
      {:ok, group1} = Users.create_group(%{name: "g1"}, nil)
      {:ok, _} = Users.create_group(%{name: "g2"}, [user.id])

      result = User.not_in_group(group1.id) |> Repo.all()

      assert user.id in Enum.map(result, & &1.id)
    end
  end
end
