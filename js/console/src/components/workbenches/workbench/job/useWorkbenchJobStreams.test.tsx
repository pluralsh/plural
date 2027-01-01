import {
  ApolloClient,
  ApolloLink,
  ApolloProvider,
  InMemoryCache,
  Observable,
} from '@apollo/client'
import { getMainDefinition } from '@apollo/client/utilities'
import { act, renderHook, waitFor } from '@testing-library/react'
import {
  useWorkbenchJobActivitiesQuery,
  WorkbenchJobStatus,
} from 'generated/graphql'
import { authenticatedCacheConfig } from 'helpers/client'
import { notifySocketReconnect } from 'helpers/socketReconnect'
import { ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { usePollWhileRunning } from './usePollWhileRunning'
import { useWorkbenchJobStreams } from './useWorkbenchJobStreams'
import { isJobRunning } from './WorkbenchJobActivity'

const jobId = 'job-1'
const { Successful, Running } = WorkbenchJobStatus

function jobWith(status: WorkbenchJobStatus) {
  return {
    workbenchJob: {
      __typename: 'WorkbenchJob',
      id: jobId,
      status,
      prompt: 'investigate',
      insertedAt: null,
      attachments: null,
      modes: null,
      workbench: null,
      referencedJob: null,
      activities: { __typename: 'WorkbenchJobActivityConnection', edges: [] },
      queuedPrompts: { __typename: 'QueuedPromptConnection', edges: [] },
    },
  }
}

// a server whose job can change without any subscription event arriving
function setup() {
  const server = { status: Successful, queries: 0 }
  const subscriptions: Record<string, { error: (e: Error) => void }[]> = {}
  const link = new ApolloLink(({ query, operationName }) => {
    const definition = getMainDefinition(query)
    if (
      definition.kind === 'OperationDefinition' &&
      definition.operation === 'subscription'
    )
      return new Observable((observer) => {
        ;(subscriptions[operationName] ??= []).push(observer)
      })

    return new Observable((observer) => {
      server.queries += 1
      const data = jobWith(server.status)
      setTimeout(() => {
        observer.next({ data })
        observer.complete()
      })
    })
  })
  const client = new ApolloClient({
    link,
    cache: new InMemoryCache(authenticatedCacheConfig),
    devtools: { enabled: false },
  })
  const wrapper = ({ children }: { children: ReactNode }) => (
    <ApolloProvider client={client}>{children}</ApolloProvider>
  )
  // what the job page does with its activities
  const open = () =>
    renderHook(
      () => {
        const query = useWorkbenchJobActivitiesQuery({
          variables: { id: jobId },
          fetchPolicy: 'cache-and-network',
        })
        const status = query.data?.workbenchJob?.status
        usePollWhileRunning(query, isJobRunning(status))
        useWorkbenchJobStreams(jobId, !!query.data)
        return status
      },
      { wrapper }
    )

  return { server, subscriptions, open }
}

function setVisibility(state: DocumentVisibilityState) {
  vi.spyOn(document, 'visibilityState', 'get').mockReturnValue(state)
  document.dispatchEvent(new Event('visibilitychange'))
}

describe('a job whose updates were missed', () => {
  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('is refetched when navigating back to its page', async () => {
    const { server, open } = setup()
    const first = open()
    await waitFor(() => expect(first.result.current).toBe(Successful))
    first.unmount()

    server.status = Running
    const second = open()
    expect(second.result.current).toBe(Successful)
    await waitFor(() => expect(second.result.current).toBe(Running))
  })

  // it isn't polled, as the last status seen was a finished one
  it('is refetched on returning to the browser tab', async () => {
    const { server, open } = setup()
    const { result } = open()
    await waitFor(() => expect(result.current).toBe(Successful))

    const now = Date.now()
    setVisibility('hidden')
    server.status = Running
    vi.spyOn(Date, 'now').mockReturnValue(now + 60_000)
    act(() => setVisibility('visible'))

    await waitFor(() => expect(result.current).toBe(Running))
  })

  it('is refetched once when the socket reconnects', async () => {
    const { server, open } = setup()
    const { result } = open()
    await waitFor(() => expect(result.current).toBe(Successful))

    server.status = Running
    act(() => notifySocketReconnect())

    await waitFor(() => expect(result.current).toBe(Running))
    expect(server.queries).toBe(2)
  })

  it('is refetched after a subscription fails, which is restarted', async () => {
    const { server, subscriptions, open } = setup()
    const { result } = open()
    await waitFor(() =>
      expect(subscriptions.WorkbenchJobActivityDelta).toHaveLength(1)
    )

    server.status = Running
    act(() =>
      subscriptions.WorkbenchJobActivityDelta[0].error(new Error('closed'))
    )

    await waitFor(() => expect(result.current).toBe(Running), {
      timeout: 8_000,
    })
    expect(subscriptions.WorkbenchJobActivityDelta).toHaveLength(2)
  }, 10_000)
})
