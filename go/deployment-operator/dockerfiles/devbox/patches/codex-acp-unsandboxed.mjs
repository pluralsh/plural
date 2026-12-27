// Takes Codex's own sandbox out of codex-acp's session modes: the devbox is the sandbox, and Codex's (no network,
// writes only under the workspace) breaks package downloads through the box's egress proxy. Without a sandbox to
// escalate out of, `on-request` never asks, so the asking modes ask about everything not known to be safe.
//
//   node codex-acp-unsandboxed.mjs <codex-acp dist/index.js>
//
// Fails when the mode definitions changed shape, so an adapter bump can't silently bring the sandbox back. Since
// 2.18 the workspace mode spells out its sandbox and the agent (auto review) mode reuses it by reference.
import { readFileSync, writeFileSync } from 'node:fs'

const [file] = process.argv.slice(2)
let src = readFileSync(file, 'utf8')
const unsandboxed = (reviewer) => `"untrusted",\n    "${reviewer}",\n    { type: "dangerFullAccess" },\n    "danger-full-access"`
const modes = [
  ['workspace', /"on-request",\s*"user",\s*\{\s*type: "workspaceWrite",[^}]*\},\s*"workspace-write"/g, unsandboxed('user')],
  ['agent', /"on-request",\s*"auto_review",\s*_AgentMode\.WorkspaceWrite\.sandboxPolicy,\s*"workspace-write"/g, unsandboxed('auto_review')],
]
for (const [name, sandboxed, replacement] of modes) {
  const found = src.match(sandboxed)?.length ?? 0
  if (found !== 1) {
    console.error(`${file}: expected the ${name} mode's sandbox once, found ${found}`)
    process.exit(1)
  }
  src = src.replace(sandboxed, replacement)
}
writeFileSync(file, src)
