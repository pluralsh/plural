import { Table } from '@pluralsh/design-system'
import { useLogin } from 'components/contexts'
import { useThrottle } from 'components/hooks/useThrottle'
import {
  PageToolbarPortal,
  ToolbarSearchInput,
} from 'components/layout/PageToolbar'
import { GqlError } from 'components/utils/Alert'
import { useFetchPaginatedData } from 'components/utils/table/useFetchPaginatedData'
import { UsersDocument } from 'generated/graphql-documents'
import { useMemo, useState } from 'react'
import styled from 'styled-components'
import { mapExistingNodes } from 'utils/graphql'
import {
  membershipExpandTableProps,
  useMembershipListPagination,
} from '../MembershipExpandPanel'
import UserInvite from './UserInvite'
import { UserGroupsExpand, usersCols } from './UsersColumns'

export function UsersList() {
  const { configuration, me } = useLogin()
  const [q, setQ] = useState('')
  const throttledQ = useThrottle(q, 300)

  const { data, loading, error, pageInfo, fetchNextPage, setVirtualSlice } =
    useFetchPaginatedData(
      { query: UsersDocument, keyPath: ['users'] },
      { q: throttledQ }
    )

  const users = useMemo(() => mapExistingNodes(data?.users), [data?.users])
  const onVirtualSliceChange = useMembershipListPagination({
    itemCount: users.length,
    hasNextPage: pageInfo?.hasNextPage,
    isFetching: loading,
    fetchNextPage,
    setVirtualSlice,
  })

  return (
    <ListWrapperSC>
      <PageToolbarPortal>
        <ToolbarSearchInput
          placeholder="Search users"
          value={q}
          onChange={setQ}
        />
      </PageToolbarPortal>
      {error ? (
        <GqlError error={error} />
      ) : (
        <Table
          fullHeightWrap
          virtualizeRows
          {...membershipExpandTableProps}
          data={users}
          columns={usersCols}
          loading={!data && loading}
          onVirtualSliceChange={onVirtualSliceChange}
          renderExpanded={({ row }) => <UserGroupsExpand row={row} />}
          emptyStateProps={{
            message: !throttledQ
              ? "Looks like you don't have any users yet."
              : `No users found for ${throttledQ}`,
            // invites are only available to admins, when not using login with Plural.
            children: !!me?.roles?.admin &&
              configuration &&
              !configuration?.pluralLogin && <UserInvite />,
          }}
        />
      )}
    </ListWrapperSC>
  )
}

export const ListWrapperSC = styled.div(({ theme }) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: theme.spacing.small,
  height: '100%',
  minHeight: 0,
}))
