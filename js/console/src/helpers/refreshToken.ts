import { ApolloError, FetchResult, Observable } from '@apollo/client'
import { ErrorHandler } from '@apollo/client/link/error'
import {
  ImpersonateServiceAccountMutation,
  RefreshQuery,
} from 'generated/graphql'
import {
  ImpersonateServiceAccountDocument,
  RefreshDocument,
} from 'generated/graphql-documents'

import {
  currentRefreshToken,
  fetchToken,
  hasSession,
  isOurSession,
  recordSessionUser,
  saveRefreshedToken,
  SESSION_CHANGED,
  sessionVersion,
  setToken,
  wipeSession,
} from './auth'
import {
  getImpersonatedEmail,
  stopServiceAccountImpersonation,
} from './impersonation'
import { authlessClient } from './client'
import { jwtExpiresWithin } from './jwt'

const RETURN_TO_KEY = 'plural-return-to'
const SOCKET_TOKEN_MIN_TTL_MS = 60_000

type Refresh = { session: string | null; jwt: Promise<string | undefined> }

let refreshInFlight: Refresh | undefined

const performTokenRefresh = async (session: string | null) => {
  if (!hasSession()) return undefined

  const token = await currentRefreshToken()
  const { data } = await authlessClient
    .query<RefreshQuery>({
      query: RefreshDocument,
      variables: { token },
      fetchPolicy: 'no-cache',
      // outlives the page, or leaving it while the token is replaced would lose the new one
      context: {
        fetchOptions: { keepalive: true },
        stillWanted: () => sessionVersion() === session,
      },
    })
    .catch((err) => {
      if (isSessionOver(err)) return { data: undefined }
      throw err
    })

  ensureSession(session)
  const jwt = data?.refresh?.jwt
  if (!jwt) return undefined
  // the cookie is someone else's, so they have to log in again. A token older windows left us can be of a newer login
  if (token === '' && !(await isOurSession(jwt))) return undefined
  await recordSessionUser(jwt, session)
  // also before storing anything else, as those took a moment
  ensureSession(session)
  await saveRefreshedToken(data.refresh?.refreshToken?.token, token)

  const email = getImpersonatedEmail()

  return email ? impersonate(email, jwt) : jwt
}

const impersonate = async (email: string, jwt: string) => {
  try {
    const { data } =
      await authlessClient.mutate<ImpersonateServiceAccountMutation>({
        mutation: ImpersonateServiceAccountDocument,
        variables: { email },
        context: { headers: { authorization: `Bearer ${jwt}` } },
        fetchPolicy: 'no-cache',
      })
    const impersonated = data?.impersonateServiceAccount?.jwt
    if (impersonated) return impersonated
  } catch (err) {
    if (!isGqlError(err)) throw err
  }

  // no longer allowed, so return to the original user's own session. Whatever needed this jwt mustn't go on as them
  stopServiceAccountImpersonation()
  ;(window as Window).location.reload()
  throw new Error(`No longer allowed to impersonate ${email}`)
}

// throws if someone logged in or out, or changed who's impersonated, since `session`
const ensureSession = (session: string | null) => {
  if (sessionVersion() !== session)
    throw new Error('The session changed while refreshing it')
}

const isGqlError = (err: unknown): err is ApolloError =>
  err instanceof ApolloError && err.graphQLErrors.length > 0

// the server refusing the refresh token, any other error (eg its database being down) says nothing about the session
const isSessionOver = (err: unknown) =>
  isGqlError(err) &&
  err.graphQLErrors.some((e) => e.message === 'could not fetch refresh token')

// Gets this window a new jwt, of the impersonated service account if there is one. There is none once the session is
// over, and it throws if we couldn't tell.
export const getRefreshedToken = () => {
  const session = sessionVersion()
  if (refreshInFlight?.session === session) return refreshInFlight.jwt

  const refresh: Refresh = {
    session,
    jwt: performTokenRefresh(session)
      .then((jwt) => {
        ensureSession(session)
        if (jwt) setToken(jwt)

        return jwt
      })
      .finally(() => {
        if (refreshInFlight === refresh) refreshInFlight = undefined
      }),
  }
  refreshInFlight = refresh

  return refresh.jwt
}

// Makes sure this window has a jwt if there's a session, as it starts out without one
export const restoreSession = async () => {
  if (fetchToken() || !hasSession()) return

  if (!(await getRefreshedToken())) wipeSession()
}

// Like `restoreSession`, but also replaces a jwt that's about to expire. For websockets, which can't refresh and retry on a
// 401 like requests do: connecting with an expired jwt fails every subscription, eg when a tab wakes up after its lifetime
export const ensureFreshToken = async () => {
  await restoreSession()
  const token = fetchToken()
  if (!token || !hasSession()) return

  if (jwtExpiresWithin(token, SOCKET_TOKEN_MIN_TTL_MS))
    await getRefreshedToken()
}

// Another window logged in, logged out or changed who it impersonates. Our caches and sockets are still the prior user's,
// so start over.
window.addEventListener('storage', ({ key }) => {
  // null is a cleared storage
  if (key !== SESSION_CHANGED && key !== null) return
  // nobody was or is logged in here, eg on the login page
  if (!fetchToken() && !hasSession()) return

  setToken(null)
  ;(window as Window).location.reload()
})

export const onErrorHandler: ErrorHandler = ({
  graphQLErrors,
  networkError,
  operation,
  forward,
}) => {
  const is401 = networkError && (networkError as any).statusCode === 401
  const isUnauthenticated = graphQLErrors?.some?.(
    (err) =>
      err.message === 'unauthenticated' || err.message === 'invalid_token'
  )

  // Attempt to refresh the jwt if there's a session and the request is unauthenticated
  if ((is401 || isUnauthenticated) && hasSession()) {
    // Allow Refresh to fail without retrying
    if (operation.operationName === 'Refresh') {
      return
    }

    return new Observable<FetchResult>((observer) => {
      ;(async () => {
        try {
          const jwt = await getRefreshedToken()

          if (!jwt) logoutWithReturnTo()

          operation.setContext(({ headers = {} }) => ({
            headers: {
              ...headers,
              authorization: `Bearer ${jwt}`,
            },
          }))
          // Retry the failed request
          const subscriber = {
            next: observer.next.bind(observer),
            error: observer.error.bind(observer),
            complete: observer.complete.bind(observer),
          }

          forward(operation).subscribe(subscriber)
        } catch (err) {
          // we couldn't tell whether the session is over, so don't log out
          observer.error(err)
        }
      })()
    })
  }

  if (is401) {
    logoutWithReturnTo()
  }
}

export function logoutWithReturnTo() {
  const returnPath = window.location.pathname + window.location.search
  if (returnPath) localStorage.setItem(RETURN_TO_KEY, returnPath)

  wipeSession()
  ;(window as Window).location = '/login'
}

export function getLoginReturnPath() {
  const returnTo = localStorage.getItem(RETURN_TO_KEY)
  localStorage.removeItem(RETURN_TO_KEY)
  if (
    typeof returnTo === 'string' &&
    returnTo.startsWith('/') &&
    !returnTo.startsWith('//')
  )
    return returnTo

  return '/'
}
