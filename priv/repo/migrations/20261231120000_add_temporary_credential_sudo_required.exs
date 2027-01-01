defmodule Console.Repo.Migrations.AddTemporaryCredentialSudoRequired do
  use Ecto.Migration

  def change do
    alter table(:temporary_credentials) do
      add :sudo_required, :boolean, default: true, null: false
    end
  end
end
