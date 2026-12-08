defmodule Core.Repo.Migrations.AddEnforceDomainMappings do
  use Ecto.Migration

  def change do
    alter table(:accounts) do
      add :enforce_domain_mappings, :boolean, default: false, null: false
    end
  end
end
