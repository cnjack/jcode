import { api, isAPIError } from '../lib/api'
import { clearAuthToken, getAuthToken } from '../lib/authToken'

export type StartupPhase = 'checking' | 'auth' | 'expired' | 'setup' | 'ready'

/** A rejected credential is recoverable in the form. Transport failures must
 * leave a saved credential intact and offer a connection retry instead. */
export async function verifyWebToken(token: string): Promise<boolean> {
  try {
    return (await api.authVerify(token)).ok
  } catch (error) {
    if (isAPIError(error) && error.status === 401) return false
    throw error
  }
}

/** Health is public and reports server policy even for signed-in browsers.
 * No protected endpoint (including the provider catalog) may run before this
 * decision. The caller discards a superseded boot on every async boundary. */
export async function resolveAccess(
  health: { auth_required?: boolean; needs_setup?: boolean },
  current: () => boolean,
  justVerified?: string,
): Promise<'auth' | 'expired' | 'setup' | 'workspace' | undefined> {
  if (health.auth_required) {
    const token = getAuthToken()
    if (!token) return 'auth'
    const valid = token === justVerified || await verifyWebToken(token)
    if (!current()) return
    if (token !== getAuthToken()) return 'auth'
    if (!valid) {
      clearAuthToken()
      return 'expired'
    }
  }
  return health.needs_setup ? 'setup' : 'workspace'
}
