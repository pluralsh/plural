import { ApolloCache, ApolloClient, useApolloClient } from '@apollo/client'
import { useSubscriptionRecovery } from 'components/hooks/useSubscriptionRecovery'
import {
  Delta,
  QueuedPromptTinyFragment,
  useQueuedPromptDeltaSubscription,
  useWorkbenchCanvasStreamSubscription,
  useWorkbenchJobActivityDeltaSubscription,
  useWorkbenchJobDeltaSubscription,
  useWorkbenchJobProgressSubscription,
  useWorkbenchJobThoughtDeltaSubscription,
  WorkbenchCanvasBlockFragment,
  WorkbenchJobActivitiesQuery,
  WorkbenchJobActivityFragment,
  WorkbenchJobFragment,
  WorkbenchJobProgressFragment,
  WorkbenchJobThoughtFragment,
} from 'generated/graphql'
import {
  WorkbenchJobActivitiesDocument,
  WorkbenchJobActivityWithThoughtsFragmentDoc,
  WorkbenchJobFragmentDoc,
} from 'generated/graphql-documents'
import { sortBy } from 'lodash'
import { useCallback, useEffect, useRef, useState } from 'react'
import {
  appendConnectionToEnd,
  updateCache,
  updateFragment,
} from 'utils/graphql'
import { isNonNullable } from 'utils/isNonNullable'
import { onReturnToTab, RETURN_TO_TAB_MIN_HIDDEN_MS } from 'utils/visibility'
import { isJobRunning } from './WorkbenchJobActivity'
import { isWorkbenchJobAction } from './workbenchJobActionsUtils'

const ACTION_QUERIES = ['WorkbenchJobActionSummary', 'WorkbenchJobActions']
// everything on the job page that subscriptions keep current
const JOB_QUERIES = new Set([
  'WorkbenchJob',
  'WorkbenchJobActivities',
  'WorkbenchJobActivity',
  ...ACTION_QUERIES,
])

// keyed by activity id
type WorkbenchJobLatestThoughtMap = Record<string, WorkbenchJobThoughtFragment>

export type WorkbenchJobLevelThinkingItem = WorkbenchJobProgressFragment & {
  localKey: number
}

// only returns maps of the ephemeral streams, others subs are added to Apollo cache
export function useWorkbenchJobStreams(
  jobId: Nullable<string>,
  activityQueryLoaded: boolean
) {
  const client = useApolloClient()
  const [latestThoughtMap, setLatestThoughtMap] =
    useState<WorkbenchJobLatestThoughtMap>({})
  const [jobLevelThinking, setJobLevelThinking] = useState<
    WorkbenchJobLevelThinkingItem[]
  >([])
  const thinkingKeyRef = useRef(0)

  // events published while the socket was down or the tab frozen are lost, and
  // polling only covers jobs last seen running, so one that was resumed in the
  // meantime would look finished until the page is reloaded
  const catchUp = useCallback(() => refetchJobQueries(client), [client])
  const recovery = { skip: !jobId, onRecover: catchUp }
  useEffect(
    () => onReturnToTab(catchUp, RETURN_TO_TAB_MIN_HIDDEN_MS),
    [catchUp]
  )

  const jobDeltas = useWorkbenchJobDeltaSubscription({
    variables: { id: jobId ?? '' },
    skip: !jobId,
    onData: ({ data: { data } }) => {
      const status = data?.workbenchJobDelta?.payload?.status
      if (status && !isJobRunning(status)) setJobLevelThinking([])
    },
  })
  useSubscriptionRecovery(jobDeltas, recovery)

  useWorkbenchJobProgressSubscription({
    variables: { jobId: jobId ?? '' },
    skip: !jobId,
    ignoreResults: true,
    onData: ({ data: { data } }) => {
      const progress = data?.workbenchJobProgress
      if (!progress || progress.activityId) return
      setJobLevelThinking((prev) => [
        ...prev,
        { ...progress, localKey: thinkingKeyRef.current++ },
      ])
    },
  })

  const thoughtDeltas = useWorkbenchJobThoughtDeltaSubscription({
    variables: { jobId: jobId ?? '' },
    skip: !jobId,
    onData: ({ data: { data } }) => {
      const thought = data?.workbenchJobThoughtDelta?.payload
      const activityId = thought?.activity?.id
      if (!thought || !activityId) return
      appendThoughtToActivityCache(client.cache, thought)
      setLatestThoughtMap((prev) => ({ ...prev, [activityId]: thought }))
    },
  })
  useSubscriptionRecovery(thoughtDeltas, recovery)
  useWorkbenchJobActivityDeltas(jobId, {
    skip: !activityQueryLoaded,
    onCreate: () => setJobLevelThinking([]),
    onRecover: catchUp,
  })
  useQueuedPromptDeltaSubscription({
    variables: { jobId: jobId ?? '' },
    skip: !jobId || !activityQueryLoaded,
    ignoreResults: true,
    onData: ({ data: { data } }) => {
      const event = data?.queuedPromptDelta
      if (!jobId || !event?.delta || !event.payload) return
      updateQueuedPromptsInCache(
        client.cache,
        jobId,
        event.delta,
        event.payload
      )
    },
  })
  useWorkbenchCanvasStreamSubscription({
    variables: { jobId: jobId ?? '' },
    skip: !jobId,
    ignoreResults: true,
    onData: ({ data: { data } }) => {
      const block = data?.workbenchCanvasStream
      if (!block || !jobId) return
      upsertCanvasBlockInJobCache(client.cache, jobId, block)
    },
  })

  return { latestThoughtMap, jobLevelThinking }
}

// keeps the job's cached activities, and the action queries fed by them, current
export function useWorkbenchJobActivityDeltas(
  jobId: Nullable<string>,
  {
    skip = false,
    onCreate,
    onRecover,
  }: {
    skip?: boolean
    onCreate?: () => void
    // called when deltas may have been missed
    onRecover?: () => void
  } = {}
) {
  const client = useApolloClient()

  // not `ignoreResults`, which would also hide the errors to recover from
  const activityDeltas = useWorkbenchJobActivityDeltaSubscription({
    variables: { jobId: jobId ?? '' },
    skip: !jobId || skip,
    onData: ({ data: { data } }) => {
      const activityDelta = data?.workbenchJobActivityDelta
      const activity = activityDelta?.payload

      if (activityDelta?.delta === Delta.Create) onCreate?.()

      appendActivityToCache(client.cache, jobId ?? '', activity)

      // action lists and summaries are separate connections the delta can't
      // update in place
      if (activity && isWorkbenchJobAction(activity))
        client.refetchQueries({ include: ACTION_QUERIES })
    },
  })
  useSubscriptionRecovery(activityDeltas, { skip: !jobId || skip, onRecover })
}

// only those on screen; identical requests in flight are shared, so it's fine
// for several subscriptions to recover at once
const refetchJobQueries = (client: ApolloClient<object>) =>
  client.getObservableQueries('active').forEach((query) => {
    if (JOB_QUERIES.has(query.queryName ?? '')) query.refetch().catch(() => {})
  })

export const appendActivityToCache = (
  cache: ApolloCache<object>,
  jobId: string,
  activity: Nullable<WorkbenchJobActivityFragment>
) =>
  updateCache<WorkbenchJobActivitiesQuery>(cache, {
    query: WorkbenchJobActivitiesDocument,
    variables: { id: jobId },
    update: (prev) => ({
      ...prev,
      workbenchJob: appendConnectionToEnd(
        prev.workbenchJob,
        activity,
        'activities'
      ),
    }),
  })

// the job's queue only holds unconsumed prompts, ordered like the server's
// list: by dequeableAt, then insertedAt
const updateQueuedPromptsInCache = (
  cache: ApolloCache<object>,
  jobId: string,
  delta: Delta,
  {
    consumedAt,
    ...prompt
  }: QueuedPromptTinyFragment & { consumedAt?: Nullable<string> }
) =>
  updateCache<WorkbenchJobActivitiesQuery>(cache, {
    query: WorkbenchJobActivitiesDocument,
    variables: { id: jobId },
    update: (prev) => {
      if (!prev.workbenchJob?.queuedPrompts) return prev
      const queued = prev.workbenchJob.queuedPrompts
      const others = (queued.edges ?? []).filter(
        (edge) => edge?.node?.id !== prompt.id
      )
      const edges =
        delta === Delta.Delete || consumedAt
          ? others
          : sortBy(
              [
                ...others,
                { __typename: 'QueuedPromptEdge' as const, node: prompt },
              ],
              [
                (edge) => edge?.node?.dequeableAt ?? '',
                (edge) => edge?.node?.insertedAt ?? '',
              ]
            )

      return {
        ...prev,
        workbenchJob: {
          ...prev.workbenchJob,
          queuedPrompts: { ...queued, edges },
        },
      }
    },
  })

const appendThoughtToActivityCache = (
  cache: ApolloCache<object>,
  thought: WorkbenchJobThoughtFragment
) =>
  updateFragment(cache, {
    id: cache.identify({
      __typename: 'WorkbenchJobActivity',
      id: thought.activity?.id,
    }),
    fragment: WorkbenchJobActivityWithThoughtsFragmentDoc,
    fragmentName: 'WorkbenchJobActivityWithThoughts',
    update: (prev) => {
      const thoughts = prev.thoughts ?? []
      if (thoughts.some((t) => t?.id === thought.id)) return prev
      return { ...prev, thoughts: [...thoughts, thought] }
    },
  })

const upsertCanvasBlockInJobCache = (
  cache: ApolloCache<object>,
  jobId: string,
  block: WorkbenchCanvasBlockFragment
) =>
  updateFragment(cache, {
    id: cache.identify({ __typename: 'WorkbenchJob', id: jobId }),
    fragment: WorkbenchJobFragmentDoc,
    fragmentName: 'WorkbenchJob',
    update: (prev: WorkbenchJobFragment) => {
      if (!prev.result) return prev
      const existing = (prev.result.canvas ?? []).filter(isNonNullable)
      const idx = block.identifier
        ? existing.findIndex((b) => b.identifier === block.identifier)
        : -1
      const canvas =
        idx >= 0
          ? existing.map((b, i) => (i === idx ? block : b))
          : [...existing, block]
      return { ...prev, result: { ...prev.result, canvas } }
    },
  })
