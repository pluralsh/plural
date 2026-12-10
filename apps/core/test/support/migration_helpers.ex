defmodule Core.MigrationHelpers do
  @moduledoc """
  Runs a real migration file against the test database, so data migrations can be tested against rows seeded by the
  test.  Everything it changes is rolled back with the rest of the test by the sql sandbox.

  `Ecto.Migrator` can't be used inside the sandbox: it holds the connection in a transaction for its migration lock
  while running the migration from another process, which deadlocks on the single sandboxed connection.  So this
  goes straight to `Ecto.Migration.Runner`, which is what the migrator uses to execute a migration, in the calling
  process.  No migration lock is taken and nothing is recorded in `schema_migrations`.
  """

  @doc """
  Runs `up` for the migration in `priv/repo/migrations/<file>`, returns `:ok`
  """
  @spec run_migration(binary) :: :ok
  def run_migration(file) do
    module = load(file)
    version = System.unique_integer([:positive, :monotonic])
    operation = if function_exported?(module, :up, 0), do: :up, else: :change
    Ecto.Migration.Runner.run(Core.Repo, Core.Repo.config(), version, module, :forward, operation, :up, log: false)
    :ok
  end

  # migrations aren't compiled with the app, so require the file once (requiring it again would redefine the module)
  defp load(file) do
    path = Path.join([:code.priv_dir(:core), "repo", "migrations", file])
    module = module_name(path)
    unless Code.ensure_loaded?(module), do: Code.require_file(path)
    module
  end

  # `defmodule Core.Repo.Migrations.Foo do` -> Core.Repo.Migrations.Foo
  defp module_name(path) do
    [_, name] = Regex.run(~r/defmodule\s+([\w\.]+)\s+do/, File.read!(path))
    Module.concat([name])
  end
end
