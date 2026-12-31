import Cookies from 'js-cookie'

import { EncryptStorage } from 'encrypt-storage'

export const AUTH_TOKEN = 'auth-token-v3'
export const REFRESH_TOKEN = 'refresh-token-v3'
export const CHALLENGE_KEY = 'oauth-challenge'

// Asks the server to keep our refresh token in an HttpOnly cookie, out of reach of scripts, rather than returning it
// (see ConsoleWeb.Plugs.RefreshCookie). A server that predates it ignores the header and returns the token, which then
// lives in the REFRESH_TOKEN cookie as before.
export const REFRESH_COOKIE_HEADERS = { 'x-plural-refresh-cookie': 'true' }

// We can't see that HttpOnly cookie, so this records when the session moved into it. It's no secret.
const REFRESH_COOKIE_SINCE = 'refresh-cookie-since'

// how long the server still accepts a replaced refresh token (RefreshToken.replacement_expiry)
const REPLACED_TOKEN_GRACE_MS = 2 * 60 * 60 * 1000

// TODO: Remove this legacy cleanup after the v3 auth storage migration rollout is complete.
const LEGACY_REFRESH_TOKEN = 'refresh-token'
const legacyLocalStorageKeys = [
  'auth-token',
  'impersonation-original-auth-token',
  'impersonation-original-refresh-token',
  'impersonation-original-user-label',
  'auth-storage-version',
]

const { MODE, VITE_DEV_SECRET_KEY, VITE_PROD_SECRET_KEY } = import.meta.env
const secretKey =
  MODE === 'production'
    ? VITE_PROD_SECRET_KEY
    : MODE === 'test'
      ? '1234567890'
      : VITE_DEV_SECRET_KEY
const encryptStorage = EncryptStorage.create(secretKey, { engine: 'noble' })

legacyLocalStorageKeys.forEach((key) => localStorage.removeItem(key))
Cookies.remove(LEGACY_REFRESH_TOKEN, { path: '/' })

export function getEncryptedAuthValue(key: string) {
  try {
    return encryptStorage.getItem(key) ?? undefined
  } catch {
    localStorage.removeItem(key)

    return undefined
  }
}

export function wipeToken() {
  encryptStorage.removeItem(AUTH_TOKEN)
}

export function fetchToken() {
  return getEncryptedAuthValue(AUTH_TOKEN)
}

export function setToken(token: string | null | undefined) {
  if (token) {
    encryptStorage.setItem(AUTH_TOKEN, token)
  } else {
    wipeToken()
  }
}

export function setEncryptedAuthValue(
  key: string,
  value: string | null | undefined
) {
  encryptStorage.setItem(key, value || '')
}

export function removeEncryptedAuthValue(key: string) {
  encryptStorage.removeItem(key)
}

export const saveChallenge = (challenge) =>
  localStorage.setItem(CHALLENGE_KEY, challenge)
export const getChallenge = () => localStorage.getItem(CHALLENGE_KEY)
export const wipeChallenge = () => localStorage.removeItem(CHALLENGE_KEY)

export function setRefreshToken(token: string | null | undefined) {
  Cookies.set(REFRESH_TOKEN, token || '', {
    path: '/',
    secure: true,
    sameSite: 'strict',
    expires: 30,
  })
}

export function setRefreshTokenForStorage(token: string | null | undefined) {
  if (token) {
    setRefreshToken(token)
  } else {
    wipeRefreshToken()
  }
}

// whether the server holds this session's refresh token in its HttpOnly cookie
export function hasRefreshCookie() {
  return !!localStorage.getItem(REFRESH_COOKIE_SINCE)
}

// Records where a refresh left the session's refresh token: with us if the server returned it, else in its cookie.
export function saveRefreshedToken(token: string | null | undefined) {
  if (token) {
    setRefreshToken(token)
    localStorage.removeItem(REFRESH_COOKIE_SINCE)

    return
  }

  const since = Number(localStorage.getItem(REFRESH_COOKIE_SINCE))

  // windows opened before an upgrade still refresh with the readable token, so leave it to them while it's valid
  if (!since) localStorage.setItem(REFRESH_COOKIE_SINCE, `${Date.now()}`)
  else if (Date.now() - since > REPLACED_TOKEN_GRACE_MS) wipeRefreshToken()
}

export function startSession({
  jwt,
  refreshToken,
}: {
  jwt?: Nullable<string>
  refreshToken?: Nullable<{ token: string }>
}) {
  wipeSession()
  if (!jwt) return
  setToken(jwt)
  saveRefreshedToken(refreshToken?.token)
}

// the HttpOnly cookie itself is only deleted by the server, on logout
export function wipeSession() {
  wipeToken()
  wipeRefreshToken()
  localStorage.removeItem(REFRESH_COOKIE_SINCE)
}

export function wipeRefreshToken() {
  Cookies.remove(REFRESH_TOKEN, { path: '/' })
}

export function fetchRefreshToken() {
  return Cookies.get(REFRESH_TOKEN)
}
