import { ApolloError } from '@apollo/client'
import {
  AwaitingReviewAgentRunFragment,
  AwaitingReviewDevboxInstanceFragment,
  AwaitingReviewStackFragment,
  AwaitingReviewWorkbenchActivityFragment,
  DevboxInstanceStatus,
  useDevboxReviewDeltaSubscription,
  usePendingApprovalAgentRunsQuery,
  usePendingApprovalStacksQuery,
  usePendingApprovalWorkbenchActivitiesQuery,
  usePendingReviewDevboxInstancesQuery,
} from 'generated/graphql'
import {
  createContext,
  ReactNode,
  use,
  useEffect,
  useMemo,
  useRef,
} from 'react'
import { mapExistingNodes } from 'utils/graphql'

const POLL_INTERVAL = 60 * 1000
// your devboxes waiting on you arrive over `devboxReviewDelta`; the poll only
// catches up what a dropped socket missed
const DEVBOX_POLL_INTERVAL = 5 * 60 * 1000

const ENDED: ReadonlySet<DevboxInstanceStatus> = new Set([
  DevboxInstanceStatus.Completed,
  DevboxInstanceStatus.Failed,
  DevboxInstanceStatus.Cancelled,
])

// whether a pushed instance belongs in the list: `devboxReviews` only lists
// live instances, so an ended one doesn't, whatever its last state
export const devboxWaitsOnYou = (instance: {
  status: DevboxInstanceStatus
  needsReview?: Nullable<boolean>
}) => !!instance.needsReview && !ENDED.has(instance.status)

type AwaitingReviewContextValue = {
  stacks: AwaitingReviewStackFragment[]
  agentRuns: AwaitingReviewAgentRunFragment[]
  activities: AwaitingReviewWorkbenchActivityFragment[]
  devboxes: AwaitingReviewDevboxInstanceFragment[]
  count: number
  loading: boolean
  error?: ApolloError
}

const AwaitingReviewContext = createContext<AwaitingReviewContextValue>({
  stacks: [],
  agentRuns: [],
  activities: [],
  devboxes: [],
  count: 0,
  loading: false,
})

export function useAwaitingReview() {
  return use(AwaitingReviewContext)
}

export function AwaitingReviewProvider({ children }: { children: ReactNode }) {
  const {
    data: stacksData,
    loading: stacksLoading,
    error: stacksError,
  } = usePendingApprovalStacksQuery({
    pollInterval: POLL_INTERVAL,
    fetchPolicy: 'cache-and-network',
  })

  const {
    data: agentRunsData,
    loading: agentRunsLoading,
    error: agentRunsError,
  } = usePendingApprovalAgentRunsQuery({
    pollInterval: POLL_INTERVAL,
    fetchPolicy: 'cache-and-network',
  })

  const {
    data: activitiesData,
    loading: activitiesLoading,
    error: activitiesError,
  } = usePendingApprovalWorkbenchActivitiesQuery({
    pollInterval: POLL_INTERVAL,
    fetchPolicy: 'cache-and-network',
  })

  const {
    data: devboxesData,
    loading: devboxesLoading,
    error: devboxesError,
    refetch: refetchDevboxes,
  } = usePendingReviewDevboxInstancesQuery({
    pollInterval: DEVBOX_POLL_INTERVAL,
    fetchPolicy: 'cache-and-network',
  })
  const devboxes = useMemo(
    () => mapExistingNodes(devboxesData?.devboxReviews),
    [devboxesData?.devboxReviews]
  )
  // every change to one of your instances comes through, so refetch only when
  // one starts or stops waiting on you
  const listed = useRef(new Set<string>())
  useEffect(() => {
    listed.current = new Set(devboxes.map(({ id }) => id))
  }, [devboxes])
  useDevboxReviewDeltaSubscription({
    // only read to decide on a refetch: deltas land out of order, and written
    // to the cache an older one's needsReview would overwrite a newer one on
    // the instance's status icon (instance views order them by updatedAt)
    fetchPolicy: 'no-cache',
    onData: ({ data }) => {
      const instance = data.data?.devboxReviewDelta?.payload
      if (
        instance &&
        devboxWaitsOnYou(instance) !== listed.current.has(instance.id)
      )
        refetchDevboxes()
    },
  })

  const stacks = useMemo(
    () => mapExistingNodes(stacksData?.infrastructureStacks),
    [stacksData?.infrastructureStacks]
  )

  const agentRuns = useMemo(
    () => mapExistingNodes(agentRunsData?.agentRuns),
    [agentRunsData?.agentRuns]
  )

  const activities = useMemo(
    () => mapExistingNodes(activitiesData?.workbenchJobActivities),
    [activitiesData?.workbenchJobActivities]
  )

  const value = useMemo(
    () => ({
      stacks,
      agentRuns,
      activities,
      devboxes,
      count:
        stacks.length + agentRuns.length + activities.length + devboxes.length,
      loading:
        stacksLoading ||
        agentRunsLoading ||
        activitiesLoading ||
        devboxesLoading,
      error: stacksError ?? agentRunsError ?? activitiesError ?? devboxesError,
    }),
    [
      stacks,
      agentRuns,
      activities,
      devboxes,
      stacksLoading,
      agentRunsLoading,
      activitiesLoading,
      devboxesLoading,
      stacksError,
      agentRunsError,
      activitiesError,
      devboxesError,
    ]
  )

  return <AwaitingReviewContext value={value}>{children}</AwaitingReviewContext>
}
