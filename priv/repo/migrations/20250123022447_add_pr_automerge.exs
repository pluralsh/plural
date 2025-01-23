defmodule Console.Repo.Migrations.AddPrAutomerge do
  use Ecto.Migration

  def change do
    create table(:pr_automerges, primary_key: false) do
      field :id,          :uuid, primary_key: true
      field :actor,       :string
      field :name,        :string
      field :labels,      {:array, :string}
      field :title_regex, :string
      field :merge_config, :map

      field :connection_id, references(:scm_connections, type: :uuid, on_delete: :delete_all)

      timestamps()
    end

    create unique_index(:pr_automerges, [:name])
    create index(:pr_automerges, [:connection_id])
  end
end
