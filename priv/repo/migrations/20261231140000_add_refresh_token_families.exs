defmodule Console.Repo.Migrations.AddRefreshTokenFamilies do
  use Ecto.Migration

  def change do
    alter table(:refresh_tokens) do
      add :family_id,   :uuid
      add :replaced_ip, :string
    end
  end
end
