defmodule Console.Sentry do
  alias GRPC.Server.Adapters.ReportException

  # unknown, deadline_exceeded, internal and data_loss, which are our own failures rather than an answer to the caller
  @grpc_failures [GRPC.Status.unknown(), GRPC.Status.deadline_exceeded(), GRPC.Status.internal(), GRPC.Status.data_loss()]

  def filter_non_500(%Sentry.Event{original_exception: exception} = event) do
    cond do
      expected_grpc_error?(exception) -> nil

      Plug.Exception.status(exception) < 500 -> nil

      # Fall back to the default event filter.
      Sentry.DefaultEventFilter.exclude_exception?(exception, event.source) -> nil

      true -> event
    end
  end

  # The grpc server reports every error an rpc ends with, including those raised to refuse a call (eg its caller isn't
  # authenticated, or github turned down a devbox's pull request).  A crash wraps the exception that caused it instead.
  defp expected_grpc_error?(%ReportException{reason: %GRPC.RPCError{status: status}}), do: status not in @grpc_failures
  defp expected_grpc_error?(_), do: false
end
