defmodule Core.Repo.Migrations.DomainMappingsCaseInsensitive do
  use Ecto.Migration

  def up do
    %{rows: conflicts} = repo().query!("""
      SELECT lower(domain), array_agg(DISTINCT account_id::text)
      FROM domain_mappings
      GROUP BY lower(domain)
      HAVING count(DISTINCT account_id) > 1
    """)

    if conflicts != [] do
      details = Enum.map_join(conflicts, "\n", fn [domain, accounts] -> "  #{domain}: #{Enum.join(accounts, ", ")}" end)
      raise "domain mappings differing only by case belong to multiple accounts, resolve these manually:\n#{details}"
    end

    execute """
      DELETE FROM domain_mappings dm
      USING (
        SELECT id, row_number() OVER (
          PARTITION BY lower(domain)
          ORDER BY enable_sso DESC NULLS LAST, inserted_at ASC
        ) AS rn
        FROM domain_mappings
      ) ranked
      WHERE dm.id = ranked.id AND ranked.rn > 1
    """

    execute "UPDATE domain_mappings SET domain = lower(domain) WHERE domain <> lower(domain)"

    create unique_index(:domain_mappings, ["lower(domain)"], name: :domain_mappings_lower_domain_index)
  end

  def down do
    drop_if_exists index(:domain_mappings, ["lower(domain)"], name: :domain_mappings_lower_domain_index)
  end
end
