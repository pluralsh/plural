import {
  Button,
  Chip,
  EditIcon,
  Flex,
  GitForkIcon,
  ICON_FRAME_ICON_SIZE,
  Input,
  ListBoxItem,
  Modal,
  PlayFilledIcon,
  TrashCanIcon,
  WarningIcon,
} from '@pluralsh/design-system'
import { WorkbenchEmptyText } from 'components/workbenches/common/WorkbenchEmptyState'
import { WorkbenchJobPrChip } from 'components/workbenches/common/WorkbenchJobPrIcon'
import { ApolloError } from '@apollo/client'
import usePersistedState from 'components/hooks/usePersistedState'
import { ProgressRingGlyph } from 'components/workbenches/common/IssueStatusGlyph'
import { Collapse } from 'components/workbenches/common/Collapse'
import { PlusMinusSC } from 'components/workbenches/common/PlusMinus'
import {
  QuietGroupHeader,
  QuietGroupSC,
} from 'components/workbenches/common/QuietGroupHeader'
import { GqlError } from 'components/utils/Alert'
import { Confirm } from 'components/utils/Confirm'
import { MoreMenu } from 'components/utils/MoreMenu'
import { useSimpleToast } from 'components/utils/SimpleToastContext'
import { TRUNCATE } from 'components/utils/truncate'
import { CaptionP } from 'components/utils/typography/Text'
import {
  DevboxAgentType,
  DevboxInstanceFragment,
  DevboxInstanceStatus,
  DevboxPullRequestFragment,
  DevboxThreadFragment,
  DevboxThreadStage,
  useDeleteDevboxThreadMutation,
  useDevboxImportableSessionsQuery,
  useForkDevboxThreadMutation,
  useImportDevboxThreadMutation,
  useRenameDevboxThreadMutation,
  useResumeDevboxThreadMutation,
  WorkbenchJobStatus,
} from 'generated/graphql'
import { ReactNode, useMemo, useState } from 'react'
import { JobStatusIcon } from '../WorkbenchJobsGroupedList'
import styled from 'styled-components'
import { formatShortAge, fromNow } from 'utils/datetime'
import { isNonNullable } from 'utils/isNonNullable'
import { pendingInteractions } from './devboxInteractions'
import { isUnsupportedError } from './devboxErrors'
import { isInstanceTerminal } from './devboxIdle'
import {
  pullRequestsByThread,
  pullRequestsStatus,
  useDevboxPullRequests,
} from './devboxPullRequests'
import { attributeInteractions } from './devboxApprovals'
import { DevboxAgentIcon } from './DevboxChips'
import { agentLabel } from './devboxStartForm'
import { DevboxTimelineStore } from './devboxTimeline'
import { pendingInteractionsFor } from './devboxSubagentState'
import {
  availableThreadActions,
  buildThreadTree,
  capabilitiesFor,
  DevboxThreadAction,
  DevboxThreadNode,
  DevboxThreadState,
  groupThreadsByStage,
  threadState,
  threadTitle,
} from './devboxThreads'
import { useStableOrder } from './useStableOrder'

const COLLAPSED_STAGES_KEY = 'plural-devbox-collapsed-thread-stages'

// running and completed read like the matching job statuses; needs review is
// Linear's In Review ring
const STAGE_STYLES: Record<DevboxThreadStage, { icon: ReactNode }> = {
  [DevboxThreadStage.NeedsReview]: {
    icon: (
      <ProgressRingGlyph
        progress={0.75}
        color="icon-warning"
      />
    ),
  },
  [DevboxThreadStage.Running]: {
    icon: <JobStatusIcon status={WorkbenchJobStatus.Running} />,
  },
  [DevboxThreadStage.Completed]: {
    icon: <JobStatusIcon status={WorkbenchJobStatus.Successful} />,
  },
}

// the group already says running, idle or closed; only these add anything
const STATE_SEVERITY: Partial<
  Record<DevboxThreadState, 'warning' | 'neutral'>
> = {
  'awaiting approval': 'warning',
  'needs you': 'warning',
  waiting: 'neutral',
}

const needsAttention = (state: DevboxThreadState) =>
  state === 'awaiting approval' || state === 'needs you'

const ACTION_LABELS: Record<DevboxThreadAction, string> = {
  rename: 'Rename',
  fork: 'Fork',
  resume: 'Resume',
  delete: 'Delete',
}

const ACTION_ICONS: Record<DevboxThreadAction, ReactNode> = {
  rename: <EditIcon size={ICON_FRAME_ICON_SIZE.small} />,
  fork: <GitForkIcon size={ICON_FRAME_ICON_SIZE.small} />,
  resume: <PlayFilledIcon size={ICON_FRAME_ICON_SIZE.small} />,
  delete: (
    <TrashCanIcon
      size={ICON_FRAME_ICON_SIZE.small}
      color="icon-danger"
    />
  ),
}

export function DevboxThreadList({
  instance,
  timeline,
  selectedThreadId,
  onSelect,
  disabled,
}: {
  instance: DevboxInstanceFragment
  timeline?: DevboxTimelineStore
  selectedThreadId: Nullable<string>
  onSelect: (threadId: string) => void
  disabled?: boolean
}) {
  const { popToast } = useSimpleToast()
  const agents = instance.devbox?.agents
  // threads sort by last activity, which two busy ones keep trading
  const tree = useStableOrder(buildThreadTree(instance.threads))
  const interactions = attributeInteractions(
    pendingInteractions(instance.interactions),
    (instance.threads ?? []).filter(isNonNullable),
    timeline
  )
  const stateOf = (thread: DevboxThreadFragment) =>
    threadState(thread, pendingInteractionsFor(thread, interactions))
  const unread = useUnreadThreads(
    (instance.threads ?? []).filter(isNonNullable),
    selectedThreadId
  )
  const { pullRequests } = useDevboxPullRequests(instance.id)
  const threadPrs = useMemo(
    () => pullRequestsByThread(pullRequests),
    [pullRequests]
  )
  const [renaming, setRenaming] = useState<Nullable<DevboxThreadFragment>>(null)
  const [deleting, setDeleting] = useState<Nullable<DevboxThreadFragment>>(null)
  // groups folded while viewing a thread, overriding what would hold them
  // open; switching threads lets them open again
  const [folded, setFolded] = useState<{
    threadId: Nullable<string>
    stages: DevboxThreadStage[]
  }>({ threadId: null, stages: [] })
  const foldedWhileViewing =
    folded.threadId === selectedThreadId ? folded.stages : []
  const [openSubagents, setOpenSubagents] = useState<Record<string, boolean>>(
    {}
  )
  const [collapsed, setCollapsed] = usePersistedState<DevboxThreadStage[]>(
    COLLAPSED_STAGES_KEY,
    [DevboxThreadStage.Completed]
  )
  // per agent: actions that came back UNSUPPORTED at runtime
  const [unsupported, setUnsupported] = useState<
    Partial<Record<DevboxAgentType, Set<DevboxThreadAction>>>
  >({})

  const onActionError =
    (thread: DevboxThreadFragment, action: DevboxThreadAction) =>
    (error: ApolloError) => {
      if (isUnsupportedError(error) && thread.agent) {
        const agent = thread.agent
        setUnsupported((u) => ({
          ...u,
          [agent]: new Set([...(u[agent] ?? []), action]),
        }))
        popToast({
          content: `${agentLabel(agent)} doesn't support ${action} here`,
          severity: 'info',
        })
      } else popToast({ content: error.message, severity: 'danger' })
    }

  const [fork] = useForkDevboxThreadMutation()
  const [resume] = useResumeDevboxThreadMutation()
  const [del, delState] = useDeleteDevboxThreadMutation()

  const run = (thread: DevboxThreadFragment, action: DevboxThreadAction) => {
    const variables = { id: thread.id }
    const onError = onActionError(thread, action)
    switch (action) {
      case 'rename':
        return setRenaming(thread)
      case 'delete':
        return setDeleting(thread)
      case 'fork':
        return fork({
          variables: { ...variables, title: `${threadTitle(thread)} (fork)` },
          onCompleted: (d) =>
            d.forkDevboxThread?.id && onSelect(d.forkDevboxThread.id),
          onError,
        })
      case 'resume':
        return resume({ variables, onError })
    }
  }

  if (!tree.length)
    return <WorkbenchEmptyText>No sessions yet</WorkbenchEmptyText>

  // a thread's subagents show under it until folded by hand
  const subagentsOpen = (thread: DevboxThreadNode) =>
    openSubagents[thread.id] ?? true

  const renderThread = (thread: DevboxThreadNode) => {
    const actions = availableThreadActions(
      thread,
      capabilitiesFor(agents, thread.agent),
      thread.agent ? unsupported[thread.agent] : undefined
    )
    // only renaming works without a running instance
    const blocked: DevboxThreadAction[] = disabled
      ? actions.filter((a) => a !== 'rename')
      : []
    const hasSubagents = thread.children.length > 0
    const showSubagents = hasSubagents && subagentsOpen(thread)
    return (
      <div key={thread.id}>
        <ThreadRow
          thread={thread}
          expander={
            hasSubagents ? (
              <ExpanderSC
                type="button"
                aria-expanded={showSubagents}
                aria-label={`${showSubagents ? 'Hide' : 'Show'} ${thread.children.length} subagent${thread.children.length === 1 ? '' : 's'}`}
                onClick={() =>
                  setOpenSubagents((open) => ({
                    ...open,
                    [thread.id]: !showSubagents,
                  }))
                }
              >
                <PlusMinusSC
                  $open={showSubagents}
                  aria-hidden
                />
              </ExpanderSC>
            ) : undefined
          }
          state={stateOf(thread)}
          selected={thread.id === selectedThreadId}
          unread={unread.has(thread.id)}
          prs={threadPrs.get(thread.id)}
          onSelect={() => onSelect(thread.id)}
          actions={
            actions.length ? (
              <MoreMenu
                // anchored to the trigger's left edge, so it opens to the right
                placement="left"
                triggerProps={{ size: 'small' }}
                // ListBoxItem's disabled only greys it out; this blocks selecting it
                disabledKeys={blocked}
                onSelectionChange={(key) => {
                  const action = key as DevboxThreadAction
                  if (!blocked.includes(action)) run(thread, action)
                }}
              >
                {actions.map((action) => {
                  const isBlocked = blocked.includes(action)
                  return (
                    <ListBoxItem
                      key={action}
                      size="small"
                      label={ACTION_LABELS[action]}
                      leftContent={ACTION_ICONS[action]}
                      destructive={action === 'delete'}
                      disabled={isBlocked}
                      description={
                        isBlocked ? blockedReason(instance.status) : undefined
                      }
                    />
                  )
                })}
              </MoreMenu>
            ) : null
          }
        />
        {hasSubagents && (
          <Collapse open={showSubagents}>
            {thread.children.map((child) => (
              <ThreadRow
                key={child.id}
                nested
                thread={child}
                state={stateOf(child)}
                selected={child.id === selectedThreadId}
                unread={unread.has(child.id)}
                prs={threadPrs.get(child.id)}
                onSelect={() => onSelect(child.id)}
              />
            ))}
          </Collapse>
        )}
      </div>
    )
  }

  return (
    <ListSC>
      {groupThreadsByStage(tree).map((group) => {
        const holdsSelected = group.threads.some(
          (t) =>
            t.id === selectedThreadId ||
            t.children.some((c) => c.id === selectedThreadId)
        )
        // a group opens for the thread being viewed or one waiting on the user,
        // unless folded while viewing it; folding never leaves the thread
        const holdsAttention = group.threads.some((t) =>
          [t, ...t.children].some((c) => needsAttention(stateOf(c)))
        )
        const foldedHere = foldedWhileViewing.includes(group.stage)
        const open =
          !foldedHere &&
          (holdsSelected || holdsAttention || !collapsed.includes(group.stage))
        return (
          <QuietGroupSC key={group.stage}>
            <QuietGroupHeader
              label={group.label}
              count={group.threads.length}
              icon={STAGE_STYLES[group.stage].icon}
              open={open}
              onToggle={() => {
                const others = collapsed.filter((s) => s !== group.stage)
                setCollapsed(open ? [...others, group.stage] : others)
                setFolded({
                  threadId: selectedThreadId,
                  stages: open
                    ? [...foldedWhileViewing, group.stage]
                    : foldedWhileViewing.filter((s) => s !== group.stage),
                })
              }}
            />
            <Collapse open={open}>{group.threads.map(renderThread)}</Collapse>
          </QuietGroupSC>
        )
      })}
      {renaming && (
        <RenameThreadModal
          thread={renaming}
          onClose={() => setRenaming(null)}
        />
      )}
      <Confirm
        open={!!deleting}
        close={() => setDeleting(null)}
        destructive
        label="Delete"
        title="Delete thread"
        text={`Delete "${deleting ? threadTitle(deleting) : ''}"? Its transcript stays archived for audit but disappears from the instance.`}
        loading={delState.loading}
        error={delState.error}
        submit={() =>
          deleting &&
          del({
            variables: { id: deleting.id },
            onCompleted: () => setDeleting(null),
            onError: (e) => {
              if (isUnsupportedError(e)) {
                onActionError(deleting, 'delete')(e)
                setDeleting(null)
              }
            },
          })
        }
      />
    </ListSC>
  )
}

// a thread is unread when it has activity the viewer hasn't opened since
function useUnreadThreads(
  threads: { id: string; lastActivityAt?: Nullable<string> }[],
  selectedId: Nullable<string>
) {
  // the last activity the user saw per thread; first sight counts as read
  const [seen, setSeen] = useState<Record<string, string>>({})
  const newlySeen = Object.fromEntries(
    threads
      .filter((t) => !(t.id in seen) || t.id === selectedId)
      .map((t) => [t.id, t.lastActivityAt ?? ''])
      .filter(([id, activity]) => seen[id] !== activity)
  )
  if (Object.keys(newlySeen).length) setSeen({ ...seen, ...newlySeen })
  return new Set(
    threads
      .filter(
        (t) =>
          t.id !== selectedId &&
          t.id in seen &&
          (t.lastActivityAt ?? '') > seen[t.id]
      )
      .map((t) => t.id)
  )
}

export function ThreadRow({
  thread,
  state,
  selected,
  unread,
  nested = false,
  prs,
  onSelect,
  actions,
  expander,
}: {
  thread: DevboxThreadFragment
  state: DevboxThreadState
  selected: boolean
  unread: boolean
  nested?: boolean
  prs?: DevboxPullRequestFragment[]
  onSelect: () => void
  actions?: React.ReactNode
  // folds the thread's subagents, at the row's end, the menu just before it
  expander?: React.ReactNode
}) {
  const age = formatShortAge(thread.lastActivityAt)
  const stateChip = STATE_SEVERITY[state] && (
    <Chip
      size="small"
      severity={STATE_SEVERITY[state]}
      icon={needsAttention(state) ? <WarningIcon /> : undefined}
      css={{ flexShrink: 0 }}
    >
      {state}
    </Chip>
  )

  const prChip = (
    <PrChipSC>
      <WorkbenchJobPrChip
        pullRequests={prs}
        status={prs && pullRequestsStatus(prs)}
        fillLevel={0}
        iconOnly
      />
    </PrChipSC>
  )
  const hasPrs = !!prs?.length
  const label = agentLabel(thread.agent)

  // a thread reads on two lines, its title over its agent, age and PRs; a
  // subagent, on one, indented under its parent, with no agent or menu. The
  // button stretches over the whole row, the PR chip and menu sit above it,
  // so opening a PR doesn't also select the thread
  return (
    <ThreadRowSC
      $selected={selected}
      $nested={nested}
    >
      <ThreadBodySC>
        <ThreadLineSC>
          <ThreadButtonSC
            type="button"
            onClick={onSelect}
            aria-current={selected}
            title={
              thread.lastActivityAt
                ? `${threadTitle(thread)} · ${fromNow(thread.lastActivityAt)}`
                : threadTitle(thread)
            }
          >
            {unread && <UnreadDotSC aria-label="unread" />}
            <ThreadTitleSC $unread={unread}>
              {threadTitle(thread)}
            </ThreadTitleSC>
          </ThreadButtonSC>
          {stateChip}
          {nested && age && <AgeSC>{age}</AgeSC>}
          {nested && hasPrs && prChip}
        </ThreadLineSC>
        {!nested && (
          <ThreadMetaSC>
            <AgentIconSC>
              <DevboxAgentIcon
                agent={thread.agent}
                size={12}
              />
            </AgentIconSC>
            <MetaTextSC>{[label, age].filter(Boolean).join(' · ')}</MetaTextSC>
            {hasPrs && (
              <>
                <MetaSepSC aria-hidden>·</MetaSepSC>
                {prChip}
              </>
            )}
          </ThreadMetaSC>
        )}
      </ThreadBodySC>
      {/* a top-level row's last slot is always there: the +/- when it has
          subagents, else where the menu shows on hover. With a +/- there, the
          menu shows just before it instead */}
      {expander && actions && (
        <ActionsSC className="thread-actions collapses">{actions}</ActionsSC>
      )}
      {!nested && (
        <EndSlotSC>
          {/* || not ??: a falsy expander (eg `false`) still yields the menu */}
          {expander ||
            (actions && (
              <ActionsSC className="thread-actions">{actions}</ActionsSC>
            ))}
        </EndSlotSC>
      )}
    </ThreadRowSC>
  )
}

export function ImportThreadModal({
  instance,
  onClose,
  onImported,
}: {
  instance: DevboxInstanceFragment
  onClose: () => void
  onImported: (threadId: string) => void
}) {
  const { data, loading, error } = useDevboxImportableSessionsQuery({
    variables: { instanceId: instance.id },
    fetchPolicy: 'network-only',
  })
  const sessions = (data?.devboxImportableSessions ?? []).filter(isNonNullable)
  const [importSession, importState] = useImportDevboxThreadMutation({
    onCompleted: (d) => {
      if (d.importDevboxThread?.id) onImported(d.importDevboxThread.id)
      onClose()
    },
  })

  return (
    <Modal
      open
      onClose={onClose}
      header="Import a session"
      size="large"
    >
      <Flex
        direction="column"
        gap="small"
      >
        <CaptionP $color="text-light">
          Sessions the agents already have on this box, e.g. from a CLI run in
          the terminal.
        </CaptionP>
        {error && <GqlError error={error} />}
        {importState.error && <GqlError error={importState.error} />}
        {loading && <CaptionP $color="text-xlight">Loading sessions…</CaptionP>}
        {!loading && !sessions.length && (
          <CaptionP $color="text-xlight">No importable sessions.</CaptionP>
        )}
        {sessions.map((s) => (
          <Flex
            key={`${s.agent}:${s.sessionId}`}
            justify="space-between"
            align="center"
            gap="small"
          >
            <Flex direction="column">
              <span>{s.title || s.sessionId}</span>
              <ThreadMetaSC>
                <AgentIconSC>
                  <DevboxAgentIcon
                    agent={s.agent}
                    size={12}
                  />
                </AgentIconSC>
                <MetaTextSC>
                  {agentLabel(s.agent)}
                  {s.cwd ? ` · ${s.cwd}` : ''}
                  {s.updatedAt ? ` · ${fromNow(s.updatedAt)}` : ''}
                </MetaTextSC>
              </ThreadMetaSC>
            </Flex>
            <Button
              small
              secondary
              disabled={importState.loading || !s.agent}
              onClick={() =>
                s.agent &&
                importSession({
                  variables: {
                    instanceId: instance.id,
                    attributes: {
                      agent: s.agent,
                      sessionId: s.sessionId,
                      cwd: s.cwd,
                      title: s.title,
                    },
                  },
                })
              }
            >
              Import
            </Button>
          </Flex>
        ))}
      </Flex>
    </Modal>
  )
}

function RenameThreadModal({
  thread,
  onClose,
}: {
  thread: DevboxThreadFragment
  onClose: () => void
}) {
  const [title, setTitle] = useState(threadTitle(thread))
  const [rename, { loading, error }] = useRenameDevboxThreadMutation({
    onCompleted: onClose,
  })
  return (
    <Modal
      open
      onClose={onClose}
      header="Rename thread"
      actions={
        <Flex gap="small">
          <Button
            secondary
            onClick={onClose}
          >
            Cancel
          </Button>
          <Button
            loading={loading}
            disabled={!title.trim()}
            onClick={() =>
              rename({ variables: { id: thread.id, title: title.trim() } })
            }
          >
            Rename
          </Button>
        </Flex>
      }
    >
      {error && <GqlError error={error} />}
      <Input
        value={title}
        onChange={(e) => setTitle(e.currentTarget.value)}
      />
    </Modal>
  )
}

// outlasts the dropdown's closing animation (~200ms)
const MENU_FADE_MS = 300
// roomier than the menu's trigger
const MENU_MAX_WIDTH = 48

const ListSC = styled.div({ display: 'flex', flexDirection: 'column' })

const ThreadRowSC = styled.div<{ $selected: boolean; $nested: boolean }>(
  ({ theme, $selected, $nested }) => ({
    position: 'relative',
    display: 'flex',
    alignItems: 'center',
    gap: theme.spacing.xxsmall,
    // a subagent's row is indented under its parent's
    paddingLeft: $nested ? theme.spacing.xlarge : theme.spacing.medium,
    paddingRight: theme.spacing.xsmall,
    backgroundColor: $selected
      ? theme.colors['fill-zero-selected']
      : 'transparent',
    '&:hover': { backgroundColor: theme.colors['fill-zero-hover'] },
    // the menu shows while the row is hovered, keyboard-focused or the menu is
    // open. Not any focus: closing the menu hands focus back to its trigger,
    // which would keep it showing after a click elsewhere. Hiding it never
    // drops its box (no display: none): the dropdown fades out
    // anchored to the trigger, and a box-less trigger measures at 0,0, which
    // sent the fading dropdown to the screen's top left. So it goes
    // transparent at once, but only gives up its room and focusability once
    // the fade is done
    '.thread-actions': {
      display: 'flex',
      opacity: 0,
      pointerEvents: 'none',
      visibility: 'hidden',
      transition: `visibility 0s ${MENU_FADE_MS}ms`,
    },
    // beside a +/-, the menu also takes no room while hidden, leaving idle
    // rows' titles the width
    '.thread-actions.collapses': {
      maxWidth: 0,
      marginLeft: `-${theme.spacing.xxsmall}`,
      overflow: 'hidden',
      transition: ['visibility', 'max-width', 'margin-left']
        .map((p) => `${p} 0s ${MENU_FADE_MS}ms`)
        .join(', '),
    },
    '&:hover .thread-actions, &:has(:focus-visible) .thread-actions, & .thread-actions:has([aria-expanded="true"])':
      {
        opacity: 1,
        pointerEvents: 'auto',
        visibility: 'visible',
        // a length, not none, so the delayed hide can transition from it
        maxWidth: MENU_MAX_WIDTH,
        marginLeft: 0,
        overflow: 'visible',
        transition: 'none',
      },
  })
)

const ExpanderSC = styled.button(({ theme }) => ({
  ...theme.partials.reset.button,
  alignItems: 'center',
  borderRadius: theme.borderRadiuses.medium,
  color: theme.colors['icon-xlight'],
  cursor: 'pointer',
  display: 'flex',
  flexShrink: 0,
  height: 24,
  justifyContent: 'center',
  width: 24,
  '&:hover': { backgroundColor: theme.colors['fill-zero-hover'] },
  '&:focus-visible': { outline: theme.borders['outline-focused'] },
}))

const ThreadBodySC = styled.div(({ theme }) => ({
  flex: 1,
  minWidth: 0,
  display: 'flex',
  flexDirection: 'column',
  gap: theme.spacing.xxxsmall,
  padding: `${theme.spacing.xsmall} 0`,
}))

// its ::after covers the whole row, so all of it selects the thread
const ThreadButtonSC = styled.button(({ theme }) => ({
  ...theme.partials.reset.button,
  flex: 1,
  minWidth: 0,
  display: 'flex',
  alignItems: 'center',
  gap: theme.spacing.xsmall,
  textAlign: 'left',
  color: theme.colors.text,
  '&::after': {
    content: '""',
    position: 'absolute',
    inset: 0,
    cursor: 'pointer',
  },
  '&:focus-visible': { outline: 'none' },
  '&:focus-visible::after': {
    outline: theme.borders['outline-focused'],
    outlineOffset: -1,
  },
}))

// above the row's button. The chip sits bare in the line, a little taller than
// its text; its border and fill show on hover or focus to say it opens
// something, the border kept transparent so showing it doesn't shift the line.
// '&&' outranks the chip's own '&&'
const PrChipSC = styled.span(({ theme }) => ({
  position: 'relative',
  zIndex: 1,
  display: 'flex',
  flexShrink: 0,
  '&& > [data-clickable]': {
    padding: `1px ${theme.spacing.xxsmall}`,
    borderColor: 'transparent',
    backgroundColor: 'transparent',
    boxShadow: 'none',
    '&:hover': {
      borderColor: theme.colors.border,
      backgroundColor: theme.colors['fill-one-hover'],
    },
    '&:focus-visible': { borderColor: theme.colors['border-outline-focused'] },
  },
  '.children': { lineHeight: '16px' },
  '.children > *': { gap: theme.spacing.xxsmall },
}))

const ThreadLineSC = styled.span(({ theme }) => ({
  display: 'flex',
  alignItems: 'center',
  gap: theme.spacing.xsmall,
  minWidth: 0,
}))

const AgeSC = styled.span(({ theme }) => ({
  ...theme.partials.text.caption,
  color: theme.colors['text-xlight'],
  flexShrink: 0,
  whiteSpace: 'nowrap',
}))

// above the row's button
const ActionsSC = styled.span({
  position: 'relative',
  zIndex: 1,
  alignItems: 'center',
})

const EndSlotSC = styled.span({
  position: 'relative',
  zIndex: 1,
  display: 'flex',
  flexShrink: 0,
  justifyContent: 'center',
  width: 24,
})

const ThreadTitleSC = styled.span<{ $unread: boolean }>(
  ({ theme, $unread }) => ({
    ...TRUNCATE,
    ...($unread ? theme.partials.text.body2Bold : theme.partials.text.body2),
    // a step down from body text, nearer the 12px group headers and meta
    fontSize: 13,
    lineHeight: '20px',
    flex: 1,
    minWidth: 0,
  })
)

const ThreadMetaSC = styled.span(({ theme }) => ({
  ...theme.partials.text.caption,
  display: 'flex',
  alignItems: 'center',
  gap: theme.spacing.xxsmall,
  minWidth: 0,
  color: theme.colors['text-xlight'],
  // the bare chip's padding stands in for the space after the dot
  [`& > ${PrChipSC}`]: { marginLeft: `-${theme.spacing.xxsmall}` },
}))

const MetaSepSC = styled.span({ flexShrink: 0 })

const AgentIconSC = styled.span({ display: 'flex', flexShrink: 0 })

const MetaTextSC = styled.span({ ...TRUNCATE, minWidth: 0 })

const UnreadDotSC = styled.span(({ theme }) => ({
  width: 6,
  height: 6,
  borderRadius: '50%',
  flexShrink: 0,
  backgroundColor: theme.colors['icon-info'],
}))

// why a session action can't run, worded by the instance's status
function blockedReason(status: DevboxInstanceStatus) {
  if (isInstanceTerminal(status)) return 'The instance has ended'
  if (status === DevboxInstanceStatus.Suspended)
    return 'Resume the instance first'
  return 'Available once the instance is running'
}
