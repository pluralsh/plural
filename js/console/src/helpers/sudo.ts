// Sudo mode: a short lived proof of a recent re-login (see Console.Sudo on the server), sent in the
// x-plural-sudo header next to the normal session on the few operations that need it.
//
// The sudo token only ever lives in memory: a reload drops it and the next sensitive action asks to log in again.

export const SUDO_HEADER = 'x-plural-sudo'

export const SUDO_REQUIRED_MESSAGE =
  'sudo required: log in again to perform this action'

// the operations that carry the sudo token, add new sudo-gated mutations here
export const SUDO_OPERATIONS: ReadonlySet<string> = new Set([
  'ApproveTemporaryCredentialRequest',
  'DenyTemporaryCredentialRequest',
  'FetchTemporaryCredential',
  // from a login session, see Console.Sudo.session_required?/1
  'CreateAccessToken',
  'ServiceAccountAccessToken',
  // only to make someone an admin
  'UpdateUser',
])

// treat the token as expired a little early so a request doesn't race its expiry
const EXPIRY_MARGIN_MS = 15_000

export type SudoToken = { token: string; expiresAt: number }

let sudoToken: SudoToken | null = null

export function setSudoToken({
  token,
  expiresAt,
}: {
  token: string
  expiresAt: string | number | Date
}) {
  const expiry = new Date(expiresAt).getTime()

  sudoToken = Number.isNaN(expiry) ? null : { token, expiresAt: expiry }
}

export function getSudoToken(now = Date.now()): string | undefined {
  if (!sudoToken) return undefined
  if (sudoToken.expiresAt - EXPIRY_MARGIN_MS <= now) {
    sudoToken = null

    return undefined
  }

  return sudoToken.token
}

export function clearSudoToken() {
  sudoToken = null
}

export function isSudoOperation(operationName: Nullable<string>) {
  return !!operationName && SUDO_OPERATIONS.has(operationName)
}

// the headers a request for `operationName` should carry, empty unless it's sudo-gated and we're in sudo mode
export function sudoHeaders(
  operationName: Nullable<string>
): Record<string, string> {
  if (!isSudoOperation(operationName)) return {}
  const token = getSudoToken()

  return token ? { [SUDO_HEADER]: token } : {}
}

type MaybeGqlErrors = {
  message?: unknown
  graphQLErrors?: ReadonlyArray<{ message?: unknown }>
  errors?: ReadonlyArray<{ message?: unknown }>
}

// whether `error` (an ApolloError, a GraphQL error, or a mutation result's errors) is the server refusing an
// operation for lack of sudo mode
export function isSudoRequiredError(error: unknown): boolean {
  if (!error) return false
  if (Array.isArray(error)) return error.some(isSudoRequiredError)
  if (typeof error !== 'object') return false

  const { message, graphQLErrors, errors } = error as MaybeGqlErrors

  if (message === SUDO_REQUIRED_MESSAGE) return true

  return (
    !!graphQLErrors?.some((e) => e?.message === SUDO_REQUIRED_MESSAGE) ||
    !!errors?.some((e) => e?.message === SUDO_REQUIRED_MESSAGE)
  )
}
