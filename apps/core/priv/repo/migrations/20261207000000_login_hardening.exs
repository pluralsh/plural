defmodule Core.Repo.Migrations.LoginHardening do
  use Ecto.Migration

  def change do
    alter table(:domain_mappings) do
      add :verified,           :boolean, default: false, null: false
      add :verification_token, :string
      add :verified_at,        :utc_datetime_usec
    end

    # existing mappings predate verification, so they keep working until re-verified
    execute "UPDATE domain_mappings SET verified = true, verified_at = now()", ""

    alter table(:login_tokens) do
      add :ip,      :string
      add :country, :string
      add :city,    :string
    end
  end
end
