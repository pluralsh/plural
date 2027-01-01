import {
  ApolloClient,
  DocumentNode,
  InMemoryCache,
  InMemoryCacheConfig,
  split,
} from '@apollo/client'
import { setContext } from '@apollo/client/link/context'
import { onError } from '@apollo/client/link/error'
import { createPersistedQueryLink } from '@apollo/client/link/persisted-queries'
import { RetryLink } from '@apollo/client/link/retry'
import { GraphQLWsLink } from '@apollo/client/link/subscriptions'
import { getMainDefinition } from '@apollo/client/utilities'
import { sessionLockLink } from './sessionLock'
import { createLink } from './absintheUploadLink'
import { createClient } from 'graphql-ws'
import { Socket as PhoenixSocket } from 'phoenix'
import { mergeConnectionsByNodeId } from 'utils/graphql'
import {
  keepAnswer,
  mergeInstanceInteractions,
  mergeInteractionState,
} from 'components/workbenches/workbench/devboxes/devboxInteractions'
import { isDocumentHidden, onReturnToTab } from 'utils/visibility'

import fragments from '../generated/fragments.json'
import { fetchToken, REFRESH_COOKIE_HEADERS } from './auth'
import { sudoHeaders } from './sudo'

import {
  ensureFreshToken,
  onErrorHandler,
  restoreSession,
} from './refreshToken'
import { shouldRetryRequest } from './retryPolicy'
import { notifySocketReconnect } from './socketReconnect'

import customFetch from './uploadLink'

const GQL_URL = '/gql'
const WS_URI = '/socket'
const GQL_WS_URI = '/socket/gql-ws'
const RETURN_TO_TAB_MIN_HIDDEN_MS = 5_000

export const authlessCacheConfig: InMemoryCacheConfig = {
  typePolicies: {
    // un-normalized and fetched piecemeal by the public page and each panel graph
    PublicWorkbenchDashboard: { merge: true },
  },
}

export const authenticatedCacheConfig: InMemoryCacheConfig = {
  possibleTypes: fragments.possibleTypes,
  typePolicies: {
    // un-normalized and fetched piecemeal, e.g. the devbox tab only asks for
    // its own limits, so replacing would evict the rest of the workbench
    WorkbenchConfiguration: { merge: true },
    WorkbenchCoding: { merge: true },
    WorkbenchDevboxConfig: { merge: true },
    WorkbenchInfrastructure: { merge: true },
    WorkbenchObservability: { merge: true },
    // an entity is only unique by session, type and id (claude's thinking and
    // its reply share an api message id), and the timeline reducer owns them
    DevboxEntity: { keyFields: false },
    // a devbox question or approval reaches the cache from index deltas and from queries, and a query read before a
    // delta can land after it. A request only moves forward (pending, then answered, cancelled or expired), so the
    // older write can't reopen an answered form, and the instance's pending list keeps what a delta just added
    DevboxInteraction: {
      fields: {
        state: { merge: mergeInteractionState },
        answeredAt: { merge: keepAnswer },
        response: { merge: keepAnswer },
        answeredBy: { merge: keepAnswer },
      },
    },
    DevboxInstance: {
      fields: {
        interactions: { merge: mergeInstanceInteractions },
      },
    },
    Command: {
      fields: {
        exitCode: {
          merge(code, incoming) {
            if (code || code === 0) return code

            return incoming
          },
        },
      },
    },
    // TODO: re-evaluate if this logic is actually being used correctly
    // Only configure specific merge behavior for the problematic connection
    ChatThread: {
      fields: {
        chats: {
          merge(existing, incoming, { args }) {
            // For paginated chats, merge properly based on cursor
            if (!existing) return incoming
            if (!incoming) return existing

            // If it's a fresh fetch (no cursor args), replace entirely
            if (!args?.after && !args?.before) {
              return incoming
            }

            // Otherwise merge the connections
            return {
              ...incoming,
              edges: [...(existing.edges || []), ...(incoming.edges || [])],
            }
          },
        },
      },
    },
    WorkbenchJob: {
      fields: {
        // Poll responses can have been resolved before a subscription event
        // arrives. Preserve activity edges added by the subscription when
        // that older response is written to the cache.
        activities: {
          merge(existing, incoming, options) {
            if (options.args?.status || options.args?.type) return incoming

            return mergeConnectionsByNodeId(existing, incoming, options)
          },
        },
      },
    },
  },
}

// Apollo's dev-mode devtools hint fires a timer 10s after a client is created; under vitest that can outlive the
// test file's jsdom and throw "window is not defined" as an unhandled error, so leave devtools off in tests
const devtools = { enabled: import.meta.env.MODE !== 'test' }

export const { client, socket } = buildClient(
  { gql: GQL_URL, ws: WS_URI, gqlws: GQL_WS_URI },
  fetchToken
)

export const authlessClient = new ApolloClient({
  devtools,
  link: sessionLockLink.concat(
    createLink({ uri: GQL_URL, headers: REFRESH_COOKIE_HEADERS })
  ),
  cache: new InMemoryCache(authlessCacheConfig),
})

function maybeReconnect(socket) {
  if (socket.connectionState() === 'closed') {
    console.warn('found dead websocket, attempting a reconnect')
    if (!socket.conn) {
      console.warn('connecting websocket transport')
      socket.connect()
    } else if (socket.conn?.readyState === WebSocket.CLOSED) {
      console.warn('handling closed websocket')
      socket.reconnectTimer.reset()
      socket.reconnectTimer.scheduleTimeout()
    }

    return
  }
}

export function buildClient(
  { gql: gqlUrl, ws: wsUrl, gqlws: gqlwsUrl },
  fetchToken
) {
  const currentAuthorization = () => {
    const token = fetchToken()

    return token ? `Bearer ${token}` : undefined
  }
  const httpLink = createLink({
    uri: gqlUrl,
    fetch: customFetch,
    headers: REFRESH_COOKIE_HEADERS,
  })

  const authLink = setContext(async ({ operationName }, { headers }) => {
    await restoreSession()
    const authorization = currentAuthorization()
    const authHeaders = authorization ? { authorization } : {}

    return {
      headers: { ...headers, ...authHeaders, ...sudoHeaders(operationName) },
    }
  })

  const errorLink = onError(onErrorHandler)

  const retryLink = new RetryLink({
    delay: { initial: 200, max: 5000 },
    attempts: (attempt, operation, error) =>
      shouldRetryRequest(attempt, error, {
        authenticated: !!fetchToken(),
        noRetry: operation.getContext().noRetry,
      }),
  })

  const socket = new PhoenixSocket(wsUrl, {
    params: () => {
      const authorization = currentAuthorization()

      return authorization ? { Authorization: authorization } : {}
    },
  })

  const socketLink = new GraphQLWsLink(
    createClient({
      url: gqlwsUrl,
      lazy: true,
      connectionParams: async () => {
        await ensureFreshToken().catch(console.error)
        const authorization = currentAuthorization()
        return authorization ? { token: authorization } : {}
      },
      // Send a JSON-level ping every 5s so Bandit's 60s read_timeout is never hit
      // and silent TCP drops (from LBs / NAT) are detected within one interval.
      // Absinthe responds to {"type":"ping"} with {"type":"pong"} per graphql-ws spec.
      keepAlive: 5_000,
      // Never give up reconnecting — this is a long-lived application socket.
      retryAttempts: Infinity,
      on: {
        connected: (_socket, _payload, wasRetry) => {
          if (wasRetry) notifySocketReconnect()
        },
      },
    })
  )

  const persistedQueryLink = createPersistedQueryLink(
    getPersistedQueryLinkOptions()
  )

  const gqlLink = errorLink
    .concat(persistedQueryLink)
    .concat(sessionLockLink)
    .concat(httpLink)

  const splitLink = split(
    ({ query }) => {
      const definition = getMainDefinition(query)

      return (
        definition.kind === 'OperationDefinition' &&
        definition.operation === 'subscription'
      )
    },
    socketLink,
    authLink.concat(retryLink).concat(gqlLink)
  )

  const client = new ApolloClient({
    devtools,
    link: splitLink,
    // nobody sees a background tab's data, so its polls wait until it's shown again
    defaultOptions: {
      watchQuery: { skipPollAttempt: isDocumentHidden },
    },
    cache: new InMemoryCache(authenticatedCacheConfig),
  })

  // Reconnecting under Vitest outlives the jsdom environment and reads a torn-down localStorage.
  if (import.meta.env.MODE !== 'test')
    setInterval(() => maybeReconnect(socket), 5000)

  // a background tab skips its polls and can miss subscription events (eg a frozen socket),
  // so catch the polling queries up right away instead of waiting for their next tick
  onReturnToTab(
    () => refetchPollingQueries(client),
    RETURN_TO_TAB_MIN_HIDDEN_MS
  )

  return { client, socket }
}
export function refetchPollingQueries(client: ApolloClient<unknown>) {
  client.getObservableQueries('active').forEach((query) => {
    if (query.options.pollInterval) query.refetch().catch(() => {})
  })
}

// partially adapted from https://github.com/apollographql/apollo-utils/blob/main/packages/persisted-query-lists/
function getPersistedQueryLinkOptions() {
  const operationIdsByNamePromise = Promise.resolve(
    import('../generated/persisted-queries/client.json')
  ).then(
    (manifest) =>
      new Map(
        Object.entries(manifest.operations).map(([id, { name }]) => [name, id])
      )
  )
  // errors here will still be caught and handled when we await the promise below, when we actually run an operation
  operationIdsByNamePromise.catch(() => {})

  async function generateHash(document: DocumentNode) {
    const operationIdsByName = await operationIdsByNamePromise

    let operationName: string | null = null
    for (const definition of document.definitions) {
      if (definition.kind === 'OperationDefinition') {
        if (!definition.name)
          throw new Error('Anonymous operations are not supported')
        if (operationName !== null)
          throw new Error('Multi-operation GraphQL documents are not supported')
        operationName = definition.name.value
      }
    }
    if (!operationName)
      throw new Error('Documents without operations are not supported')

    const operationId = operationIdsByName.get(operationName)
    // if we don't find the operation in the manifest, we want to log the error because it should be looked into
    // but it should still return a string for the hash so Apollo still triggers a retry with the full query string
    if (!operationId)
      console.error(`Operation ${operationName} not found in manifest`)
    return operationId || 'not-found'
  }

  return {
    generateHash,
    // keep sending query IDs even if the other side doesn't know them
    disable: () => false,
  }
}
