defmodule Core.Schema.DomainMapping do
  use Piazza.Ecto.Schema
  alias Core.Schema.Account

  @verification_prefix "_plural-verification"

  schema "domain_mappings" do
    field :domain,               :string
    field :enable_sso,           :boolean
    field :workos_connection_id, :string
    field :verified,             :boolean, default: false
    field :verification_token,   :string
    field :verified_at,          :utc_datetime_usec

    belongs_to :account, Account

    timestamps()
  end

  def for_account(query \\ __MODULE__, aid) do
    from(dm in query, where: dm.account_id == ^aid)
  end

  def for_domains(query \\ __MODULE__, domains) do
    domains = Enum.map(domains, &String.downcase/1)
    from(dm in query, where: fragment("lower(?)", dm.domain) in ^domains)
  end

  def for_domain_insensitive(query \\ __MODULE__, domain) do
    domain = String.downcase(domain)
    from(dm in query, where: fragment("lower(?)", dm.domain) == ^domain)
  end

  def for_connection(query \\ __MODULE__, conn_id) do
    from(dm in query, where: dm.workos_connection_id == ^conn_id)
  end

  def verified(query \\ __MODULE__) do
    from(dm in query, where: dm.verified)
  end

  @doc "the mapping, only if its domain and verification token are still the ones that were checked"
  def unchanged(query \\ __MODULE__, %__MODULE__{id: id, domain: domain, verification_token: token}) do
    from(dm in query, where: dm.id == ^id and dm.domain == ^domain and dm.verification_token == ^token)
  end

  @doc "the dns name an account must publish its verification token under as a TXT record"
  def verification_record(%__MODULE__{domain: domain}), do: "#{@verification_prefix}.#{domain}"

  @restricted Core.priv_file!("generic_emails.txt") |> String.split(~r/\s+/)

  def restricted(), do: @restricted

  @valid ~w(domain account_id enable_sso workos_connection_id)a

  def changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, @valid)
    |> update_change(:domain, &String.downcase/1)
    |> reset_verification()
    |> unique_constraint(:domain)
    |> unique_constraint(:domain, name: :domain_mappings_lower_domain_index)
    |> validate_exclusion(:domain, @restricted, message: "cannot create domain mappings for consumer email domains")
    |> foreign_key_constraint(:account_id)
    |> validate_required([:domain])
  end

  def verify_changeset(model) do
    change(model, %{verified: true, verified_at: Timex.now()})
  end

  defp reset_verification(%Ecto.Changeset{data: %{domain: prev}} = cs) when is_binary(prev) do
    case get_change(cs, :domain) do
      domain when is_binary(domain) and domain != prev ->
        change(cs, %{verified: false, verified_at: nil, verification_token: gen_token()})
      _ -> ensure_token(cs)
    end
  end
  defp reset_verification(cs), do: ensure_token(cs)

  defp ensure_token(cs) do
    case get_field(cs, :verification_token) do
      nil -> put_change(cs, :verification_token, gen_token())
      _ -> cs
    end
  end

  defp gen_token() do
    "plural-domain-verification=" <> (:crypto.strong_rand_bytes(24) |> Base.url_encode64(padding: false))
  end
end
