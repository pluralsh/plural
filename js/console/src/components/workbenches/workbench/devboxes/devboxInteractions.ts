import { ApolloCache, FieldMergeFunction, Reference } from '@apollo/client'
import {
  DevboxInteractionFragment,
  DevboxInteractionState,
} from 'generated/graphql'
import { isNonNullable } from 'utils/isNonNullable'

const PENDING_ARGS = '"pending":true'

// how long a request an index delta reported pending outlives query responses that leave it out: a response read
// before the request existed can land after its delta (a 7s instance query spanning the moment the agent asked
// dropped the form until a reload), and it can't be told from one read after it was answered, but no response
// stays in flight this long
export const DELTA_PENDING_PROTECT_MS = 60_000

// requests index deltas reported pending, and when, until a delta reports them otherwise
const deltaPending = new Map<string, number>()

export function noteDeltaInteractions(
  changed: Pick<DevboxInteractionFragment, 'id' | 'state'>[],
  now = Date.now()
) {
  for (const i of changed)
    if (i.state === DevboxInteractionState.Pending) deltaPending.set(i.id, now)
    else deltaPending.delete(i.id)
  for (const [id, at] of deltaPending)
    if (now - at > DELTA_PENDING_PROTECT_MS) deltaPending.delete(id)
}

const SETTLED: ReadonlySet<Nullable<DevboxInteractionState>> = new Set([
  DevboxInteractionState.Answered,
  DevboxInteractionState.Cancelled,
])

// The instance's pending requests as the cache holds them, for showing. The server lists only pending ones, but a
// query response read before an answer can land after the answer's delta took it off, putting it back (its state
// stays answered, see mergeInteractionState), and nothing takes it off again: its card stuck in the thread, and its
// thread kept needing review, until a reload. Answered and cancelled ones are left out; expired ones stay, since an
// expired question can still be answered late.
export function pendingInteractions<
  T extends Pick<DevboxInteractionFragment, 'state'>,
>(interactions: Nullable<Nullable<T>[]>): T[] {
  return (interactions ?? [])
    .filter(isNonNullable)
    .filter((i) => !SETTLED.has(i.state))
}

// `DevboxInteraction.state` merge: a request leaves pending once and never returns to it, so pending from an older
// read doesn't replace the answered, cancelled or expired state a delta (or the answer's own response) wrote
export const mergeInteractionState: FieldMergeFunction<string, string> = (
  existing,
  incoming
) =>
  existing &&
  existing !== DevboxInteractionState.Pending &&
  incoming === DevboxInteractionState.Pending
    ? existing
    : incoming

// an answer, once written, isn't cleared by an older read from before it
export const keepAnswer: FieldMergeFunction = (existing, incoming) =>
  incoming ?? existing

// `DevboxInstance.interactions` merge: a query's pending list replaces the cached one, except that requests a recent
// index delta added stay while they're still pending, so a response read before they were asked can't take them off
export const mergeInstanceInteractions: FieldMergeFunction<
  Reference[],
  Reference[]
> = (existing, incoming, { args, readField }) => {
  if (!args?.pending || !existing?.length) return incoming
  const now = Date.now()
  const ids = new Set(incoming.map((ref) => readField<string>('id', ref)))
  const kept = existing.filter((ref) => {
    const id = readField<string>('id', ref)
    const at = id ? deltaPending.get(id) : undefined
    return (
      !!id &&
      !ids.has(id) &&
      at !== undefined &&
      now - at <= DELTA_PENDING_PROTECT_MS &&
      readField<string>('state', ref) === DevboxInteractionState.Pending
    )
  })
  return kept.length ? [...incoming, ...kept] : incoming
}

// folds interactions from an index delta into the instance's cached pending list:
// new requests show up, answered, cancelled and expired ones drop off
export function mergePendingInteractions(
  cache: ApolloCache<unknown>,
  instanceId: string,
  changed: DevboxInteractionFragment[]
) {
  noteDeltaInteractions(changed)
  const id = cache.identify({ __typename: 'DevboxInstance', id: instanceId })
  if (!id || !changed.length) return
  const byId = new Map(changed.map((i) => [i.id, i]))
  const pending = (i: Nullable<DevboxInteractionFragment>) =>
    i?.state === DevboxInteractionState.Pending

  cache.modify({
    id,
    fields: {
      interactions(existing, { readField, toReference, storeFieldName }) {
        if (!Array.isArray(existing) || !storeFieldName.includes(PENDING_ARGS))
          return existing
        const kept = existing.filter((ref) => {
          const update = byId.get(readField<string>('id', ref) ?? '')
          return !update || pending(update)
        })
        const known = new Set(kept.map((ref) => readField<string>('id', ref)))
        const added = changed
          .filter((i) => pending(i) && !known.has(i.id))
          .map((i) =>
            toReference({ __typename: 'DevboxInteraction', id: i.id })
          )
          .filter((ref): ref is Reference => !!ref)
        return [...kept, ...added]
      },
    },
  })
}
