import { Card, ListBoxItem, useFloatingDropdown } from '@pluralsh/design-system'
import { MoreMenuTrigger } from 'components/utils/MoreMenu'
import { WorkbenchPromptPopover } from 'components/workbenches/workbench/WorkbenchPromptModeSelector/WorkbenchPromptModeSelector'
import {
  cloneElement,
  KeyboardEvent,
  ReactNode,
  useLayoutEffect,
  useRef,
  useState,
} from 'react'
import { useButton } from 'react-aria'
import { useTheme } from 'styled-components'

export type MenuAction = {
  key: string
  label: string
  description?: string
  icon?: ReactNode
  right?: ReactNode
  disabled?: boolean
  destructive?: boolean
}

const MENU_WIDTH = 256
const MENU_MAX_HEIGHT = 400

// a more menu whose submenu slides in beside it, as the workbench prompt
// options do: both levels sit side by side in a track that translates
export function DevboxSlideMenu({
  main,
  sub,
  submenuKey,
  backKey,
  disabled,
  onSelect,
}: {
  main: MenuAction[]
  sub: MenuAction[]
  // the main item that opens the submenu, and the submenu item that returns
  submenuKey: string
  backKey: string
  disabled?: boolean
  onSelect: (key: string) => void
}) {
  const theme = useTheme()
  const triggerRef = useRef<HTMLDivElement>(null)
  const [isOpen, setIsOpen] = useState(false)
  const [inSub, setInSub] = useState(false)
  const { floating, triggerRef: mergedTriggerRef } = useFloatingDropdown({
    triggerRef,
    width: MENU_WIDTH,
    minWidth: MENU_WIDTH,
    maxHeight: MENU_MAX_HEIGHT,
    minHeight: 0,
    sizeToContent: true,
    placement: 'right',
  })
  const close = () => {
    setIsOpen(false)
    setInSub(false)
  }
  const { buttonProps } = useButton(
    {
      onPress: () => (isOpen ? close() : setIsOpen(true)),
      isDisabled: disabled,
    },
    triggerRef
  )

  // the card takes the showing panel's height, so the main menu doesn't carry
  // the submenu's extra rows; focus goes to the panel (not an item) so a click
  // doesn't draw a focus ring, while arrow keys still move through it
  // panels are tracked as state, not refs: the popover mounts them after it
  // opens (and remounts them on each open), so measuring has to rerun then
  const [mainEl, setMainEl] = useState<HTMLDivElement | null>(null)
  const [subEl, setSubEl] = useState<HTMLDivElement | null>(null)
  const [height, setHeight] = useState<number>()
  useLayoutEffect(() => {
    const el = inSub ? subEl : mainEl
    if (!isOpen || !el) return
    const measure = () => setHeight(el.offsetHeight)
    measure()
    el.focus({ preventScroll: true })
    const observer = new ResizeObserver(measure)
    observer.observe(el)
    return () => observer.disconnect()
  }, [isOpen, inSub, mainEl, subEl])
  useLayoutEffect(() => {
    if (isOpen) void floating.update()
  }, [isOpen, height, floating])

  const select = (a: MenuAction) => {
    if (a.disabled) return
    if (a.key === submenuKey) return setInSub(true)
    if (a.key === backKey) return setInSub(false)
    close()
    onSelect(a.key)
  }

  const panel = (
    ref: (el: HTMLDivElement | null) => void,
    actions: MenuAction[],
    hidden: boolean
  ) => (
    <div
      ref={ref}
      role="menu"
      tabIndex={-1}
      aria-hidden={hidden}
      inert={hidden}
      onKeyDown={onMenuKeyDown}
      css={{
        display: 'flex',
        flexDirection: 'column',
        width: MENU_WIDTH,
        flexShrink: 0,
        maxHeight: MENU_MAX_HEIGHT,
        minHeight: 0,
        overflowY: 'auto',
        padding: `${theme.spacing.xxsmall} 0`,
        pointerEvents: hidden ? 'none' : undefined,
        '&:focus': { outline: 'none' },
      }}
    >
      {actions.map((a) => (
        <ListBoxItem
          key={a.key}
          size="small"
          role="menuitem"
          tabIndex={-1}
          aria-disabled={a.disabled || undefined}
          label={a.label}
          description={a.description}
          leftContent={a.icon}
          rightContent={a.right}
          disabled={a.disabled}
          destructive={a.destructive}
          onClick={() => select(a)}
          onKeyDown={(e) => {
            if (e.key !== 'Enter' && e.key !== ' ') return
            e.preventDefault()
            select(a)
          }}
        />
      ))}
    </div>
  )

  return (
    <>
      {cloneElement(<MoreMenuTrigger disabled={disabled} />, {
        ref: mergedTriggerRef,
        ...buttonProps,
      })}
      <WorkbenchPromptPopover
        isOpen={isOpen}
        onClose={close}
        floating={floating}
        style={{ width: MENU_WIDTH, minWidth: MENU_WIDTH }}
      >
        <Card
          style={{ height }}
          css={{
            width: MENU_WIDTH,
            maxHeight: '100%',
            minHeight: 0,
            overflow: 'hidden',
            transition: 'height 240ms ease-in-out',
            '@media (prefers-reduced-motion: reduce)': {
              transition: 'none',
            },
            padding: 0,
            background:
              theme.mode === 'light'
                ? theme.colors['fill-zero']
                : theme.colors['fill-one'],
            borderRadius: theme.borderRadiuses.medium,
            boxShadow: theme.boxShadows.slight,
          }}
        >
          <div
            css={{
              display: 'flex',
              alignItems: 'flex-start',
              width: MENU_WIDTH * 2,
              maxHeight: '100%',
              minHeight: 0,
              transform: `translateX(${inSub ? -MENU_WIDTH : 0}px)`,
              transition: 'transform 240ms ease-in-out',
              willChange: 'transform',
              '@media (prefers-reduced-motion: reduce)': {
                transition: 'none',
              },
            }}
          >
            {panel(setMainEl, main, inSub)}
            {panel(setSubEl, sub, !inSub)}
          </div>
        </Card>
      </WorkbenchPromptPopover>
    </>
  )
}

function menuItems(menu: Nullable<HTMLElement>) {
  return Array.from(
    menu?.querySelectorAll<HTMLElement>(
      '[role="menuitem"]:not([aria-disabled="true"])'
    ) ?? []
  )
}

function focusItem(menu: Nullable<HTMLElement>, index: number) {
  const items = menuItems(menu)
  if (!items.length) return
  items[(index + items.length) % items.length].focus({ preventScroll: true })
}

function onMenuKeyDown(e: KeyboardEvent<HTMLDivElement>) {
  const step = e.key === 'ArrowDown' ? 1 : e.key === 'ArrowUp' ? -1 : 0
  if (!step) return
  e.preventDefault()
  const items = menuItems(e.currentTarget)
  const current = items.indexOf(document.activeElement as HTMLElement)
  // from the panel itself, down starts at the first item and up at the last
  focusItem(e.currentTarget, current < 0 ? Math.min(step, 0) : current + step)
}
