defmodule Core.Repo.Migrations.AddPersistedTokenScopes do
  use Ecto.Migration

  def change do
    alter table(:persisted_tokens) do
      add :scopes, {:array, :map}
    end
  end
end
