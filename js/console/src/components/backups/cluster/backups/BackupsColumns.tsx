import { Chip } from '@pluralsh/design-system'
import { createColumnHelper } from '@tanstack/react-table'
import { ColClusterContentSC } from 'components/cd/clusters/ClustersColumns'
import { DynamicClusterIcon } from 'components/cd/clusters/DynamicClusterIcon'
import { DateTimeCol } from 'components/utils/table/DateTimeCol'
import { StackedText } from 'components/utils/table/StackedText'
import { BasicLink } from 'components/utils/typography/BasicLink'
import { ClusterBackup, ClusterBasicFragment } from 'generated/graphql'
import { Edge } from 'utils/graphql'

const columnHelper = createColumnHelper<Edge<ClusterBackup>>()

export const ColCluster = columnHelper.accessor(({ node }) => node?.id, {
  id: 'cluster',
  header: 'Cluster',
  cell: ({ table }) => {
    const { cluster } = table.options.meta as {
      cluster?: ClusterBasicFragment
    }

    return (
      <ColClusterContentSC>
        <DynamicClusterIcon
          deleting={!!cluster?.deletedAt}
          protect={!!cluster?.protect}
          self={!!cluster?.self}
        />
        <StackedText
          first={
            <BasicLink css={{ whiteSpace: 'nowrap' }}>
              {cluster?.name}
            </BasicLink>
          }
          second={`handle: ${cluster?.handle}`}
        />
      </ColClusterContentSC>
    )
  },
})
export const ColBackupId = columnHelper.accessor(({ node }) => node?.id, {
  id: 'id',
  header: 'Backup ID',
  enableSorting: true,
  enableGlobalFilter: true,
  cell: ({ getValue }) => getValue(),
})
export const ColBackupDate = columnHelper.accessor(
  ({ node }) => node?.insertedAt,
  {
    id: 'date',
    header: 'Backup date',
    enableSorting: true,
    enableGlobalFilter: true,
    cell: ({ getValue }) => <DateTimeCol date={getValue()} />,
  }
)
export const ColStatus = columnHelper.accessor(
  ({ node }) => node?.garbageCollected,
  {
    id: 'status',
    header: 'Status',
    enableSorting: true,
    enableGlobalFilter: true,
    cell: ({ getValue }) =>
      getValue() ? (
        <Chip severity="danger">Garbage collected</Chip>
      ) : (
        <Chip severity="success">Ready</Chip>
      ),
  }
)
