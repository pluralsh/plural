import {
  AzureDevopsLogoIcon,
  BitBucketIcon,
  GitPullIcon,
  GitHubLogoIcon,
  GitLabLogoIcon,
  DashboardIcon,
  SentinelIcon,
  SirenIcon,
  StackIcon,
  TestTubeIcon,
  Tooltip,
  WarningShieldIcon,
  WorkbenchIcon,
  WrapWithIf,
} from '@pluralsh/design-system'
import { ClusterProviderIcon } from 'components/utils/Provider'
import { ClusterDistro, ScmType } from 'generated/graphql'
import {
  ComponentProps,
  ComponentPropsWithoutRef,
  ComponentType,
  Ref,
  ReactNode,
} from 'react'
import type { ExtraProps } from 'react-markdown'
import { Link } from 'react-router-dom'
import {
  getClusterDetailsPath,
  getSentinelRunAbsPath,
  getSentinelRunJobAbsPath,
  getServiceDetailsPath,
} from 'routes/cdRoutesConsts'
import { getStacksAbsPath } from 'routes/stacksRoutesConsts'
import {
  getWorkbenchMonitoringDashboardAbsPath,
  getWorkbenchMonitoringMonitorAbsPath,
} from 'routes/workbenchesRoutesConsts'
import styled from 'styled-components'
import { chipDisplayText, ChipAttrsByKind, MentionKind } from './mentionTypes'
import {
  hasVulnerabilityChipTooltip,
  VulnerabilityChipTooltipLabel,
  vulnerabilityChipTooltipText,
} from './VulnerabilityChipTooltipLabel'
import {
  SentinelChipTooltipLabel,
  sentinelChipTooltipText,
} from './SentinelChipTooltipLabel'

// span-only so chips can safely render inside markdown <p> (as opposed to our DS chip)
type ChipBodyProps = {
  icon: ReactNode
  children: ReactNode
} & ComponentPropsWithoutRef<typeof ChipBodySC>

export const ChipBody = function ChipBody({
  icon,
  children,
  ref,
  ...rest
}: ChipBodyProps & { ref?: Ref<HTMLSpanElement> }) {
  return (
    <ChipBodySC
      ref={ref}
      {...rest}
    >
      {icon}
      <ChipLabelSC title={typeof children === 'string' ? children : undefined}>
        {children}
      </ChipLabelSC>
    </ChipBodySC>
  )
}

// react-markdown picks the component by tag name and spreads only the XML
// attributes — so `kind` isn't on the rendered props (it's the tag itself)
// `node` and `children` come from react-markdown.
type RenderedChipProps<K extends MentionKind> = Omit<
  ChipAttrsByKind[K],
  'kind'
> &
  ExtraProps & { children?: ReactNode }

function PlrlClusterChip(props: RenderedChipProps<MentionKind.Cluster>) {
  const id = props['item-id']
  const label =
    chipDisplayText(MentionKind.Cluster, {
      'item-name': props['item-name'],
      handle: props.handle,
    }) ||
    props['item-name'] ||
    id
  const icon = (
    <ClusterProviderIcon
      cluster={{
        distro: (props.distro as ClusterDistro | undefined) ?? null,
        provider: { cloud: props.provider ?? null },
      }}
      size={12}
    />
  )
  return (
    <WrapWithIf
      condition={!!id}
      wrapper={<ChipLinkSC to={getClusterDetailsPath({ clusterId: id })} />}
    >
      <ChipBody icon={icon}>{label}</ChipBody>
    </WrapWithIf>
  )
}

export function PlrlServiceChip(props: RenderedChipProps<MentionKind.Service>) {
  const id = props['item-id']
  const clusterId = props['cluster-id']
  const label =
    chipDisplayText(MentionKind.Service, {
      'item-name': props['item-name'],
      'cluster-handle': props['cluster-handle'],
      'cluster-name': props['cluster-name'],
    }) ||
    props['item-name'] ||
    id
  const icon = <GitPullIcon size={12} />
  return (
    <WrapWithIf
      condition={!!id && !!clusterId}
      wrapper={
        <ChipLinkSC to={getServiceDetailsPath({ serviceId: id, clusterId })} />
      }
    >
      <ChipBody icon={icon}>{label}</ChipBody>
    </WrapWithIf>
  )
}

export function PlrlStackChip(props: RenderedChipProps<MentionKind.Stack>) {
  const id = props['item-id']
  const name = props['item-name'] || id
  const icon = <StackIcon size={12} />
  return (
    <WrapWithIf
      condition={!!id}
      wrapper={<ChipLinkSC to={getStacksAbsPath(id)} />}
    >
      <ChipBody icon={icon}>{name}</ChipBody>
    </WrapWithIf>
  )
}

function PlrlSkillChip(props: RenderedChipProps<MentionKind.Skill>) {
  const name = props['item-name']
  const description = props.description

  return (
    <WrapWithIf
      condition={!!description}
      wrapper={
        <Tooltip
          label={description}
          placement="top"
          style={{ maxWidth: 500, overflowWrap: 'break-word' }}
        />
      }
    >
      <ChipBody icon={<WorkbenchIcon size={12} />}>{name}</ChipBody>
    </WrapWithIf>
  )
}

function PlrlVulnerabilityChip(
  props: RenderedChipProps<MentionKind.Vulnerability>
) {
  const label =
    chipDisplayText(MentionKind.Vulnerability, {
      'item-name': props['item-name'],
      severity: props.severity,
    }) ||
    props['item-name'] ||
    props['item-id']
  const link = props['primary-link']
  const title = props.title
  const description = props.description
  const hasTooltip = hasVulnerabilityChipTooltip({ title, description })
  const chip = (
    <ChipBody icon={<WarningShieldIcon size={12} />}>{label}</ChipBody>
  )

  return (
    <WrapWithIf
      condition={hasTooltip}
      wrapper={
        <Tooltip
          label={
            <VulnerabilityChipTooltipLabel
              title={title}
              description={description}
            />
          }
          textValue={vulnerabilityChipTooltipText({ title, description })}
          placement="top"
          style={{ maxWidth: 500, overflowWrap: 'break-word' }}
        />
      }
    >
      <WrapWithIf
        condition={!!link}
        wrapper={
          <ChipExternalLinkSC
            href={link!}
            target="_blank"
            rel="noopener noreferrer"
          />
        }
      >
        {chip}
      </WrapWithIf>
    </WrapWithIf>
  )
}

function PlrlRepositoryChip(props: RenderedChipProps<MentionKind.Repository>) {
  const label =
    chipDisplayText(MentionKind.Repository, {
      'item-name': props['item-name'],
    }) ||
    props['repo-url'] ||
    props['item-id']
  const icon = repositoryChipIcon(props.provider)

  return <ChipBody icon={icon}>{label}</ChipBody>
}

function PlrlMonitoringChip(props: RenderedChipProps<MentionKind.Monitoring>) {
  const id = props['item-id']
  const workbenchId = props['workbench-id']
  const resourceType = props['resource-type']
  const label =
    chipDisplayText(MentionKind.Monitoring, {
      'item-name': props['item-name'],
    }) ||
    props['item-name'] ||
    id
  const icon =
    resourceType === 'monitor' ? (
      <SirenIcon size={12} />
    ) : (
      <DashboardIcon size={12} />
    )
  const to =
    id && workbenchId
      ? resourceType === 'monitor'
        ? getWorkbenchMonitoringMonitorAbsPath({ workbenchId, monitorId: id })
        : getWorkbenchMonitoringDashboardAbsPath({
            workbenchId,
            dashboardId: id,
          })
      : undefined

  return (
    <WrapWithIf
      condition={!!to}
      wrapper={<ChipLinkSC to={to!} />}
    >
      <ChipBody icon={icon}>{label}</ChipBody>
    </WrapWithIf>
  )
}

function PlrlSentinelRunChip(
  props: RenderedChipProps<MentionKind.SentinelRun>
) {
  const id = props['item-id']
  const sentinelId = props['sentinel-id']
  const label = props['item-name'] || id

  return (
    <SentinelChipTooltip
      kind={MentionKind.SentinelRun}
      attrs={props}
    >
      <WrapWithIf
        condition={!!id && !!sentinelId}
        wrapper={
          <ChipLinkSC
            to={getSentinelRunAbsPath({ sentinelId: sentinelId!, runId: id })}
          />
        }
      >
        <ChipBody icon={<SentinelIcon size={12} />}>{label}</ChipBody>
      </WrapWithIf>
    </SentinelChipTooltip>
  )
}

function PlrlSentinelRunJobChip(
  props: RenderedChipProps<MentionKind.SentinelRunJob>
) {
  const id = props['item-id']
  const sentinelId = props['sentinel-id']
  const runId = props['run-id']
  const label =
    chipDisplayText(MentionKind.SentinelRunJob, {
      'item-name': props['item-name'],
      'cluster-handle': props['cluster-handle'],
    }) || id

  return (
    <SentinelChipTooltip
      kind={MentionKind.SentinelRunJob}
      attrs={props}
    >
      <WrapWithIf
        condition={!!id && !!sentinelId && !!runId}
        wrapper={
          <ChipLinkSC
            to={getSentinelRunJobAbsPath({
              sentinelId: sentinelId!,
              runId: runId!,
              jobId: id,
            })}
          />
        }
      >
        <ChipBody icon={<TestTubeIcon size={12} />}>{label}</ChipBody>
      </WrapWithIf>
    </SentinelChipTooltip>
  )
}

function SentinelChipTooltip({
  kind,
  attrs,
  children,
}: {
  kind: MentionKind.SentinelRun | MentionKind.SentinelRunJob
  attrs: ComponentProps<typeof SentinelChipTooltipLabel>['attrs']
  children: ReactNode
}) {
  const textValue = sentinelChipTooltipText(kind, attrs)

  return (
    <WrapWithIf
      condition={!!textValue}
      wrapper={
        <Tooltip
          label={
            <SentinelChipTooltipLabel
              kind={kind}
              attrs={attrs}
            />
          }
          textValue={textValue}
          placement="top"
          style={{ maxWidth: 500, overflowWrap: 'break-word' }}
        />
      }
    >
      {children}
    </WrapWithIf>
  )
}

function repositoryChipIcon(provider?: string): ReactNode {
  switch (provider) {
    case ScmType.Github:
      return (
        <GitHubLogoIcon
          size={12}
          fullColor
        />
      )
    case ScmType.Gitlab:
      return (
        <GitLabLogoIcon
          size={12}
          fullColor
        />
      )
    case ScmType.Bitbucket:
      return (
        <BitBucketIcon
          size={12}
          fullColor
        />
      )
    case ScmType.AzureDevops:
      return (
        <AzureDevopsLogoIcon
          size={12}
          fullColor
        />
      )
    default:
      return <GitPullIcon size={12} />
  }
}

export const plrlChipComponents = {
  [MentionKind.Cluster]: PlrlClusterChip,
  [MentionKind.Service]: PlrlServiceChip,
  [MentionKind.Stack]: PlrlStackChip,
  [MentionKind.Skill]: PlrlSkillChip,
  [MentionKind.Vulnerability]: PlrlVulnerabilityChip,
  [MentionKind.Repository]: PlrlRepositoryChip,
  [MentionKind.Monitoring]: PlrlMonitoringChip,
  [MentionKind.SentinelRun]: PlrlSentinelRunChip,
  [MentionKind.SentinelRunJob]: PlrlSentinelRunJobChip,
} satisfies {
  [K in MentionKind]: ComponentType<RenderedChipProps<K>>
}

const CHIP_MAX_WIDTH = '16rem'

const ChipBodySC = styled.span(({ theme }) => ({
  ...theme.partials.text.body2,
  display: 'inline-flex',
  alignItems: 'center',
  gap: theme.spacing.xxsmall,
  verticalAlign: 'middle',
  padding: `${theme.spacing.xxxsmall} ${theme.spacing.xsmall}`,
  fontSize: '0.75rem',
  lineHeight: '1rem',
  color: theme.colors.text,
  border: theme.borders['fill-three'],
  borderRadius: theme.borderRadiuses.medium,
  background: theme.colors['fill-two'],
  transition: 'background 0.1s ease-in-out',
  margin: '1px',
  // long names truncate rather than wrap, so a chip never takes over a card
  maxWidth: `min(calc(100% - 2px), ${CHIP_MAX_WIDTH})`,
  '& > svg, & > img': { flexShrink: 0 },
}))

const ChipLabelSC = styled.span({
  minWidth: 0,
  overflow: 'hidden',
  textOverflow: 'ellipsis',
  whiteSpace: 'nowrap',
})

export const ChipLinkSC = styled(Link)(({ theme }) => ({
  textDecoration: 'none',
  '&:hover > *': { background: theme.colors['fill-two-hover'] },
}))

const ChipExternalLinkSC = styled.a(({ theme }) => ({
  textDecoration: 'none',
  '&:hover > *': { background: theme.colors['fill-two-hover'] },
}))
