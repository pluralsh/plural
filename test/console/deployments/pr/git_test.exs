defmodule Console.Deployments.Pr.GitTest do
  use ExUnit.Case, async: true

  alias Console.Deployments.Pr.Git
  alias Console.Schema.ScmConnection

  defp github_conn(attrs \\ []) do
    struct!(
      %ScmConnection{type: :github, name: "gh", token: "pat"},
      attrs
    )
  end

  defp gitlab_conn(attrs \\ []) do
    struct!(
      %ScmConnection{type: :gitlab, name: "gl", token: "pat"},
      attrs
    )
  end

  defp bitbucket_conn do
    %ScmConnection{type: :bitbucket, name: "bb", token: "pat"}
  end

  defp bitbucket_datacenter_conn(base_url) do
    %ScmConnection{type: :bitbucket_datacenter, name: "bb-dc", token: "pat", base_url: base_url}
  end

  defp azure_conn(organization, project) do
    %ScmConnection{
      type: :azure_devops,
      name: "ado",
      token: "pat",
      azure: %ScmConnection.Azure{
        organization: organization,
        project: project,
        username: "pat-user"
      }
    }
  end

  describe "clone_branch/3" do
    test "it never sends credentials to another host" do
      for conn <- [github_conn(), gitlab_conn(base_url: "https://gitlab.example.com")],
          url <- ["https://evil.example.com/org/repo.git", "https://github.com@evil.example.com/org/repo", "https://github.com.evil.example.com/a/b"] do
        assert {:error, "repository" <> _} = Git.clone_branch(conn, url, "main")
        assert {:error, "repository" <> _} = Git.setup(conn, url, "branch")
      end
    end
  end

  describe "repository HTTPS origins" do
    test "preserves enterprise ports, IPv6 and path case across clone URL forms" do
      assert Git.repository_key("https://[::1]:8443/Org/Repo.git/") == "[::1]:8443/Org/Repo"
      assert Git.repository_key("https://Git.Example:0443/Org/Repo.git") == "git.example/Org/Repo"
      assert Git.repository_key("ssh://git@git.example:7999/Org/Repo.git") == "git.example/Org/Repo"
      assert Git.repository_key("git@git.example:Org/Repo.git.git") == "git.example/Org/Repo.git"
    end

    test "requires a valid registered HTTPS origin" do
      for base <- ["http://git.example", "https://git.example:65536", "https://user@git.example"] do
        assert Git.scm_authority(github_conn(base_url: base)) == nil
      end
      assert Git.scm_authority(github_conn()) == "github.com"
    end
  end

  describe "to_http/2" do
    test "GitHub: SCP-style ssh (git@host:org/repo)" do
      conn = github_conn()

      assert Git.to_http(conn, "git@github.com:pluralsh/console.git") ==
               "https://github.com/pluralsh/console.git"
    end

    test "GitLab: ssh:// with non-default ssh port (common for self-managed)" do
      conn = gitlab_conn()

      assert Git.to_http(conn, "ssh://git@gitlab.com:2222/mygroup/myproject.git") ==
               "https://gitlab.com/2222/mygroup/myproject.git"
    end

    test "GitHub: https clone URL is preserved and normalized to a .git suffix" do
      conn = github_conn()

      assert Git.to_http(conn, "https://github.com/pluralsh/console.git") ==
               "https://github.com/pluralsh/console.git"

      assert Git.to_http(conn, "https://github.com/pluralsh/console") ==
               "https://github.com/pluralsh/console.git"
    end

    test "GitHub Enterprise: uses base_url from the connection" do
      conn = github_conn(base_url: "https://github.acme.corp")

      assert Git.to_http(conn, "git@github.acme.corp:platform/deployments.git") ==
               "https://github.acme.corp/platform/deployments.git"
    end

    test "GitLab.com: nested groups over ssh" do
      conn = gitlab_conn()

      assert Git.to_http(conn, "git@gitlab.com:mygroup/mysubgroup/myproject.git") ==
               "https://gitlab.com/mygroup/mysubgroup/myproject.git"
    end

    test "GitLab self-managed: base_url and matching ssh host" do
      conn = gitlab_conn(base_url: "https://gitlab.example.com")

      assert Git.to_http(conn, "git@gitlab.example.com:group/repo.git") ==
               "https://gitlab.example.com/group/repo.git"
    end

    test "Bitbucket Cloud" do
      conn = bitbucket_conn()

      assert Git.to_http(conn, "git@bitbucket.org:workspace_slug/repository.git") ==
               "https://bitbucket.org/workspace_slug/repository.git"
    end

    test "Bitbucket Data Center: ssh maps onto configured HTTPS base" do
      conn = bitbucket_datacenter_conn("https://bitbucket.example.com/scm")

      assert Git.to_http(conn, "git@bitbucket.example.com:7999/PROJ/repo-key.git") ==
               "https://bitbucket.example.com/scm/7999/PROJ/repo-key.git"
    end

    test "Azure DevOps: ssh.dev.azure.com with git user and v3 path" do
      conn = azure_conn("FabrikamFiber", "FabrikamFiber")

      assert Git.to_http(
               conn,
               "git@ssh.dev.azure.com:v3/FabrikamFiber/FabrikamFiber/FabrikamWebsite"
             ) ==
               "https://dev.azure.com/FabrikamFiber/FabrikamFiber/_git/v3/FabrikamFiber/FabrikamFiber/FabrikamWebsite"
    end

    test "Azure DevOps: legacy vs-ssh.visualstudio.com with organization as ssh username (not git)" do
      conn = azure_conn("SOME-ORG", "SRE")

      assert Git.to_http(
               conn,
               "SOME-ORG@vs-ssh.visualstudio.com:v3/SOME-ORG/SRE/plural-mgmtcluster"
             ) ==
               "https://dev.azure.com/SOME-ORG/SRE/_git/v3/SOME-ORG/SRE/plural-mgmtcluster"
    end

    test "Azure DevOps: vs-ssh.visualstudio.com with explicit git username" do
      conn = azure_conn("MyOrg", "MyProject")

      assert Git.to_http(
               conn,
               "git@vs-ssh.visualstudio.com:v3/MyOrg/MyProject/my-repo.git"
             ) ==
               "https://dev.azure.com/MyOrg/MyProject/_git/v3/MyOrg/MyProject/my-repo"
    end

    test "Azure DevOps: ssh:// prefix is stripped before parsing" do
      conn = azure_conn("Contoso", "Web")

      assert Git.to_http(
               conn,
               "ssh://Contoso@vs-ssh.visualstudio.com:v3/Contoso/Web/application"
             ) ==
               "https://dev.azure.com/Contoso/Web/_git/v3/Contoso/Web/application"
    end

    test "Azure DevOps: https URL is unchanged and not given a .git suffix" do
      conn = azure_conn("Contoso", "Web")

      https =
        "https://Contoso@dev.azure.com/Contoso/Web/_git/application"

      assert Git.to_http(conn, https) == https
    end

    test "non-Azure: https URL does not duplicate .git when already present" do
      conn = github_conn()

      assert Git.to_http(conn, "https://github.com/org/repo.git") ==
               "https://github.com/org/repo.git"
    end
  end

  describe "serves?/2" do
    test "hosted connections serve their host, in any url form" do
      assert Git.serves?(github_conn(), "https://github.com/pluralsh/console.git")
      assert Git.serves?(github_conn(), "https://GitHub.com/pluralsh/console")
      assert Git.serves?(github_conn(), "git@github.com:pluralsh/console.git")
      assert Git.serves?(github_conn(), "ssh://git@github.com/pluralsh/console.git")
      refute Git.serves?(github_conn(), "https://gitlab.com/pluralsh/console.git")
      refute Git.serves?(github_conn(), "https://github.company.com/pluralsh/console.git")
      assert Git.serves?(%ScmConnection{type: :gitlab}, "git@gitlab.com:a/b.git")
    end

    test "self hosted connections serve what sits under their base url" do
      conn = github_conn(base_url: "https://ghe.example.com/")
      assert Git.serves?(conn, "https://ghe.example.com/team/app.git")
      assert Git.serves?(conn, "ssh://git@ghe.example.com:2222/team/app.git")
      refute Git.serves?(conn, "https://github.com/team/app.git")
      refute Git.serves?(conn, "https://ghe.example.com.evil.io/team/app.git")
    end

    test "bitbucket datacenter serves both its /scm https urls and its ssh ones" do
      conn = %ScmConnection{type: :bitbucket_datacenter, base_url: "https://bb.example.com/scm"}
      assert Git.serves?(conn, "https://bb.example.com/scm/proj/app.git")
      assert Git.serves?(conn, "ssh://git@bb.example.com:7999/proj/app.git")
    end

    test "azure devops connections serve their organization's project" do
      conn = %ScmConnection{type: :azure_devops, azure: %ScmConnection.Azure{organization: "org", project: "proj"}}
      assert Git.serves?(conn, "https://dev.azure.com/org/proj/_git/app")
      refute Git.serves?(conn, "https://dev.azure.com/other/proj/_git/app")
      refute Git.serves?(%ScmConnection{type: :azure_devops}, "https://dev.azure.com/org/proj/_git/app")
    end
  end
end
