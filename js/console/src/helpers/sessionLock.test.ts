import { ApolloLink, execute, gql, Observable } from '@apollo/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { sessionLockLink } from './sessionLock'

const REFRESH = gql`
  query Refresh {
    refresh(token: "") {
      jwt
    }
  }
`
const ME = gql`
  query Me {
    me {
      id
    }
  }
`

// one exclusive lock, like the browser's: a request whose signal aborts while it waits is rejected and never runs
function fakeLocks() {
  let last: Promise<unknown> = Promise.resolve()

  return {
    request: (
      _name: string,
      { signal }: { signal: AbortSignal },
      run: () => Promise<void>
    ) =>
      new Promise((resolve, reject) => {
        let granted = false

        signal.addEventListener('abort', () => {
          if (!granted) reject(signal.reason)
        })
        last = last.then(() => {
          if (signal.aborted) return
          granted = true

          return run().then(resolve)
        })
      }),
  }
}

beforeEach(() => vi.stubGlobal('navigator', { locks: fakeLocks() }))
afterEach(() => vi.unstubAllGlobals())

const settle = () => new Promise((resolve) => setTimeout(resolve, 5))

it('holds back a request writing the cookie until the prior one was handled', async () => {
  const answers: (() => void)[] = []
  const http = new ApolloLink(
    () =>
      new Observable((observer) => {
        answers.push(() => {
          observer.next({ data: {} })
          observer.complete()
        })
      })
  )
  const link = sessionLockLink.concat(http)
  const done = vi.fn()

  execute(link, { query: REFRESH }).subscribe({ complete: done })
  execute(link, { query: REFRESH }).subscribe({ complete: done })
  await settle()
  expect(answers).toHaveLength(1)

  // any other request goes ahead
  execute(link, { query: ME }).subscribe({})
  expect(answers).toHaveLength(2)

  answers[0]()
  await settle()
  expect(done).toHaveBeenCalledOnce()
  expect(answers).toHaveLength(3)
})

it('lets go of the lock when a request fails', async () => {
  const http = vi
    .fn()
    .mockReturnValueOnce(
      new Observable((observer) => observer.error(new Error('down')))
    )
    .mockReturnValueOnce(Observable.of({ data: {} }))
  const link = sessionLockLink.concat(new ApolloLink(http))
  const error = vi.fn()
  const next = vi.fn()

  execute(link, { query: REFRESH }).subscribe({ error })
  execute(link, { query: REFRESH }).subscribe({ next })
  await settle()
  expect(error).toHaveBeenCalledOnce()
  expect(next).toHaveBeenCalledOnce()
})

it('drops a refresh the login it waited for made obsolete', async () => {
  const http = vi.fn(() => Observable.of({ data: {} }))
  const link = sessionLockLink.concat(new ApolloLink(http))
  let current = true
  const error = vi.fn()

  execute(link, { query: REFRESH }).subscribe({
    complete: () => (current = false),
  })
  execute(link, {
    query: REFRESH,
    context: { stillWanted: () => current },
  }).subscribe({ error })
  await settle()

  expect(http).toHaveBeenCalledOnce()
  expect(error).toHaveBeenCalledOnce()
})

it('stops waiting for a request that hangs, unless nobody wants the answer anymore', async () => {
  const timeout = new AbortController()
  vi.spyOn(AbortSignal, 'timeout').mockReturnValue(timeout.signal)
  const http = vi
    .fn()
    .mockReturnValueOnce(new Observable(() => {}))
    .mockReturnValue(Observable.of({ data: {} }))
  const link = sessionLockLink.concat(new ApolloLink(http))
  const next = vi.fn()

  execute(link, { query: REFRESH }).subscribe({})
  execute(link, { query: REFRESH }).subscribe({ next })
  execute(link, { query: REFRESH }).subscribe({}).unsubscribe()
  await settle()
  expect(http).toHaveBeenCalledOnce()

  timeout.abort()
  await settle()
  expect(next).toHaveBeenCalledOnce()
  expect(http).toHaveBeenCalledTimes(2)
  vi.restoreAllMocks()
})
