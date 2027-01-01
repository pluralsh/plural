import Cookies from 'js-cookie'

export const REFRESH_TOKEN = 'refresh-token-v3'
export const CHALLENGE_KEY = 'oauth-challenge'

// Asks the server to keep our refresh token in an HttpOnly cookie, out of reach of scripts, rather than returning it
// (see ConsoleWeb.Plugs.RefreshCookie). A server that predates it ignores the header and returns the token, which then
// lives in the REFRESH_TOKEN cookie as before.
export const REFRESH_COOKIE_HEADERS = { 'x-plural-refresh-cookie': 'true' }

// We can't see that HttpOnly cookie, so this records when the session moved into it. It's no secret.
const REFRESH_COOKIE_SINCE = 'refresh-cookie-since'

// The hash of the readable token the session had before it moved, which windows opened before an upgrade still use for a while. If
// another one shows up, such a window has refreshed or logged in since, maybe as someone else.
const MOVED_REFRESH_TOKEN = 'refresh-cookie-moved-from'

// Its value changes whenever a login, logout or impersonation changes who this browser is, to tell the other windows
export const SESSION_CHANGED = 'session-changed'

// how long the server still accepts a replaced refresh token (RefreshToken.replacement_expiry)
const REPLACED_TOKEN_GRACE_MS = 2 * 60 * 60 * 1000

// The service account being impersonated, see ./impersonation
export const IMPERSONATION_KEY = 'impersonated-service-account'

// Whose session this is, a hash of its jwt's subject. A response that was still on its way when someone else logged in can leave the
// prior user's refresh token in the cookie, which we can't see
const SESSION_USER = 'session-user'

function jwtSubject(jwt: string): string | undefined {
  try {
    const payload = jwt.split('.')[1].replace(/-/g, '+').replace(/_/g, '/')

    return JSON.parse(atob(payload)).sub
  } catch {
    return undefined
  }
}

// Does nothing if the session, as of `session`, is replaced while this hashes: the user is then that of a prior one
export async function recordSessionUser(
  jwt: string,
  session = sessionVersion()
) {
  const user = jwtSubject(jwt)
  if (!user) return
  const hash = await fingerprint(user)
  if (sessionVersion() === session) localStorage.setItem(SESSION_USER, hash)
}

export async function isOurSession(jwt: string) {
  const recorded = localStorage.getItem(SESSION_USER)
  if (!recorded) return true
  const user = jwtSubject(jwt)

  return !!user && (await fingerprint(user)) === recorded
}

// where older frontends stored their jwts. TODO: remove once no window can still be running one
const LEGACY_STORAGE_KEYS = [
  'auth-token-v3',
  'impersonation-original-auth-token-v3',
  'impersonation-original-refresh-token-v3',
  'impersonation-original-user-label-v3',
]

// The jwt only ever lives in memory: each window gets its own with the refresh token, see `restoreSession`
let currentToken: string | undefined

export function fetchToken() {
  return currentToken
}

export function setToken(token: string | null | undefined) {
  currentToken = token || undefined
}

export const saveChallenge = (challenge) =>
  localStorage.setItem(CHALLENGE_KEY, challenge)
export const getChallenge = () => localStorage.getItem(CHALLENGE_KEY)
export const wipeChallenge = () => localStorage.removeItem(CHALLENGE_KEY)

export function fetchRefreshToken() {
  return Cookies.get(REFRESH_TOKEN)
}

// whether the server holds this session's refresh token in its HttpOnly cookie
export function hasRefreshCookie() {
  return !!localStorage.getItem(REFRESH_COOKIE_SINCE)
}

// The token to refresh with, blank to have the server use its cookie
export async function currentRefreshToken() {
  const readable = fetchRefreshToken()
  if (!hasRefreshCookie()) return readable

  return readable &&
    (await fingerprint(readable)) !== localStorage.getItem(MOVED_REFRESH_TOKEN)
    ? readable
    : ''
}

async function fingerprint(token: string) {
  const hash = await crypto.subtle.digest(
    'SHA-256',
    new TextEncoder().encode(token)
  )

  return Array.from(new Uint8Array(hash), (byte) =>
    byte.toString(16).padStart(2, '0')
  ).join('')
}

// whether there's a session to get a jwt for
export function hasSession() {
  return hasRefreshCookie() || !!fetchRefreshToken()
}

// Records where a refresh with `usedToken` left the session's refresh token: with us if the server returned it, else in
// its cookie.
export async function saveRefreshedToken(
  token: string | null | undefined,
  usedToken?: string
) {
  if (token) {
    Cookies.set(REFRESH_TOKEN, token, {
      path: '/',
      secure: true,
      sameSite: 'strict',
      expires: 30,
    })
    localStorage.removeItem(REFRESH_COOKIE_SINCE)

    return
  }

  const since = Number(localStorage.getItem(REFRESH_COOKIE_SINCE))

  if (!since || usedToken) {
    // it just moved, but leave the readable tokens to older windows while they're valid
    localStorage.setItem(REFRESH_COOKIE_SINCE, `${Date.now()}`)
    if (usedToken)
      localStorage.setItem(MOVED_REFRESH_TOKEN, await fingerprint(usedToken))
  } else if (Date.now() - since > REPLACED_TOKEN_GRACE_MS) wipeReadableTokens()
}

export function startSession({
  jwt,
  refreshToken,
}: {
  jwt?: Nullable<string>
  refreshToken?: Nullable<{ token: string }>
}) {
  resetSession()
  if (jwt) {
    setToken(jwt)
    saveRefreshedToken(refreshToken?.token)
  }
  announceSessionChange()
  if (jwt) recordSessionUser(jwt)
}

// the HttpOnly cookie itself is only deleted by the server, on logout
export function wipeSession() {
  resetSession()
  announceSessionChange()
}

function resetSession() {
  setToken(null)
  localStorage.removeItem(IMPERSONATION_KEY)
  localStorage.removeItem(SESSION_USER)
  wipeReadableTokens()
  localStorage.removeItem(REFRESH_COOKIE_SINCE)
}

// identifies who this browser currently is, to tell whether that changed in the meantime
export const sessionVersion = () => localStorage.getItem(SESSION_CHANGED)

export function announceSessionChange() {
  localStorage.setItem(SESSION_CHANGED, `${Date.now()}-${Math.random()}`)
}

function wipeReadableTokens() {
  Cookies.remove(REFRESH_TOKEN, { path: '/' })
  localStorage.removeItem(MOVED_REFRESH_TOKEN)
  LEGACY_STORAGE_KEYS.forEach((key) => localStorage.removeItem(key))
}
