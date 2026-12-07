import { useEffect } from 'react'
import { useApolloClient, useMutation } from '@apollo/client'
import { Flex } from '@pluralsh/design-system'
import { useLocation, useNavigate, useParams } from 'react-router-dom'
import qs from 'query-string'

import { setAuthFromUser } from '../../helpers/authentication'
import { authlessClient } from '../../helpers/authlessClient'
import { host } from '../../helpers/hostname'
import { GqlError } from '../utils/Alert'
import LoadingIndicator from '../utils/LoadingIndicator'

import { handleOauthChallenge } from './MagicLogin'
import { OAUTH_CALLBACK } from './queries'
import { DEVICE_LOGIN_PATH, getChallenge, getDeviceToken } from './utils'
import { getLocalReturnUrl } from './utils'

export function OAuthCallback() {
  const navigate = useNavigate()
  const location = useLocation()
  const client = useApolloClient()
  const { service } = useParams()
  const { code } = qs.parse(location.search)

  const [mutation, { error, loading }] = useMutation(OAUTH_CALLBACK, {
    client: authlessClient,
    variables: {
      code,
      host: host(),
      provider: service?.toUpperCase(),
    },
    onCompleted: ({ oauthCallback }) => {
      setAuthFromUser(oauthCallback)
      const challenge = getChallenge()

      if (getDeviceToken()) {
        navigate(DEVICE_LOGIN_PATH)
      } else if (challenge) {
        handleOauthChallenge(client, challenge)
      } else {
        navigate(getLocalReturnUrl())
      }
    },
  })

  useEffect(() => {
    mutation()
  }, [mutation])

  if (loading) return <LoadingIndicator />

  return error ? (
    <Flex
      direction="column"
      height="100vh"
      width="100vw"
      align="center"
      justify="center"
    >
      <GqlError
        error={error}
        header="Failed to log in"
      />
    </Flex>
  ) : null
}
