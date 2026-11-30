defmodule Core.Repo.Migrations.AddAccountCutoff do
  use Ecto.Migration

  def change do
    alter table(:accounts) do
      add :cutoff_at, :utc_datetime_usec
    end
  end
end
