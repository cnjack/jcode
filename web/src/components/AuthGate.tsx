/** AuthGate — login form shown when the server requires a token. */

import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { verifyWebToken } from '../app/access'
import { setAuthToken, clearAuthToken } from '../lib/authToken'
import { useAppDispatch, useAppSelector } from '../app/hooks'
import { uiActions } from '../app/store'

export function AuthGate({ expired, onVerified }: {
  expired: boolean
  onVerified: (token: string) => void
}) {
  const { t } = useTranslation()
  const [token, setToken] = useState('')
  const [error, setError] = useState('')
  const [checking, setChecking] = useState(false)

  const mounted = useRef(false)
  useEffect(() => {
    mounted.current = true
    return () => { mounted.current = false }
  }, [])

  async function submit(e: React.FormEvent) {
    e.preventDefault()
    const candidate = token.trim()
    if (!candidate || checking) return
    setChecking(true)
    setError('')
    try {
      const valid = await verifyWebToken(candidate)
      if (!mounted.current) return
      if (!valid) {
        setError(t('auth.invalid'))
        return
      }
      setAuthToken(candidate)
      onVerified(candidate)
    } catch {
      setError(t('auth.serverError'))
    } finally {
      setChecking(false)
    }
  }

  return (
    <div className="setup-frame relative flex min-h-[100dvh] items-center justify-center p-4 bg-[var(--color-background)]">
      <div className="titlebar-drag" data-tauri-drag-region aria-hidden="true" />
      <form
        onSubmit={submit}
        className="w-full max-w-sm rounded-[var(--radius-xl)] border border-[var(--color-border)] bg-[var(--color-surface)] p-6 shadow-[var(--shadow-md)]"
      >
        <h1 className="text-lg font-semibold">{t('auth.title')}</h1>
        <p className="mt-1 text-sm text-[var(--color-muted-foreground)]">
          {t('auth.body')}
        </p>
        {expired && <p role="status" className="mt-2 text-sm">{t('auth.expired')}</p>}
        <input
          type="password"
          aria-label={t('auth.placeholder')}
          aria-invalid={!!error}
          aria-describedby={error ? 'token-error' : undefined}
          autoComplete="current-password"
          readOnly={checking}
          value={token}
          onChange={(e) => {
            setToken(e.target.value)
            setError('')
          }}
          placeholder={t('auth.placeholder')}
          autoFocus
          className="mt-4 w-full rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-muted)] px-3 py-2 text-sm outline-none focus:border-[var(--color-primary)]"
        />
        {error && <div role="alert" id="token-error" className="mt-2 text-xs text-[var(--color-error-fg)]">{error}</div>}
        <button
          type="submit"
          disabled={checking || !token.trim()}
          className="mt-4 w-full rounded-[var(--radius-md)] bg-[var(--color-primary)] px-3 py-2 text-sm font-medium text-[var(--color-on-primary)] disabled:opacity-50"
        >
          {checking ? t('auth.verifying') : t('auth.submit')}
        </button>
      </form>
    </div>
  )
}

export function WebSignOut() {
  const { t } = useTranslation()
  const dispatch = useAppDispatch()
  const required = useAppSelector((s) => s.ui.authRequired)
  if (!required) return null
  return (
    <button
      type="button"
      className="shrink-0 rounded-[var(--radius-md)] border border-[var(--color-border)] px-3 py-2 text-xs hover:bg-[var(--color-muted)]"
      onClick={() => {
        clearAuthToken()
        dispatch(uiActions.setStartup('auth'))
      }}
    >
      {t('auth.signOut')}
    </button>
  )
}
