defmodule Console.Repo.Migrations.WidenSentinelRunJobError do
  use Ecto.Migration

  def up do
    alter table(:sentinel_run_jobs) do
      modify :error, :string, size: 2048
    end
  end

  # errors saved since may not fit in the default size
  def down, do: :ok
end
