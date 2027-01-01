import { ApolloError, useApolloClient } from '@apollo/client'
import { Button, Flex } from '@pluralsh/design-system'
import { WelcomeHeader } from 'components/utils/WelcomeHeader'
import {
  useLoginInfoQuery,
  useMeQuery,
  User,
  useSignInMutation,
} from 'generated/graphql'
import { AcceptLoginDocument } from 'generated/graphql-documents'
import queryString from 'query-string'
import { RefObject, useEffect, useRef, useState } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { isValidEmail } from 'utils/email'

import { useTheme } from 'styled-components'

import {
  fetchToken,
  saveChallenge,
  startSession,
  wipeChallenge,
} from '../../helpers/auth'
import { localized } from '../../helpers/hostname'
import { LoginContextProvider } from '../contexts'

import { GqlError } from '../utils/Alert'
import { LabelledInput } from '../utils/LabelledInput'
import { FullPageLoadingIndicator } from '../utils/LoadingIndicator'

import { Body1P } from 'components/utils/typography/Text'
import { getLoginReturnPath, logoutWithReturnTo } from 'helpers/refreshToken'
import { LoginPortal } from './LoginPortal'

// 30 seconds
const POLL_INTERVAL = 30 * 1000
const ME_POLL_INTERVAL = 5 * 60 * 1000

const setInputFocus = (ref: RefObject<any>) => {
  requestAnimationFrame(() => {
    const node = ref.current

    if (!node) return
    if (typeof node.focus === 'function' && node.matches?.('input, textarea')) {
      node.focus()
      return
    }
    node.querySelector?.('input, textarea')?.focus()
  })
}

function LoginError({
  me,
  error,
}: {
  me: Nullable<User>
  error: ApolloError | undefined
}) {
  useEffect(() => {
    if (!error?.networkError && !me) {
      const to = setTimeout(() => logoutWithReturnTo(), 2000)

      return () => clearTimeout(to)
    }
  }, [error?.networkError, me])

  console.error('Login error:', error)

  return <FullPageLoadingIndicator />
}

export function EnsureLogin({ children }) {
  const { data, error, loading } = useMeQuery({
    pollInterval: ME_POLL_INTERVAL,
    errorPolicy: 'ignore',
  })

  const loginContextValue = data

  if (error || (!loading && (!data?.configuration || !data?.me))) {
    return (
      <LoginError
        me={data?.me}
        error={error}
      />
    )
  }

  if (!data?.configuration) return null

  return (
    <LoginContextProvider value={loginContextValue}>
      {children}
    </LoginContextProvider>
  )
}

function OIDCLogin({ oidcUri, external, oidcName }) {
  return (
    <LoginPortal>
      <Flex
        flexDirection="column"
        gap="xlarge"
      >
        <Flex
          flexDirection="column"
          gap="xsmall"
        >
          <WelcomeHeader />
          <Body1P
            $color="text-light"
            css={{ textAlign: 'center' }}
          >
            Connect to your Plural account for access to this Console.
          </Body1P>
        </Flex>
        <Button
          id="plrl-login"
          onClick={() => {
            window.location = oidcUri // needed for cases when console + oidc callback are on same fqdn
          }}
        >
          Log in with {external ? oidcName || 'OIDC' : 'Plural'}
        </Button>
      </Flex>
    </LoginPortal>
  )
}

export function handleOauthChallenge(client, challenge) {
  client
    .mutate({
      mutation: AcceptLoginDocument,
      variables: { challenge },
    })
    .then(
      ({
        data: {
          acceptLogin: { redirectTo },
        },
      }) => {
        window.location = redirectTo
      }
    )
    .catch((err) => {
      console.error(err)
      wipeChallenge()
    })
}

export default function Login() {
  const theme = useTheme()
  const navigate = useNavigate()
  const [form, setForm] = useState({ email: '', password: '' })
  const emailRef = useRef<any>(undefined)
  const location = useLocation()
  const client = useApolloClient()
  const jwt = fetchToken()
  const { login_challenge: challenge } = queryString.parse(location.search)

  useEffect(() => {
    wipeChallenge()
    if (challenge) saveChallenge(challenge)
    setInputFocus(emailRef)
  }, [challenge])

  useEffect(() => {
    if (jwt && challenge) {
      handleOauthChallenge(client, challenge)
    }
  }, [jwt, challenge, client])

  const { data } = useMeQuery()
  const { data: loginData, loading } = useLoginInfoQuery({
    variables: { redirect: localized('/oauth/callback') },
    pollInterval: POLL_INTERVAL,
  })

  const [loginMutation, { loading: loginMLoading, error: loginMError }] =
    useSignInMutation({
      variables: form,
      onCompleted: ({ signIn }) => {
        startSession(signIn ?? {})
        navigate(getLoginReturnPath())
      },
      onError: console.error,
    })

  useEffect(() => {
    if (!loginMError && data?.me) navigate(getLoginReturnPath())
  }, [loginMError, data?.me, navigate])

  if (loading) return <FullPageLoadingIndicator />

  if (loginData?.loginInfo?.oidcUri) {
    return (
      <OIDCLogin
        oidcUri={loginData.loginInfo.oidcUri}
        external={loginData.loginInfo.external}
        oidcName={loginData.loginInfo.oidcName}
      />
    )
  }

  const disabled = form.password.length === 0 || !isValidEmail(form.email)
  const onSubmit = (e) => {
    e.preventDefault()
    if (disabled) {
      return
    }
    loginMutation()
  }
  const passwordErrorMsg =
    loginMError?.message === 'invalid password' ? 'Invalid password' : undefined
  const loginError = !passwordErrorMsg && loginMError

  return (
    <LoginPortal>
      <WelcomeHeader marginBottom="xlarge" />
      <form onSubmit={onSubmit}>
        <div
          css={{
            display: 'flex',
            flexDirection: 'column',
            marginBottom: '0.625rem',
            gap: theme.spacing.xsmall,
          }}
        >
          {loginMError && (
            <div css={{ marginBottom: theme.spacing.large }}>
              <GqlError
                header="Login failed"
                error={loginError}
              />
            </div>
          )}
          <Flex
            flexDirection="column"
            gap="small"
            marginBottom={theme.spacing.small}
          >
            <LabelledInput
              ref={emailRef}
              label="Email address"
              value={form.email}
              onChange={(email) => setForm({ ...form, email })}
              placeholder="Enter email address"
            />
            <LabelledInput
              label="Password"
              type="password"
              hint={passwordErrorMsg}
              error={!!passwordErrorMsg}
              value={form.password}
              onChange={(password) => setForm({ ...form, password })}
              placeholder="Enter password"
            />
          </Flex>
          <Button
            type="submit"
            loading={loginMLoading}
            disabled={disabled}
          >
            Log in
          </Button>
        </div>
      </form>
    </LoginPortal>
  )
}
