import { gql, InMemoryCache } from '@apollo/client'
import {
  DevboxInteractionFragment,
  DevboxInteractionState,
} from 'generated/graphql'
import { describe, expect, it } from 'vitest'

import { authenticatedCacheConfig } from 'helpers/client'
import {
  mergePendingInteractions,
  pendingInteractions,
} from './devboxInteractions'

const QUERY = gql`
  query Pending($id: ID!) {
    devboxInstance(id: $id) {
      id
      interactions(pending: true) {
        id
        state
        title
      }
    }
  }
`

const interaction = (id: string, state: DevboxInteractionState) =>
  ({
    __typename: 'DevboxInteraction',
    id,
    state,
    title: `edit ${id}`,
  }) as unknown as DevboxInteractionFragment

function cacheWith(pending: DevboxInteractionFragment[]) {
  const cache = new InMemoryCache()
  cache.writeQuery({
    query: QUERY,
    variables: { id: 'inst' },
    data: {
      devboxInstance: {
        __typename: 'DevboxInstance',
        id: 'inst',
        interactions: pending,
      },
    },
  })
  return cache
}

const pendingIds = (cache: InMemoryCache) =>
  cache
    .readQuery<{ devboxInstance: { interactions: { id: string }[] } }>({
      query: QUERY,
      variables: { id: 'inst' },
    })
    ?.devboxInstance.interactions.map((i) => i.id)

describe('mergePendingInteractions', () => {
  it('adds new requests and drops resolved ones', () => {
    const cache = cacheWith([interaction('a', DevboxInteractionState.Pending)])
    const added = interaction('b', DevboxInteractionState.Pending)
    cache.writeFragment({
      fragment: gql`
        fragment I on DevboxInteraction {
          id
          state
          title
        }
      `,
      data: added,
    })

    mergePendingInteractions(cache, 'inst', [added])
    expect(pendingIds(cache)).toEqual(['a', 'b'])

    mergePendingInteractions(cache, 'inst', [
      interaction('a', DevboxInteractionState.Answered),
    ])
    expect(pendingIds(cache)).toEqual(['b'])
  })
})

describe('pending requests against older query responses', () => {
  const STAMPED = gql`
    query PendingStamped($id: ID!) {
      devboxInstance(id: $id) {
        id
        interactions(pending: true) {
          id
          state
          title
          updatedAt
        }
      }
    }
  `
  const at = (s: number) =>
    `2026-12-17T19:47:${String(s).padStart(2, '0')}.000000Z`
  const row = (id: string, state: DevboxInteractionState, updatedAt: string) =>
    ({
      __typename: 'DevboxInteraction',
      id,
      state,
      title: `ask ${id}`,
      updatedAt,
    }) as unknown as DevboxInteractionFragment
  const respond = (
    cache: InMemoryCache,
    pending: DevboxInteractionFragment[]
  ) =>
    cache.writeQuery({
      query: STAMPED,
      variables: { id: 'inst' },
      data: {
        devboxInstance: {
          __typename: 'DevboxInstance',
          id: 'inst',
          interactions: pending,
        },
      },
    })
  const read = (cache: InMemoryCache) =>
    cache
      .readQuery<{
        devboxInstance: { interactions: DevboxInteractionFragment[] }
      }>({ query: STAMPED, variables: { id: 'inst' } })
      ?.devboxInstance.interactions.map((i) => [i.id, i.state])

  // the incident: a 7s instance query was read just before the agent asked, the question's delta merged, then the
  // query's response landed without it and took the form away until a reload
  it('keeps a question a delta just added when an older response leaves it out', () => {
    const cache = new InMemoryCache(authenticatedCacheConfig)
    respond(cache, [])
    const asked = row('q1', DevboxInteractionState.Pending, at(34))
    cache.writeFragment({
      id: cache.identify(asked),
      fragment: gql`
        fragment Q on DevboxInteraction {
          id
          state
          title
          updatedAt
        }
      `,
      data: asked,
    })
    mergePendingInteractions(cache, 'inst', [asked])
    expect(read(cache)).toEqual([['q1', DevboxInteractionState.Pending]])

    respond(cache, [])
    expect(read(cache)).toEqual([['q1', DevboxInteractionState.Pending]])
  })

  it('lets a response drop a request once a delta says it was answered, and never reopens it', () => {
    const cache = new InMemoryCache(authenticatedCacheConfig)
    respond(cache, [row('q2', DevboxInteractionState.Pending, at(10))])
    const answered = row('q2', DevboxInteractionState.Answered, at(40))
    cache.writeFragment({
      id: cache.identify(answered),
      fragment: gql`
        fragment Q2 on DevboxInteraction {
          id
          state
          title
          updatedAt
        }
      `,
      data: answered,
    })
    mergePendingInteractions(cache, 'inst', [answered])
    expect(read(cache)).toEqual([])

    // an older response still listing it pending keeps the newer answered state
    respond(cache, [row('q2', DevboxInteractionState.Pending, at(10))])
    expect(
      cache.readFragment<DevboxInteractionFragment>({
        id: cache.identify(answered),
        fragment: gql`
          fragment Q3 on DevboxInteraction {
            id
            state
          }
        `,
      })?.state
    ).toBe(DevboxInteractionState.Answered)
    // the response put it back on the list, settled: what's shown leaves it out, or its card sticks in the thread
    const listed = cache.readQuery<{
      devboxInstance: { interactions: DevboxInteractionFragment[] }
    }>({ query: STAMPED, variables: { id: 'inst' } })?.devboxInstance
      .interactions
    expect(listed?.map((i) => i.id)).toEqual(['q2'])
    expect(pendingInteractions(listed)).toEqual([])
  })

  it('follows responses for requests no delta reported', () => {
    const cache = new InMemoryCache(authenticatedCacheConfig)
    respond(cache, [row('q3', DevboxInteractionState.Pending, at(5))])
    respond(cache, [])
    expect(read(cache)).toEqual([])
  })
})

describe('pendingInteractions', () => {
  it('leaves out settled requests but keeps pending and expired ones', () => {
    const list = [
      interaction('p', DevboxInteractionState.Pending),
      interaction('a', DevboxInteractionState.Answered),
      interaction('c', DevboxInteractionState.Cancelled),
      interaction('e', DevboxInteractionState.Expired),
      null,
    ]
    expect(pendingInteractions(list).map((i) => i.id)).toEqual(['p', 'e'])
    expect(pendingInteractions(null)).toEqual([])
  })
})
