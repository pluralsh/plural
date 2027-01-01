import { ApolloLink, FetchResult, Observable } from '@apollo/client'
import { getMainDefinition } from '@apollo/client/utilities'

const LOCK = 'plural-session'
// a request that hangs mustn't keep every window from logging in, `isOurSession` is there for what then goes wrong
const LOCK_TIMEOUT_MS = 10_000

// the fields whose response writes the HttpOnly cookie of the refresh token
const COOKIE_FIELDS = new Set([
  'refresh',
  'signIn',
  'signup',
  'loginLink',
  'oauthCallback',
  'logout',
])

const writesCookie = (query: Parameters<typeof getMainDefinition>[0]) =>
  getMainDefinition(query).selectionSet.selections.some(
    (field) => field.kind === 'Field' && COOKIE_FIELDS.has(field.name.value)
  )

// Has the windows of a browser take turns with requests that write the session's cookie. The browser stores the cookie of
// a response before we see it, so a refresh that's answered after another window's login would replace that login.
//
// This goes right before the http link, so nothing that refreshes is waited on with the lock held.
export const sessionLockLink = new ApolloLink((operation, forward) => {
  if (!navigator.locks || !writesCookie(operation.query))
    return forward(operation)

  return new Observable<FetchResult>((observer) => {
    let closed = false
    let finish = () => {}

    const send = () =>
      new Promise<void>((release) => {
        if (closed) {
          release()

          return
        }
        const subscription = forward(operation).subscribe(observer)

        finish = () => {
          subscription.unsubscribe()
          // once whoever sent it has recorded the new session
          setTimeout(release)
        }
      })

    navigator.locks
      .request(LOCK, { signal: AbortSignal.timeout(LOCK_TIMEOUT_MS) }, send)
      .catch(send)

    // also called once the request completes or fails
    return () => {
      closed = true
      finish()
    }
  })
})
