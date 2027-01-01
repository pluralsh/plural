import { Button, Callout } from '@pluralsh/design-system'
import qs from 'query-string'
import { useEffect, useRef } from 'react'
import { useLocation } from 'react-router'
import { useNavigate } from 'react-router-dom'
import { useTheme } from 'styled-components'

import { GqlError } from 'components/utils/Alert'
import { FullPageLoadingIndicator } from 'components/utils/LoadingIndicator'

import { getChallenge, startSession } from '../../helpers/auth'
import { localized } from '../../helpers/hostname'

import { useApolloClient } from '@apollo/client'
import {
  OauthCallbackMutationVariables,
  useOauthCallbackMutation,
} from 'generated/graphql'
import { getLoginReturnPath } from 'helpers/refreshToken'
import { getPendingSudoLogin } from 'helpers/sudoLogin'
import { handleOauthChallenge } from './Login'
import { LoginPortal } from './LoginPortal'
import { SudoCallback } from './SudoCallback'

function OAuthError({ error: { error, error_description: description } }: any) {
  return (
    <LoginPortal>
      <Callout
        severity="danger"
        title={error}
      >
        {description ||
          'You cannot log into this console instance, make sure your Plural user was added to its OIDC provider'}{' '}
      </Callout>
    </LoginPortal>
  )
}

export function OAuthCallback() {
  const location = useLocation()
  const { state } = qs.parse(location.search)
  // a sudo login (see helpers/sudoLogin) comes back through this same callback, told apart by the state it saved
  const sudoLogin = getPendingSudoLogin(
    typeof state === 'string' ? state : null
  )

  return sudoLogin ? (
    <SudoCallback
      login={sudoLogin}
      state={state as string}
    />
  ) : (
    <LoginCallback />
  )
}

function LoginCallback() {
  const location = useLocation()
  const navigate = useNavigate()
  const theme = useTheme()
  const client = useApolloClient()
  const { code, state, ...oauthError } = qs.parse(location.search)

  const prevCode = useRef<any>(undefined)
  const [mutation, { error, loading }] = useOauthCallbackMutation({
    variables: {
      code,
      state,
      redirect: localized('/oauth/callback'),
    } as OauthCallbackMutationVariables,
    onCompleted: (result) => {
      startSession(result?.oauthCallback ?? {})

      const challenge = getChallenge()
      if (challenge) {
        handleOauthChallenge(client, challenge)
        return
      }

      navigate(getLoginReturnPath())
    },
  })

  useEffect(() => {
    if (code !== prevCode.current) {
      mutation()
      prevCode.current = code
    }
  }, [code, mutation])

  if (!code) return <OAuthError error={oauthError} />

  if (loading) return <FullPageLoadingIndicator />

  return error ? (
    <div
      css={{
        display: 'flex',
        flexDirection: 'column',
        height: '100vh',
        width: '100vw',
        alignItems: 'center',
        justifyContent: 'center',
        gap: theme.spacing.medium,
      }}
    >
      <GqlError
        error={error}
        header="Failed to log in"
      />
      {error && (
        <Button
          onClick={() => {
            navigate('/login')
          }}
        >
          Go to login page
        </Button>
      )}
    </div>
  ) : null
}
