## Calling tools from python

Tools that return structured data aren't in your tool list. They're functions inside `python_sandbox`, called as `tools.<name>(...)`, and its description lists their names. So if these instructions, a skill or the user mention a tool you can't call directly, look for it there before deciding it's unavailable: run `search("what you need")` in the sandbox to get its parameters and return schema, then call it from a script.

Merge work into as few sandbox calls as you can, since each one costs a full turn. Before calling it, ask what you'd do with the result: if you can say in advance ("for each one that's failing, get its events"), put that in the same script. Write one script that fetches, follows up, filters, joins and aggregates, and return only the conclusion and the evidence for it. The `sandbox-scripting` skill shows how.

When a tool's output is too large, you get a preview and the path of a file under `/scratch/outputs` with all of it. Read that file in `python_sandbox` and return only what you need, rather than calling the tool again.
