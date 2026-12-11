import { useApolloClient } from '@apollo/client'
import { Button, Divider, Flex, LoadingSpinner } from '@pluralsh/design-system'
import queryString from 'query-string'
import {
  RefObject,
  createElement,
  useCallback,
  useEffect,
  useRef,
  useState,
} from 'react'
import {
  GoogleReCaptchaProvider,
  useGoogleReCaptcha,
} from 'react-google-recaptcha-v3'
import { useLocation, useNavigate, useParams } from 'react-router-dom'
import styled, { useTheme } from 'styled-components'

import {
  AcceptLoginDocument,
  LoginMethod,
  MfaLoginChallengeFragment,
  useCompleteLoginMutation,
  useLoginMethodLazyQuery,
  useStartLoginMutation,
  useOauthUrlsQuery,
  usePasswordlessLoginMutation,
} from '../../generated/graphql'

import { WelcomeHeader } from '../utils/WelcomeHeader'

import { fetchToken, setAuthFromUser } from '../../helpers/authentication'
import { authlessClient } from '../../helpers/authlessClient'
import { host } from '../../helpers/hostname'
import { PLURAL_MARK_WHITE } from '../constants'
import { Alert, AlertStatus, GqlError } from '../utils/Alert'
import {
  Body2P,
  InlineLinkButtonSC,
  InlineLinkSC,
  Subtitle1H1,
} from '../utils/Typography'

import { getLocalReturnUrl } from './utils'
import { isValidEmail } from '../../utils/email'

import { MfaProofForm } from '../mfa/MfaProofForm'

import { LabelledInput } from './LabelledInput'
import { LOGIN_BREAKPOINT, LoginPortal } from './LoginPortal'
import {
  DEVICE_LOGIN_PATH,
  METHOD_ICONS,
  saveChallenge,
  saveDeviceToken,
  wipeChallenge,
  wipeDeviceToken,
} from './utils'

// Requires a click rather than logging in on page load, so link scanners in mail
// clients can't consume the single-use token before the user does.
export function PasswordlessLogin() {
  const { token } = useParams()
  const navigate = useNavigate()
  const [mutation, { error, loading, data }] = usePasswordlessLoginMutation({
    client: authlessClient,
    variables: { token: token ?? '' },
    onCompleted: ({ passwordlessLogin }) => setAuthFromUser(passwordlessLogin),
  })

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
          <Subtitle1H1 as="p">Passwordless Login</Subtitle1H1>
        </Flex>
        {error && (
          <GqlError
            error={error}
            header="Error validating login"
          />
        )}
        {data ? (
          <>
            <Alert
              status={AlertStatus.SUCCESS}
              header="You're now logged in!"
              description="The tab you started logging in from will continue automatically, or you can continue here."
            />
            <Button onClick={() => navigate('/')}>Continue to Plural</Button>
          </>
        ) : (
          <>
            <Body2P $color="text-light">
              This logs in this browser. If you didn&apos;t just request a login
              link, close this page.
            </Body2P>
            <Button
              loading={loading}
              disabled={!!error}
              onClick={() => mutation().catch(() => undefined)}
            >
              Log in to Plural
            </Button>
          </>
        )}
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

// The emailed link logs in whichever tab opens it. Auth lives in localStorage,
// so this tab picks the session up once the user opens the link in this browser.
function PasswordlessPending({ onLogin }: { onLogin: () => void }) {
  const [success, setSuccess] = useState(false)

  useEffect(() => {
    const check = () => {
      if (!fetchToken()) return
      setSuccess(true)
      onLogin()
    }
    const interval = setInterval(check, 1000)

    window.addEventListener('storage', check)

    return () => {
      clearInterval(interval)
      window.removeEventListener('storage', check)
    }
  }, [onLogin])

  if (success) {
    return (
      <Alert
        status={AlertStatus.SUCCESS}
        header="Login Verified!"
        description="we'll redirect you to the app shortly"
      />
    )
  }

  return (
    <Alert
      status={AlertStatus.SUCCESS}
      header="Check your email!"
      description="Open the link we emailed you in this browser to log in. It expires in 15 minutes."
    />
  )
}

const sortOrder = ['GITHUB', 'GITLAB', 'GOOGLE']

function sortOauthUrls(a, b) {
  return sortOrder.indexOf(a.provider) - sortOrder.indexOf(b.provider)
}

export function OAuthOptions({ oauthUrls }: any) {
  const theme = useTheme()

  return (
    <div css={{ marginBottom: theme.spacing.medium }}>
      {oauthUrls && (
        <>
          <Divider
            text="Or continue with"
            color="text-xlight"
            backgroundColor="border"
            marginTop="large"
            marginBottom="large"
          />
          <OAuthGridSC>
            {[...oauthUrls].sort(sortOauthUrls).map((url) => (
              <OAuthOption
                key={url.provider}
                url={url}
              />
            ))}
          </OAuthGridSC>
        </>
      )}
    </div>
  )
}

type LoginState =
  | 'Initial'
  | 'CheckEmail'
  | 'CheckingEmail'
  | 'PwdLogin_CheckingPwd'
  | 'PwdLogin'
  | 'MfaLogin'
  | 'PasswordlessLogin'
  | 'Signup'

const State = {
  Initial: 'Initial',
  CheckEmail: 'CheckEmail',
  CheckingEmail: 'CheckingEmail',
  PwdLogin: 'PwdLogin',
  MfaLogin: 'MfaLogin',
  PwdLogin_CheckingPwd: 'PwdLogin_CheckingPwd',
  PasswordlessLogin: 'PasswordlessLogin',
  Signup: 'Signup',
} as const satisfies Record<LoginState, LoginState>

const setInputFocus = (ref: RefObject<any>) => {
  requestAnimationFrame(() => {
    ref.current?.querySelector('input')?.focus()
  })
}

export function Login() {
  return (
    <GoogleReCaptchaProvider
      reCaptchaKey="6LcKLkQqAAAAABfRRfhQGp3c0rcytvDzcx8cddcq"
      language="en"
    >
      <LoginInternal />
    </GoogleReCaptchaProvider>
  )
}

function LoginInternal() {
  const theme = useTheme()
  const navigate = useNavigate()
  const [state, setState] = useState<LoginState>(State.Initial)
  const prevState = useRef<LoginState>(State.Initial)
  const client = useApolloClient()
  const location = useLocation()
  const jwt = fetchToken()
  const [ran, setRan] = useState(false)
  const { login_challenge: challenge, deviceToken } = queryString.parse(
    location.search
  )
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const passwordRef = useRef<HTMLDivElement>(null)
  const emailRef = useRef<HTMLDivElement>(null)

  const { executeRecaptcha } = useGoogleReCaptcha()
  const [isVerifyingCaptcha, setIsVerifyingCaptcha] = useState(false)
  const [captchaError, setCaptchaError] = useState<string>()
  const handleReCaptchaVerify = useCallback(async () => {
    if (!executeRecaptcha) {
      setCaptchaError('reCAPTCHA is still loading. Please try again.')

      return undefined
    }

    setIsVerifyingCaptcha(true)
    setCaptchaError(undefined)

    try {
      return await executeRecaptcha('login')
    } catch (_) {
      setCaptchaError('Unable to verify reCAPTCHA. Please try again.')

      return undefined
    } finally {
      setIsVerifyingCaptcha(false)
    }
  }, [executeRecaptcha])

  useEffect(() => {
    setInputFocus(emailRef)
  }, [])

  const [
    loginMethodQuery,
    {
      data: loginMethodData,
      loading: loginMethodLoading,
      error: loginMethodError,
    },
  ] = useLoginMethodLazyQuery({ client: authlessClient })
  const getLoginMethod = useCallback(() => {
    loginMethodQuery({
      variables: { email, host: host() },
    })
  }, [email, loginMethodQuery])

  const completeLogin = useCallback(() => {
    if (typeof deviceToken === 'string') {
      navigate(DEVICE_LOGIN_PATH)
    } else if (challenge) {
      handleOauthChallenge(client, challenge)
    } else {
      navigate(getLocalReturnUrl())
    }
  }, [challenge, client, deviceToken, navigate])

  const [mfaChallenge, setMfaChallenge] = useState<MfaLoginChallengeFragment>()

  // second step of the login, answers the challenge opened by startLogin
  const [
    completeLoginMutation,
    { loading: completeLoading, error: completeError },
  ] = useCompleteLoginMutation({
    client: authlessClient,
    onCompleted: ({ completeLogin: user }) => {
      setAuthFromUser(user)
      completeLogin()
    },
  })

  // first step, checks the password.  Users without mfa devices finish immediately, everyone else answers a challenge.
  const [loginMutation, { loading: loginMLoading, error: loginMError }] =
    useStartLoginMutation({
      client: authlessClient,
      onCompleted: ({ startLogin }) => {
        if (!startLogin) return
        if (startLogin.devices.length === 0) {
          completeLoginMutation({
            variables: { challengeId: startLogin.id },
          }).catch(() => undefined)
        } else {
          setMfaChallenge(startLogin)
          setState(State.MfaLogin)
        }
      },
    })

  useEffect(() => {
    if (state !== prevState.current) {
      switch (state) {
        case State.Initial:
          setInputFocus(emailRef)
          break
        case State.CheckEmail:
          getLoginMethod()
          setState(State.CheckingEmail)
          break
        case State.PwdLogin:
          setInputFocus(passwordRef)
          break
        default:
          break
      }
    }
    prevState.current = state
  }, [getLoginMethod, state])

  useEffect(() => {
    if (state === State.Signup) {
      navigate('/signup', { state: { email } })
    }
  })

  useEffect(() => {
    if (
      state === State.PwdLogin_CheckingPwd &&
      (loginMError || completeError)
    ) {
      setState(State.PwdLogin)
      setPassword('')
    }
  }, [loginMError, completeError, state])
  const passwordErrorMsg =
    loginMError?.message === 'invalid password' ? 'Invalid password' : undefined
  const loginError =
    !passwordErrorMsg &&
    (loginMError || (state !== State.MfaLogin && completeError))

  useEffect(() => {
    if (
      !loginMethodLoading &&
      loginMethodData &&
      state === State.CheckingEmail
    ) {
      const loginMethod = loginMethodData?.loginMethod?.loginMethod

      if (!loginMethod) {
        setState(State.Signup)
      } else if (loginMethod === LoginMethod.Password) {
        setState(State.PwdLogin)
      } else if (loginMethod === LoginMethod.Passwordless) {
        setState(State.PasswordlessLogin)
      }
    }
  }, [loginMethodData, loginMethodLoading, state])

  useEffect(() => {
    wipeChallenge()
    wipeDeviceToken()

    if (challenge) saveChallenge(challenge)
    if (typeof deviceToken === 'string') saveDeviceToken(deviceToken)

    if (loginMethodData?.loginMethod?.authorizeUrl) {
      window.location = loginMethodData.loginMethod.authorizeUrl as any
    }
  }, [loginMethodData, challenge, deviceToken])

  useEffect(() => {
    if (jwt && challenge && !ran) {
      setRan(true)
      handleOauthChallenge(client, challenge)
    } else if (jwt && typeof deviceToken === 'string') {
      navigate(DEVICE_LOGIN_PATH)
    } else if (!deviceToken && !challenge && jwt) {
      navigate(getLocalReturnUrl())
    }
  }, [challenge, deviceToken, navigate, client, jwt, ran, setRan])

  useEffect(() => {
    if (state === State.CheckingEmail && loginMethodError) {
      setState(State.Signup)
    }
  }, [loginMethodError, state])

  const { data: oAuthData } = useOauthUrlsQuery({
    client: authlessClient,
    variables: { host: host() },
  })

  const isPasswordLogin =
    state === State.PwdLogin || state === State.PwdLogin_CheckingPwd
  const disableSubmit = isPasswordLogin
    ? password.length === 0 || isVerifyingCaptcha || !executeRecaptcha
    : !isValidEmail(email)
  const hintMessage = captchaError
    ? captchaError
    : isPasswordLogin && !executeRecaptcha
      ? 'Loading reCAPTCHA...'
      : undefined
  const passwordHint = passwordErrorMsg || hintMessage
  const passwordError = !!passwordErrorMsg || !!captchaError

  const submitPasswordLogin = useCallback(async () => {
    const captcha = await handleReCaptchaVerify()
    if (!captcha) return

    setState(State.PwdLogin_CheckingPwd)
    loginMutation({
      variables: { email, password, captcha },
    }).catch(() => undefined)
  }, [email, handleReCaptchaVerify, loginMutation, password, setState])

  const onSubmit = useCallback(
    (e) => {
      e.preventDefault()
      if (disableSubmit) {
        return
      }
      switch (state) {
        case State.PwdLogin:
          submitPasswordLogin()
          break
        case State.Initial:
          setState(State.CheckEmail)
          break
        default:
          break
      }
    },
    [disableSubmit, state, submitPasswordLogin]
  )

  const loading =
    loginMethodLoading || loginMLoading || completeLoading || isVerifyingCaptcha

  // This is to ensure that if both login token and login challenge are
  // available, user will not see the login view while oauth challenge
  // and redirect to the oauth consent happen.
  if (jwt && challenge) {
    return (
      <Flex
        grow={1}
        justify="center"
        align="center"
      >
        <LoadingSpinner />
      </Flex>
    )
  }

  return (
    <LoginPortal>
      <div>
        <div css={{ marginBottom: theme.spacing.xlarge }}>
          <WelcomeHeader />
        </div>
        {state === State.PasswordlessLogin && (
          <div>
            <PasswordlessPending onLogin={completeLogin} />
          </div>
        )}
        {state === State.MfaLogin && mfaChallenge && (
          <Flex
            direction="column"
            gap="medium"
          >
            <Subtitle1H1 as="p">Two-factor authentication</Subtitle1H1>
            <MfaProofForm
              challenge={mfaChallenge}
              loading={completeLoading}
              error={completeError}
              onSubmit={(proof) =>
                completeLoginMutation({
                  variables: { challengeId: mfaChallenge.id, proof },
                }).catch(() => undefined)
              }
            />
            <InlineLinkButtonSC
              type="button"
              onClick={() => {
                setPassword('')
                setMfaChallenge(undefined)
                setState(State.PwdLogin)
              }}
            >
              start over
            </InlineLinkButtonSC>
          </Flex>
        )}
        {state !== State.PasswordlessLogin && state !== State.MfaLogin && (
          <>
            <form onSubmit={onSubmit}>
              {loginError && (
                <div css={{ marginBottom: theme.spacing.medium }}>
                  <GqlError
                    error={loginError}
                    header="Login Failed"
                  />
                </div>
              )}
              <LabelledInput
                ref={emailRef}
                label="Email address"
                value={email}
                onChange={isPasswordLogin ? undefined : setEmail}
                disabled={isPasswordLogin}
                placeholder="Enter email address"
                caption={
                  isPasswordLogin ? (
                    <InlineLinkButtonSC
                      type="button"
                      onClick={() => {
                        setEmail('')
                        setState(State.Initial)
                      }}
                    >
                      change email
                    </InlineLinkButtonSC>
                  ) : null
                }
              />
              {state === State.PwdLogin && (
                <LabelledInput
                  ref={passwordRef}
                  label="Password"
                  type="password"
                  caption={
                    <InlineLinkSC
                      to="/password-reset"
                      onClick={(e) => {
                        e.preventDefault()
                        navigate('/password-reset', { state: { email } })
                      }}
                    >
                      forgot your password?
                    </InlineLinkSC>
                  }
                  hint={passwordHint}
                  error={passwordError}
                  value={password}
                  onChange={setPassword}
                  placeholder="Enter password"
                />
              )}
              <Button
                type="submit"
                width="100%"
                loading={loading}
                disabled={disableSubmit}
              >
                {isPasswordLogin ? 'Log in' : 'Continue'}
              </Button>
            </form>
            {!deviceToken && <OAuthOptions oauthUrls={oAuthData?.oauthUrls} />}
            <Body2P
              $color="text-light"
              css={{ textAlign: 'center' }}
            >
              Don&apos;t have an account?{' '}
              <InlineLinkSC
                to="/signup"
                state={{ email }}
              >
                Sign up for Plural
              </InlineLinkSC>
            </Body2P>
          </>
        )}
      </div>
    </LoginPortal>
  )
}

const providerToName = {
  github: 'GitHub',
  google: 'Google',
  gitlab: 'GitLab',
}

const OAuthGridSC = styled.div(({ theme }) => ({
  display: 'grid',
  gap: theme.spacing.small,
  [LOGIN_BREAKPOINT]: {
    gridAutoFlow: 'column',
    gridAutoColumns: 'minmax(0, 1fr)',
  },
}))

function OAuthOption({ url: { authorizeUrl, provider } }: any) {
  const icon = METHOD_ICONS[provider]

  provider = provider.toLowerCase()

  return (
    <Button
      data-phid={`signup-${provider}`}
      width="100%"
      height={44}
      secondary
      as="a"
      href={authorizeUrl}
      startIcon={createElement(icon, { size: 20, fullColor: true })}
    >
      {providerToName[provider]}
    </Button>
  )
}
