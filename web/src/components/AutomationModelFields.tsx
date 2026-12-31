import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api } from '../lib/api'
import type { AutomationCreate, AutomationTarget } from '../lib/automation'
import { SelectMenu, type SelectMenuOption } from './SelectMenu'

export interface ModelChoice {
  provider: string
  model: string
  fallback_model: string
}

// Preserve partial legacy pins as unavailable selections. Never display or
// save a missing pin as an implicit choice to follow the current model.
function reference(choice: ModelChoice) {
  if (choice.provider || (choice.model && choice.model !== 'small')) return choice.provider + '/' + choice.model
  return choice.model
}

function choiceFor(value: string): ModelChoice {
  const split = value.indexOf('/')
  return {
    provider: split < 0 ? '' : value.slice(0, split),
    model: value.slice(split + 1),
    fallback_model: '',
  }
}

export function AutomationModelFields({ value, onChange, preview }: {
  value: ModelChoice
  onChange: (choice: ModelChoice) => void
  preview: AutomationCreate
}) {
  const { t } = useTranslation()
  const [models, setModels] = useState<SelectMenuOption[]>([])
  const [target, setTarget] = useState<AutomationTarget>()
  const [failed, setFailed] = useState(false)
  const [catalogError, setCatalogError] = useState(false)
  const [revision, setRevision] = useState(0)
  useEffect(() => {
    let live = true
    setCatalogError(false)
    void api.models().then(({ providers }) => {
      if (!live) return
      setModels((providers || []).flatMap((p) => (p.models || [])
        .filter((m) => m.enabled && m.tool_call && (m.output_modalities?.includes('text') ?? true))
        .map((m) => ({ value: p.id + '/' + m.id, label: p.id + '/' + m.id }))))
    }).catch(() => { if (live) setCatalogError(true) })
    return () => { live = false }
  }, [revision])

  useEffect(() => {
    let live = true
    setTarget(undefined)
    setFailed(false)
    void api.automationPreview(preview).then((result) => {
      if (live) setTarget(result)
    }).catch(() => { if (live) setFailed(true) })
    return () => { live = false }
  }, [preview, revision])

  const selected = reference(value)
  const fallback = value.fallback_model
  const withSaved = (ref: string) => ref && !models.some((option) => option.value === ref)
    ? [{ value: ref, label: ref }, ...models] : models
  const pinned = selected.includes('/')
  const mode = target?.mode === 'plan' ? 'plan' : target?.mode === 'approval' ? 'ask' : 'autopilot'
  return (
    <div className="flex min-w-0 flex-col gap-1.5">
      <div className="grid grid-cols-1 gap-2 sm:grid-cols-[repeat(auto-fit,minmax(210px,1fr))]">
        <div className="flex min-w-0 flex-col gap-1.5">
          <span className="text-xs font-semibold">{t('automations.routing.model')}</span>
          <SelectMenu
            ariaLabel={t('automations.routing.model')}
            value={selected}
            options={[
              { value: '', label: t(preview.context_policy === 'conversation' ? 'automations.routing.owner' : 'automations.routing.current') },
              { value: 'small', label: t('automations.routing.small') },
              ...withSaved(pinned ? selected : ''),
            ]}
            onChange={(next) => { if (next !== selected) onChange(choiceFor(next)) }}
          />
        </div>
        {pinned && (
          <div className="flex min-w-0 flex-col gap-1.5">
            <span className="text-xs font-semibold">{t('automations.routing.fallback')}</span>
            <SelectMenu
              ariaLabel={t('automations.routing.fallback')}
              value={fallback}
              options={[
                { value: '', label: t('automations.routing.stop') },
                ...withSaved(fallback).filter((option) => option.value !== selected),
              ]}
              onChange={(next) => onChange({ ...value, fallback_model: next })}
            />
          </div>
        )}
      </div>
      <div aria-live="polite" className="break-words text-xs leading-relaxed text-[var(--color-muted-foreground)]">
        {target && (
          <details>
            <summary className="cursor-pointer [overflow-wrap:anywhere]">
              {target.source === 'fallback' && t('automations.routing.usingFallback') + ' · '}
              {target.source === 'small_inherit' && t('automations.routing.inherited') + ' · '}
              {target.provider}/{target.model} · {t(`automations.mode.${mode}`)}
            </summary>
            <p>{t('automations.routing.scope')}</p>
            {target.cloud && <p>{t('automations.routing.cloud')}</p>}
          </details>
        )}
        {(failed || catalogError) && (
          <p className="text-[var(--color-error-fg)]">
            {t(failed ? 'automations.routing.failed' : 'automations.routing.catalog')}{' '}
            <button type="button" className="underline" onClick={() => setRevision((n) => n + 1)}>
              {t('automations.routing.retry')}
            </button>
          </p>
        )}
      </div>
    </div>
  )
}
