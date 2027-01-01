import { ApolloError } from '@apollo/client'
import { GraphQLError } from 'graphql'
import { beforeEach, describe, expect, it, vi } from 'vitest'

// The session's tokens, with only the network and the browser's cookies faked
const { cookies, query, mutate } = vi.hoisted(() => ({
  cookies: new Map<string, string>(),
  query: vi.fn(),
  mutate: vi.fn(),
}))

vi.mock('js-cookie', () => ({
  default: {
    get: (key: string) => cookies.get(key),
    set: (key: string, value: string) => cookies.set(key, value),
    remove: (key: string) => cookies.delete(key),
  },
}))
vi.mock('./client', () => ({ authlessClient: { query, mutate } }))

import {
  fetchRefreshToken,
  fetchToken,
  hasRefreshCookie,
  hasSession,
  REFRESH_TOKEN,
  SESSION_CHANGED,
  setToken,
  startSession,
  wipeSession,
} from './auth'
import {
  getOriginalUserLabel,
  isImpersonatingServiceAccount,
  startServiceAccountImpersonation,
  stopServiceAccountImpersonation,
} from './impersonation'
import {
  ensureFreshToken,
  getRefreshedToken,
  onErrorHandler,
  restoreSession,
} from './refreshToken'

const reloadPage = vi.fn()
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

const respond = (token: string | null = null, jwt = 'jwt-2') =>
  query.mockResolvedValue({
    data: { refresh: { jwt, refreshToken: token ? { token } : null } },
  })
const refuse = (message: string) =>
  new ApolloError({ graphQLErrors: [new GraphQLError(message)] })
const sentToken = () => query.mock.lastCall?.[0].variables.token
// a page load starts without a jwt
const reload = () => setToken(null)

describe('session', () => {
  beforeEach(() => {
    vi.useRealTimers()
    vi.stubGlobal('localStorage', localStorageMock)
    vi.stubGlobal('location', {
      pathname: '/',
      search: '',
      reload: reloadPage,
    })
    reloadPage.mockReset()
    storage.clear()
    cookies.clear()
    setToken(null)
    query.mockReset()
    mutate.mockReset()
  })

  it('stores neither token, and restores the session on load', async () => {
    startSession({ jwt: 'secret-jwt', refreshToken: null })
    expect(fetchToken()).toBe('secret-jwt')
    expect([...storage.values()].join()).not.toContain('secret-jwt')
    expect(cookies.size).toBe(0)

    reload()
    respond()
    await restoreSession()
    expect(sentToken()).toBe('')
    expect(fetchToken()).toBe('jwt-2')

    await restoreSession()
    expect(query).toHaveBeenCalledOnce()
  })

  it('shares one refresh between concurrent callers', async () => {
    startSession({ jwt: 'jwt', refreshToken: null })
    respond()

    await expect(
      Promise.all([getRefreshedToken(), getRefreshedToken()])
    ).resolves.toEqual(['jwt-2', 'jwt-2'])
    expect(query).toHaveBeenCalledOnce()

    await getRefreshedToken()
    expect(query).toHaveBeenCalledTimes(2)
  })

  describe('ensureFreshToken', () => {
    const jwt = (ttlSeconds: number) =>
      `e30.${btoa(JSON.stringify({ exp: Date.now() / 1000 + ttlSeconds }))}.sig`

    beforeEach(() => {
      vi.useFakeTimers({ now: new Date('2027-01-01T00:00:00Z') })
      respond()
    })

    it.each([-60, 0, 59])(
      'replaces a jwt with %i seconds left',
      async (ttl) => {
        startSession({ jwt: jwt(ttl), refreshToken: null })
        await ensureFreshToken()
        expect(query).toHaveBeenCalledOnce()
        expect(fetchToken()).toBe('jwt-2')
      }
    )

    it.each([60, 61, 600])('keeps a jwt with %i seconds left', async (ttl) => {
      const token = jwt(ttl)
      startSession({ jwt: token, refreshToken: null })
      await ensureFreshToken()
      expect(query).not.toHaveBeenCalled()
      expect(fetchToken()).toBe(token)
    })

    it('uses a jwt without a session to refresh it with as it is', async () => {
      const token = jwt(-60)
      setToken(token)
      await ensureFreshToken()
      expect(query).not.toHaveBeenCalled()
      expect(fetchToken()).toBe(token)
    })
  })

  it('asks nothing of the server without a session', async () => {
    await restoreSession()
    expect(query).not.toHaveBeenCalled()
  })

  it('ends a session the server refuses, but not when it only fails', async () => {
    startSession({ jwt: 'jwt', refreshToken: null })
    reload()

    for (const err of [
      new ApolloError({ networkError: new Error('Failed to fetch') }),
      refuse('unknown error (check the logs for more details)'),
    ]) {
      query.mockRejectedValue(err)
      await expect(restoreSession()).rejects.toBe(err)
      expect(hasSession()).toBe(true)
    }

    query.mockRejectedValue(refuse('could not fetch refresh token'))
    await restoreSession()
    expect(hasSession()).toBe(false)
    expect(fetchToken()).toBeUndefined()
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

  it('moves an existing session over, leaving its tokens to older windows for their grace period', async () => {
    vi.useFakeTimers()
    cookies.set(REFRESH_TOKEN, 'refresh-1')
    storage.set('auth-token-v3', 'encrypted')
    respond()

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
    expect(storage.has('auth-token-v3')).toBe(false)
    expect(hasRefreshCookie()).toBe(true)
  })

  it('follows a login in an older window rather than its own cookie', async () => {
    cookies.set(REFRESH_TOKEN, 'user-a')
    respond()
    await getRefreshedToken()
    expect([...storage.values()].join()).not.toContain('user-a')

    // the older frontend only knows about the readable token
    cookies.set(REFRESH_TOKEN, 'user-b')
    await getRefreshedToken()
    expect(sentToken()).toBe('user-b')

    // which is now in the server's cookie
    await getRefreshedToken()
    expect(sentToken()).toBe('')
  })

  it('drops the tokens of the previous session when a new one starts', () => {
    cookies.set(REFRESH_TOKEN, 'refresh-1')
    startSession({ jwt: 'jwt', refreshToken: null })
    expect(fetchRefreshToken()).toBeUndefined()
  })

  it("doesn't log back in with the server's cookie after a logout", async () => {
    startSession({ jwt: 'jwt', refreshToken: null })
    wipeSession()

    await restoreSession()
    expect(fetchToken()).toBeUndefined()
    expect(query).not.toHaveBeenCalled()
  })

  it('gets a jwt for the impersonated service account until impersonation stops', async () => {
    startSession({ jwt: 'jwt', refreshToken: null })
    respond()
    mutate.mockResolvedValue({
      data: { impersonateServiceAccount: { jwt: 'service-account-jwt' } },
    })

    startServiceAccountImpersonation('sa@example.com', 'user@example.com')
    reload()
    await restoreSession()
    expect(fetchToken()).toBe('service-account-jwt')
    expect(getOriginalUserLabel()).toBe('user@example.com')
    expect(mutate.mock.lastCall?.[0]).toMatchObject({
      variables: { email: 'sa@example.com' },
      context: { headers: { authorization: 'Bearer jwt-2' } },
    })

    stopServiceAccountImpersonation()
    reload()
    await restoreSession()
    expect(fetchToken()).toBe('jwt-2')
  })

  it('returns to the original user once impersonation is refused, without going on as them', async () => {
    startSession({ jwt: 'jwt', refreshToken: null })
    startServiceAccountImpersonation('sa@example.com')
    respond()
    mutate.mockRejectedValue(refuse('forbidden'))

    // a request the service account made just before
    const forward = vi.fn()
    const error = await new Promise((resolve) =>
      onErrorHandler({
        graphQLErrors: [new GraphQLError('unauthenticated')],
        operation: { operationName: 'DeleteService', setContext: vi.fn() },
        forward,
      } as any)?.subscribe({ error: resolve })
    )
    expect(error).toBeInstanceOf(Error)
    expect(forward).not.toHaveBeenCalled()
    expect(isImpersonatingServiceAccount()).toBe(false)
    expect(hasSession()).toBe(true)
    expect(reloadPage).toHaveBeenCalled()
  })

  it('leaves a newer login alone when a refresh is still hashing its user', async () => {
    const jwt = (sub: string) => `h.${btoa(JSON.stringify({ sub }))}.s`
    const digest = crypto.subtle.digest.bind(crypto.subtle)
    startSession({ jwt: jwt('user:a'), refreshToken: null })
    await vi.waitFor(() =>
      expect(localStorage.getItem('session-user')).toBeTruthy()
    )

    let hash: () => void = () => {}
    const held = new Promise<void>((resolve) => (hash = resolve))
    const slow = vi
      .spyOn(crypto.subtle, 'digest')
      .mockImplementationOnce(async (...args) => {
        await held

        return digest(...args)
      })
    respond('a-token', jwt('user:a'))
    const outdated = getRefreshedToken()
    await vi.waitFor(() => expect(slow).toHaveBeenCalled())

    startSession({ jwt: jwt('user:b'), refreshToken: null })
    await vi.waitFor(() =>
      expect(localStorage.getItem('session-user')).toBeTruthy()
    )
    const user = localStorage.getItem('session-user')
    hash()

    await expect(outdated).rejects.toThrow('session changed')
    expect(localStorage.getItem('session-user')).toBe(user)
    expect(fetchRefreshToken()).toBeUndefined()
    expect(fetchToken()).toBe(jwt('user:b'))
    slow.mockRestore()
  })

  it("doesn't become someone else when their refresh token ends up in the cookie", async () => {
    const jwt = (sub: string) => `h.${btoa(JSON.stringify({ sub }))}.s`
    startSession({ jwt: jwt('user:b'), refreshToken: null })
    await vi.waitFor(() =>
      expect(localStorage.getItem('session-user')).toBeTruthy()
    )
    expect(localStorage.getItem('session-user')).not.toContain('user:b')
    setToken(null)

    respond(null, jwt('user:b'))
    await restoreSession()
    expect(fetchToken()).toBe(jwt('user:b'))

    setToken(null)
    respond(null, jwt('user:a'))
    await restoreSession()
    expect(fetchToken()).toBeUndefined()
    expect(hasSession()).toBe(false)
  })

  it('stops impersonating when a new session starts', () => {
    startSession({ jwt: 'jwt', refreshToken: null })
    startServiceAccountImpersonation('sa@example.com')
    startSession({ jwt: 'other-jwt', refreshToken: null })

    expect(isImpersonatingServiceAccount()).toBe(false)
  })

  it('discards a refresh of a session that was replaced in the meantime', async () => {
    startSession({ jwt: 'user-a', refreshToken: null })
    let answer: (value: unknown) => void = () => {}
    query.mockReturnValueOnce(new Promise((resolve) => (answer = resolve)))
    const outdated = getRefreshedToken()
    await vi.waitFor(() => expect(query).toHaveBeenCalledOnce())

    startSession({ jwt: 'user-b', refreshToken: null })
    // it isn't joined by those of the new session either
    respond(null, 'user-b-2')
    await expect(getRefreshedToken()).resolves.toBe('user-b-2')

    answer({ data: { refresh: { jwt: 'user-a-2', refreshToken: null } } })
    await expect(outdated).rejects.toThrow('session changed')
    expect(fetchToken()).toBe('user-b-2')
  })

  it('starts over when another window changes the session, unless nobody is logged in', () => {
    const change = () =>
      window.dispatchEvent(
        new StorageEvent('storage', { key: SESSION_CHANGED })
      )

    change()
    expect(reloadPage).not.toHaveBeenCalled()

    startSession({ jwt: 'jwt', refreshToken: null })
    change()
    expect(reloadPage).toHaveBeenCalledOnce()
    expect(fetchToken()).toBeUndefined()
  })
})
