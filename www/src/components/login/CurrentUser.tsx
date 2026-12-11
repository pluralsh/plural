import { useQuery } from '@apollo/client'
import { Navigate } from 'react-router-dom'

import { ConsoleInstancesContextProvider } from '../../contexts/ConsoleInstancesContext'

import { CurrentUserContextProvider } from '../../contexts/CurrentUserContext'
import PluralConfigurationContext from '../../contexts/PluralConfigurationContext'
import {
  MeQuery,
  useMeQuery,
  useSubscriptionQuery,
} from '../../generated/graphql'
import {
  setPreviousUserData,
  setRefreshToken,
  setToken,
  wipeRefreshToken,
  wipeToken,
} from '../../helpers/authentication'
import { useNotificationSubscription } from '../../hooks/useNotificationSubscription'
import BillingPlatformPlansProvider from '../account/billing/BillingPlatformPlansProvider'
import BillingSubscriptionProvider from '../account/billing/BillingSubscriptionProvider'
import { PLATFORM_PLANS_QUERY } from '../account/billing/queries'
import { AuthGate } from '../mfa/AuthGate'
import LoadingIndicator from '../utils/LoadingIndicator'
import { getLoginUrlWithReturn } from 'components/users/utils'

export function handlePreviousUserClick({ jwt, refreshToken }: any) {
  setToken(jwt)
  if (refreshToken) setRefreshToken(refreshToken)
  setPreviousUserData(null)
  window.location.reload()
}

export function PluralProvider({ children }: any) {
  const { loading, error, data, refetch } = useMeQuery({
    fetchPolicy: 'network-only',
    pollInterval: 60_000,
  })

  if (!data && loading) return <LoadingIndicator />

  if (error || !data?.me?.id) {
    wipeToken()
    wipeRefreshToken()

    return <Navigate to={getLoginUrlWithReturn()} />
  }

  // The api rejects everything but `me` for a gated session, so the rest of the app must not mount at all.
  if (data.me.gate)
    return (
      <AuthGate
        gate={data.me.gate}
        email={data.me.email}
        refetch={() => {
          refetch()
        }}
      />
    )

  return <PluralShell data={data}>{children}</PluralShell>
}

function PluralShell({ data, children }: { data: MeQuery; children: any }) {
  // Below queries were extracted from providers to use less loading animations.
  // This should be handled by parent Suspense element once Apollo Client will support it.
  //
  // See:
  // - https://react.dev/reference/react/Suspense
  // - https://github.com/apollographql/apollo-client/issues/9627
  // - https://github.com/apollographql/apollo-client/issues/10231
  const {
    data: platformPlansData,
    loading: platformPlansLoading,
    error: platformPlansError,
  } = useQuery(PLATFORM_PLANS_QUERY)

  const { data: subscriptionData, refetch: subscriptionRefetch } =
    useSubscriptionQuery({
      errorPolicy: 'all',
      fetchPolicy: 'network-only',
      pollInterval: 60_000,
    })

  useNotificationSubscription()

  if (!platformPlansData && platformPlansLoading) return <LoadingIndicator />

  const { configuration } = data

  return (
    <PluralConfigurationContext.Provider value={configuration}>
      <CurrentUserContextProvider value={data.me}>
        <BillingPlatformPlansProvider
          data={platformPlansData}
          error={platformPlansError}
        >
          <BillingSubscriptionProvider
            data={subscriptionData}
            refetch={subscriptionRefetch}
          >
            <ConsoleInstancesContextProvider>
              {children}
            </ConsoleInstancesContextProvider>
          </BillingSubscriptionProvider>
        </BillingPlatformPlansProvider>
      </CurrentUserContextProvider>
    </PluralConfigurationContext.Provider>
  )
}
