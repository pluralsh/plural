import { jwtDecode } from 'jwt-decode'

// true when a jwt is expired, or will be within `withinMs` (an unreadable one counts as expired)
export function jwtExpiresWithin(jwt: string, withinMs: number) {
  return (getJwtExpiry(jwt) ?? 0) * 1000 < Date.now() + withinMs
}

function getJwtExpiry(jwt: string) {
  try {
    return jwtDecode(jwt)?.exp
  } catch {
    return undefined
  }
}
