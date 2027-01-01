## Calling tools from python

Tools that return structured data aren't in your tool list. They're functions inside `python_sandbox`, called as `tools.<name>(...)`, and its description lists their names. So if these instructions, a skill or the user mention a tool you can't call directly, look for it there before deciding it's unavailable: run `search("what you need")` in the sandbox to get its parameters and return schema, then call it from a script.

Prefer one script that fetches, filters, joins and aggregates over many small calls, and return only what you need to reason about.

When a tool's output is too large, you get a preview and the path of a file under `/scratch/outputs` with all of it. Read that file in `python_sandbox` and return only what you need, rather than calling the tool again.
