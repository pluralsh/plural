import { GitPullIcon, StackIcon } from '@pluralsh/design-system'
import { useInfraMentionNodes } from 'components/ai/chatbot/input/autocomplete/useInfraMentionNodes'
import { useLayoutEffect, useMemo } from 'react'
import {
  DevboxInfraScope,
  serviceMentionChip,
  stackMentionChip,
} from './devboxInfraMentions'
import { DevboxSuggestion, DevboxSuggestionMenu } from './DevboxSuggestionMenu'

// builds the chip for a picked row
export type DevboxInfraPick = () => HTMLElement

// the `@>` picker: services and stacks from the same queries the workbench's `@`
// picker runs. Kept out of the composer so it only needs apollo while open; the
// rows' chip builders go to `onPicks` for the composer's keyboard handling
export function DevboxInfraMentionMenu({
  query,
  scope,
  active,
  onPicks,
  onPick,
  onHover,
  triggerRect,
}: {
  query: string
  scope: DevboxInfraScope
  active: number
  // the rows' chip builders, in order, and [] once the picker closes
  onPicks: (picks: DevboxInfraPick[]) => void
  onPick: (index: number) => void
  onHover: (index: number) => void
  triggerRect?: () => Nullable<DOMRect>
}) {
  const { services, stacks, servicesLoading, stacksLoading } =
    useInfraMentionNodes({ query, ...scope })

  const rows = useMemo(
    () => [
      ...services.map((svc) => ({
        pick: () => serviceMentionChip(svc),
        item: {
          key: `service:${svc.id}`,
          title: svc.name,
          subtitle: [svc.cluster?.handle || svc.cluster?.name, svc.namespace]
            .filter(Boolean)
            .join(' / '),
          group: 'Services',
          icon: <GitPullIcon size={14} />,
        } satisfies DevboxSuggestion,
      })),
      ...stacks.map((stack) => ({
        pick: () => stackMentionChip(stack),
        item: {
          key: `stack:${stack.id}`,
          title: stack.name,
          subtitle: stack.type.toLowerCase(),
          group: 'Stacks',
          icon: <StackIcon size={14} />,
        } satisfies DevboxSuggestion,
      })),
    ],
    [services, stacks]
  )

  useLayoutEffect(() => {
    onPicks(rows.map((r) => r.pick))
  }, [onPicks, rows])
  useLayoutEffect(() => () => onPicks([]), [onPicks])

  return (
    <DevboxSuggestionMenu
      label="Services and stacks"
      items={rows.map((r) => r.item)}
      active={active}
      loading={rows.length === 0 && (servicesLoading || stacksLoading)}
      onPick={onPick}
      onHover={onHover}
      triggerRect={triggerRect}
    />
  )
}
