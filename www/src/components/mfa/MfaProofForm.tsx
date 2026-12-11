import { Button, Flex, Input } from '@pluralsh/design-system'
import { useState } from 'react'

import {
  MfaDeviceType,
  MfaLoginChallengeFragment,
  MfaProofAttributes,
} from '../../generated/graphql'
import { getAssertion } from '../../helpers/webauthn'
import { Body2P } from '../utils/Typography'
import { GqlError } from '../utils/Alert'

// Answers a login challenge with whichever of the user's devices they pick: a totp code or a security key.
export function MfaProofForm({
  challenge,
  loading,
  error,
  onSubmit,
}: {
  challenge: MfaLoginChallengeFragment
  loading?: boolean
  error?: any
  onSubmit: (proof: MfaProofAttributes) => void
}) {
  const [code, setCode] = useState('')
  const [keyError, setKeyError] = useState<string>()
  // which control was used, so only that one shows a spinner
  const [method, setMethod] = useState<'totp' | 'key'>()
  const hasTotp = challenge.devices.some((d) => d.type === MfaDeviceType.Totp)

  const useKey = async () => {
    setKeyError(undefined)
    setMethod('key')
    try {
      onSubmit(await getAssertion(challenge.webauthn ?? '{}'))
    } catch (e: any) {
      setKeyError(e?.message ?? 'Security key verification failed')
    }
  }

  return (
    <Flex
      direction="column"
      gap="medium"
    >
      {error && (
        <GqlError
          error={error}
          header="Verification failed"
        />
      )}
      {keyError && (
        <GqlError
          error={{ graphQLErrors: [{ message: keyError }] as any }}
          header="Security key failed"
        />
      )}
      {hasTotp && (
        <form
          onSubmit={(e) => {
            e.preventDefault()
            if (!code.trim()) return
            setMethod('totp')
            onSubmit({ code: code.trim() })
          }}
        >
          <Flex
            direction="column"
            gap="small"
          >
            <Body2P $color="text-light">
              Enter the 6-digit code from your authenticator app.
            </Body2P>
            <Input
              autoFocus
              inputMode="numeric"
              autoComplete="one-time-code"
              placeholder="123456"
              value={code}
              onChange={(e) => setCode(e.target.value)}
            />
            <Button
              type="submit"
              loading={loading && method === 'totp'}
              disabled={loading || code.trim().length < 6}
            >
              Verify
            </Button>
          </Flex>
        </form>
      )}
      {challenge.webauthn && (
        <Button
          secondary={hasTotp}
          loading={loading && method === 'key'}
          disabled={loading}
          onClick={useKey}
        >
          Use security key
        </Button>
      )}
    </Flex>
  )
}
