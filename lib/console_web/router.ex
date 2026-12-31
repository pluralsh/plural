defmodule ConsoleWeb.Router do
  use ConsoleWeb, :router

  @graphql_limits Console.GraphQl.Limits.limits()

  pipeline :api do
    plug :accepts, ["json"]
  end

  pipeline :auth do
    plug ConsoleWeb.GuardianPipeline
    plug ConsoleWeb.Plugs.AbsintheContext
  end

  pipeline :federation_rate_limit do
    plug Hammer.Plug, [
      rate_limit: &Console.federation_rate_limit/0,
      by: {:conn, &Console.federation_rate_limit_key/1}
    ]
  end

  pipeline :tarball_rate_limit do
    plug Hammer.Plug, [
      rate_limit: &Console.tarball_rate_limit/0,
      by: {:conn, &Console.tarball_rate_limit_key/1}
    ]
  end

  pipeline :graphql_multipart_spec do
    plug ConsoleWeb.Plugs.GraphQLMultipartSpec
    plug ConsoleWeb.Plugs.GraphQLBatch
  end

  pipeline :workload_documents do
    plug ConsoleWeb.Plugs.WorkloadDocuments
  end

  pipeline :refresh_cookie do
    plug ConsoleWeb.Plugs.RefreshCookie
  end

  pipeline :openapi do
    plug :accepts, ["json"]
    plug ConsoleWeb.Plugs.EnsureAuthenticated
    plug Oaskit.Plugs.SpecProvider, spec: Console.OpenAPI
  end

  get "/health", ConsoleWeb.HealthController, :health

  scope "/v1", ConsoleWeb do
    pipe_through [:api]

    post "/token/exchange", JWTController, :exchange
    get "/dashboard/cluster", WebhookController, :cluster
  end

  pipeline :mcp do
    plug ConsoleWeb.Plugs.DevboxToken
    plug ConsoleWeb.GuardianPipeline
    plug ConsoleWeb.Plugs.EnsureAuthenticated
  end

  pipeline :workbench_files do
    plug ConsoleWeb.Plugs.DevboxToken, scope: "workbench_files"
    plug ConsoleWeb.GuardianPipeline
    plug ConsoleWeb.Plugs.EnsureAuthenticated
  end

  scope "/oidc/:scope_type/:scope_id", ConsoleWeb do
    get "/.well-known/openid-configuration", OIDCController, :discovery
    get "/jwks", OIDCController, :jwks
    get "/jwks.json", OIDCController, :jwks
  end

  scope "/mcp", ConsoleWeb do
    get "/.well-known/jwks.json", JWKController, :mcp

    scope "/" do
      pipe_through [:mcp]

      forward "/workbench", Plugs.WorkbenchMCP
    end
  end

  scope "/ext" do
    ## the workbench MCP, also served here so agents on remote clusters reach it through the external host when the
    ## console's own host is private.  Only scoped to a live agent run or devbox instance here (see the plug).
    scope "/mcp", ConsoleWeb do
      pipe_through [:mcp]

      forward "/workbench", Plugs.WorkbenchMCP, ext: true
    end

    ## federation: these authenticate with service account tokens themselves
    scope "/v1", ConsoleWeb do
      pipe_through [:api, :federation_rate_limit]

      post "/federation/exchange", FederationController, :exchange
      post "/exchange/:kind", FederationController, :exchange_workload
    end

    ## unauthenticated routes
    scope "/" do
      pipe_through [:api]

      scope "/v1", ConsoleWeb do
        scope "/ai" do
          scope "/openai" do
            post "/v1/chat/completions", AIController, :openai_chat_completions
            post "/v1/embeddings", AIController, :openai_embeddings
          end
        end

        get "/agent/chart", GitController, :agent_chart
        post "/webhooks/observability/:type/:id", WebhookController, :observability
        post "/webhooks/issues/:type/:id", WebhookController, :issue
        post "/webhooks/teams/:id", WebhookController, :teams
        post "/webhooks/:type/:id", WebhookController, :scm

        scope "/states" do
          scope "/terraform" do
            get "/:stack_id",         StackController, :get_tf_state
            post "/:stack_id/lock",   StackController, :lock_tf_state
            post "/:stack_id/unlock", StackController, :unlock_tf_state
            post "/:stack_id",        StackController, :update_tf_state
          end
        end
      end
    end

    ## authenticated routes
    scope "/" do
      pipe_through [:auth]

      scope "/" do
        pipe_through [:graphql_multipart_spec, :workload_documents]

        forward "/gql", Console.ExternalGraphQl.Plug,
          schema: Console.ExternalGraphQl,
          json_codec: Console.JSON,
          document_providers: [Console.GraphQl.PersistedQuery, Absinthe.Plug.DocumentProvider.Default],
          analyze_complexity: @graphql_limits[:analyze_complexity],
          max_complexity: @graphql_limits[:max_complexity],
          token_limit: @graphql_limits[:token_limit]
      end

      scope "/v1", ConsoleWeb do
        pipe_through [:federation_rate_limit]

        post "/federation/bootstrap", FederationController, :bootstrap
      end

      # the keys console's jwts are verified with, for anyone it has authenticated
      scope "/v1", ConsoleWeb do
        get "/jwks", JWKSController, :index
      end

      scope "/v1", ConsoleWeb do
        pipe_through [:tarball_rate_limit]

        get "/digests", GitController, :digest
        get "/git/tarballs", GitController, :tarball
        get "/git/stacks/tarballs", GitController, :stack_tarball
        get "/git/sentinels/tarballs", GitController, :sentinel_tarball
      end

      scope "/v1", ConsoleWeb do
        post "/webhooks/:type/:id", WebhookController, :scm
        post "/vulnerabilities", PolicyController, :vulnerabilities
        post "/constraints",     PolicyController, :constraints
        post "/costs",           CostController, :ingest
        post "/services/:id/components", ComponentController, :update

        get "/gate/:cluster/:name", GitController, :proceed
        get "/gate/:id", GitController, :proceed
        post "/gate/:cluster/:name", GitController, :proceed
        post "/gate/:id", GitController, :proceed

        get "/rollback/:cluster/:name", GitController, :rollback
        get "/rollback/:id", GitController, :rollback
        post "/rollback/:cluster/:name", GitController, :rollback
        post "/rollback/:id", GitController, :rollback
      end
    end

    scope "/v1", ConsoleWeb do
      pipe_through [:workbench_files]

      get "/workbenches/:id/files/stat",         WorkbenchFilesController, :stat
      get "/workbenches/:id/files/content",      WorkbenchFilesController, :content
      get "/workbenches/:id/files/download",     WorkbenchFilesController, :download
      get "/workbenches/:id/files/glob",         WorkbenchFilesController, :glob
      post "/workbenches/:id/files/grep",        WorkbenchFilesController, :grep
      post "/workbenches/:id/files/directories", WorkbenchFilesController, :mkdir
      post "/workbenches/:id/files/move",        WorkbenchFilesController, :move
      put "/workbenches/:id/files",              WorkbenchFilesController, :write
      delete "/workbenches/:id/files",           WorkbenchFilesController, :delete
      get "/workbenches/:id/files",              WorkbenchFilesController, :index
    end
  end

  scope "/" do
    pipe_through [:auth]

    scope "/v1", ConsoleWeb do
      get "/jwks", JWKSController, :index
    end

    scope "/v1", ConsoleWeb do
      pipe_through [:tarball_rate_limit]

      get "/digests", GitController, :digest
      get "/git/tarballs", GitController, :tarball
      get "/git/stacks/tarballs", GitController, :stack_tarball
      get "/git/sentinels/tarballs", GitController, :sentinel_tarball
    end

    scope "/v1", ConsoleWeb do
      get "/compliance/report", ComplianceController, :report
      get "/compliance/report/:name", ComplianceController, :report

      get "/workbenches/files/download", WorkbenchFileController, :download
    end

    scope "/v1", ConsoleWeb do
      pipe_through [:openapi]

      scope "/api", OpenAPI do
        get "/me", UserController, :me
        get "/serviceaccounts", ServiceAccountController, :index
        get "/serviceaccounts/email/:email", ServiceAccountController, :show_by_email
        get "/serviceaccounts/:id", ServiceAccountController, :show
        post "/serviceaccounts/:id/token", ServiceAccountController, :token

        scope "/cd", CD do
          post "/clusters",       ClusterController, :create
          get "/clusters",        ClusterController, :index
          get "/clusters/:id",    ClusterController, :show
          put "/clusters/:id",    ClusterController, :update
          delete "/clusters/:id", ClusterController, :delete
          post "/clusters/:id/upgrade", ClusterUpgradeController, :create
          get "/clusterupgrade/:id",    ClusterUpgradeController, :show

          post "/git/repositories",       GitRepositoryController, :create
          get "/git/repositories",        GitRepositoryController, :index
          get "/git/repositories/url",    GitRepositoryController, :show_by_url
          get "/git/repositories/:id",    GitRepositoryController, :show
          put "/git/repositories/:id",    GitRepositoryController, :update
          delete "/git/repositories/:id", GitRepositoryController, :delete

          get "/helm/repositories",     HelmRepositoryController, :index
          get "/helm/repositories/url", HelmRepositoryController, :show_by_url
          get "/helm/repositories/:id", HelmRepositoryController, :show
          post "/helm/repositories",    HelmRepositoryController, :upsert

          post "/services",          ServiceController, :create
          get "/services",           ServiceController, :index
          get "/services/:id",       ServiceController, :show
          put "/services/:id",       ServiceController, :update
          delete "/services/:id",    ServiceController, :delete

          post "/globalservices",          GlobalServiceController, :create
          get "/globalservices",           GlobalServiceController, :index
          get "/globalservices/:id",       GlobalServiceController, :show
          put "/globalservices/:id",       GlobalServiceController, :update
          delete "/globalservices/:id",    GlobalServiceController, :delete
          post "/globalservices/:id/sync", GlobalServiceController, :sync

          get "/pipelines",             PipelineController, :index
          get "/pipelines/name",        PipelineController, :show_by_name
          get "/pipelines/:id",         PipelineController, :show
          post "/pipelines/:id/trigger", PipelineController, :trigger
        end

        scope "/scm", SCM do
          post "/connections",       ConnectionController, :create
          get "/connections",        ConnectionController, :index
          get "/connections/:id",    ConnectionController, :show
          put "/connections/:id",    ConnectionController, :update
          delete "/connections/:id", ConnectionController, :delete

          get "/pullrequests",     PullRequestController, :index
          get "/pullrequests/:id", PullRequestController, :show

          post "/catalogs",       CatalogController, :create
          get "/catalogs",        CatalogController, :index
          get "/catalogs/:id",    CatalogController, :show
          put "/catalogs/:id",    CatalogController, :update
          delete "/catalogs/:id", CatalogController, :delete

          get "/catalogs/:catalog_id/prautomations",  PrAutomationController, :index_for_catalog
          get "/prautomations",                       PrAutomationController, :index
          get "/prautomations/name",                  PrAutomationController, :show_by_name
          get "/prautomations/:id",                   PrAutomationController, :show
          post "/prautomations/:id/invoke",           PrAutomationController, :invoke
        end

        post "/stacks", StackController, :create
        get "/stacks", StackController, :index
        get "/stacks/:id", StackController, :show
        put "/stacks/:id", StackController, :update
        delete "/stacks/:id", StackController, :delete
        post "/stacks/:id/trigger", StackController, :trigger_run
        post "/stacks/:id/resync", StackController, :resync
        put "/stacks/:id/restore", StackController, :restore

        get "/projects", ProjectController, :index
        get "/projects/:id", ProjectController, :show

        scope "/ai", AI do
          get "/runtimes",     AgentRuntimeController, :index
          get "/runtimes/:id", AgentRuntimeController, :show

          post "/runs",       AgentRunController, :create
          get "/runs",        AgentRunController, :index
          get "/runs/:id",    AgentRunController, :show

          get "/runs/:id/downloads/:name", AgentRunController, :download

          post "/sessions",    AgentSessionController, :create
          get "/sessions",     AgentSessionController, :index
          get "/sessions/:id", AgentSessionController, :show

          get "/workbenches",            WorkbenchController, :index
          get "/workbenches/name",       WorkbenchController, :show_by_name
          get "/workbenches/jobs/:id",   WorkbenchJobController, :show
          post "/workbenches/jobs/:id/prompts",        QueuedPromptController, :create
          delete "/workbenches/prompts/:id",           QueuedPromptController, :delete
          get "/workbenches/:id",        WorkbenchController, :show
          get "/workbenches/:id/jobs",    WorkbenchJobController, :index
          post "/workbenches/:id/jobs",  WorkbenchJobController, :create

          get "/devboxes",                                DevboxController, :index
          get "/devboxes/instances/:id",                  DevboxInstanceController, :show
          post "/devboxes/instances/:id/suspend",         DevboxInstanceController, :suspend
          post "/devboxes/instances/:id/resume",          DevboxInstanceController, :resume
          post "/devboxes/instances/:id/cancel",          DevboxInstanceController, :cancel
          post "/devboxes/instances/:id/keepawake",       DevboxInstanceController, :keep_awake
          delete "/devboxes/instances/:id/keepawake",     DevboxInstanceController, :cancel_keep_awake
          get "/devboxes/instances/:id/threads",          DevboxThreadController, :index
          post "/devboxes/instances/:id/threads",         DevboxThreadController, :create
          post "/devboxes/instances/:id/snapshots",       DevboxSnapshotController, :create
          get "/devboxes/threads/:id",                    DevboxThreadController, :show
          post "/devboxes/threads/:id/prompts",           DevboxThreadController, :prompt
          get "/devboxes/snapshots/:id",                  DevboxSnapshotController, :show
          delete "/devboxes/snapshots/:id",               DevboxSnapshotController, :delete
          post "/devboxes/snapshots/:id/restore",         DevboxSnapshotController, :restore
          get "/devboxes/:id",                            DevboxController, :show
          get "/workbenches/:id/devboxes/instances",      DevboxInstanceController, :index
          post "/workbenches/:id/devboxes/instances",     DevboxInstanceController, :create
          get "/workbenches/:id/devboxes/snapshots",      DevboxSnapshotController, :index

          get "/sentinels",                   SentinelController, :index
          get "/sentinels/name",              SentinelController, :show_by_name
          get "/sentinels/:id",               SentinelController, :show
          post "/sentinels/:id/trigger",      SentinelController, :trigger
          get "/sentinels/:sentinel_id/runs", SentinelRunController, :index
          get "/sentinelruns/:id",            SentinelRunController, :show
        end
      end
    end

    scope "/" do
      # a scoped workload's token resolves to its cluster on every route, so it's held to its documents here too
      pipe_through [:graphql_multipart_spec, :workload_documents, :refresh_cookie]

      forward "/gql", Absinthe.Plug,
        schema: Console.GraphQl,
        json_codec: Console.JSON,
        before_send: {ConsoleWeb.Plugs.RefreshCookie, :before_send},
        document_providers: [Console.GraphQl.PersistedQuery, Absinthe.Plug.DocumentProvider.Default],
        analyze_complexity: @graphql_limits[:analyze_complexity],
        max_complexity: @graphql_limits[:max_complexity],
        token_limit: @graphql_limits[:token_limit]
    end
  end

  scope "/", ConsoleWeb do
    get "/", PageController, :index
    get "/*path", PageController, :index
  end
end
