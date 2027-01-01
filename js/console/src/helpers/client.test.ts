import {
  ApolloClient,
  ApolloLink,
  InMemoryCache,
  Observable,
} from '@apollo/client'
import {
  DashboardGraphType,
  PublicWorkbenchDashboardGraphQuery,
  PublicWorkbenchDashboardQuery,
} from 'generated/graphql'
import {
  PublicWorkbenchDashboardDocument,
  PublicWorkbenchDashboardGraphDocument,
} from 'generated/graphql-documents'
import { describe, expect, it, vi } from 'vitest'

import {
  authlessCacheConfig,
  buildClient,
  refetchPollingQueries,
} from './client'

vi.mock('./auth', () => ({
  fetchToken: () => null,
  hasSession: () => false,
  REFRESH_COOKIE_HEADERS: { 'x-plural-refresh-cookie': 'true' },
}))

const publicId = 'abc123='
const timeRange = {
  start: '2026-10-09T10:00:00.000Z',
  end: '2026-10-09T11:00:00.000Z',
}

const page: PublicWorkbenchDashboardQuery = {
  publicWorkbenchDashboard: {
    __typename: 'PublicWorkbenchDashboard',
    name: 'Shared',
    description: 'A shared dashboard',
    graphs: [
      {
        __typename: 'PublicWorkbenchDashboardGraph',
        identifier: 'requests',
        title: 'Requests',
        description: null,
        type: DashboardGraphType.Timeseries,
        unit: null,
        sectionId: null,
        markdown: null,
        options: null,
        layout: {
          __typename: 'WorkbenchDashboardGraphLayout',
          x: 0,
          y: 0,
          w: 2,
          h: 2,
        },
        hasDatasource: true,
      },
    ],
  },
}

const graph = (
  value: number
): PublicWorkbenchDashboardGraphQuery['publicWorkbenchDashboard'] => ({
  __typename: 'PublicWorkbenchDashboard',
  name: 'Shared',
  graph: {
    __typename: 'WorkbenchDashboardGraphResult',
    series: [
      {
        __typename: 'MetricResponse',
        name: 'requests',
        metric: null,
        values: [
          {
            __typename: 'MetricResult',
            timestamp: String(Date.parse(timeRange.start) / 1000),
            value: String(value),
          },
        ],
      },
    ],
    logs: null,
    traces: null,
  },
})

function writeAll(cache: InMemoryCache) {
  cache.writeQuery({
    query: PublicWorkbenchDashboardDocument,
    variables: { publicId },
    data: page,
  })
  for (const [identifier, value] of [
    ['requests', 1],
    ['errors', 2],
  ] as const)
    cache.writeQuery({
      query: PublicWorkbenchDashboardGraphDocument,
      variables: { publicId, identifier, timeRange },
      data: { publicWorkbenchDashboard: graph(value) },
    })
}

const readPage = (cache: InMemoryCache) =>
  cache.readQuery({
    query: PublicWorkbenchDashboardDocument,
    variables: { publicId },
  })

const readGraph = (cache: InMemoryCache, identifier: string) =>
  cache.readQuery({
    query: PublicWorkbenchDashboardGraphDocument,
    variables: { publicId, identifier, timeRange },
  })

describe('authlessCacheConfig', () => {
  it('keeps the public page query and panel graph queries side by side', () => {
    const cache = new InMemoryCache(authlessCacheConfig)
    writeAll(cache)

    expect(readPage(cache)).toEqual(page)
    expect(readGraph(cache, 'requests')).toEqual({
      publicWorkbenchDashboard: graph(1),
    })
    expect(readGraph(cache, 'errors')).toEqual({
      publicWorkbenchDashboard: graph(2),
    })
  })

  it('loses the page query without the type policy', () => {
    const cache = new InMemoryCache()
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    writeAll(cache)

    expect(readPage(cache)).toBeNull()
  })
})

describe('buildClient', () => {
  it('skips poll attempts while the tab is hidden', () => {
    const { client } = buildClient(
      { gql: '/gql', ws: '/socket', gqlws: '/socket/gql-ws' },
      () => null
    )
    const { options } = client.watchQuery({
      query: PublicWorkbenchDashboardDocument,
      variables: { publicId },
      pollInterval: 1000,
    })
    const visibility = vi.spyOn(document, 'visibilityState', 'get')

    visibility.mockReturnValue('hidden')
    expect(options.skipPollAttempt?.()).toBe(true)

    visibility.mockReturnValue('visible')
    expect(options.skipPollAttempt?.()).toBe(false)
  })
})

describe('refetchPollingQueries', () => {
  it('refetches only the active queries that poll', () => {
    const client = new ApolloClient({
      cache: new InMemoryCache(authlessCacheConfig),
      link: new ApolloLink(() => Observable.of({ data: page })),
    })
    const watch = (pollInterval?: number) =>
      client.watchQuery({
        query: PublicWorkbenchDashboardDocument,
        variables: { publicId },
        pollInterval,
      })
    const [polling, idle] = [watch(60_000), watch()]
    const subscriptions = [
      polling.subscribe(() => {}),
      idle.subscribe(() => {}),
    ]
    const [pollingRefetch, idleRefetch] = [
      vi.spyOn(polling, 'refetch'),
      vi.spyOn(idle, 'refetch'),
    ]

    refetchPollingQueries(client)

    expect(pollingRefetch).toHaveBeenCalledTimes(1)
    expect(idleRefetch).not.toHaveBeenCalled()
    subscriptions.forEach((subscription) => subscription.unsubscribe())
  })
})
