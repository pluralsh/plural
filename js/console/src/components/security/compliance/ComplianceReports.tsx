import {
  Button,
  Flex,
  InvoicesIcon,
  Table,
  useSetBreadcrumbs,
} from '@pluralsh/design-system'
import {
  COMPLIANCE_REPORTS_ABS_PATH,
  SECURITY_ABS_PATH,
  SECURITY_REL_PATH,
} from 'routes/securityRoutesConsts'

import { createColumnHelper } from '@tanstack/react-table'
import { GqlError } from 'components/utils/Alert.tsx'
import { useFetchPaginatedData } from 'components/utils/table/useFetchPaginatedData.tsx'
import { ComplianceReportGeneratorFragment } from 'generated/graphql.ts'
import { ComplianceReportGeneratorsDocument } from 'generated/graphql-documents'
import { fetchToken } from 'helpers/auth.ts'
import streamSaver from 'streamsaver'
import { parseContentDispositionFilename } from 'utils/contentDisposition.ts'
import { Edge } from 'utils/graphql.ts'
import { Permissions } from './Permissions.tsx'
import { ReportHistory } from './ReportHistory.tsx'

const fetchPolicyReport = (generator: string, token: string) => {
  streamSaver.mitm = '/mitm.html'
  fetch(`/v1/compliance/report/${generator}`, {
    method: 'GET',
    headers: { Authorization: `Bearer ${token}` },
  }).then((res) => {
    const contentDisposition = res.headers?.get('content-disposition') ?? ''
    const filename =
      parseContentDispositionFilename(contentDisposition) ?? 'report.zip'
    const writeStream = streamSaver.createWriteStream(filename)
    return res.body?.pipeTo(writeStream)
  })
}

const columnHelper =
  createColumnHelper<Edge<ComplianceReportGeneratorFragment>>()

export const columns = [
  columnHelper.accessor(({ node }) => node?.name, {
    id: 'name',
    cell: ({ getValue }) => <div>{getValue()}</div>,
  }),
  columnHelper.accessor(({ node }) => node, {
    id: 'actions',
    meta: { gridTemplate: `fit-content(300px)` },
    cell: function Cell({ getValue }) {
      const node = getValue()

      if (!node) return null

      return (
        <Flex gap={'small'}>
          <Permissions generator={node} />
          <ReportHistory name={node.name} />
          <Button
            floating
            small
            startIcon={<InvoicesIcon />}
            onClick={() => fetchPolicyReport(node.name, fetchToken() ?? '')}
          >
            Create report
          </Button>
        </Flex>
      )
    },
  }),
]

const breadcrumbs = [
  { label: SECURITY_REL_PATH, url: SECURITY_ABS_PATH },
  {
    label: 'compliance reports',
    url: COMPLIANCE_REPORTS_ABS_PATH,
  },
]

export function ComplianceReports() {
  useSetBreadcrumbs(breadcrumbs)

  const { data, loading, error, fetchNextPage, setVirtualSlice } =
    useFetchPaginatedData({
      query: ComplianceReportGeneratorsDocument,
      keyPath: ['complianceReportGenerators'],
    })

  if (error) return <GqlError error={error} />

  return (
    <Table
      fullHeightWrap
      hideHeader
      rowBg="base"
      virtualizeRows
      data={data?.complianceReportGenerators?.edges || []}
      loading={!data && loading}
      columns={columns}
      hasNextPage={data?.complianceReportGenerators?.pageInfo?.hasNextPage}
      isFetchingNextPage={loading}
      onVirtualSliceChange={setVirtualSlice}
      fetchNextPage={fetchNextPage}
    />
  )
}
