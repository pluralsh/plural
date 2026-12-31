import {
  ArrowRightIcon,
  Button,
  CameraIcon,
  CaretLeftIcon,
  CaretRightIcon,
  ClockIcon,
  Chip,
  CpuIcon,
  DatabaseIcon,
  DownloadIcon,
  Flex,
  GitCompareIcon,
  ICON_FRAME_ICON_SIZE,
  IconFrame,
  InfoOutlineIcon,
  Input,
  PlusIcon,
  Modal,
  MoonIcon,
  PlayFilledIcon,
  RamIcon,
  StopIcon,
  Tooltip,
  UpdatesIcon,
} from '@pluralsh/design-system'
import dayjs from 'dayjs'
import { useLogin } from 'components/contexts'
import { GqlError } from 'components/utils/Alert'
import { Confirm } from 'components/utils/Confirm'
import { useSimpleToast } from 'components/utils/SimpleToastContext'
import {
  DevboxAgentType,
  DevboxInstanceFragment,
  DevboxInstanceStatus,
  useCancelDevboxInstanceMutation,
  useCancelDevboxKeepAwakeMutation,
  useCreateDevboxSnapshotMutation,
  useKeepDevboxInstanceAwakeMutation,
  useRebaseDevboxInstanceMutation,
  useSuspendDevboxInstanceMutation,
} from 'generated/graphql'
import { ReactElement, ReactNode, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { WORKBENCH_DEVBOX_THREAD_QUERY_PARAM } from 'routes/workbenchesRoutesConsts'
import styled from 'styled-components'
import { formatDateTime, fromNow } from 'utils/datetime'
import { isNonNullable } from 'utils/isNonNullable'
import {
  AGENT_PROVIDER,
  attachablePlans,
  billingBadgeLabel,
  type GoogleAccount,
  billingSwitches,
  linkedAgentsFrom,
  PROVIDER_PLAN,
  toBillingMode,
  useAgentCredentials,
  useSwitchBilling,
  useWorkbenchAllowsSubscriptions,
} from './devboxCredentials'
import { agentLabel, DevboxBilling, instanceBilling } from './devboxStartForm'
import { DevboxAttachPlanModal } from './DevboxAttachPlanModal'
import { useDevboxChangeStat } from './devboxChanges'
import { useDevboxPanel } from './DevboxControlPanel'
import { DevboxCreatePrButton } from './DevboxCreatePrButton'
import { DevboxDiffStat, diffStatLabel } from './DevboxDiffStat'
import { useDevboxPullRequests } from './devboxPullRequests'
import { rootThread, selectedThread } from './devboxThreads'
import { isInstanceLive, isInstanceTerminal } from './devboxIdle'
import { DevboxResource, devboxResources } from './devboxSizing'
import { canUpdate, updateChip, updateConfirmText } from './devboxUpdates'
import { useKeepAwakeActions } from './DevboxKeepAwakeMenu'
import { DevboxRunnerDropdown } from './DevboxRunnerDropdown'
import { DevboxSlideMenu, MenuAction } from './DevboxSlideMenu'

type InstanceDetail = { label: string; value: string; tooltip?: string }

// how long it's been up, or since it slept or ended
export function instanceUptime(
  instance: DevboxInstanceFragment,
  now: Date
): Nullable<InstanceDetail> {
  if (isInstanceLive(instance.status) && instance.awakeSince)
    return {
      label: 'Up',
      value: elapsed(instance.awakeSince, now),
      tooltip: `Awake since ${formatDateTime(instance.awakeSince)}`,
    }
  if (
    instance.status === DevboxInstanceStatus.Suspended &&
    instance.suspendedAt
  )
    return { label: 'Suspended', value: fromNow(instance.suspendedAt) }
  if (isInstanceTerminal(instance.status) && instance.completedAt)
    return { label: 'Ended', value: fromNow(instance.completedAt) }
  return null
}

// the labelled facts beside its size and cluster: what it's working on and who's watching
export function instanceDetails(
  instance: DevboxInstanceFragment
): InstanceDetail[] {
  const running = instance.runningThreads ?? 0
  const waiting = instance.waitingThreads ?? 0

  return [
    (running || waiting) && {
      label: 'Threads',
      value: [running && `${running} running`, waiting && `${waiting} waiting`]
        .filter(Boolean)
        .join(', '),
    },
    instance.snapshot && {
      label: 'From snapshot',
      value: instance.snapshot.name || instance.snapshot.id.slice(0, 8),
    },
    (instance.viewerCount ?? 0) > 1 && {
      label: 'Watching',
      value: `${instance.viewerCount}`,
    },
  ].filter((d): d is InstanceDetail => !!d)
}

// e.g. "3d 4h", "2h 15m", "<1m"
function elapsed(from: string, now: Date) {
  const minutes = Math.max(0, dayjs(now).diff(from, 'minute'))
  const [d, h, m] = [
    Math.floor(minutes / 1440),
    Math.floor((minutes % 1440) / 60),
    minutes % 60,
  ]
  if (d) return h ? `${d}d ${h}h` : `${d}d`
  if (h) return m ? `${h}h ${m}m` : `${h}h`
  return m ? `${m}m` : '<1m'
}

const AWAKE_MENU_KEY = 'awake-menu'
const AWAKE_BACK_KEY = 'awake-back'
const BILLING_KEY = 'billing-'
const ATTACH_KEY = 'attach-plan-'

const billingSwitchLabel = (agent: DevboxAgentType, to: DevboxBilling) => {
  const provider = AGENT_PROVIDER[agent]
  return to === 'subscription' && provider
    ? `Run ${agentLabel(agent)} on my ${PROVIDER_PLAN[provider]}`
    : `Run ${agentLabel(agent)} on the Plural AI proxy`
}

const attachPlanLabel = (agent: DevboxAgentType) => {
  const provider = AGENT_PROVIDER[agent]
  return `Attach ${provider ? PROVIDER_PLAN[provider] : `${agentLabel(agent)} plan`}`
}

const RESOURCE_ICONS = {
  cpu: CpuIcon,
  memory: RamIcon,
  disk: DatabaseIcon,
} as const satisfies Record<DevboxResource['kind'], unknown>

const DETAIL_ICON_SIZE = 12

type DetailGroup = { key: string; items: ReactNode }

const withTooltip = (
  key: string,
  tooltip: Nullable<string>,
  node: ReactElement
) =>
  tooltip ? (
    <Tooltip
      key={key}
      label={tooltip}
      placement="bottom"
    >
      {node}
    </Tooltip>
  ) : (
    node
  )

// the plan badges to show: a box with several agents shows only the current one's billing (when it's known), so a
// Codex session never shows a Claude plan
export function billingBadges(
  instance: Pick<
    DevboxInstanceFragment,
    'agentBilling' | 'agentConnections' | 'user'
  >,
  agent?: Nullable<DevboxAgentType>,
  googleAccount?: Nullable<GoogleAccount>
): string[] {
  // Console omits proxy defaults from agentBilling, including on mixed-billing boxes.
  if (
    agent === DevboxAgentType.Agy &&
    instanceBilling(instance, agent) === 'proxy'
  )
    return ['Plural AI proxy']

  const billing = (instance.agentBilling ?? []).filter(isNonNullable)
  return (
    billing.length
      ? billing
      : (instance.agentConnections ?? [])
          .filter(isNonNullable)
          .map((c) => ({ agent: c.agent, billing: toBillingMode(c.billing) }))
  )
    .filter((b) => !agent || b.agent === agent)
    .map((b) => billingBadgeLabel(b, instance.user?.name, googleAccount))
    .filter(isNonNullable)
}

export function DevboxInstanceHeader({
  instance,
  agent,
  googleAccount,
  maxDeferralSeconds,
  now,
  onResume,
  resuming,
  onImportSession,
  summaryOpen,
  onToggleSummary,
}: {
  instance: DevboxInstanceFragment
  /** the agent being worked with (the open thread's, or the new session's): its plan and switches are the ones shown */
  agent?: Nullable<DevboxAgentType>
  googleAccount?: Nullable<GoogleAccount>
  maxDeferralSeconds: number
  now: Date
  onResume: () => void
  resuming: boolean
  onImportSession?: () => void
  summaryOpen?: boolean
  onToggleSummary?: () => void
}) {
  const { popToast } = useSimpleToast()
  const [stopOpen, setStopOpen] = useState(false)
  const [updateOpen, setUpdateOpen] = useState(false)
  const [snapshotOpen, setSnapshotOpen] = useState(false)
  const [switching, setSwitching] =
    useState<Nullable<{ agent: DevboxAgentType; to: DevboxBilling }>>(null)
  const [switchLoading, setSwitchLoading] = useState(false)
  const switchBilling = useSwitchBilling()
  const { me } = useLogin()
  const owner = !!me?.id && me.id === instance.user?.id
  const credentialsApi = useAgentCredentials()
  const { credentials } = credentialsApi
  const [attaching, setAttaching] = useState<Nullable<DevboxAgentType>>(null)
  const allowsSubscriptions = useWorkbenchAllowsSubscriptions(
    owner ? instance.workbench?.id : null
  )
  const live = isInstanceLive(instance.status)
  const terminal = isInstanceTerminal(instance.status)
  const suspended = instance.status === DevboxInstanceStatus.Suspended

  const onError = (e: Error) =>
    popToast({ content: e.message, severity: 'danger' })
  const [keepAwake, keepAwakeState] = useKeepDevboxInstanceAwakeMutation({
    onError,
  })
  const [cancelKeepAwake, cancelKeepAwakeState] =
    useCancelDevboxKeepAwakeMutation({ onError })
  const [suspend, suspendState] = useSuspendDevboxInstanceMutation({ onError })
  const [stop, stopState] = useCancelDevboxInstanceMutation({
    onCompleted: () => setStopOpen(false),
  })
  const [update, updateState] = useRebaseDevboxInstanceMutation({
    onCompleted: () => {
      setUpdateOpen(false)
      popToast({ content: 'Update started', severity: 'success' })
    },
  })
  const updateStatus = updateChip(instance)

  const forAgent = (a: Nullable<DevboxAgentType>) => !agent || a === agent
  const badges = billingBadges(instance, agent, googleAccount)
  const personalGoogle =
    agent === DevboxAgentType.Agy &&
    instanceBilling(instance, agent) === 'subscription'

  const box = instance.devbox
  const resources = devboxResources(box?.resources)
  // its size | who pays, on one line so the header keeps its fixed height;
  // where it runs, how long it's been up and what it's doing are in the info
  // shelf
  const detailGroups = (
    [
      !!resources.length && {
        key: 'size',
        items: resources.map(({ kind, value, label }) => {
          const Icon = RESOURCE_ICONS[kind]
          return withTooltip(
            kind,
            label,
            <DetailSC
              key={kind}
              aria-label={label}
            >
              <Icon
                size={DETAIL_ICON_SIZE}
                color="icon-xlight"
              />
              {value}
            </DetailSC>
          )
        }),
      },
      !!badges.length && {
        key: 'billing',
        items: badges.map((badge) => (
          <Chip
            key={badge}
            size="small"
            severity={
              personalGoogle && googleAccount?.status !== 'signed_in'
                ? 'neutral'
                : 'info'
            }
            tooltip={
              personalGoogle && googleAccount?.status === 'signed_in'
                ? googleAccount.plan ||
                  'Antigravity did not report a plan name.'
                : undefined
            }
          >
            {badge}
          </Chip>
        )),
      },
    ] as (DetailGroup | '' | false | undefined)[]
  ).filter((g): g is DetailGroup => !!g)
  const keepAwakeActions = useKeepAwakeActions({
    keepAwakeUntil: instance.keepAwakeUntil,
    maxDeferralSeconds,
    now,
    onKeepAwake: (until) =>
      keepAwake({
        variables: { id: instance.id, until: until.toISOString() },
      }),
    onCancel: () => cancelKeepAwake({ variables: { id: instance.id } }),
  })

  const awakeActions: MenuAction[] = [
    ...keepAwakeActions.items,
    {
      key: AWAKE_BACK_KEY,
      label: 'Back',
      icon: <CaretLeftIcon size={ICON_FRAME_ICON_SIZE.small} />,
    },
  ]
  const switches =
    owner && live
      ? billingSwitches(
          instance,
          linkedAgentsFrom(credentials),
          allowsSubscriptions
        ).filter((sw) => forAgent(sw.agent))
      : []
  // the workbench allows a plan the owner hasn't linked yet: set it up from here rather than hunting for the profile
  const attachable =
    owner && live && !credentialsApi.loading
      ? attachablePlans(
          instance,
          linkedAgentsFrom(credentials),
          allowsSubscriptions
        ).filter(forAgent)
      : []
  const mainActions = (
    [
      ...switches.map(({ agent, to }) => ({
        key: `${BILLING_KEY}${agent}`,
        label: billingSwitchLabel(agent, to),
        icon: <ArrowRightIcon size={ICON_FRAME_ICON_SIZE.small} />,
      })),
      ...attachable.map((agent) => ({
        key: `${ATTACH_KEY}${agent}`,
        label: attachPlanLabel(agent),
        icon: <PlusIcon size={ICON_FRAME_ICON_SIZE.small} />,
      })),
      live && {
        key: AWAKE_MENU_KEY,
        label: 'Keep awake',
        icon: <ClockIcon size={ICON_FRAME_ICON_SIZE.small} />,
        right: <CaretRightIcon size={ICON_FRAME_ICON_SIZE.small} />,
      },
      live &&
        instanceBilling(instance, DevboxAgentType.Agy) === 'proxy' && {
          key: 'snapshot',
          // says why it's greyed out while one is being taken
          label:
            instance.status === DevboxInstanceStatus.Snapshotting
              ? 'Taking a snapshot…'
              : 'Take snapshot',
          icon: <CameraIcon size={ICON_FRAME_ICON_SIZE.small} />,
          disabled: instance.status === DevboxInstanceStatus.Snapshotting,
        },
      live &&
        onImportSession && {
          key: 'import',
          label: 'Import a session',
          icon: <DownloadIcon size={ICON_FRAME_ICON_SIZE.small} />,
        },
      live && {
        key: 'suspend',
        label: 'Suspend',
        icon: <MoonIcon size={ICON_FRAME_ICON_SIZE.small} />,
      },
      canUpdate(instance) && {
        key: 'update',
        label: 'Update instance',
        description: updateStatus?.tooltip,
        icon: <UpdatesIcon size={ICON_FRAME_ICON_SIZE.small} />,
      },
      !terminal && {
        key: 'stop',
        label: 'Stop instance',
        icon: (
          <StopIcon
            size={ICON_FRAME_ICON_SIZE.small}
            color="icon-danger"
          />
        ),
        destructive: true,
      },
    ] as (MenuAction | false | undefined)[]
  ).filter((a): a is MenuAction => !!a)
  return (
    <Flex
      justify="space-between"
      align="center"
      gap="medium"
      css={{ minWidth: 0 }}
    >
      <TitleSC>
        <TitleNameSC>
          {box?.name && (
            <>
              <DevboxRunnerDropdown devbox={box} />
              <TitleSlashSC>/</TitleSlashSC>
            </>
          )}
          {instance.name || instance.id.slice(0, 8)}
        </TitleNameSC>
        {onToggleSummary && (
          <IconFrame
            clickable
            size="small"
            type={summaryOpen ? 'secondary' : 'tertiary'}
            aria-label="Instance details and summary"
            aria-expanded={!!summaryOpen}
            tooltip={summaryOpen ? 'Hide details' : 'Details and summary'}
            icon={<InfoOutlineIcon />}
            onClick={onToggleSummary}
          />
        )}
        {!!detailGroups.length && (
          <DetailsSC>
            {detailGroups.map(({ key, items }) => (
              <DetailGroupSC key={key}>
                <DividerSC />
                {items}
              </DetailGroupSC>
            ))}
          </DetailsSC>
        )}
      </TitleSC>
      <Flex
        gap="xsmall"
        align="center"
        css={{ flexShrink: 0 }}
      >
        {live && <ChangesButton instanceId={instance.id} />}
        {live && <CreatePrButton instance={instance} />}
        {/* only while it needs a manual resume: the switcher's icon shows a
            wake in flight. Secondary like its neighbours: the primary Resume
            sits with the suspended message in the main view */}
        {suspended && !resuming && (
          <Button
            small
            secondary
            startIcon={<PlayFilledIcon />}
            onClick={onResume}
          >
            Resume
          </Button>
        )}
        {updateStatus && (
          <Tooltip
            label={updateStatus.tooltip}
            placement="bottom"
          >
            <Chip
              size="small"
              severity={updateStatus.severity}
            >
              {updateStatus.label}
            </Chip>
          </Tooltip>
        )}
        {!!mainActions.length && (
          <DevboxSlideMenu
            main={mainActions}
            sub={awakeActions}
            submenuKey={AWAKE_MENU_KEY}
            backKey={AWAKE_BACK_KEY}
            disabled={
              suspendState.loading ||
              keepAwakeState.loading ||
              cancelKeepAwakeState.loading
            }
            onSelect={(key) => {
              if (keepAwakeActions.onSelect(key)) return
              if (key === 'snapshot') setSnapshotOpen(true)
              if (key === 'import') onImportSession?.()
              if (key === 'suspend') suspend({ variables: { id: instance.id } })
              if (key === 'update') setUpdateOpen(true)
              if (key === 'stop') setStopOpen(true)
              const sw = switches.find(
                (s) => `${BILLING_KEY}${s.agent}` === key
              )
              if (sw) setSwitching(sw)
              const attach = attachable.find(
                (agent) => `${ATTACH_KEY}${agent}` === key
              )
              if (attach) setAttaching(attach)
            }}
          />
        )}
      </Flex>
      <Confirm
        open={stopOpen}
        close={() => setStopOpen(false)}
        destructive
        label="Stop"
        title="Stop instance"
        text="Stopping ends the instance and discards anything not pushed or snapshotted. Transcripts stay archived."
        loading={stopState.loading}
        error={stopState.error}
        submit={() => stop({ variables: { id: instance.id } })}
      />
      <Confirm
        open={updateOpen}
        close={() => setUpdateOpen(false)}
        label="Update"
        title="Update instance"
        text={updateConfirmText(instance)}
        loading={updateState.loading}
        error={updateState.error}
        submit={() => update({ variables: { id: instance.id } })}
      />
      <Confirm
        open={!!switching}
        close={() => setSwitching(null)}
        label="Switch"
        title={
          switching ? billingSwitchLabel(switching.agent, switching.to) : ''
        }
        text={`Switching restarts this instance's ${agentLabel(switching?.agent)} agent and resumes its open threads. ${
          switching?.to === 'subscription'
            ? 'Its usage then counts against your plan instead of the workbench budget.'
            : 'Its usage then goes through the Plural AI proxy and counts against the workbench budget.'
        }`}
        loading={switchLoading}
        submit={() => {
          if (!switching) return
          setSwitchLoading(true)
          switchBilling(instance.id, switching.agent, switching.to)
            .then(() => setSwitching(null))
            .catch(onError)
            .then(() => setSwitchLoading(false))
        }}
      />
      <DevboxAttachPlanModal
        instanceId={instance.id}
        agent={attaching}
        api={credentialsApi}
        onClose={() => setAttaching(null)}
      />
      {keepAwakeActions.modal}
      {snapshotOpen && (
        <SnapshotModal
          instance={instance}
          onClose={() => setSnapshotOpen(false)}
        />
      )}
    </Flex>
  )
}

// the instance's outstanding changes, opening them in the panel
function ChangesButton({ instanceId }: { instanceId: string }) {
  const stat = useDevboxChangeStat(instanceId, true)
  const { setOpen, setTab } = useDevboxPanel()
  if (!stat.files) return null
  return (
    <Button
      small
      secondary
      startIcon={<GitCompareIcon />}
      aria-label={`View changes: ${diffStatLabel(stat)}`}
      onClick={() => {
        setTab('changes')
        setOpen(true)
      }}
    >
      <Flex
        gap="xsmall"
        align="center"
      >
        <span>
          {stat.files} {stat.files === 1 ? 'file' : 'files'}
        </span>
        <DevboxDiffStat stat={stat} />
      </Flex>
    </Button>
  )
}

// the pr is credited to the thread in view (a subagent's to the thread it
// works for), so its row shows the open-pr icon
export function CreatePrButton({
  instance,
}: {
  instance: DevboxInstanceFragment
}) {
  const [params] = useSearchParams()
  const { refetch } = useDevboxPullRequests(instance.id)
  const { setOpen, setTab, showPullRequest } = useDevboxPanel()
  const thread = rootThread(
    instance.threads,
    selectedThread(
      instance.threads,
      params.get(WORKBENCH_DEVBOX_THREAD_QUERY_PARAM)
    )
  )
  return (
    <DevboxCreatePrButton
      instanceId={instance.id}
      threadId={thread?.id}
      agentsRunning={(instance.runningThreads ?? 0) > 0}
      onCreated={(url) => {
        refetch()
        if (url) showPullRequest(url)
        else {
          setTab('prs')
          setOpen(true)
        }
      }}
    />
  )
}

// name, uptime, then where it runs, its size and what it's doing, on one line; the details give way first
const TitleSC = styled.div(({ theme }) => ({
  display: 'flex',
  alignItems: 'center',
  gap: theme.spacing.small,
  minWidth: 0,
}))

const TitleNameSC = styled.span(({ theme }) => ({
  ...theme.partials.text.body2Bold,
  flexShrink: 0,
  maxWidth: '50%',
  overflow: 'hidden',
  whiteSpace: 'nowrap',
  textOverflow: 'ellipsis',
  color: theme.colors.text,
}))

const TitleSlashSC = styled.span(({ theme }) => ({
  margin: `0 ${theme.spacing.xsmall}`,
  color: theme.colors['text-xlight'],
}))

// One line: a group that doesn't fit wraps onto a second line, which is
// clipped, so groups drop out whole (billing first, then size) instead of
// being cut off mid-item behind an ellipsis
const DetailsSC = styled.div(({ theme }) => ({
  ...theme.partials.text.caption,
  alignItems: 'center',
  color: theme.colors['text-light'],
  display: 'flex',
  flex: '0 1 auto',
  flexWrap: 'wrap',
  height: 24,
  minWidth: 0,
  overflow: 'hidden',
  rowGap: 24,
}))

const DetailGroupSC = styled.span(({ theme }) => ({
  alignItems: 'center',
  display: 'inline-flex',
  flexShrink: 0,
  gap: theme.spacing.small,
  height: 24,
  whiteSpace: 'nowrap',
}))

const DetailSC = styled.span(({ theme }) => ({
  display: 'inline-flex',
  alignItems: 'center',
  gap: theme.spacing.xxsmall,
}))

const DividerSC = styled.span(({ theme }) => ({
  display: 'inline-block',
  width: 1,
  height: 12,
  margin: `0 ${theme.spacing.xxsmall}`,
  backgroundColor: theme.colors['border-hairline'],
}))

function SnapshotModal({
  instance,
  onClose,
}: {
  instance: DevboxInstanceFragment
  onClose: () => void
}) {
  const { popToast } = useSimpleToast()
  const [name, setName] = useState('')
  const [create, { loading, error }] = useCreateDevboxSnapshotMutation({
    onCompleted: () => {
      popToast({ content: 'Snapshot started', severity: 'success' })
      onClose()
    },
  })
  return (
    <Modal
      open
      onClose={onClose}
      header="Snapshot instance"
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
            onClick={() =>
              create({
                variables: {
                  instanceId: instance.id,
                  attributes: name.trim() ? { name: name.trim() } : undefined,
                },
              })
            }
          >
            Take snapshot
          </Button>
        </Flex>
      }
    >
      <Flex
        direction="column"
        gap="small"
      >
        {error && <GqlError error={error} />}
        <span>
          Captures the workspace so a new instance can pick up where this one
          left off. Agents keep running while it's taken.
        </span>
        <Input
          placeholder="Name (optional)"
          value={name}
          onChange={(e) => setName(e.currentTarget.value)}
        />
      </Flex>
    </Modal>
  )
}
