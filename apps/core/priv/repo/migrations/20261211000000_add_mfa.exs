defmodule Core.Repo.Migrations.AddMfa do
  use Ecto.Migration

  def change do
    alter table(:users) do
      add :mfa_enabled, :boolean, default: false, null: false
    end

    alter table(:accounts) do
      add :enforce_mfa, :boolean, default: false, null: false
    end

    create table(:mfa_devices, primary_key: false) do
      add :id,            :uuid, primary_key: true
      add :user_id,       references(:users, type: :uuid, on_delete: :delete_all), null: false
      add :type,          :integer, null: false
      add :name,          :string
      add :secret,        :text
      add :credential_id, :binary
      add :public_key,    :binary
      add :sign_count,    :bigint, default: 0
      add :confirmed,     :boolean, default: false, null: false
      add :last_used_at,  :utc_datetime_usec

      timestamps()
    end

    create index(:mfa_devices, [:user_id])
    create unique_index(:mfa_devices, [:credential_id])

    create table(:mfa_challenges, primary_key: false) do
      add :id,       :uuid, primary_key: true
      add :user_id,  references(:users, type: :uuid, on_delete: :delete_all), null: false
      add :type,     :integer, null: false
      add :state,    :binary
      add :attempts, :integer, default: 0, null: false

      timestamps()
    end

    create index(:mfa_challenges, [:user_id])
    create index(:mfa_challenges, [:inserted_at])
  end
end
