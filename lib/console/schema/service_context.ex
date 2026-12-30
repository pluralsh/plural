defmodule Console.Schema.ServiceContext do
  use Console.Schema.Base
  alias Console.Schema.Project

  defmodule Secret do
    use Console.Schema.Base
    alias Console.Schema.FieldMove

    embedded_schema do
      field :name, :string
      # legacy storage, still written alongside `encrypted_value` (see `Console.Schema.FieldMove`) so older nodes keep
      # reading the right value.  `Piazza.Ecto.EncryptedString` is retained on purpose, swapping it in place would make
      # them read ciphertext as the secret.  Always read through `value/1`.
      field :value, Piazza.Ecto.EncryptedString
      field :encrypted_value, Console.Schema.EncryptedString
    end

    @doc "The secret's value, wherever it's stored"
    def value(%__MODULE__{encrypted_value: v}) when is_binary(v), do: v
    def value(%__MODULE__{value: v}), do: v
    def value(_), do: nil

    @doc "whether the raw json (of one secret or a list) still keeps a value in the legacy field"
    def legacy?(list) when is_list(list), do: Enum.any?(list, &legacy?/1)
    def legacy?(%{} = raw) do
      case {raw["value"], raw["encrypted_value"]} do
        {v, e} when is_binary(v) and v != "" and e in [nil, ""] -> true
        _ -> false
      end
    end
    def legacy?(_), do: false

    @doc "copies legacy values into the encrypted field, without changing what `value/1` returns"
    def migrate(list) when is_list(list), do: Enum.map(list, &migrate/1)
    def migrate(%__MODULE__{} = secret) do
      case value(secret) do
        v when is_binary(v) and v != "" -> %{secret | encrypted_value: v}
        _ -> secret
      end
    end
    def migrate(other), do: other

    def changeset(model, attrs) do
      attrs = FieldMove.route(attrs, :value, :encrypted_value, value(model))

      model
      |> cast(attrs, [:name, :value, :encrypted_value])
      |> validate_required([:name])
      |> validate_value()
    end

    defp validate_value(cs) do
      case value(Ecto.Changeset.apply_changes(cs)) do
        v when is_binary(v) -> cs
        _ -> add_error(cs, :value, "can't be blank")
      end
    end
  end

  schema "service_contexts" do
    field :name,          :string
    field :configuration, :map
    # set when it's read through a service whose secrets the reader can see
    field :secrets_readable, :boolean, virtual: true, default: false

    embeds_many :secrets, Secret, on_replace: :delete

    belongs_to :project, Project

    timestamps()
  end

  def for_names(query \\ __MODULE__, names) do
    from(c in query, where: c.name in ^names)
  end

  @valid ~w(name configuration project_id)a

  def changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, @valid)
    |> cast_embed(:secrets, with: &Secret.changeset/2)
    |> validate_length(:name, max: 1000)
    |> foreign_key_constraint(:project_id)
    |> validate_required([:name])
  end
end
