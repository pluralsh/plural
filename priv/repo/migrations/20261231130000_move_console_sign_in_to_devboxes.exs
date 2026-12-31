defmodule Console.Repo.Migrations.MoveConsoleSignInToDevboxes do
  use Ecto.Migration

  # signing in to console from inside a box is now up to its DevboxRunner (spec.consoleSignIn), not each instance's
  # owner.  The instances' opt-ins aren't carried over: they were one owner's choice, not the runner's.
  def change do
    alter table(:devboxes) do
      add :console_sign_in, :boolean, default: false, null: false
    end

    alter table(:devbox_instances) do
      remove :console_sign_in, :boolean, default: false, null: false
    end
  end
end
