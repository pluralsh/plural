import {
  MfaProofAttributes,
  WebauthnRegistrationAttributes,
} from '../generated/graphql'

// The api speaks base64url for every binary webauthn field, the browser api wants buffers.

export function b64uToBuffer(value: string): Uint8Array {
  const padded = value.replace(/-/g, '+').replace(/_/g, '/')
  const bin = atob(padded + '='.repeat((4 - (padded.length % 4)) % 4))

  return Uint8Array.from(bin, (c) => c.charCodeAt(0))
}

export function bufferToB64u(buffer: ArrayBuffer): string {
  const bin = String.fromCharCode(...new Uint8Array(buffer))

  return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

export const webauthnSupported = () =>
  typeof window !== 'undefined' && !!window.PublicKeyCredential

const toDescriptor = (cred: { id: string; type: string }) => ({
  ...cred,
  id: b64uToBuffer(cred.id),
})

/** Runs navigator.credentials.create for the json options of `beginWebauthnRegistration`. */
export async function createCredential(
  optionsJson: string
): Promise<
  Pick<WebauthnRegistrationAttributes, 'attestationObject' | 'clientDataJson'>
> {
  const opts = JSON.parse(optionsJson)
  const credential = (await navigator.credentials.create({
    publicKey: {
      ...opts,
      challenge: b64uToBuffer(opts.challenge),
      user: { ...opts.user, id: b64uToBuffer(opts.user.id) },
      excludeCredentials: (opts.excludeCredentials ?? []).map(toDescriptor),
    },
  })) as PublicKeyCredential | null

  if (!credential) throw new Error('No security key was registered')
  const response = credential.response as AuthenticatorAttestationResponse

  return {
    attestationObject: bufferToB64u(response.attestationObject),
    clientDataJson: bufferToB64u(response.clientDataJSON),
  }
}

/** Runs navigator.credentials.get for the json options on a login challenge. */
export async function getAssertion(
  optionsJson: string
): Promise<MfaProofAttributes> {
  const opts = JSON.parse(optionsJson)
  const credential = (await navigator.credentials.get({
    publicKey: {
      ...opts,
      challenge: b64uToBuffer(opts.challenge),
      allowCredentials: (opts.allowCredentials ?? []).map(toDescriptor),
    },
  })) as PublicKeyCredential | null

  if (!credential) throw new Error('No security key response was received')
  const response = credential.response as AuthenticatorAssertionResponse

  return {
    credentialId: bufferToB64u(credential.rawId),
    authenticatorData: bufferToB64u(response.authenticatorData),
    signature: bufferToB64u(response.signature),
    clientDataJson: bufferToB64u(response.clientDataJSON),
  }
}
