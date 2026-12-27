defmodule Console.MixProject do
  use Mix.Project

  def project do
    [
      app: :console,
      # deployed versions come from CONSOLE_VERSION (chart appVersion) and GIT_COMMIT at runtime
      version: "0.1.0",
      build_path: "_build",
      config_path: "config/config.exs",
      deps_path: "deps",
      lockfile: "mix.lock",
      elixir: "~> 1.16",
      elixirc_paths: elixirc_paths(Mix.env()),
      compilers: [:yecc, :leex] ++ Mix.compilers(),
      start_permanent: Mix.env() == :prod,
      deps: deps(),
      aliases: aliases(),
      releases: [
        console: [
          include_executables_for: [:unix],
          runtime_config_path: "rel/runtime.exs",
          applications: [
            runtime_tools: :permanent,
            opentelemetry_exporter: :permanent,
            opentelemetry: :permanent,
            console: :permanent
          ]
        ]
      ]
    ]
  end

  defp elixirc_paths(:test), do: ["lib", "test/support"]
  defp elixirc_paths(_), do: ["lib"]

  # Run "mix help compile.app" to learn about applications.
  def application do
    [
      mod: {Console.Application, []},
      extra_applications: [:logger, :runtime_tools, :ssh]
    ]
  end

  # Run "mix help deps" to learn about dependencies.
  defp deps do
    [
      {:ecto, "~> 3.13", override: true},
      {:ex_machina, "~> 2.8", only: :test},
      {:dns_cluster, "~> 0.2.0"},
      {:ex_aws, "~> 2.7"},
      {:ex_aws_cloudwatch, "~> 2.0"},
      {:ex_aws_sts, "~> 2.3.0"},
      {:ex_aws_secretsmanager, "~> 2.0"},
      {:google_api_secret_manager, "~> 0.23.0"},
      {:libvault, "~> 0.2.4"},
      {:configparser_ex, "~> 5.0"},
      {:crontab, "~> 1.1"},
      {:tentacat, "~> 2.0", git: "https://github.com/pluralsh/tentacat.git", ref: "c2c4c30b113c70b2ff2cd674fc04492b87d04100"},
      {:slack_elixir, git: "https://github.com/pluralsh/slack_elixir.git", ref: "49a65dcd0d63e3a4ce14a5ec1229569d18505340"},
      {:absinthe_client, "~> 0.1.0"},
      {:postgrex, "~> 0.22"},
      # Pin until the supervised Gun connection recovery fixes from grpc#568,
      # grpc#583, and grpc#586 are included in a release.
      {:grpc,
       github: "elixir-grpc/grpc",
       sparse: "grpc",
       ref: "b0d999892cb76e1d7b9bcabb02d22a4e9410fefc"},
      {:gun, "~> 2.4"},
      {:grpc_server, "~> 1.0"},
      {:recon, "~> 2.5"},
      {:phoenix, "~> 1.5"},
      {:phoenix_view, "~> 2.0"},
      {:phoenix_pubsub, "~> 2.0"},
      {:phoenix_ecto, "~> 4.0"},
      {:ecto_sql, "~> 3.13"},
      {:ex_aws_rds, "~> 2.0"},
      {:ex_json_schema, "~> 0.11.5"},
      {:decimal, "~> 3.0", override: true},
      {:text_diff, "~> 0.1"},

      # {:ecto_sqlite3, "~> 0.17"},
      {:yajwt, "~> 1.4"},
      {:joken, "~> 2.6"},
      {:mdex, "~> 0.1"},
      {:sentry, "~> 10.2.0"},
      {:absinthe_graphql_ws, git: "https://github.com/pluralsh/absinthe_graphql_ws.git", override: true},
      {:prom_ex, "~> 1.11.0"},
      {:telemetry_poller, "~> 1.1"},
      {:cowboy_telemetry, "~> 0.4"},
      {:telemetry_registry, "~> 0.3"},
      {:opentelemetry_api, "~> 1.5"},
      {:opentelemetry, "~> 1.7"},
      {:opentelemetry_exporter, "~> 1.10"},
      {:opentelemetry_bandit, "~> 0.3"},
      {:opentelemetry_phoenix, "~> 2.0"},
      {:opentelemetry_ecto, "~> 1.2"},
      {:opentelemetry_absinthe, "~> 2.4"},
      # hex 0.3.0 raises badarg on remote pids in $callers (fixed upstream in
      # open-telemetry/opentelemetry-erlang-contrib#480, unreleased); swap back to hex once > 0.3.0 ships
      {:opentelemetry_process_propagator,
        github: "open-telemetry/opentelemetry-erlang-contrib",
        sparse: "propagators/opentelemetry_process_propagator",
        ref: "0dfdfa512b60e5a4569d90e263ba4f62fbaab9a0",
        override: true},
      {:snap, "~> 0.11"},
      {:finch, "~> 0.19"},
      {:nimble_pool, "~> 1.1"},
      {:anubis_mcp, "~> 2.2"},
      {:piazza_core, "~> 0.3.9", git: "https://github.com/michaeljguarino/piazza_core", commit: "2a91145d0d567f1aab40d52843d77dfb491c424a", override: true},
      {:flow, "~> 1.2"},
      {:gen_stage, "~> 1.0", override: true},
      {:bourne, "~> 1.1"},
      # {:tiktoken, "~> 0.3"},
      {:phoenix_html, "~> 4.1"},
      {:parallel_task, "~> 0.1.0"},
      {:phoenix_live_reload, "~> 1.2", only: :dev},
      {:gettext, "~> 0.11"},
      {:oaskit, "~> 0.9"},
      {:jason, "~> 1.0"},
      {:plug_cowboy, "~> 2.7"},
      {:cowboy, "~> 2.12"},
      {:uniq, "~> 0.4"},
      {:oauth2, "~> 2.1"},
      {:mermaid_validator, git: "https://github.com/pluralsh/mermaid-validator.git", tag: "v0.1.2"},
      {:rustler, "~> 0.37", optional: true, override: true},
      {:mix_audit, "~> 2.0", only: [:dev, :test], runtime: false},
      {:sobelow, "~> 0.8", only: [:dev, :test]},
      {:absinthe, "~> 1.10"},
      {:absinthe_relay, "~> 1.6"},
      {:absinthe_plug, "~> 1.5", git: "https://github.com/absinthe-graphql/absinthe_plug.git", commit: "3a984cc341ebb32c79e7ae58b4ebd116d5c62f9e", override: true},
      {:absinthe_phoenix, "~> 2.0"},
      {:dataloader, "~> 2.0"},
      {:cors_plug, "~> 2.0"},
      {:timex, "~> 3.7.13"},
      {:zstream, "~> 0.6"},
      {:csv, "~> 3.2"},
      {:yaml_rustler, "~> 0.3.0", git: "https://github.com/pluralsh/yaml_rustler.git", branch: "main"},
      {:torque, "~> 0.6.0", git: "https://github.com/pluralsh/torque.git", branch: "main"},
      {:google_api_ai_platform, "~> 0.27"},
      {:goth, "~> 1.4", git: "https://github.com/pluralsh/goth.git", branch: "plrl-cleanup", commit: "4958159d1e9acec2154590ecacc732ecd58f8312", override: true},
      {:poison, "~> 6.0", override: true},
      {:ets, "~> 0.9"},
      {:reverse_proxy_plug, "~> 3.0"},
      {:kazan, "~> 0.11", github: "michaeljguarino/kazan", ref: "6af7454a113353b844946403ce81f3bbfec682bf"},
      {:comeonin, "~> 5.3"},
      {:path_glob, "~> 0.2.0"},
      {:argon2_elixir, "~> 4.1"},
      {:nimble_parsec, "~> 1.4", override: true},
      {:guardian, "~> 2.4"},
      {:accessible, "~> 0.3.0"},
      {:httpoison, "~> 3.0", github: "pluralsh/httpoison", branch: "fix-certs", commit: "75f6305ce8c89b39d12574008e596785d65d4d1c", override: true},
      {:nebulex, "~> 2.6"},
      {:shards, "~> 1.0"},      #=> For using :shards as backend
      {:decorator, "~> 1.3"},   #=> For using Caching Annotations
      {:telemetry, "~> 1.0"},
      {:apq, "~> 2.0"},
      {:deep_merge, "~> 1.0"},
      {:ymlr, "~> 2.0"},
      {:remote_ip, "~> 1.2.0"},
      {:erlsom, "~> 1.5.1"},
      {:inflex, "~> 2.0.0"},
      {:websockex, "~> 0.5.1", override: true},
      {:briefly, "~> 0.5.0"},
      {:libring, "~> 1.7"},
      {:http_stream, "~> 1.0.0"},
      {:solid, "~> 1.0.0-rc.0"},
      {:x509, "~> 0.9.2"},
      {:swoosh, "~> 1.18"},
      # phoenix_swoosh is pinned to 0.3.x because newer versions require
      # phoenix_html ~> 3.0, but the rest of the project still uses ~> 2.11.
      {:phoenix_swoosh, "~> 1.2.1"},
      {:gen_smtp, "~> 1.3", override: true},
      {:slipstream, "~> 1.0"},
      {:hut, "~> 1.3", manager: :rebar3, override: true},
      {:ex_doc, "~> 0.16", only: :dev, runtime: false, override: true},
      {:tesla, "~> 1.18"},
      {:oidcc, "~> 3.3"},
      {:hackney, "~> 4.0", override: true},
      {:protobuf, "~> 0.17", override: true},
      {:scribe, "~> 0.11"},
      {:bandit, "~> 1.12"},
      {:caramelize, "~> 1.2"},
      {:req_llm, github: "pluralsh/req_llm", ref: "4ed5dea8e4b4a0b9de423bc9ec8c4f270a9229a9"},
      {:sweet_xml, ">= 0.0.0"},
      {:jaqex, "~> 0.1.3"},
      {:waffle, "~> 1.1", git: "https://github.com/jopedroliveira/waffle.git", tag: "v1.1.9-azure.3", override: true},
      {:waffle_ecto, "~> 0.0"},
      {:ex_aws_s3, "~> 2.0"},
      {:ex_aws_auth, "~> 1.6"},
      {:pgvector, "~> 0.3.0"},
      {:regolix, "~> 0.3.3", git: "https://github.com/pluralsh/regolix.git", tag: "master"},
      {:ex_monty, "~> 0.6.1", git: "https://github.com/pluralsh/ex_monty.git", ref: "4d90153cc4301e307bdb56877b46aa9a38961c7c"},

      # if using the Mint adapter:
      {:castore, "~> 1.0", override: true},
      {:req, "~> 0.7.2", override: true},
      {:mint, "~> 1.6", override: true},
      {:botanist, "~> 0.1.0", git: "https://github.com/michaeljguarino/botanist.git", branch: "ecto3"},
      {:elixpath, "~> 0.1.1", git: "https://github.com/mtannaan/elixpath.git"},
      {:mimic, "~> 1.11", only: :test},
      {:hammer, "~> 6.0"},
      {:hammer_plug, "~> 3.0", git: "https://github.com/pluralsh/hammer-plug.git", branch: "runtime-config"}
    ]
  end

  defp aliases do
    [
      "ecto.setup": ["ecto.create", "ecto.migrate", "run priv/repo/seeds.exs"],
      "ecto.reset": ["ecto.drop", "ecto.setup"],
      test: ["ecto.create --quiet", "agent.chart", "ecto.migrate", "elasticsearch.down", "elasticsearch.up", "test"]
    ]
  end
end
