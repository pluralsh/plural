defmodule Console.Devboxes.ConsoleSignInTest do
  use Console.DataCase, async: true
  alias Console.Devboxes

  defp instance(allowed, attrs \\ []) do
    devbox = insert(:devbox, console_sign_in: allowed)
    insert(:devbox_instance, Keyword.merge([devbox: devbox, status: :running], attrs))
  end

  defp subscribe(inst), do: Phoenix.PubSub.subscribe(Console.PubSub, Devboxes.sign_in_topic(inst.id))

  describe "upsert_devbox/2" do
    test "a runner no longer allowing sign-ins closes its live instances' sockets" do
      inst = instance(true)
      devbox = inst.devbox
      ended = insert(:devbox_instance, devbox: devbox, status: :completed)
      other = instance(true)
      Enum.each([inst, ended, other], &subscribe/1)

      {:ok, updated} = Devboxes.upsert_devbox(%{name: devbox.name, console_sign_in: true}, devbox.cluster)
      assert updated.console_sign_in
      refute_receive %Phoenix.Socket.Broadcast{event: "disconnect"}, 50

      {:ok, updated} = Devboxes.upsert_devbox(%{name: devbox.name, console_sign_in: false}, devbox.cluster)
      refute updated.console_sign_in
      assert_receive %Phoenix.Socket.Broadcast{event: "disconnect", topic: topic}
      assert topic == Devboxes.sign_in_topic(inst.id)
      refute_receive %Phoenix.Socket.Broadcast{event: "disconnect"}, 50

      refute Devboxes.console_sign_in_allowed?(inst.id, inst.user)
    end

    test "it's off unless the runner sets it" do
      {:ok, devbox} = Devboxes.upsert_devbox(%{name: "box"}, insert(:cluster, allow_agents: true))
      refute devbox.console_sign_in
    end
  end

  describe "notify/2" do
    test "an instance ending closes the sockets a sign-in opened from it" do
      inst = instance(true)
      subscribe(inst)

      Devboxes.notify({:ok, %{inst | status: :running}}, :update)
      refute_receive %Phoenix.Socket.Broadcast{event: "disconnect"}, 50

      Devboxes.notify({:ok, %{inst | status: :completed}}, :update)
      assert_receive %Phoenix.Socket.Broadcast{event: "disconnect"}
    end
  end

  describe "console_sign_in_allowed?/2" do
    test "only the owner's sign-in, from a live instance of a runner allowing it" do
      inst = instance(true)
      off = instance(false)
      ended = instance(true, status: :completed)

      assert Devboxes.console_sign_in_allowed?(nil, insert(:user))
      assert Devboxes.console_sign_in_allowed?(inst.id, inst.user)
      refute Devboxes.console_sign_in_allowed?(inst.id, insert(:user))
      refute Devboxes.console_sign_in_allowed?(off.id, off.user)
      refute Devboxes.console_sign_in_allowed?(ended.id, ended.user)
      refute Devboxes.console_sign_in_allowed?("not-an-id", inst.user)
      refute Devboxes.console_sign_in_allowed?(Ecto.UUID.generate(), inst.user)
    end

    test "reads the instance from a socket's x headers" do
      assert Devboxes.sign_in_instance([{"x-forwarded-for", "1.2.3.4"}, {"X-Plural-Devbox-Instance", "i-1"}]) == "i-1"
      assert Devboxes.sign_in_instance([{"x-forwarded-for", "1.2.3.4"}]) == nil
      assert Devboxes.sign_in_instance(nil) == nil
    end
  end
end
