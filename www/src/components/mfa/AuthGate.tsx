import { Button, Flex } from '@pluralsh/design-system'
import { ReactNode, useEffect } from 'react'

import {
  AuthGate as Gate,
  useCompleteLoginMutation,
  useLogoutMutation,
  useMfaChallengeQuery,
  useResendEmailVerificationMutation,
} from '../../generated/graphql'
import { setAuthFromUser } from '../../helpers/authentication'
import { authlessClient } from '../../helpers/authlessClient'
import { clearLocalStorage } from '../../helpers/localStorage'
import { LoginPortal } from '../users/LoginPortal'
import { Alert, AlertStatus, GqlError } from '../utils/Alert'
import LoadingIndicator from '../utils/LoadingIndicator'
import { Body2P, Subtitle1H1 } from '../utils/Typography'

import { MfaEnroll } from './MfaEnroll'
import { MfaProofForm } from './MfaProofForm'

type GateProps = { email: string; refetch: () => void }

function GateLayout({
  title,
  children,
}: {
  title: string
  children: ReactNode
}) {
  const [logout] = useLogoutMutation()

  return (
    <LoginPortal>
      <Flex
        direction="column"
        gap="large"
      >
        <Subtitle1H1>{title}</Subtitle1H1>
        {children}
        <Button
          tertiary
          onClick={() =>
            logout()
              .catch(() => undefined)
              .finally(() => {
                clearLocalStorage()
                ;(window as Window).location = '/'
              })
          }
        >
          Log out
        </Button>
      </Flex>
    </LoginPortal>
  )
}

function VerifyEmail({ email, refetch }: GateProps) {
  const [resend, { loading, data, error }] =
    useResendEmailVerificationMutation()

  // pick up the verification as soon as it happens, eg when the link is opened in another tab
  useEffect(() => {
    const interval = setInterval(refetch, 5_000)

    return () => clearInterval(interval)
  }, [refetch])

  return (
    <GateLayout title="Verify your email">
      <Body2P $color="text-light">
        We sent a verification link to <strong>{email}</strong>. Open it to
        continue, this page updates automatically once your email is verified.
      </Body2P>
      {error && (
        <GqlError
          error={error}
          header="Could not resend email"
        />
      )}
      {data?.resendEmailVerification && (
        <Alert
          status={AlertStatus.SUCCESS}
          header="Verification email sent"
          description="Check your inbox, and your spam folder."
        />
      )}
      <Button
        loading={loading}
        onClick={() => resend().catch(() => undefined)}
      >
        Resend verification email
      </Button>
      <Button
        secondary
        onClick={refetch}
      >
        I&apos;ve verified my email
      </Button>
    </GateLayout>
  )
}

function SetupMfa({ refetch }: GateProps) {
  return (
    <GateLayout title="Set up multi-factor authentication">
      <Body2P $color="text-light">
        Your account requires a second factor. Register an authenticator app or
        security key to continue.
      </Body2P>
      <MfaEnroll onDone={refetch} />
    </GateLayout>
  )
}

function ChallengeMfa() {
  const {
    data,
    error: queryError,
    refetch,
  } = useMfaChallengeQuery({ fetchPolicy: 'no-cache' })
  const [complete, { loading, error, reset }] = useCompleteLoginMutation({
    client: authlessClient,
    onCompleted: ({ completeLogin }) => {
      setAuthFromUser(completeLogin)
      window.location.reload()
    },
  })
  const challenge = data?.mfaChallenge

  return (
    <GateLayout title="Verify it's you">
      {queryError && (
        <GqlError
          error={queryError}
          header="Could not start verification"
        />
      )}
      {!challenge && !queryError && <LoadingIndicator />}
      {challenge && (
        <MfaProofForm
          challenge={challenge}
          loading={loading}
          error={error}
          onSubmit={(proof) =>
            complete({
              variables: { challengeId: challenge.id, proof },
            }).catch(() => undefined)
          }
        />
      )}
      {/* challenges expire and are burned after repeated failures, so always allow starting a fresh one */}
      <Button
        secondary
        onClick={() => {
          reset()
          refetch().catch(() => undefined)
        }}
      >
        Start over with a new challenge
      </Button>
    </GateLayout>
  )
}

// Blocks the whole app for sessions that still owe an email verification or mfa step. The api refuses everything
// else for them anyway, so nothing past this screen is rendered or queried.
export function AuthGate({ gate, ...props }: GateProps & { gate: Gate }) {
  switch (gate) {
    case Gate.VerifyEmail:
      return <VerifyEmail {...props} />
    case Gate.SetupMfa:
      return <SetupMfa {...props} />
    case Gate.ChallengeMfa:
      return <ChallengeMfa />
    default:
      return null
  }
}
