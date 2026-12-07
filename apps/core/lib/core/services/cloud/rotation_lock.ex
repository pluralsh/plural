defmodule Core.Services.Cloud.RotationLock do
  @moduledoc """
  Per-instance advisory lock shared by every job that publishes an instance's saved configuration to its deployment
  (`TokenRotation`, `OidcRotation`).  Each of them syncs the whole configuration, so if they could overlap, one could
  republish a value the other had just rotated away (and possibly deleted).

  A session level advisory lock is held on one checked out connection, so a transaction on it still commits on its own
  while the lock spans the remote sync.  It's taken without waiting, so an overlapping rotation fails fast.
  """
  alias Core.Repo

  @spec with_lock(binary, (-> term)) :: term | {:error, binary}
  def with_lock(id, fun) do
    key = "cloud_instance_rotation:" <> id

    Repo.checkout(fn ->
      case Repo.query!("SELECT pg_try_advisory_lock(hashtextextended($1, 0))", [key]) do
        %{rows: [[true]]} ->
          try do
            fun.()
          after
            Repo.query!("SELECT pg_advisory_unlock(hashtextextended($1, 0))", [key])
          end
        _ -> {:error, "another rotation of instance #{id} is already running"}
      end
    end)
  end
end
