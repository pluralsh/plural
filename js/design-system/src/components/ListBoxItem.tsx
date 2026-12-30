import { type ItemProps, type SelectionMode } from '@react-types/shared'
import {
  type ComponentPropsWithRef,
  type ComponentPropsWithoutRef,
  type ElementType,
  type ReactNode,
} from 'react'
import styled, { useTheme } from 'styled-components'

import Flex from './Flex'
import CheckRoundedIcon from './icons/CheckRoundedIcon'
import PlusIcon from './icons/PlusIcon'
import ChipList from './ListBoxItemChipList'
import Checkbox from './Checkbox'

type ListBoxItemBaseProps = {
  focused?: boolean
  selected?: boolean
  disabled?: boolean
  label?: ReactNode
  description?: ReactNode
  key?: string
  labelProps?: ComponentPropsWithoutRef<ElementType>
  descriptionProps?: ComponentPropsWithoutRef<ElementType>
  selectionMode?: SelectionMode
} & ComponentPropsWithRef<'div'> &
  Omit<ItemProps<void>, 'children'>

type ListBoxItemProps = {
  leftContent?: ReactNode
  rightContent?: ReactNode
  destructive?: boolean
  size?: 'small' | 'medium'
} & ListBoxItemBaseProps

const ListBoxItemInner = styled.div<
  Partial<Omit<ListBoxItemProps, 'size'>> & { $small: boolean }
>(({ theme, disabled, focused, destructive, $small }) => ({
  display: 'flex',
  gap: $small ? theme.spacing.xsmall : theme.spacing.small,
  alignItems: 'center',
  position: 'relative',
  width: 'auto',
  margin: `0 ${theme.spacing.xxsmall}`,
  padding: $small
    ? `6px ${theme.spacing.xsmall}`
    : `${theme.spacing.xsmall} ${theme.spacing.small}`,
  borderRadius: theme.borderRadiuses.medium,
  backgroundColor: 'none',
  cursor: 'pointer',
  '&:hover': {
    backgroundColor: !disabled ? theme.colors['fill-one-hover'] : 'none',
  },
  '&:focus, &:focus-visible': {
    outline: 'none',
  },
  '&:last-child': {
    borderBottom: 'none',
  },
  '&:focus-visible::after': {
    content: '""',
    position: 'absolute',
    top: 0,
    left: 0,
    right: 0,
    bottom: 0,
    borderRadius: 'inherit',
    ...theme.partials.focus.outline,
  },
  ...(focused ? { '&': { ...theme.partials.focus.outline } } : {}),
  '.center-content': {
    flexGrow: 1,
    width: 'max-content',
  },
  '.label': {
    ...($small ? theme.partials.text.caption : theme.partials.text.body2),
    color: disabled
      ? theme.colors['text-primary-disabled']
      : destructive
        ? theme.colors['text-danger-light']
        : theme.colors.text,
  },
  '.description': {
    ...theme.partials.text.caption,
    color: theme.colors['text-xlight'],
  },
}))

function ListBoxItem({
  ref,
  selected,
  label,
  labelProps = {},
  description,
  descriptionProps = {},
  leftContent,
  rightContent,
  selectionMode,
  size = 'medium',
  ...props
}: ListBoxItemProps) {
  return (
    <ListBoxItemInner
      ref={ref}
      selected={selected}
      $small={size === 'small'}
      {...props}
    >
      {selectionMode === 'multiple' && (
        <Checkbox
          small
          checked={!!selected}
          style={{ paddingLeft: 0 }}
        />
      )}
      {leftContent && <Flex>{leftContent}</Flex>}
      <div className="center-content">
        {label && (
          <div
            className="label"
            {...labelProps}
          >
            {label}
          </div>
        )}
        {description && (
          <div
            className="description"
            {...descriptionProps}
          >
            {description}
          </div>
        )}
      </div>
      {selectionMode === 'single' && selected && <CheckRoundedIcon size={16} />}
      {rightContent && <Flex>{rightContent}</Flex>}
    </ListBoxItemInner>
  )
}

type ListBoxFooterProps = ComponentPropsWithRef<typeof ListBoxFooterInner> & {
  children: ReactNode
  leftContent?: ReactNode
  rightContent?: ReactNode
}
const ListBoxFooterInner = styled.button<{ $focused?: boolean }>(
  ({ theme, $focused: focused = false }) => ({
    ...theme.partials.reset.button,
    display: 'flex',
    position: 'relative',
    width: `calc(100% - 2 * ${theme.spacing.xxsmall})`,
    margin: theme.spacing.xxsmall,
    padding: `${theme.spacing.xsmall} ${theme.spacing.small}`,
    borderRadius: theme.borderRadiuses.medium,
    '&:hover': {
      backgroundColor: theme.colors['fill-one-hover'],
    },
    '.children': {
      flexGrow: 1,
    },
    '.leftContent': {
      display: 'flex',
      marginRight: theme.spacing.medium,
    },
    '.rightContent': {
      display: 'flex',
      marginLeft: theme.spacing.medium,
    },
    '&:focus, &:focus-visible': {
      outline: 'none',
    },
    '&:focus-visible::after': {
      ...theme.partials.focus.insetAbsolute,
      borderRadius: 'inherit',
    },
    ...(focused
      ? {
          '&::after': {
            ...theme.partials.focus.insetAbsolute,
            borderRadius: 'inherit',
          },
        }
      : {}),
  })
)

function ListBoxFooter({
  ref,
  leftContent,
  rightContent,
  children,
  ...props
}: ListBoxFooterProps) {
  return (
    <ListBoxFooterInner
      tabIndex={0}
      ref={ref}
      {...props}
    >
      {leftContent && <div className="leftContent">{leftContent}</div>}
      <div className="children">{children}</div>
      {rightContent && <div className="rightContent">{rightContent}</div>}
    </ListBoxFooterInner>
  )
}

const ListBoxFooterPlusInner = styled(ListBoxFooter)(({ theme }) => ({
  color: theme.colors['text-primary-accent'],
}))

function ListBoxFooterPlus({
  ref,
  leftContent,
  children,
  ...props
}: ListBoxFooterProps) {
  const theme = useTheme()

  return (
    <ListBoxFooterPlusInner
      ref={ref}
      leftContent={
        leftContent || (
          <PlusIcon
            size={16}
            color={
              (theme.colors?.['text-primary-accent'] ?? undefined) as string
            }
          >
            {children || 'Add'}
          </PlusIcon>
        )
      }
      {...props}
    >
      {children}
    </ListBoxFooterPlusInner>
  )
}

export {
  ListBoxFooter,
  ListBoxFooterPlus,
  ListBoxItem,
  ChipList as ListBoxItemChipList,
}
export type {
  ListBoxFooterProps as ListBoxFooterPlusProps,
  ListBoxFooterProps,
  ListBoxItemBaseProps,
  ListBoxItemProps,
}
