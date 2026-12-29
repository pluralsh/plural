import {
  DevboxAgentFragment,
  DevboxAgentType,
  DevboxForegroundState,
  DevboxInteractionFragment,
  DevboxInteractionKind,
  DevboxSessionCapabilitiesFragment,
  DevboxThreadFragment,
  DevboxThreadKind,
  DevboxThreadStage,
  DevboxThreadStatus,
} from 'generated/graphql'
import { prettifyPrompt } from 'components/utils/contentEditableChips'
import { isNonNullable } from 'utils/isNonNullable'

export type DevboxThreadAction = 'rename' | 'fork' | 'resume' | 'delete'

export type DevboxThreadState =
  | 'running'
  | 'awaiting approval'
  | 'needs you'
  | 'waiting'
  | 'idle'
  | 'closed'

// the thread param while composing a new session
export const NEW_SESSION = 'new'

// the thread in the URL, else the first live top-level one
export function selectedThread(
  threads: Nullable<Nullable<DevboxThreadFragment>[]>,
  threadId: Nullable<string>
) {
  if (threadId === NEW_SESSION) return undefined
  const all = (threads ?? []).filter(isNonNullable)
  // else the most recently active top-level thread, not the server's order
  return (
    all.find((t) => t.id === threadId) ??
    all
      .filter(
        (t) =>
          t.kind !== DevboxThreadKind.Subagent &&
          t.status !== DevboxThreadStatus.Deleted
      )
      .toSorted((a, b) =>
        `${b.lastActivityAt ?? b.insertedAt ?? ''}`.localeCompare(
          `${a.lastActivityAt ?? a.insertedAt ?? ''}`
        )
      )[0]
  )
}

// the top-level thread a subagent (at any depth) works for
export function rootThread(
  threads: Nullable<Nullable<DevboxThreadFragment>[]>,
  thread: Nullable<DevboxThreadFragment>
) {
  const byId = new Map(
    (threads ?? []).filter(isNonNullable).map((t) => [t.id, t])
  )
  const seen = new Set<string>()
  let root = thread
  while (
    root?.kind === DevboxThreadKind.Subagent &&
    root.parent?.id &&
    !seen.has(root.id)
  ) {
    seen.add(root.id)
    const parent = byId.get(root.parent.id)
    if (!parent) break
    root = parent
  }
  return root ?? undefined
}

// a thread's pending interactions count over its foreground state, which a
// subagent idled by its parent no longer reports
export function threadState(
  thread: Pick<DevboxThreadFragment, 'status' | 'foregroundState'>,
  pending: Pick<DevboxInteractionFragment, 'kind'>[] = []
): DevboxThreadState {
  if (
    thread.status === DevboxThreadStatus.Closed ||
    thread.status === DevboxThreadStatus.Deleted
  )
    return 'closed'
  if (pending.some((i) => i.kind === DevboxInteractionKind.Permission))
    return 'awaiting approval'
  if (
    pending.length ||
    thread.foregroundState === DevboxForegroundState.RequiresAction
  )
    return 'needs you'
  if (thread.status === DevboxThreadStatus.Waiting) return 'waiting'
  if (thread.foregroundState === DevboxForegroundState.Running) return 'running'
  return 'idle'
}

// titles taken from a prompt carry its file mention tags
const FILE_MENTION_TAG =
  /<plrl-devbox-file\s+path="([^"]*)"\s*(?:\/>|><\/plrl-devbox-file>)/g

// prompt text with file mention tags shown as @name, and the other chips
// (picked elements) as their labels
export const promptPreview = (text: string) =>
  prettifyPrompt(
    text.replace(
      FILE_MENTION_TAG,
      (_, path: string) =>
        `@${path.replace(/\/$/, '').split('/').pop() || path}`
    )
  )

export const threadTitle = (
  thread: Pick<DevboxThreadFragment, 'title' | 'agentTitle' | 'id'>
) => promptPreview(thread.title || thread.agentTitle || 'Untitled thread')

export function capabilitiesFor(
  agents: Nullable<Nullable<DevboxAgentFragment>[]>,
  agent: Nullable<DevboxAgentType>
): DevboxSessionCapabilitiesFragment {
  return agents?.find((a) => a?.type === agent)?.sessionCapabilities ?? {}
}

// Every thread operation is an ACP built-in, so actions the agent doesn't
// advertise are hidden. Delete always works: it's console-side only without
// agent support. Actions that came back UNSUPPORTED at runtime are hidden too.
// There's no close: a finished thread is already completed, and prompting it
// carries on, so closing only freed the agent's session for a resume step.
// Threads closed before keep resume.
export function availableThreadActions(
  thread: Pick<DevboxThreadFragment, 'status' | 'kind'>,
  caps: DevboxSessionCapabilitiesFragment,
  unsupported: ReadonlySet<DevboxThreadAction> = new Set()
): DevboxThreadAction[] {
  if (thread.kind === DevboxThreadKind.Subagent) return []
  const closed =
    thread.status === DevboxThreadStatus.Closed ||
    thread.status === DevboxThreadStatus.Deleted
  const actions: DevboxThreadAction[] = ['rename']
  if (caps.fork && !closed) actions.push('fork')
  if (closed && (caps.resume || caps.load)) actions.push('resume')
  if (thread.status !== DevboxThreadStatus.Deleted) actions.push('delete')
  return actions.filter((a) => !unsupported.has(a))
}

export const canImportSessions = (
  agents: Nullable<Nullable<DevboxAgentFragment>[]>
) => (agents ?? []).some((a) => a?.sessionCapabilities?.list)

export type DevboxThreadNode = DevboxThreadFragment & {
  children: DevboxThreadFragment[]
}

// top-level threads, each with the subagents it spawned
export function buildThreadTree(
  threads: Nullable<Nullable<DevboxThreadFragment>[]>
): DevboxThreadNode[] {
  const list = (threads ?? []).filter(isNonNullable)
  const children = new Map<string, DevboxThreadFragment[]>()
  for (const t of list) {
    if (t.kind !== DevboxThreadKind.Subagent || !t.parent?.id) continue
    children.set(t.parent.id, [...(children.get(t.parent.id) ?? []), t])
  }
  return list
    .filter((t) => t.kind !== DevboxThreadKind.Subagent || !t.parent?.id)
    .filter((t) => t.status !== DevboxThreadStatus.Deleted)
    .toSorted((a, b) =>
      `${b.lastActivityAt ?? b.insertedAt ?? ''}`.localeCompare(
        `${a.lastActivityAt ?? a.insertedAt ?? ''}`
      )
    )
    .map((t) => ({ ...t, children: children.get(t.id) ?? [] }))
}

export const THREAD_STAGES = [
  { stage: DevboxThreadStage.NeedsReview, label: 'Needs review' },
  { stage: DevboxThreadStage.Running, label: 'Running' },
  { stage: DevboxThreadStage.Completed, label: 'Completed' },
] as const

export type DevboxThreadGroup = (typeof THREAD_STAGES)[number] & {
  threads: DevboxThreadNode[]
}

// the thread tree split by the server-computed stage, empty stages dropped
export function groupThreadsByStage(
  tree: DevboxThreadNode[]
): DevboxThreadGroup[] {
  return THREAD_STAGES.map((group) => ({
    ...group,
    threads: tree.filter((t) => t.stage === group.stage),
  })).filter((group) => group.threads.length)
}

export const ALL_REPOSITORIES_CWD = '~'
export const repoCwd = (name: string) => `~/${name}`
