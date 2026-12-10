defmodule Core.Repo.Migrations.AddEnforceGoogleAuth do
  use Ecto.Migration

  def change do
    alter table(:accounts) do
      add :enforce_google_auth, :boolean, default: false, null: false
    end
  end
end
