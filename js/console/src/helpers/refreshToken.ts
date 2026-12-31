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
  fetchRefreshToken,
  fetchToken,
  hasRefreshCookie,
  hasSession,
  saveRefreshedToken,
  SESSION_CHANGED,
  setToken,
  wipeSession,
} from './auth'
import {
  clearServiceAccountImpersonation,
  getImpersonatedEmail,
  stopServiceAccountImpersonation,
} from './impersonation'
import { authlessClient } from './client'

const RETURN_TO_KEY = 'plural-return-to'

let refreshInFlight: Promise<string | undefined> | undefined

const performTokenRefresh = async () => {
  if (!hasSession()) return undefined

  const { data } = await authlessClient
    .query<RefreshQuery>({
      query: RefreshDocument,
      // a blank token has the server use its cookie
      variables: { token: hasRefreshCookie() ? '' : fetchRefreshToken() },
      fetchPolicy: 'no-cache',
      // outlives the page, or leaving it while the token is replaced would lose the new one
      context: { fetchOptions: { keepalive: true } },
    })
    .catch((err) => {
      if (isSessionOver(err)) return { data: undefined }
      throw err
    })

  const jwt = data?.refresh?.jwt
  if (!jwt) return undefined
  saveRefreshedToken(data.refresh?.refreshToken?.token)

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

  // no longer allowed, so return to the original user's own session
  stopServiceAccountImpersonation()
  ;(window as Window).location.reload()

  return jwt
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
  if (!refreshInFlight) {
    refreshInFlight = performTokenRefresh()
      .then((jwt) => {
        if (jwt) setToken(jwt)

        return jwt
      })
      .finally(() => {
        refreshInFlight = undefined
      })
  }

  return refreshInFlight
}

// Makes sure this window has a jwt if there's a session, as it starts out without one
export const restoreSession = async () => {
  if (fetchToken() || !hasSession()) return

  if (!(await getRefreshedToken())) wipeSession()
}

// another window logged in, logged out or changed who it impersonates, so our jwt may be someone else's
window.addEventListener('storage', ({ key }) => {
  // null is a cleared storage
  if (key !== SESSION_CHANGED && key !== null) return
  setToken(null)
  restoreSession().catch(console.error)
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

  clearServiceAccountImpersonation()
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
