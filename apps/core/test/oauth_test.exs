defmodule Core.OAuthTest do
  use Core.SchemaCase, async: true
  use Mimic
  alias Core.OAuth.{Github, Gitlab, Google}

  describe "#callback/3" do
    test "it will properly bootstrap a user" do
      expect(Github, :get_token!, fn "https://example.com", "code" -> "token" end)
      expect(Github, :get_user, fn "token" -> {:ok, %{name: "someone", email: "someone@gmail.com"}} end)

      {:ok, user} = Core.OAuth.callback(:github, "https://example.com", "code")

      assert user.name == "someone"
      assert user.email == "someone@gmail.com"
      assert user.trusted_icon
    end

    test "it will not bootstrap users on sso-enabled domains" do
      insert(:domain_mapping, domain: "example.com", enable_sso: true, workos_connection_id: "conn_id")
      expect(Github, :get_token!, fn "https://example.com", "code" -> "token" end)
      expect(Github, :get_user, fn "token" -> {:ok, %{name: "someone", email: "someone@example.com"}} end)

      {:error, _} = Core.OAuth.callback(:github, "https://example.com", "code")

      refute Core.Services.Users.get_user_by_email("someone@example.com")
    end
  end

  describe "Github.get_user/1" do
    test "it will use the verified primary email" do
      expect(OAuth2.Client, :get, 2, fn
        _, "/user" -> {:ok, %OAuth2.Response{body: %{"login" => "someone"}}}
        _, "/user/emails" -> {:ok, %OAuth2.Response{body: [
          %{"primary" => false, "verified" => true, "email" => "other@example.com"},
          %{"primary" => true, "verified" => true, "email" => "someone@example.com"}
        ]}}
      end)

      {:ok, %{email: "someone@example.com"}} = Github.get_user(:client)
    end

    test "it will reject unverified primary emails" do
      expect(OAuth2.Client, :get, 2, fn
        _, "/user" -> {:ok, %OAuth2.Response{body: %{"login" => "someone"}}}
        _, "/user/emails" -> {:ok, %OAuth2.Response{body: [
          %{"primary" => true, "verified" => false, "email" => "someone@example.com"}
        ]}}
      end)

      {:error, :no_verified_email} = Github.get_user(:client)
    end
  end

  describe "Gitlab.get_user/1" do
    test "it will reject unconfirmed emails" do
      expect(OAuth2.Client, :get, 2, fn
        _, "/api/v4/user" -> {:ok, %OAuth2.Response{body: %{"name" => "someone"}}}
        _, "/api/v4/user/emails" -> {:ok, %OAuth2.Response{body: [
          %{"email" => "someone@example.com", "confirmed_at" => nil}
        ]}}
      end)

      {:error, :no_verified_email} = Gitlab.get_user(:client)
    end

    test "it will use confirmed emails" do
      expect(OAuth2.Client, :get, 2, fn
        _, "/api/v4/user" -> {:ok, %OAuth2.Response{body: %{"name" => "someone"}}}
        _, "/api/v4/user/emails" -> {:ok, %OAuth2.Response{body: [
          %{"email" => "unconfirmed@example.com", "confirmed_at" => nil},
          %{"email" => "someone@example.com", "confirmed_at" => "2024-01-01T00:00:00Z"}
        ]}}
      end)

      {:ok, %{email: "someone@example.com"}} = Gitlab.get_user(:client)
    end
  end

  describe "Google.get_user/1" do
    test "it will reject unverified emails" do
      expect(OAuth2.Client, :get, fn _, _ ->
        {:ok, %OAuth2.Response{body: %{"email" => "someone@example.com", "email_verified" => false}}}
      end)

      {:error, :no_verified_email} = Google.get_user(:client)
    end

    test "it will accept verified emails" do
      expect(OAuth2.Client, :get, fn _, _ ->
        {:ok, %OAuth2.Response{body: %{"email" => "someone@example.com", "name" => "someone", "email_verified" => true}}}
      end)

      {:ok, %{email: "someone@example.com"}} = Google.get_user(:client)
    end
  end
end
