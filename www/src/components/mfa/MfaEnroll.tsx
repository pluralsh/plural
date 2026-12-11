import { Button, Flex, Input } from '@pluralsh/design-system'
import { useState } from 'react'
import { QRCodeSVG } from 'qrcode.react'

import {
  useBeginWebauthnRegistrationMutation,
  useConfirmTotpDeviceMutation,
  useCreateTotpDeviceMutation,
  useFinishWebauthnRegistrationMutation,
} from '../../generated/graphql'
import { createCredential, webauthnSupported } from '../../helpers/webauthn'
import { GqlError } from '../utils/Alert'
import { Body2P } from '../utils/Typography'

// Registers a new mfa device, either an authenticator app (qr code + confirmation code) or a security key.
// Used by the mandatory setup screen and the security settings.
export function MfaEnroll({
  onDone,
  onCancel,
}: {
  onDone: () => void
  onCancel?: () => void
}) {
  const [mode, setMode] = useState<'choose' | 'totp'>('choose')
  const [code, setCode] = useState('')
  const [keyError, setKeyError] = useState<string>()
  const [keyLoading, setKeyLoading] = useState(false)

  const [createTotp, { data: totp, loading: creating, error: createError }] =
    useCreateTotpDeviceMutation()
  const [confirmTotp, { loading: confirming, error: confirmError }] =
    useConfirmTotpDeviceMutation({ onCompleted: onDone })
  const [beginWebauthn, { error: beginError }] =
    useBeginWebauthnRegistrationMutation()
  const [finishWebauthn, { error: finishError }] =
    useFinishWebauthnRegistrationMutation({ onCompleted: onDone })

  const registerKey = async () => {
    setKeyError(undefined)
    setKeyLoading(true)
    try {
      const { data } = await beginWebauthn()
      const reg = data?.beginWebauthnRegistration
      if (!reg) return
      const credential = await createCredential(reg.options)

      await finishWebauthn({
        variables: {
          attributes: {
            challengeId: reg.id,
            name: 'Security key',
            ...credential,
          },
        },
      })
    } catch (e: any) {
      setKeyError(e?.message)
    } finally {
      setKeyLoading(false)
    }
  }

  const error = createError || confirmError || beginError || finishError

  return (
    <Flex
      direction="column"
      gap="medium"
    >
      {error && (
        <GqlError
          error={error}
          header="Could not set up mfa"
        />
      )}
      {keyError && (
        <GqlError
          error={{ graphQLErrors: [{ message: keyError }] as any }}
          header="Security key registration failed"
        />
      )}
      {mode === 'choose' && (
        <>
          <Button
            loading={creating}
            onClick={() => {
              setMode('totp')
              createTotp({ variables: { name: 'Authenticator app' } }).catch(
                () => undefined
              )
            }}
          >
            Use an authenticator app
          </Button>
          {webauthnSupported() && (
            <Button
              secondary
              loading={keyLoading}
              onClick={registerKey}
            >
              Use a security key or passkey
            </Button>
          )}
        </>
      )}
      {mode === 'totp' && totp?.createTotpDevice && (
        <Flex
          direction="column"
          gap="small"
          align="center"
        >
          <Body2P $color="text-light">
            Scan this code with your authenticator app, then enter the 6-digit
            code it shows.
          </Body2P>
          <div css={{ background: 'white', padding: 12, borderRadius: 8 }}>
            <QRCodeSVG
              value={totp.createTotpDevice.uri}
              size={176}
            />
          </div>
          <Body2P
            $color="text-xlight"
            css={{ wordBreak: 'break-all', textAlign: 'center' }}
          >
            Or enter this key manually: {totp.createTotpDevice.secret}
          </Body2P>
          <form
            css={{ width: '100%' }}
            onSubmit={(e) => {
              e.preventDefault()
              confirmTotp({
                variables: {
                  id: totp.createTotpDevice!.device.id,
                  code: code.trim(),
                },
              }).catch(() => undefined)
            }}
          >
            <Flex
              direction="column"
              gap="small"
            >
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
                loading={confirming}
                disabled={code.trim().length < 6}
              >
                Confirm
              </Button>
            </Flex>
          </form>
        </Flex>
      )}
      {(mode === 'totp' || onCancel) && (
        <Button
          secondary
          onClick={() => (mode === 'totp' ? setMode('choose') : onCancel?.())}
        >
          {mode === 'totp' ? 'Back' : 'Cancel'}
        </Button>
      )}
    </Flex>
  )
}
