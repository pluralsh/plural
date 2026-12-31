import { FetchResult, Observable } from '@apollo/client'
import { NetworkError } from '@apollo/client/errors'
import { ErrorHandler } from '@apollo/client/link/error'
import { RefreshQuery } from 'generated/graphql'
import { RefreshDocument } from 'generated/graphql-documents'

import {
  fetchRefreshToken,
  hasRefreshCookie,
  saveRefreshedToken,
  setToken,
  wipeSession,
} from './auth'
import {
  clearServiceAccountImpersonation,
  isImpersonatingServiceAccount,
  stopServiceAccountImpersonation,
} from './impersonation'
import { authlessClient } from './client'

const RETURN_TO_KEY = 'plural-return-to'

let refreshInFlight: Promise<string | undefined> | undefined

// the HttpOnly cookie stays the original user's while impersonating, so it can't renew that session
const canRefresh = () =>
  !!fetchRefreshToken() ||
  (hasRefreshCookie() && !isImpersonatingServiceAccount())

const performTokenRefresh = async () => {
  if (!canRefresh()) return undefined

  // a blank token has the server use its cookie
  const refreshToken = hasRefreshCookie() ? '' : fetchRefreshToken()
  const refreshResolverResponse = await authlessClient.query<RefreshQuery>({
    query: RefreshDocument,
    variables: { token: refreshToken },
    fetchPolicy: 'no-cache',
  })

  const user = refreshResolverResponse?.data?.refresh
  if (user?.jwt) saveRefreshedToken(user.refreshToken?.token)

  return user?.jwt ?? undefined
}

export const getRefreshedToken = () => {
  if (!refreshInFlight) {
    refreshInFlight = performTokenRefresh().finally(() => {
      refreshInFlight = undefined
    })
  }

  return refreshInFlight
}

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

  // Attempt to refresh jwt if we have a refresh token (or the server does) and the request is
  // unauthenticated
  if ((is401 || isUnauthenticated) && canRefresh()) {
    // Allow Refresh to fail without retrying
    if (operation.operationName === 'Refresh') {
      return
    }

    return new Observable<FetchResult>((observer) => {
      ;(async () => {
        try {
          const jwt = await getRefreshedToken()

          if (!jwt) {
            logoutWithReturnTo()
          } else {
            setToken(jwt)
          }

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
          observer.error(err)
          // Prevent logout if refresh endpoint is just unreachable
          if (
            (err as Nullable<{ networkError?: Nullable<NetworkError> }>)
              ?.networkError?.message === 'Failed to fetch'
          ) {
            return
          }
          logoutWithReturnTo()
        }
      })()
    })
  }

  if ((is401 || isUnauthenticated) && isImpersonatingServiceAccount()) {
    stopServiceAccountImpersonation()
    ;(window as Window).location.reload()

    return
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
