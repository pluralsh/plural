import {
  GitHubLogoIcon,
  GitLabLogoIcon,
  GoogleLogoIcon,
} from '@pluralsh/design-system'

export const obscure = (token) => token.substring(0, 9) + 'x'.repeat(15)

const CHALLENGE_KEY = 'oauth-challenge'
const DEVICE_TOKEN_KEY = 'device-token'
export const RETURN_TO_KEY = `return-to`

export const saveChallenge = (challenge) =>
  localStorage.setItem(CHALLENGE_KEY, challenge)
export const getChallenge = () => localStorage.getItem(CHALLENGE_KEY)
export const wipeChallenge = () => localStorage.removeItem(CHALLENGE_KEY)

export const DEVICE_LOGIN_PATH = '/device-login'

// Tab-scoped so a pending device login can't linger and be approved later from another tab.
export const saveDeviceToken = (deviceToken) =>
  sessionStorage.setItem(DEVICE_TOKEN_KEY, deviceToken)
export const getDeviceToken = () => sessionStorage.getItem(DEVICE_TOKEN_KEY)
export const wipeDeviceToken = () => {
  sessionStorage.removeItem(DEVICE_TOKEN_KEY)
  localStorage.removeItem(DEVICE_TOKEN_KEY)
}

export function getLoginUrlWithReturn() {
  const { pathname, search } = window.location
  const returnPath = pathname + search

  // Keep login params (e.g. deviceToken, login_challenge) on the URL instead of
  // turning the login page into its own post-login destination.
  if (pathname === '/login') return returnPath
  if (returnPath) localStorage.setItem(RETURN_TO_KEY, returnPath)

  return '/login'
}

export function getLocalReturnUrl(defaultPath: string = '/'): string {
  const returnTo = localStorage.getItem(RETURN_TO_KEY)
  localStorage.removeItem(RETURN_TO_KEY)

  if (
    typeof returnTo === 'string' &&
    returnTo.startsWith('/') &&
    !returnTo.startsWith('//')
  )
    return returnTo

  return defaultPath
}

export const METHOD_ICONS = {
  GOOGLE: GoogleLogoIcon,
  GITHUB: GitHubLogoIcon,
  GITLAB: GitLabLogoIcon,
}
