import { Button, Flex } from '@pluralsh/design-system'
import { useEffect } from 'react'
import { useNavigate } from 'react-router-dom'
import { useTheme } from 'styled-components'

import {
  DeviceLoginRequestQuery,
  useApproveDeviceLoginMutation,
  useDeviceLoginRequestQuery,
} from '../../generated/graphql'
import { fetchToken } from '../../helpers/authentication'
import { PLURAL_MARK_WHITE } from '../constants'
import { Alert, AlertStatus, GqlError } from '../utils/Alert'
import LoadingIndicator from '../utils/LoadingIndicator'
import { Body2P, Subtitle1H1 } from '../utils/Typography'

import { finishedDeviceLogin } from './DeviceLoginNotif'
import { LoginPortal } from './LoginPortal'
import { getDeviceToken, wipeDeviceToken } from './utils'

function requestedFrom({
  city,
  country,
  ip,
}: NonNullable<DeviceLoginRequestQuery['deviceLoginRequest']>) {
  const place = [city, country].filter(Boolean).join(', ')

  if (place && ip) return `${place} (${ip})`

  return place || ip || 'an unknown location'
}

export function DeviceLoginApproval() {
  const theme = useTheme()
  const navigate = useNavigate()
  const jwt = fetchToken()
  const deviceToken = getDeviceToken() ?? ''

  useEffect(() => {
    if (!jwt) {
      navigate(
        deviceToken
          ? `/login?deviceToken=${encodeURIComponent(deviceToken)}`
          : '/login'
      )
    }
  }, [jwt, deviceToken, navigate])

  const { data, loading, error } = useDeviceLoginRequestQuery({
    variables: { deviceToken },
    skip: !jwt || !deviceToken,
    fetchPolicy: 'network-only',
  })

  const [approve, { loading: approving, error: approveError }] =
    useApproveDeviceLoginMutation({
      variables: { deviceToken },
      onCompleted: () => {
        finishedDeviceLogin()
        navigate('/')
      },
    })

  const deny = () => {
    wipeDeviceToken()
    navigate('/')
  }

  if (!jwt || loading) return <LoadingIndicator />

  const request = data?.deviceLoginRequest

  return (
    <LoginPortal>
      <Flex
        direction="column"
        gap="medium"
      >
        <Flex
          direction="column"
          gap="xsmall"
          align="center"
        >
          <img
            src={PLURAL_MARK_WHITE}
            width="45px"
          />
          <Subtitle1H1 as="p">Approve device login</Subtitle1H1>
        </Flex>
        {(!deviceToken || error || !request) && (
          <Alert
            status={AlertStatus.ERROR}
            header="This device login is no longer valid"
            description="Device logins expire after 10 minutes and can only be approved once. Run `plural login` again to get a new link."
          />
        )}
        {request && (
          <>
            <Body2P>
              A device is asking for access to your Plural account. It was
              requested from <b>{requestedFrom(request)}</b>.
            </Body2P>
            <Body2P $color="text-light">
              Only approve this if you just ran <code>plural login</code>{' '}
              yourself. Anyone who sent you this link would get full access to
              your account.
            </Body2P>
            {approveError && (
              <GqlError
                error={approveError}
                header="Could not approve this device"
              />
            )}
            <Flex gap="small">
              <Button
                secondary
                width="100%"
                onClick={deny}
              >
                Deny
              </Button>
              <Button
                width="100%"
                loading={approving}
                onClick={() => approve()}
              >
                Approve
              </Button>
            </Flex>
          </>
        )}
        {!request && (
          <Button
            secondary
            css={{ marginTop: theme.spacing.small }}
            onClick={deny}
          >
            Back to Plural
          </Button>
        )}
      </Flex>
    </LoginPortal>
  )
}
