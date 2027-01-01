defmodule Console.SentryTest do
  use ExUnit.Case, async: true
  alias GRPC.Server.Adapters.ReportException

  defp report(exception), do: event(ReportException.new([req: :ok], exception))

  defp event(exception), do: Console.Sentry.filter_non_500(Sentry.Event.create_event(exception: exception))

  test "errors a grpc call is refused with aren't reported" do
    for status <- ~w(failed_precondition unauthenticated not_found invalid_argument permission_denied unavailable)a,
      do: refute report(GRPC.RPCError.exception(status: status, message: "no"))
  end

  test "grpc failures of our own are" do
    for status <- ~w(unknown internal deadline_exceeded data_loss)a,
      do: assert %Sentry.Event{} = report(GRPC.RPCError.exception(status: status, message: "oops"))
    assert %Sentry.Event{} = report(%RuntimeError{message: "crashed"})
  end

  test "http errors are only reported if they're ours" do
    refute event(%Ecto.NoResultsError{message: "not found"})
    assert %Sentry.Event{} = event(%RuntimeError{message: "crashed"})
  end
end
