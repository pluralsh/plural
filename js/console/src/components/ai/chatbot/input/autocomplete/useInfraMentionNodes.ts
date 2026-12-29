import { useThrottle } from 'components/hooks/useThrottle'
import {
  ServiceDeploymentsRowFragment,
  StackTinyFragment,
  useServiceDeploymentsQuery,
  useStacksQuery,
} from 'generated/graphql'
import { useMemo } from 'react'
import { mapExistingNodes } from 'utils/graphql'

export const MAX_MENTIONS_PER_KIND = 8
const QUERY_THROTTLE_MS = 200

// the services and stacks matching a mention's query, shared by the workbench
// `@` picker and the devbox `@>` one so both hit the same cached queries
export function useInfraMentionNodes({
  query,
  services: wantsServices,
  stacks: wantsStacks,
  flowId,
}: {
  query: string
  services: boolean
  stacks: boolean
  flowId?: Nullable<string>
}): {
  services: ServiceDeploymentsRowFragment[]
  stacks: (StackTinyFragment & { id: string })[]
  servicesLoading: boolean
  stacksLoading: boolean
} {
  const throttled = useThrottle(query, QUERY_THROTTLE_MS)
  const variables = { q: throttled || undefined, first: MAX_MENTIONS_PER_KIND }

  const {
    data: svcCur,
    previousData: svcPrev,
    loading: servicesLoading,
  } = useServiceDeploymentsQuery({
    variables: { ...variables, flowId: flowId || undefined },
    skip: !wantsServices,
    fetchPolicy: 'cache-and-network',
  })
  const serviceData = svcCur || svcPrev

  const {
    data: stkCur,
    previousData: stkPrev,
    loading: stacksLoading,
  } = useStacksQuery({
    variables,
    skip: !wantsStacks,
    fetchPolicy: 'cache-and-network',
  })
  const stackData = stkCur || stkPrev

  const services = useMemo(
    () =>
      wantsServices
        ? mapExistingNodes(serviceData?.serviceDeployments).filter(
            (n) => !!n.id
          )
        : [],
    [serviceData, wantsServices]
  )
  const stacks = useMemo(
    () =>
      wantsStacks
        ? mapExistingNodes(stackData?.infrastructureStacks).filter(
            (n): n is typeof n & { id: string } => !!n.id
          )
        : [],
    [stackData, wantsStacks]
  )

  return { services, stacks, servicesLoading, stacksLoading }
}
