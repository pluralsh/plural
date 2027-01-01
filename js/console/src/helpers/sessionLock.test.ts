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

// one exclusive lock, like the browser's
function fakeLocks() {
  let last: Promise<unknown> = Promise.resolve()

  return {
    request: (_name: string, _opts: unknown, run: () => Promise<void>) =>
      (last = last.then(run)),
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
