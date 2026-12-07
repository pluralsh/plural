import { Button, Flex } from '@pluralsh/design-system'

import { useState } from 'react'
import { useParams } from 'react-router-dom'
import { useTheme } from 'styled-components'

import {
  useInviteQuery,
  useMeQuery,
  useRealizeInviteMutation,
  useSignupInviteMutation,
  InviteFragment,
} from '../generated/graphql'
import {
  fetchToken,
  setAuthFromUser,
  wipeRefreshToken,
  wipeToken,
} from '../helpers/authentication'

import { LabelledInput } from './users/LabelledInput'
import { LoginPortal } from './users/LoginPortal'
import { validatePassword } from './users/PasswordValidation'
import { ConfirmPasswordField, SetPasswordField } from './users/Signup'
import { getLoginUrlWithReturn } from './users/utils'
import { WelcomeHeader } from './utils/WelcomeHeader'
import LoadingIndicator from './utils/LoadingIndicator'
import isEmpty from 'lodash/isEmpty'
import { GqlError } from './utils/Alert'
import { Body1P } from './utils/Typography'

// existing users accept invites as themselves, so send them through login and back here
function loginToAccept(loggedIn: boolean) {
  if (loggedIn) {
    wipeToken()
    wipeRefreshToken()
  }
  ;(window as Window).location = getLoginUrlWithReturn()
}

function ExistingInvite({
  inviteId,
  invite: { account, email },
  user,
  loggedInAsInvitee,
  loggedIn,
}: {
  inviteId: string
  invite: InviteFragment
  user: InviteFragment['user']
  loggedInAsInvitee: boolean
  loggedIn: boolean
}) {
  const [mutation, { loading, error }] = useRealizeInviteMutation({
    variables: { id: inviteId },
    onCompleted: ({ realizeInvite }) => {
      setAuthFromUser(realizeInvite)
      ;(window as Window).location = '/'
    },
  })

  if (!loggedInAsInvitee)
    return (
      <LoginPortal>
        <Flex
          direction="column"
          gap="medium"
        >
          <Body1P $color="text-xlight">
            {account?.name} invited {email} to join their Plural account. Log in
            as {email} to accept.
          </Body1P>
          <Button
            onClick={() => loginToAccept(loggedIn)}
            width="100%"
            padding="medium"
          >
            Log in as {email}
          </Button>
        </Flex>
      </LoginPortal>
    )

  return (
    <LoginPortal>
      <Flex
        direction="column"
        gap="medium"
      >
        {error && (
          <GqlError
            error={error}
            header="Something went wrong!"
          />
        )}
        <Body1P $color="text-xlight">
          {account?.name} invited you to join their Plural account. Joining will
          remove {user?.email} from the {user?.account?.name} account.
        </Body1P>
        <Button
          onClick={() => mutation()}
          loading={loading}
          width="100%"
          padding="medium"
        >
          Leave {user?.account?.name} and join {account?.name}
        </Button>
      </Flex>
    </LoginPortal>
  )
}

export default function Invite() {
  const theme = useTheme()
  const { inviteId } = useParams()
  const [name, setName] = useState('')
  const [password, setPassword] = useState('')
  const [confirm, setConfirm] = useState('')
  const loggedIn = !!fetchToken()
  const { data: meData, loading: meLoading } = useMeQuery({
    skip: !loggedIn,
  })

  const [mutation, { loading, error }] = useSignupInviteMutation({
    variables: {
      inviteId: inviteId ?? '',
      attributes: { name, password },
    },
    onCompleted: ({ signup }) => {
      setAuthFromUser(signup)
      ;(window as Window).location = '/'
    },
  })

  const {
    data,
    loading: inviteLoading,
    error: inviteError,
  } = useInviteQuery({
    variables: { id: inviteId ?? '' },
  })

  const invite = data?.invite

  if ((!data && inviteLoading) || meLoading) return <LoadingIndicator />

  if (inviteError)
    return (
      <Flex
        grow={1}
        align="center"
        justify="center"
      >
        <GqlError
          error={error}
          header="Could not load invite"
        />
      </Flex>
    )

  if (!invite || !inviteId)
    return (
      <Flex
        grow={1}
        align="center"
        justify="center"
      >
        This invite code does not exist or is no longer valid
      </Flex>
    )

  const { disabled: passwordDisabled, error: passwordError } = validatePassword(
    password,
    confirm
  )

  const me = meData?.me
  const loggedInAsInvitee = !!me && me.email === invite.email

  if (invite.user || loggedInAsInvitee)
    return (
      <ExistingInvite
        inviteId={inviteId}
        invite={invite}
        user={invite.user ?? me}
        loggedInAsInvitee={loggedInAsInvitee}
        loggedIn={loggedIn}
      />
    )

  const submitEnabled = !isEmpty(name) && !passwordDisabled
  const onSubmit = (e) => {
    e.preventDefault()
    if (!submitEnabled) {
      return
    }
    mutation()
  }

  return (
    <LoginPortal>
      <div css={{ marginBottom: theme.spacing.xlarge }}>
        <div css={{ marginBottom: theme.spacing.xxsmall }}>
          <WelcomeHeader textAlign="left" />
        </div>
        <Body1P $color="text-xlight">
          {invite.account?.name} invited you to join their Plural account.
          Create an account to join.
        </Body1P>
      </div>
      <form onSubmit={onSubmit}>
        {error && (
          <div css={{ marginBottom: theme.spacing.large }}>
            <GqlError
              header="Signup failed"
              error={error}
            />
          </div>
        )}
        <Flex
          direction="column"
          gap="small"
          marginBottom="small"
        >
          <LabelledInput
            label="Email"
            value={invite.email}
            disabled
          />
          <LabelledInput
            label="Username"
            value={name}
            placeholder="Enter username"
            onChange={setName}
            required
          />
          <SetPasswordField
            value={password}
            onChange={setPassword}
            errorCode={passwordError}
          />
          <ConfirmPasswordField
            value={confirm}
            onChange={setConfirm}
            errorCode={passwordError}
          />
        </Flex>
        <Button
          type="submit"
          primary
          width="100%"
          loading={loading}
          disabled={!submitEnabled}
        >
          Sign up
        </Button>
        <Button
          type="button"
          secondary
          width="100%"
          marginTop="small"
          onClick={() => loginToAccept(loggedIn)}
        >
          Already have an account? Log in to accept
        </Button>
      </form>
    </LoginPortal>
  )
}
