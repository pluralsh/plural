import { announceSessionChange, IMPERSONATION_KEY } from './auth'

// Only who is impersonated is stored. The service account's jwt is minted with the original user's session, which stays
// in place, whenever a window needs one (see `getRefreshedToken`).

type Impersonation = { email: string; originalUserLabel?: Nullable<string> }

function getImpersonation(): Impersonation | undefined {
  try {
    const parsed = JSON.parse(localStorage.getItem(IMPERSONATION_KEY) ?? 'null')

    return parsed?.email ? parsed : undefined
  } catch {
    return undefined
  }
}

export const getImpersonatedEmail = () => getImpersonation()?.email

export const isImpersonatingServiceAccount = () => !!getImpersonation()

export const getOriginalUserLabel = () => getImpersonation()?.originalUserLabel

// the page needs a reload after starting or stopping, to load everything as the new user
export function startServiceAccountImpersonation(
  email: string,
  originalUserLabel?: Nullable<string>
) {
  const label = getOriginalUserLabel() ?? originalUserLabel

  localStorage.setItem(
    IMPERSONATION_KEY,
    JSON.stringify({ email, originalUserLabel: label })
  )
  announceSessionChange()
}

export function stopServiceAccountImpersonation() {
  localStorage.removeItem(IMPERSONATION_KEY)
  announceSessionChange()
}
