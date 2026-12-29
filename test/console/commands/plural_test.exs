defmodule Console.Commands.PluralTest do
  use ExUnit.Case, async: false
  alias Console.Commands.{Plural, Tee}

  test "templates don't run with the console's environment" do
    {:ok, bin} = Briefly.create(directory: true)
    File.write!(Path.join(bin, "plural"), "#!/bin/sh\nenv\n")
    File.chmod!(Path.join(bin, "plural"), 0o755)

    path = System.get_env("PATH")
    System.put_env(%{"PATH" => "#{bin}:#{path}", "TEMPLATE_TEST_SECRET" => "hidden"})
    on_exit(fn ->
      System.put_env("PATH", path)
      System.delete_env("TEMPLATE_TEST_SECRET")
    end)

    {:ok, tee} = Plural.template("conf.yaml", bin, nil, [{"HTTPS_PROXY", "http://proxy"}])
    out = Tee.output(tee)

    refute out =~ "TEMPLATE_TEST_SECRET"
    assert out =~ "HTTPS_PROXY=http://proxy"
    assert out =~ "PATH=#{bin}"
  end
end
