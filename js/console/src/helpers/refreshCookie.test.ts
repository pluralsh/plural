import { beforeEach, describe, expect, it, vi } from 'vitest'

// The refresh token's move into the server's HttpOnly cookie, with only the network and the browser's stores faked
const { cookies, query } = vi.hoisted(() => ({
  cookies: new Map<string, string>(),
  query: vi.fn(),
}))

vi.mock('js-cookie', () => ({
  default: {
    get: (key: string) => cookies.get(key),
    set: (key: string, value: string) => cookies.set(key, value),
    remove: (key: string) => cookies.delete(key),
  },
}))
vi.mock('./client', () => ({ authlessClient: { query } }))
vi.mock('generated/graphql-documents', () => ({ RefreshDocument: {} }))

import {
  fetchRefreshToken,
  fetchToken,
  hasRefreshCookie,
  setRefreshToken,
  startSession,
  wipeSession,
} from './auth'
import {
  startServiceAccountImpersonation,
  stopServiceAccountImpersonation,
} from './impersonation'
import { getRefreshedToken } from './refreshToken'

const storage = new Map<string, string>()
const localStorageMock = {
  clear: () => storage.clear(),
  getItem: (key: string) => storage.get(key) ?? null,
  key: (index: number) => Array.from(storage.keys())[index] ?? null,
  get length() {
    return storage.size
  },
  removeItem: (key: string) => storage.delete(key),
  setItem: (key: string, value: string) => storage.set(key, value),
} as Storage

const HOUR = 60 * 60 * 1000

const respond = (token: string | null) =>
  query.mockResolvedValue({
    data: { refresh: { jwt: 'jwt-2', refreshToken: token ? { token } : null } },
  })
const sentToken = () => query.mock.lastCall?.[0].variables.token

describe('refresh cookie', () => {
  beforeEach(() => {
    vi.useRealTimers()
    vi.stubGlobal('localStorage', localStorageMock)
    storage.clear()
    cookies.clear()
    query.mockReset()
  })

  it('keeps no refresh token when the server holds it in its cookie', async () => {
    startSession({ jwt: 'jwt', refreshToken: null })
    expect(fetchToken()).toBe('jwt')
    expect(fetchRefreshToken()).toBeUndefined()

    respond(null)
    await expect(getRefreshedToken()).resolves.toBe('jwt-2')
    expect(sentToken()).toBe('')
    expect(fetchRefreshToken()).toBeUndefined()
  })

  it('keeps using a returned token with a server that has no cookie support', async () => {
    startSession({ jwt: 'jwt', refreshToken: { token: 'refresh-1' } })
    expect(hasRefreshCookie()).toBe(false)

    respond('refresh-2')
    await getRefreshedToken()
    expect(sentToken()).toBe('refresh-1')
    expect(fetchRefreshToken()).toBe('refresh-2')
    expect(hasRefreshCookie()).toBe(false)
  })

  it('moves an existing session over, leaving the old token to older windows for its grace period', async () => {
    vi.useFakeTimers()
    setRefreshToken('refresh-1')
    respond(null)

    await getRefreshedToken()
    expect(sentToken()).toBe('refresh-1')
    expect(hasRefreshCookie()).toBe(true)

    vi.advanceTimersByTime(HOUR)
    await getRefreshedToken()
    expect(sentToken()).toBe('')
    expect(fetchRefreshToken()).toBe('refresh-1')

    vi.advanceTimersByTime(HOUR + 1)
    await getRefreshedToken()
    expect(fetchRefreshToken()).toBeUndefined()
    expect(hasRefreshCookie()).toBe(true)
  })

  it('drops the token of the previous session when a new one starts', () => {
    setRefreshToken('refresh-1')
    startSession({ jwt: 'jwt', refreshToken: null })
    expect(fetchRefreshToken()).toBeUndefined()
  })

  it("doesn't refresh as the original user while impersonating, and does again after", async () => {
    startSession({ jwt: 'jwt', refreshToken: null })
    respond(null)

    startServiceAccountImpersonation('service-account-jwt', 'user@example.com')
    await expect(getRefreshedToken()).resolves.toBeUndefined()
    expect(query).not.toHaveBeenCalled()

    stopServiceAccountImpersonation()
    expect(fetchToken()).toBe('jwt')
    await expect(getRefreshedToken()).resolves.toBe('jwt-2')
  })

  it("doesn't log back in with the server's cookie after a logout", async () => {
    startSession({ jwt: 'jwt', refreshToken: null })
    wipeSession()

    await expect(getRefreshedToken()).resolves.toBeUndefined()
    expect(query).not.toHaveBeenCalled()
  })
})
