import {
  Button,
  Callout,
  Flex,
  IconFrame,
  ListBoxItem,
  PlayFilledIcon,
  ReturnIcon,
} from '@pluralsh/design-system'
import { DevboxFileOpenContext } from 'components/ai/chatbot/DevboxFileChip'
import { CancelDevboxRunDialog } from 'components/ai/agent-runs/details/CancelDevboxRunDialog'
import { GqlError } from 'components/utils/Alert'
import { Confirm } from 'components/utils/Confirm'
import { useSimpleToast } from 'components/utils/SimpleToastContext'
import { RectangleSkeleton } from 'components/utils/SkeletonLoaders'
import { CaptionP } from 'components/utils/typography/Text'
import {
  DevboxAgentType,
  DevboxContentBlockType,
  DevboxEntityFragment,
  DevboxEntityType,
  DevboxInstanceFragment,
  DevboxInstanceStatus,
  DevboxInteractionFragment,
  DevboxInteractionKind,
  DevboxThreadFragment,
  DevboxThreadKind,
  DevboxThreadStatus,
  DevboxToolCallFragment,
  DevboxForegroundState,
  useCancelDevboxPromptMutation,
  useDevboxInstanceCommandsQuery,
  usePromptDevboxThreadMutation,
  useResumeDevboxInstanceMutation,
  useResumeDevboxThreadMutation,
  useSetDevboxThreadConfigOptionMutation,
} from 'generated/graphql'
import { useCallback, useEffect, useRef, useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { getAgentRunAbsPath } from 'routes/aiRoutesConsts'
import {
  WORKBENCH_DEVBOX_POSITION_QUERY_PARAM,
  WORKBENCH_DEVBOX_THREAD_QUERY_PARAM,
} from 'routes/workbenchesRoutesConsts'
import styled from 'styled-components'
import { isNonNullable } from 'utils/isNonNullable'
import { pendingInteractions } from './devboxInteractions'
import { WorkbenchEmptyState } from 'components/workbenches/common/WorkbenchEmptyState'
import {
  AI_SUBSCRIPTIONS_ABS_PATH,
  useSwitchBilling,
} from './devboxCredentials'
import { DevboxUnavailable } from './DevboxUnavailable'
import { attributeInteractions, findToolCall } from './devboxApprovals'
import { useFollowBottom } from './useFollowBottom'
import { isMcpOutcomePrompt } from './DevboxMcpApproval'
import { unmatchedQuestionCalls, useQuestionRecovery } from './devboxQuestions'
import { DevboxAgentIcon, DevboxAgentLabel } from './DevboxChips'
import { useDevboxInfraMentions } from './devboxInfraMentions'
import { DevboxComposer } from './DevboxComposer'
import { useDevboxGoogleLogin } from './DevboxGoogleLogin'
import { useDevboxPanel } from './DevboxControlPanel'
import { describeThreadError, isInstanceStartingError } from './devboxErrors'
import { McpToolIndexContext, useMcpToolIndex } from './devboxIntegrations'
import {
  isInstanceLive,
  isInstanceTerminal,
  DevboxThreadCommand,
  threadCommands,
} from './devboxIdle'
import {
  DevboxInlineApproval,
  DevboxInteraction,
  isAnswerable,
  isExpired,
  inlineQuestions,
  isInlineApproval,
} from './DevboxInteractionCard'
import { PillSelect } from './DevboxPromptPills'
import { DevboxUsageMeter } from './DevboxUsageMeter'
import { DevboxBackgroundCommands } from './DevboxBackgroundCommands'
import { DevboxQueuedPrompts } from './DevboxQueuedPrompts'
import {
  echoedPromptIds,
  PendingPromptContext,
  queuedPromptIds,
  withPendingPrompts,
} from './devboxPendingPrompts'
import { usePendingPrompts } from './usePendingPrompts'
import { DevboxSubagentActivity } from './DevboxSubagents'
import {
  latestToolCall,
  subagentState,
  subagentSummary,
  subtreeIds,
} from './devboxSubagentState'
import {
  availableThreadActions,
  capabilitiesFor,
  threadTitle,
} from './devboxThreads'
import {
  agentLabel,
  findAgent,
  instanceBilling,
  isProxyBilled,
  proxyModelOf,
} from './devboxStartForm'
import { selectOrderedEntities, selectTerminalOutput } from './devboxTimeline'
import { useBeginDevboxThreadSwitch } from './DevboxThreadSwitch'
import { DevboxTranscript, TranscriptPlacement } from './DevboxTranscript'
import { useDevboxWorkspaceApi } from './devboxWorkspaceApi'
import { DevboxTimelineStoreApi } from './useDevboxTimeline'

export function DevboxThreadPane({
  instance,
  thread,
  timeline,
  position,
}: {
  instance: DevboxInstanceFragment
  thread: DevboxThreadFragment
  timeline: DevboxTimelineStoreApi
  position?: Nullable<number>
}) {
  const live = isInstanceLive(instance.status)
  // an ended instance's actor is deleted, and its transcript with it
  const ended = isInstanceTerminal(instance.status)
  const sessionId = thread.sessionId
  const session = sessionId ? timeline.store.sessions[sessionId] : undefined
  const sessionError = sessionId ? timeline.errors[sessionId] : undefined
  const scrollRef = useRef<HTMLDivElement>(null)
  const contentRef = useRef<HTMLDivElement>(null)
  const [scrolledTo, setScrolledTo] = useState<Nullable<number>>(null)
  // a deep link holds its position instead of following the stream
  const followBottom = useFollowBottom(scrollRef, contentRef, {
    enabled: !!session?.loaded,
    initiallyPinned: position == null,
  })

  const { ensureSession } = timeline
  // `live` is a dependency so a load that failed while the box was waking
  // (INSTANCE_STARTING) runs again once it's running
  useEffect(() => {
    if (!ended) ensureSession(sessionId)
  }, [ended, live, ensureSession, sessionId])
  useRetryWhileStarting(timeline, sessionId, ended)

  const [prompt, promptState] = usePromptDevboxThreadMutation()
  // a sent prompt is shown at once, and swapped for the box's message when it arrives
  const pendingPrompts = usePendingPrompts(thread.id, (p) =>
    prompt({
      variables: {
        id: thread.id,
        prompt: p.text || null,
        promptId: p.promptId,
        ...(p.files.length > 0 ? { attachments: p.files } : {}),
      },
    }).then(({ errors }) => {
      if (errors?.length) throw new Error(errors[0].message)
    })
  )
  const transcript = selectOrderedEntities(session)
  const { opening, entities: opened } = openingTranscript(
    thread,
    session,
    transcript
  )
  const { settle } = pendingPrompts
  // the box's own messages: the opening ones built from the queue carry the prompt id too, and would settle it early
  useEffect(
    () => settle(echoedPromptIds(transcript), queuedPromptIds(thread)),
    [settle, thread, transcript]
  )
  // an approval outcome console delivered as a prompt is shown on the approval's card, not as a message
  const entities = withPendingPrompts(
    thread,
    opened,
    pendingPrompts.pending
  ).filter((e) => !isMcpOutcomePrompt(e.message?.promptId))
  const threads = (instance.threads ?? []).filter(isNonNullable)
  const subagents = threads.filter(
    (t) => t.kind === DevboxThreadKind.Subagent && t.parent?.id === thread.id
  )
  const parent = thread.parent?.id
    ? threads.find((t) => t.id === thread.parent?.id)
    : undefined
  const threadIds = subtreeIds(thread.id, threads)
  // one with no thread to file it under is shown here rather than nowhere
  const interactions = attributeInteractions(
    pendingInteractions(instance.interactions),
    threads,
    timeline.store
  ).filter((i) => !i.thread?.id || threadIds.has(i.thread.id))
  const ownThread = (i: DevboxInteractionFragment) =>
    !i.thread?.id || i.thread.id === thread.id
  // a permission request is answered under its tool call, and a subagent's
  // under its row; a card is left for questions (forms, links) and for requests
  // whose call isn't in the loaded transcript
  const transcriptCalls = new Set(
    entities.flatMap((e) =>
      e.type === DevboxEntityType.ToolCall && e.toolCall?.toolCallId
        ? [e.toolCall.toolCallId]
        : []
    )
  )
  const inlineApprovals = new Map(
    interactions
      .filter(
        (i) =>
          ownThread(i) &&
          isInlineApproval(i) &&
          !!i.toolCallId &&
          transcriptCalls.has(i.toolCallId)
      )
      .map((i) => [i.toolCallId ?? '', i])
  )
  // a question (a form, like Claude's AskUserQuestion, or a link) sits in the
  // history at the tool call that asked it, answered or not, so the choices
  // made read as part of the conversation rather than trailing after it
  const questions = inlineQuestions(
    interactions,
    ownThread,
    transcriptCalls,
    new Set(inlineApprovals.keys())
  )
  // a question the transcript shows pending with no request behind it gets the instance refetched until the request
  // arrives, rather than waiting on a reload
  useQuestionRecovery(unmatchedQuestionCalls(entities, interactions), !ended)
  // the transcript answers what it can place, under the tool call or on the
  // subagent's card; every other request gets a card of its own
  const unplacedInteractions = ({
    approvals,
    subagents,
  }: TranscriptPlacement) =>
    interactions.filter((i) =>
      ownThread(i)
        ? !(i.toolCallId && approvals.has(i.toolCallId)) &&
          (i.kind !== DevboxInteractionKind.Permission || isAnswerable(i))
        : // a subagent's card lists its pending requests; an expired one is answered here, its late answer going
          // to this thread
          isAnswerable(i) &&
          (isExpired(i) || !subagents.has(i.thread?.id ?? ''))
    )
  const toolCall = (id: Nullable<string>) => findToolCall(timeline.store, id)
  const [, setParams] = useSearchParams()
  const beginSwitch = useBeginDevboxThreadSwitch()
  // a history entry, so back returns to the thread it was opened from
  const openThread = (id: string) => {
    beginSwitch(id)
    setParams((prev) => {
      const next = new URLSearchParams(prev)
      next.set(WORKBENCH_DEVBOX_THREAD_QUERY_PARAM, id)
      next.delete(WORKBENCH_DEVBOX_POSITION_QUERY_PARAM)
      return next
    })
  }
  useEffect(() => {
    const el = scrollRef.current
    if (!el || !session?.loaded || position == null || scrolledTo === position)
      return
    const target = el.querySelector(`[data-position="${position}"]`)
    if (target) {
      target.scrollIntoView({ block: 'center' })
      setScrolledTo(position)
    }
  }, [entities.length, position, scrolledTo, session?.loaded])

  // a background command's output, by the tool call that started it, or else the terminal it runs in, scrolled to
  // once its row is on the page. Older pages load until it is, or the history runs out, but only for a tool call:
  // a background task's own id, which the box reports in place of a terminal's, shows nowhere in the transcript
  const seekingCommand = useRef<Nullable<DevboxThreadCommand>>(null)
  const { loadOlder } = timeline
  const loadingOlder = !!sessionId && !!timeline.loading[sessionId]
  const seekCommand = useCallback(() => {
    const command = seekingCommand.current
    if (!command || !session?.loaded) return
    const row = scrollRef.current?.querySelector(
      [
        command.toolCallId &&
          `[data-tool-call-ids~="${CSS.escape(command.toolCallId)}"]`,
        `[data-terminal-ids~="${CSS.escape(command.id)}"]`,
      ]
        .filter(Boolean)
        .join(', ')
    )
    if (row) row.scrollIntoView({ block: 'center', behavior: 'smooth' })
    if (
      row ||
      !command.toolCallId ||
      !sessionId ||
      !session.hasMore ||
      sessionError
    )
      seekingCommand.current = null
    else if (!loadingOlder) loadOlder(sessionId)
  }, [loadOlder, loadingOlder, session, sessionError, sessionId])
  useEffect(seekCommand, [entities.length, seekCommand])
  const showCommand = (command: DevboxThreadCommand) => {
    seekingCommand.current = command
    seekCommand()
  }

  const agent = findAgent(instance.devbox, thread.agent)
  const agy = thread.agent === DevboxAgentType.Agy
  const proxyBilled = agy
    ? instanceBilling(instance, thread.agent) === 'proxy'
    : isProxyBilled(instance, thread.agent)
  const proxyModelIds = agent?.models?.filter(isNonNullable).map((m) => m.id)
  const switchToProxy = useSwitchBilling()
  const { popToast } = useSimpleToast()
  const [switchingModel, setSwitchingModel] =
    useState<Nullable<{ configId: string; value: string }>>(null)
  const [switchState, setSwitchState] = useState({ loading: false })
  const { data: commandsData } = useDevboxInstanceCommandsQuery({
    variables: { threadId: thread.id },
    skip: !live || thread.status === DevboxThreadStatus.Closed,
    fetchPolicy: 'cache-and-network',
  })
  const commands =
    commandsData?.devboxInstanceCommands ??
    thread.availableCommands ??
    agent?.commands

  const [cancel, cancelState] = useCancelDevboxPromptMutation()
  const [confirmCancel, setConfirmCancel] = useState(false)
  const [setOption] = useSetDevboxThreadConfigOptionMutation()
  const closed =
    thread.status === DevboxThreadStatus.Closed ||
    thread.status === DevboxThreadStatus.Deleted
  const canResumeWithPrompt =
    !!thread.agentRunId &&
    thread.status !== DevboxThreadStatus.Deleted &&
    (live || instance.status === DevboxInstanceStatus.Suspended)
  const subagent = thread.kind === DevboxThreadKind.Subagent
  const infraMentions = useDevboxInfraMentions()
  const { listFiles, searchFiles, openStream, readFile } =
    useDevboxWorkspaceApi(live ? instance.id : null)
  const personal =
    agy && instanceBilling(instance, thread.agent) === 'subscription'
  const canSignIn = personal && live && !subagent
  const login = useDevboxGoogleLogin(
    canSignIn ? instance.id : null,
    openStream,
    personal &&
      describeThreadError(
        { ...thread, billing: 'subscription' },
        entities.at(-1)
      )?.actions.includes('googleLogin')
  )
  const mcpTools = useMcpToolIndex(instance.id)

  // the box starts a new thread's session in the background, with the first prompt queued on it
  const starting =
    !sessionId &&
    !subagent &&
    thread.foregroundState === DevboxForegroundState.Running
  // linked files open in the side panel, beside the conversation
  const {
    peekFile: openFile,
    showPlan,
    isOpen,
    tab,
    browserToMain,
  } = useDevboxPanel()
  // a vnc ticket with a url opens it in the box's browser, which is then shown
  // where it already is, or in the main view
  const openUrl =
    instance.devbox?.browser && openStream
      ? (url: string) => {
          openStream({ kind: 'vnc', url }).catch((e) =>
            popToast({
              content: `Couldn't open ${url}: ${(e as Error).message}`,
              severity: 'danger',
            })
          )
          if (!(isOpen && tab === 'browser')) browserToMain()
        }
      : undefined

  return (
    <PaneSC>
      {thread.agentRunId && (
        <Button
          small
          secondary
          as={Link}
          to={`${getAgentRunAbsPath({ agentRunId: thread.agentRunId })}?view=summary`}
          css={{ alignSelf: 'flex-start' }}
        >
          Agent run details
        </Button>
      )}
      {subagent && parent && (
        <Flex
          gap="small"
          align="center"
        >
          <IconFrame
            clickable
            type="secondary"
            icon={<ReturnIcon />}
            tooltip={`Back to ${threadTitle(parent)}`}
            onClick={() => openThread(parent.id)}
          />
          <CaptionP $color="text-xlight">
            Subagent of {threadTitle(parent)}
          </CaptionP>
        </Flex>
      )}
      <DevboxFileOpenContext
        value={
          live
            ? {
                openFile,
                openPlan: showPlan,
                cwd: thread.cwd,
                openUrl,
                readFile,
              }
            : null
        }
      >
        <ScrollSC ref={scrollRef}>
          <ContentSC ref={contentRef}>
            {sessionError &&
              (isInstanceStartingError(sessionError) ? (
                <Callout
                  severity="info"
                  title="The box is waking up"
                >
                  The transcript loads once it&apos;s running. A cold start can
                  take a few minutes.
                </Callout>
              ) : (
                <GqlError error={sessionError} />
              ))}
            {session?.hasMore && sessionId && (
              <Button
                small
                tertiary
                loading={!!timeline.loading[sessionId]}
                onClick={() => timeline.loadOlder(sessionId)}
                css={{ alignSelf: 'center' }}
              >
                Load earlier messages
              </Button>
            )}
            <McpToolIndexContext value={mcpTools}>
              <PendingPromptContext value={pendingPrompts.lookup}>
                <DevboxTranscript
                  entities={entities}
                  terminal={(id) => selectTerminalOutput(session, id)}
                  approvalFor={(id) => {
                    const approval = inlineApprovals.get(id)
                    if (approval)
                      return <DevboxInlineApproval interaction={approval} />
                    const question = questions.get(id)
                    return question ? (
                      <DevboxInteraction
                        interaction={question}
                        toolCall={toolCall(id) ?? question.toolCall}
                      />
                    ) : null
                  }}
                  subagents={subagents}
                  complete={!!session?.loaded && !session.hasMore}
                  running={
                    thread.foregroundState === DevboxForegroundState.Running
                  }
                  renderSubagent={(s, spawner) => (
                    <SubagentCard
                      subagent={s}
                      spawner={spawner}
                      timeline={timeline}
                      ended={ended}
                      interactions={interactions}
                      toolCall={toolCall}
                      onOpen={() => openThread(s.id)}
                    />
                  )}
                  empty={
                    ended ? (
                      <DevboxUnavailable
                        title="Transcript unavailable"
                        message="This instance has ended, so its transcript isn't available anymore."
                      />
                    ) : starting ? (
                      <DevboxUnavailable
                        title="Starting the session"
                        message="Your prompt runs as soon as it's ready."
                      />
                    ) : session?.loaded || !sessionId ? (
                      <DevboxUnavailable
                        title="No messages yet"
                        message="Send a prompt to start working with the agent."
                      />
                    ) : (
                      <Flex
                        direction="column"
                        gap="medium"
                      >
                        <RectangleSkeleton $height="xlarge" />
                        <RectangleSkeleton
                          $height="xxxlarge"
                          $width="70%"
                        />
                        <RectangleSkeleton $height="xlarge" />
                      </Flex>
                    )
                  }
                  renderUnplaced={(placed) =>
                    unplacedInteractions(placed).map((interaction) => (
                      <DevboxInteraction
                        key={interaction.id}
                        interaction={interaction}
                        toolCall={
                          toolCall(interaction.toolCallId) ??
                          interaction.toolCall
                        }
                      />
                    ))
                  }
                />
              </PendingPromptContext>
            </McpToolIndexContext>
          </ContentSC>
        </ScrollSC>
      </DevboxFileOpenContext>
      {login.panel}
      <ThreadErrorBanner
        hasLoginPanel={canSignIn}
        lastEntity={entities.at(-1)}
        thread={thread}
        instance={instance}
      />
      {thread.agentRunId && promptState.error && (
        <GqlError error={promptState.error} />
      )}
      {cancelState.error && <GqlError error={cancelState.error} />}
      {confirmCancel && thread.agentRunId && (
        <CancelDevboxRunDialog
          id={thread.agentRunId}
          open
          close={() => setConfirmCancel(false)}
        />
      )}
      {!subagent &&
      !canResumeWithPrompt &&
      instance.status === DevboxInstanceStatus.Suspended ? (
        <ResumeInstance instanceId={instance.id} />
      ) : !subagent &&
        !canResumeWithPrompt &&
        live &&
        thread.status === DevboxThreadStatus.Closed ? (
        <ResumeSession
          threadId={thread.id}
          canResume={availableThreadActions(
            thread,
            capabilitiesFor(instance.devbox?.agents, thread.agent)
          ).includes('resume')}
        />
      ) : (
        !subagent && (
          <ComposerStackSC>
            <DevboxBackgroundCommands
              commands={threadCommands(instance.idleState, thread.id)}
              onSelect={showCommand}
            />
            {!opening && (
              <DevboxQueuedPrompts
                thread={thread}
                running={
                  thread.foregroundState === DevboxForegroundState.Running
                }
              />
            )}
            <DevboxComposer
              draftKey={thread.id}
              insertsFor={live ? instance.id : null}
              commands={commands}
              configOptions={thread.configOptions}
              autonomyPolicy={instance.devbox?.autonomy}
              proxyBilled={proxyBilled}
              proxyModels={
                proxyBilled
                  ? proxyModelIds
                  : agy
                    ? agent?.subscriptionModels
                        ?.filter(isNonNullable)
                        .map((m) => m.id)
                    : null
              }
              switchModels={proxyBilled || agy ? null : proxyModelIds}
              onSwitchModel={(configId, value) =>
                setSwitchingModel({ configId, value })
              }
              listFiles={listFiles}
              searchFiles={searchFiles}
              infraMentions={infraMentions}
              toolbar={
                thread.agent && (
                  <PillSelect
                    label="Agent"
                    selectedKey={thread.agent}
                    onSelect={() => {}}
                    disabled
                    title={`${agentLabel(thread.agent)}, fixed for this session`}
                    trigger={<DevboxAgentLabel agent={thread.agent} />}
                  >
                    <ListBoxItem
                      key={thread.agent}
                      label={agentLabel(thread.agent)}
                      leftContent={<DevboxAgentIcon agent={thread.agent} />}
                    />
                  </PillSelect>
                )
              }
              meter={
                <DevboxUsageMeter
                  usage={thread.usage}
                  billing={thread.billing}
                />
              }
              modelSwitchable={agent?.modelSwitchable !== false}
              running={thread.foregroundState === DevboxForegroundState.Running}
              disabled={
                login.blocked || ((closed || !live) && !canResumeWithPrompt)
              }
              placeholder={
                login.blocked
                  ? 'Sign in with Google to send a prompt'
                  : canResumeWithPrompt && (closed || !live)
                    ? 'Send a follow-up to resume this agent run'
                    : ended
                      ? 'This instance has ended. Start a new instance to keep working'
                      : !live
                        ? "This instance is starting. You can send a prompt once it's running"
                        : closed
                          ? 'This session has been deleted'
                          : undefined
              }
              onSubmit={(text, attachments) => {
                followBottom()
                // The harness assigns its own turn ID, so a client prompt ID
                // would never be echoed to settle an optimistic message.
                if (thread.agentRunId)
                  return prompt({
                    variables: {
                      id: thread.id,
                      prompt: text || null,
                      ...(attachments.length > 0 ? { attachments } : {}),
                    },
                  }).then(
                    ({ errors }) => !errors?.length,
                    () => false
                  )
                // the composer clears now; a send that fails is kept on its message to retry
                pendingPrompts.submit(text, attachments)
                return true
              }}
              onCancel={() =>
                thread.agentRunId
                  ? setConfirmCancel(true)
                  : cancel({ variables: { id: thread.id } })
              }
              onSetConfigOption={(configId, value) =>
                setOption({ variables: { id: thread.id, configId, value } })
              }
            />
          </ComposerStackSC>
        )
      )}
      <Confirm
        open={!!switchingModel}
        close={() => setSwitchingModel(null)}
        label="Switch"
        title="Switch to the Plural AI proxy"
        text={`${proxyModelOf(switchingModel?.value)?.slug ?? switchingModel?.value} runs on the Plural AI proxy, not your ${agentLabel(thread.agent)} subscription. Switching restarts this instance's ${agentLabel(thread.agent)} agent on the proxy, resuming its open threads there, and bills its usage to the proxy until you switch back.`}
        loading={switchState.loading}
        submit={() => {
          if (!switchingModel || !thread.agent) return
          const { configId, value } = switchingModel
          setSwitchState({ loading: true })
          switchToProxy(instance.id, thread.agent)
            .then(() =>
              setOption({ variables: { id: thread.id, configId, value } })
            )
            .then(() => setSwitchingModel(null))
            .catch((e) =>
              popToast({ content: (e as Error).message, severity: 'danger' })
            )
            .then(() => setSwitchState({ loading: false }))
        }}
      />
    </PaneSC>
  )
}

const STARTING_RETRY_MS = 5000

// The gateway can answer INSTANCE_STARTING while console already shows the box
// running (it's adopting the box after a restart, or finishing a snapshot), so
// nothing the effects above depend on changes: retry on a timer while it lasts.
function useRetryWhileStarting(
  timeline: DevboxTimelineStoreApi,
  sessionId: Nullable<string>,
  ended: boolean
) {
  const error = sessionId ? timeline.errors[sessionId] : undefined
  const waking = !ended && isInstanceStartingError(error)
  const { ensureSession } = timeline
  useEffect(() => {
    if (!waking) return
    const timer = setTimeout(() => ensureSession(sessionId), STARTING_RETRY_MS)
    return () => clearTimeout(timer)
  }, [waking, error, ensureSession, sessionId])
}

// loads the subagent's own session, so its card can say what it's doing
function SubagentCard({
  subagent,
  spawner,
  timeline,
  ended,
  interactions,
  toolCall,
  onOpen,
}: {
  subagent: DevboxThreadFragment
  spawner?: DevboxEntityFragment
  timeline: DevboxTimelineStoreApi
  ended: boolean
  interactions: DevboxInteractionFragment[]
  toolCall: (id: Nullable<string>) => Nullable<DevboxToolCallFragment>
  onOpen: () => void
}) {
  const session = subagent.sessionId
    ? timeline.store.sessions[subagent.sessionId]
    : undefined
  const { ensureSession } = timeline
  useEffect(() => {
    if (!ended) ensureSession(subagent.sessionId)
  }, [ended, ensureSession, subagent.sessionId])
  useRetryWhileStarting(timeline, subagent.sessionId, ended)
  const entities = selectOrderedEntities(session)
  // its transcript still streaming counts too: async subagents work past the
  // turn that spawned them
  const streaming = entities.some((e) => !e.settled)
  const state = subagentState(subagent, interactions)
  const running = state === 'running' || (state === 'done' && streaming)
  return (
    <DevboxSubagentActivity
      subagent={subagent}
      running={running}
      interactions={interactions}
      summary={subagentSummary(entities, running, spawner)}
      latestTool={running ? latestToolCall(entities) : null}
      toolCall={toolCall}
      onOpen={onOpen}
    />
  )
}

export function ThreadErrorBanner({
  hasLoginPanel,
  lastEntity,
  thread,
  instance,
}: {
  hasLoginPanel?: boolean
  lastEntity?: DevboxEntityFragment
  thread: DevboxThreadFragment
  instance: DevboxInstanceFragment
}) {
  const { popToast } = useSimpleToast()
  const switchToProxy = useSwitchBilling()
  const [switching, setSwitching] = useState(false)
  const info = describeThreadError(
    thread.agent === DevboxAgentType.Agy
      ? { ...thread, billing: instanceBilling(instance, thread.agent) }
      : thread,
    lastEntity
  )
  if (!info || (hasLoginPanel && info.actions.includes('googleLogin')))
    return null
  return (
    <Callout
      severity="danger"
      title={info.title}
    >
      <Flex
        direction="column"
        gap="small"
      >
        {info.message && <span>{info.message}</span>}
        {info.actions.some((action) => action !== 'googleLogin') && (
          <Flex gap="small">
            {info.actions.includes('switchToProxy') && (
              <Button
                small
                loading={switching}
                disabled={!thread.agent}
                onClick={() => {
                  if (!thread.agent) return
                  setSwitching(true)
                  switchToProxy(instance.id, thread.agent)
                    .then(() =>
                      popToast({
                        content: 'Restarting the agent on the Plural AI proxy',
                        severity: 'success',
                      })
                    )
                    .catch((e) =>
                      popToast({
                        content: (e as Error).message,
                        severity: 'danger',
                      })
                    )
                    .then(() => setSwitching(false))
                }}
              >
                Switch to Plural AI proxy
              </Button>
            )}
            {info.actions.includes('relink') && (
              <Button
                small
                secondary
                as={Link}
                to={AI_SUBSCRIPTIONS_ABS_PATH}
              >
                Relink
              </Button>
            )}
          </Flex>
        )}
      </Flex>
    </Callout>
  )
}

const PaneSC = styled.div(({ theme }) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: theme.spacing.medium,
  height: '100%',
  minHeight: 0,
  [`& > :first-child:not(${ScrollSC})`]: { marginTop: theme.spacing.large },
}))

// takes the composer's place while the instance is suspended: resuming is the
// next step, so it's the main view's primary action
function ResumeInstance({ instanceId }: { instanceId: string }) {
  const { popToast } = useSimpleToast()
  const [resume, { loading }] = useResumeDevboxInstanceMutation({
    variables: { id: instanceId },
    onError: (e) => popToast({ content: e.message, severity: 'danger' }),
  })
  return (
    <ComposerEmptyStateSC
      inset={false}
      message="Instance is suspended"
      description="Resume it to send a prompt."
    >
      <Button
        small
        startIcon={<PlayFilledIcon />}
        loading={loading}
        onClick={() => resume()}
      >
        Resume
      </Button>
    </ComposerEmptyStateSC>
  )
}

// takes the composer's place in a closed session of a running instance; agents
// that can neither resume nor load a session get the message without the button
function ResumeSession({
  threadId,
  canResume,
}: {
  threadId: string
  canResume: boolean
}) {
  const { popToast } = useSimpleToast()
  const [resume, { loading }] = useResumeDevboxThreadMutation({
    variables: { id: threadId },
    onError: (e) => popToast({ content: e.message, severity: 'danger' }),
  })
  return (
    <ComposerEmptyStateSC
      inset={false}
      message="This session is closed"
      description={
        canResume
          ? 'Resume it to keep working with the agent.'
          : "This agent can't reopen closed sessions. Start a new session to keep working."
      }
    >
      {canResume && (
        <Button
          small
          startIcon={<PlayFilledIcon />}
          loading={loading}
          onClick={() => resume()}
        >
          Resume session
        </Button>
      )}
    </ComposerEmptyStateSC>
  )
}

// sits where the composer goes, so it keeps its content height instead of
// growing into the transcript like a full-view empty state
const ComposerEmptyStateSC = styled(WorkbenchEmptyState)({ flex: 'none' })

const ComposerStackSC = styled.div({
  display: 'flex',
  flexDirection: 'column',
})

// Runs on through the pane's gap so text scrolls right up to the composer instead of vanishing above it; the
// content's bottom padding keeps that gap under the last entry.
const ScrollSC = styled.div(({ theme }) => ({
  flex: 1,
  minHeight: 0,
  overflowY: 'auto',
  // its size comes from the pane, so the composer's layout stops here
  contain: 'strict',
  paddingRight: theme.spacing.small,
  marginBottom: `-${theme.spacing.medium}`,
}))

const ContentSC = styled.div(({ theme }) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: theme.spacing.medium,
  paddingTop: theme.spacing.large,
  paddingBottom: theme.spacing.medium,
}))

// A thread with nothing in it yet opens with its queued prompts: the box holds
// the first one while it starts the session, so they're the start of the
// conversation, shown as the user messages they'll become, not prompts waiting
// behind a turn on the queue.
export function openingTranscript(
  thread: Pick<
    DevboxThreadFragment,
    'id' | 'kind' | 'sessionId' | 'queuedPrompts' | 'entityCount'
  >,
  session: Nullable<{ loaded: boolean; hasMore: boolean }>,
  transcript: DevboxEntityFragment[]
): { opening: boolean; entities: DevboxEntityFragment[] } {
  // a thread the box reports no entities for yet is new, so its first page loading isn't
  // a reason to swap the prompt for a skeleton and back
  const fresh = thread.entityCount === 0 && !transcript.length
  const opening =
    thread.kind !== DevboxThreadKind.Subagent &&
    (!thread.sessionId ||
      (!!session?.loaded && !session.hasMore && transcript.length === 0) ||
      (!session?.loaded && fresh))
  if (!opening) return { opening, entities: transcript }
  const queued = (thread.queuedPrompts ?? [])
    .filter(isNonNullable)
    .filter((p) => !isMcpOutcomePrompt(p.promptId))
  return {
    opening,
    entities: [
      ...transcript,
      ...queued.map((prompt) => ({
        id: `queued-${prompt.promptId}`,
        sessionId: thread.sessionId ?? thread.id,
        type: DevboxEntityType.UserMessage,
        position: '0',
        revision: '0',
        settled: false,
        message: {
          messageId: `prompt-${prompt.promptId}`,
          promptId: prompt.promptId,
          content: [
            // typed like the box's own blocks, which the transcript renders by __typename: without it the prompt
            // showed as a raw JSON card until the real message arrived
            {
              __typename: 'DevboxTextContent' as const,
              type: DevboxContentBlockType.Text,
              text: prompt.text ?? '',
            },
            ...(prompt.attachments ?? []).filter(isNonNullable).map((name) => ({
              __typename: 'DevboxResourceLinkContent' as const,
              type: DevboxContentBlockType.ResourceLink,
              uri: name,
              name,
            })),
          ],
        },
      })),
    ],
  }
}
