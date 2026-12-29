import { ListBoxItem } from '@pluralsh/design-system'
import { GqlError } from 'components/utils/Alert'
import { CaptionP } from 'components/utils/typography/Text'
import {
  DevboxAgentType,
  DevboxInstanceFragment,
  DevboxInstanceStatus,
  DevboxProbeStatus,
} from 'generated/graphql'
import { useEffect, useRef, useState } from 'react'
import styled from 'styled-components'
import {
  autonomyChoices,
  defaultAutonomy,
  isAutonomyOption,
} from './devboxAutonomy'
import {
  DevboxAgentIcon,
  DevboxAgentLabel,
  DevboxModelLabel,
  DevboxModelProviderIcon,
} from './DevboxChips'
import { useDevboxInfraMentions } from './devboxInfraMentions'
import { DevboxComposer, persistComposerDraft } from './DevboxComposer'
import { DevboxLaunching } from './DevboxLaunchCard'
import { useDevboxGoogleLogin } from './DevboxGoogleLogin'
import { launchStage } from './devboxLaunch'
import {
  DevboxHydrationProgress,
  hydrationProgress,
  isInstanceLive,
  isInstanceTerminal,
} from './devboxIdle'
import { AutonomyPillSelect, PillSelect } from './DevboxPromptPills'
import {
  agentLabel,
  agentsOf,
  defaultAgentOf,
  defaultModelOf,
  findAgent,
  instanceBilling,
  isProxyBilled,
  modelDisplayName,
  modelDisplayNameOf,
  modelsOf,
} from './devboxStartForm'
import { useDevboxWorkspaceApi } from './devboxWorkspaceApi'
import { useStartDevboxThread } from './useStartDevboxThread'

export function DevboxNewSession({
  instance,
  onStarted,
  onAgentChange,
  simulateSend,
}: {
  instance: DevboxInstanceFragment
  onStarted: (threadId: string) => void
  /** the agent picked for the new session, so the header can show that agent's plan and switches */
  onAgentChange?: (agent: Nullable<DevboxAgentType>) => void
  // dev preview only: takes the prompt instead of starting a real session
  simulateSend?: (text: string) => void
}) {
  const box = instance.devbox
  const agyMode = instanceBilling(instance, DevboxAgentType.Agy)
  const agents = agentsOf(box, agyMode)
  // the model and autonomy reset with the agent, as both are per agent
  const [picks, setPicks] = useState<{
    agent: Nullable<DevboxAgentType>
    model?: Nullable<string>
    autonomy?: Nullable<string>
  }>(() => ({
    agent:
      agents.find((a) => a.type === instance.agent)?.type ??
      defaultAgentOf(box, agyMode)?.type ??
      null,
  }))
  const { agent } = picks
  useEffect(() => onAgentChange?.(agent), [agent, onAgentChange])
  const agentEntry = findAgent(box, agent)
  const billing = instanceBilling(instance, agent)
  const models = modelsOf(agentEntry, billing)
  const autonomyOption = (agentEntry?.configOptions ?? []).find(
    isAutonomyOption
  )
  const proxyBilled = isProxyBilled(instance, agent)
  const autonomyLevels = autonomyOption
    ? autonomyChoices(autonomyOption, box?.autonomy, proxyBilled)
    : []

  const model =
    picks.model !== undefined
      ? picks.model
      : defaultModelOf(agentEntry, billing)
  const autonomy =
    picks.autonomy !== undefined
      ? picks.autonomy
      : autonomyOption
        ? defaultAutonomy(autonomyOption, box?.autonomy, proxyBilled)
        : null

  const { start, error } = useStartDevboxThread(instance)
  const live = isInstanceLive(instance.status)
  const terminal = isInstanceTerminal(instance.status)
  const hydrating = live ? hydrationProgress(instance.idleState) : null
  // a suspended box is waiting to be resumed, not launching
  const starting =
    instance.status === DevboxInstanceStatus.Pending ||
    instance.status === DevboxInstanceStatus.Provisioning ||
    (live && !!hydrating)
  const [sawLaunch, setSawLaunch] = useState(starting)
  if (starting && !sawLaunch) setSawLaunch(true)
  const settled = useWorkspaceSettled(instance, live, hydrating)
  // a box this page watched start keeps launching until its repositories are
  // confirmed in place, as Running arrives before the first setup report
  const launching = starting || (sawLaunch && live && !settled)
  const justLaunched = sawLaunch && live && !launching
  const name = instance.name ?? instance.devbox?.name ?? 'your devbox'
  const infraMentions = useDevboxInfraMentions()
  const { listFiles, searchFiles, openStream } = useDevboxWorkspaceApi(
    live && !simulateSend ? instance.id : null
  )
  const personal =
    !simulateSend && agent === DevboxAgentType.Agy && billing === 'subscription'
  const login = useDevboxGoogleLogin(
    live && personal ? instance.id : null,
    openStream,
    !!error?.message.match(/sign in with Google|Google sign-in/i),
    launching
  )
  // Keep the agent picker available on boxes with more than one agent.
  const showComposer =
    agents.length > 1 || !personal || (!login.blocked && !launching)
  const ready = live && !hydrating && !launching && !login.blocked

  const send = (text: string, files: File[]) =>
    simulateSend
      ? (simulateSend(text), true)
      : agent
        ? start({
            agent,
            model,
            configOptions: autonomyOption
              ? { [autonomyOption.configId]: autonomy }
              : {},
            text,
            files,
          }).then(
            (id) => {
              if (id) onStarted(id)
              return !!id
            },
            () => false
          )
        : false

  // a first prompt sent while the box launches, started once it's ready
  const [queued, setQueued] = useState<Nullable<QueuedPrompt>>(null)
  // remounting the composer is how a cancelled prompt goes back into it
  const [composerKey, setComposerKey] = useState(0)
  const draftKey = `new:${instance.id}`
  // puts a prompt back in the composer, so no instructions are lost
  const restoreToComposer = (prompt: QueuedPrompt) => {
    persistComposerDraft(draftKey, prompt)
    setComposerKey((k) => k + 1)
  }
  const cancelQueued = () => {
    if (queued) restoreToComposer(queued)
    setQueued(null)
  }
  // once the box is ready the queued prompt is on its way and can't be called
  // back, so Cancel goes and the composer stays locked until it lands
  const sendingQueued = !!queued && ready
  const sendingRef = useRef(false)
  // the latest picks, so the queued prompt runs with the agent shown now
  const sendRef = useRef(send)
  useEffect(() => {
    sendRef.current = send
  })
  const restoreRef = useRef(restoreToComposer)
  useEffect(() => {
    restoreRef.current = restoreToComposer
  })
  useEffect(() => {
    if (!ready || !queued || sendingRef.current) return
    sendingRef.current = true
    void Promise.resolve(sendRef.current(queued.text, queued.files)).then(
      (ok) => {
        sendingRef.current = false
        // a failed send keeps the prompt, back in the composer to retry
        if (!ok) restoreRef.current(queued)
        setQueued(null)
      }
    )
  }, [ready, queued])

  return (
    <CenterSC>
      {error && <GqlError error={error} />}
      {terminal ? (
        <CaptionP $color="text-xlight">
          This instance has ended. Start a new instance to keep working.
        </CaptionP>
      ) : (
        <>
          {(launching || justLaunched || login.panel) && (
            <DevboxLaunching
              name={name}
              stage={launchStage(instance.status, hydrating)}
              ready={!launching}
              readyHint={`Give ${agentLabel(agent)} its first task below`}
              action={login.panel}
              queued={queued && queuedSummary(queued)}
              queuedLabel={
                sendingQueued ? 'Starting the session' : 'Starts when ready'
              }
              onCancelQueued={sendingQueued ? undefined : cancelQueued}
            />
          )}
          {showComposer && (
            <DevboxComposer
              key={composerKey}
              draftKey={draftKey}
              insertsFor={instance.id}
              commands={agentEntry?.commands}
              listFiles={listFiles}
              searchFiles={searchFiles}
              infraMentions={infraMentions}
              autoFocus
              disabled={
                !agent || !!queued || (!ready && (!launching || personal))
              }
              placeholder={
                personal && !ready
                  ? 'Your prompt will be available when setup is complete'
                  : queued
                    ? `Your first task starts when ${name} is ready`
                    : launching
                      ? `Give ${agentLabel(agent)} a first task now; it starts when ${name} is ready`
                      : live
                        ? `Tell ${agentLabel(agent)} what to do, / for commands${infraMentions ? ', @ for files or @> for services and stacks' : ' or @ for files'}`
                        : 'You can start a session once the instance is running'
              }
              onSubmit={(text, files) => {
                if (ready) return send(text, files)
                if (personal) return false
                if (!text.trim() && !files.length) return false
                setQueued({ text, files })
                return true
              }}
              toolbar={
                <>
                  {!!agents.length && (
                    <PillSelect
                      label="Agent"
                      selectedKey={agent}
                      onSelect={(key) =>
                        setPicks({ agent: key as DevboxAgentType })
                      }
                      showArrow={agents.length > 1}
                      disabled={agents.length < 2}
                      title={
                        agents.length < 2
                          ? `${agentLabel(agent)}, the only one this box offers`
                          : undefined
                      }
                      trigger={<DevboxAgentLabel agent={agent} />}
                    >
                      {agents.map((a) => (
                        <ListBoxItem
                          key={a.type}
                          label={agentLabel(a.type)}
                          leftContent={<DevboxAgentIcon agent={a.type} />}
                          disabled={unavailable(a.probeStatus)}
                          description={
                            unavailable(a.probeStatus)
                              ? "Not installed in the box's image"
                              : undefined
                          }
                        />
                      ))}
                    </PillSelect>
                  )}
                  {!!models.length && (
                    <PillSelect
                      label="Model"
                      selectedKey={model}
                      onSelect={(key) => setPicks({ ...picks, model: key })}
                      trigger={
                        <DevboxModelLabel
                          model={model}
                          label={
                            modelDisplayNameOf(agentEntry, model) ?? 'Model'
                          }
                        />
                      }
                    >
                      {models.map((m) => (
                        <ListBoxItem
                          key={m.id}
                          label={modelDisplayName(m)}
                          description={m.description ?? undefined}
                          leftContent={<DevboxModelProviderIcon model={m.id} />}
                        />
                      ))}
                    </PillSelect>
                  )}
                  {autonomyOption && !!autonomyLevels.length && (
                    <AutonomyPillSelect
                      levels={autonomyLevels}
                      value={autonomy}
                      onSelect={(key) => setPicks({ ...picks, autonomy: key })}
                    />
                  )}
                </>
              }
            />
          )}
        </>
      )}
    </CenterSC>
  )
}

type QueuedPrompt = { text: string; files: File[] }

// what a queued prompt shows on the launch card; attachments count, as a
// prompt can be files alone
function queuedSummary({ text, files }: QueuedPrompt) {
  const attached = files.length
    ? `${files.length} attachment${files.length === 1 ? '' : 's'}`
    : ''
  return [text.trim(), attached].filter(Boolean).join(' · ')
}

// how long a box that came up waits for its repositories to be confirmed
// before the page stops waiting, so a missed report can't hang the launch
const SETTLE_TIMEOUT = 45_000

// whether a box that came up has its requested repositories in place: it ran
// its first-boot setup (seen in progress), or the repositories are checked
// out, as with a snapshot restore. The box doesn't report setup finishing, so
// this is the closest confirmation the page gets.
function useWorkspaceSettled(
  instance: Pick<DevboxInstanceFragment, 'repositories' | 'checkouts'>,
  live: boolean,
  hydrating: Nullable<DevboxHydrationProgress>
) {
  const requested = (instance.repositories ?? []).filter(Boolean).length
  const checkedOut = (instance.checkouts ?? []).filter(Boolean).length
  const [sawSetup, setSawSetup] = useState(!!hydrating)
  if (hydrating && !sawSetup) setSawSetup(true)
  const confirmed = !requested || sawSetup || checkedOut >= requested
  const [gaveUp, setGaveUp] = useState(false)

  useEffect(() => {
    if (!live || hydrating || confirmed) return
    const timer = setTimeout(() => setGaveUp(true), SETTLE_TIMEOUT)
    return () => clearTimeout(timer)
  }, [live, hydrating, confirmed])

  return live && !hydrating && (confirmed || gaveUp)
}

// between the launch form's column and the old composer width
export const NEW_SESSION_MAX_WIDTH = 640

const unavailable = (status: Nullable<DevboxProbeStatus>) =>
  status === DevboxProbeStatus.Missing

const CenterSC = styled.div(({ theme }) => ({
  display: 'flex',
  flexDirection: 'column',
  justifyContent: 'center',
  gap: theme.spacing.medium,
  width: '100%',
  maxWidth: NEW_SESSION_MAX_WIDTH,
  height: '100%',
  margin: '0 auto',
}))
