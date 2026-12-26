import { ComponentPropsWithRef, ReactNode, use } from 'react'
import styled, { DefaultTheme } from 'styled-components'
import chroma from 'chroma-js'

import { Tooltip, WrapWithIf } from '@pluralsh/design-system'
import { SidebarContext } from 'components/layout/Sidebar'
import { TRUNCATE } from 'components/utils/truncate'
import { Link, LinkProps } from 'react-router-dom'

type SidebarItemProps = ComponentPropsWithRef<'button'> & {
  tooltip?: ReactNode
  expandedLabel?: string
  // shown instead of the label when expanded (e.g. a wordmark), the label
  // still naming it for screen readers
  expandedContent?: ReactNode
  active?: boolean
} & ({ asLink?: never } | ({ asLink: true } & LinkProps))

/** Soft darken for nav chrome — lighter than table hover (avoid heavy grey pills). */
export function navInteractionFill(fillAccent: string, amount: number) {
  try {
    return chroma.mix(fillAccent, '#000000', amount, 'rgb').hex()
  } catch {
    return fillAccent
  }
}

// the sidebar items' fills, kept soft on light chrome, for rows that should
// highlight like them
export function navItemFill(theme: DefaultTheme, state: 'active' | 'hover') {
  if (theme.mode === 'light')
    return navInteractionFill(
      theme.colors['fill-accent'],
      state === 'active' ? 0.04 : 0.025
    )
  return theme.colors[
    state === 'active' ? 'fill-zero-selected' : 'fill-zero-hover'
  ]
}

// Expanded items stretch across their section, inside its padding, so their
// fills stand clear of the sidebar's edges and every icon sits the same
// distance from them (as the collapse toggle's). Collapsed ones are centered
// squares.
export const SIDEBAR_ITEM_SIZE = '2rem'
// the items' icons and labels, a step smaller than the page's
export const SIDEBAR_ICON_SIZE = '0.875rem'

export function sidebarItemLayout(theme: DefaultTheme, isExpanded: boolean) {
  return {
    flexShrink: 0,
    flexGrow: 0,
    height: SIDEBAR_ITEM_SIZE,
    padding: `0 ${theme.spacing.small}`,
    ...(isExpanded
      ? {
          alignSelf: 'stretch',
          width: 'auto',
        }
      : { alignSelf: 'center', width: SIDEBAR_ITEM_SIZE }),
  } as const
}

export function SidebarItem({
  asLink,
  tooltip,
  expandedLabel,
  expandedContent,
  active,
  children,
  ...props
}: SidebarItemProps) {
  const { isExpanded } = use(SidebarContext)
  return (
    <WrapWithIf
      condition={!!tooltip && !isExpanded}
      wrapper={
        <Tooltip
          label={tooltip}
          placement="right"
          css={{ whiteSpace: 'nowrap' }}
        />
      }
    >
      <ItemSC
        as={asLink ? Link : 'button'}
        {...props}
        $active={!!active}
        $isExpanded={isExpanded}
      >
        {children}
        {isExpanded && expandedContent ? (
          <span
            aria-label={expandedLabel}
            css={{ display: 'flex', minWidth: 0 }}
          >
            {expandedContent}
          </span>
        ) : isExpanded && expandedLabel ? (
          <span
            title={expandedLabel}
            css={{ ...TRUNCATE, minWidth: 0 }}
          >
            {expandedLabel}
          </span>
        ) : null}
      </ItemSC>
    </WrapWithIf>
  )
}

const ItemSC = styled.button<{
  $active: boolean
  $isExpanded: boolean
}>(({ theme, $active, $isExpanded }) => {
  const accent = theme.colors['fill-accent']
  // Keep nav pills soft on light chrome (≪ table row hover contrast)
  const lightActive = navInteractionFill(accent, 0.04)
  const lightHover = navInteractionFill(accent, 0.025)

  return {
    boxSizing: 'border-box',
    ...theme.partials.reset.button,
    display: 'flex',
    alignItems: 'center',
    justifyContent: $isExpanded ? 'flex-start' : 'center',
    gap: theme.spacing.xsmall,
    textDecoration: 'none',
    whiteSpace: 'nowrap',
    ...theme.partials.text.body2,
    fontSize: '0.8125rem',
    '& svg': { height: SIDEBAR_ICON_SIZE, width: SIDEBAR_ICON_SIZE },
    ...sidebarItemLayout(theme, $isExpanded),
    // the same corners as buttons
    borderRadius: theme.borderRadiuses.medium,
    overflow: 'hidden',
    color: theme.colors['icon-light'],
    background: $active
      ? theme.mode === 'light'
        ? lightActive
        : theme.colors['fill-zero-selected']
      : 'transparent',
    cursor: 'pointer',
    '&:hover': {
      background: !$active
        ? theme.mode === 'light'
          ? lightHover
          : theme.colors['fill-zero-hover']
        : undefined,
    },
    '&:focus-visible': {
      outline: theme.borders['outline-focused'],
    },
  }
})
