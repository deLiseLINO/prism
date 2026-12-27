import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import type { ModelCostView, ModelSettingsView, ProviderMutationResponse, ProviderView, ProvidersView as ProvidersViewData } from '@prism/contracts'
import { AsyncBoundary, Banner, Button, Confirm, Empty, SearchInput, StaleNotice, Toggle } from '../components/Ui'
import { Dialog, DialogSection, PageHeader, StatusChip } from '../components/Patterns'
import { useAsync, useTask, describeError } from '../useAsync'
import { ApiError, api } from '../api'
import { EditConflict, editProvider, modelEdit, withProvider } from '../configEdits'
import { ModelSettingsModal, draftToSettings, type ModelSettingsDraft } from '../components/ModelSettingsModal'
import { ProviderModal } from '../components/ProviderModal'
import { wireLabel } from '../wires'

export function sortProviders(list: readonly ProviderView[], disabledSnapshot: Readonly<Record<string, boolean>>): ProviderView[] {
  return list.slice().sort((a, b) => {
    const oa = disabledSnapshot[a.id] ? 1 : 0
    const ob = disabledSnapshot[b.id] ? 1 : 0
    if (oa !== ob) return oa - ob
    return 0
  })
}

export function enabledModelCount(provider: Pick<ProviderView, 'models' | 'disabledModels'>): number {
  const disabled = new Set(provider.disabledModels ?? [])
  return (provider.models ?? []).filter((model) => !disabled.has(model)).length
}

// The antigravity model view: logical family rows carry effort rungs a user
// set manually in model settings, raw rows are the wire ids the daemon
// routes. The mode switch persists through the daemon, so the stored list,
// the catalog, and agent integrations all move between the two views together.

export function defaultEffort(efforts: readonly string[]): string {
  if (efforts.includes('medium')) return 'medium'
  if (efforts.includes('high')) return 'high'
  return efforts[0] ?? ''
}

export interface RungChip {
  readonly effort: string
  readonly defaultRung: boolean
}

export function rungChips(model: string, settings: Readonly<Record<string, ModelSettingsView>> | undefined): readonly RungChip[] {
  const efforts = settings?.[model]?.reasoningEfforts
  if (efforts === undefined || efforts.length === 0) return []
  const def = defaultEffort(efforts)
  return efforts.map((effort) => ({ effort, defaultRung: effort === def }))
}

// Names a model of this provider may not take as its alias: the stored ids and
// the aliases of every other model.
export function takenModelNames(provider: Pick<ProviderView, 'models' | 'modelSettings'>, model: string): readonly string[] {
  const names = (provider.models ?? []).filter((m) => m !== model)
  for (const [other, settings] of Object.entries(provider.modelSettings ?? {})) {
    if (other !== model && settings.alias !== undefined && settings.alias !== '') names.push(settings.alias)
  }
  return names
}

// The catalog price the model falls back to without a manual one.
export function catalogCostFallback(provider: Pick<ProviderView, 'resolvedFacts'>, model: string): ModelCostView | undefined {
  return provider.resolvedFacts?.[model]?.cost
}

export function visibleModelRows(
  models: readonly string[],
  needle: string,
  modelSettings?: Readonly<Record<string, { readonly alias?: string }>>,
): readonly string[] {
  if (needle === '') return models
  return models.filter(
    (m) => m.toLowerCase().includes(needle) || (modelSettings?.[m]?.alias ?? '').toLowerCase().includes(needle),
  )
}

// A new model id may not repeat a stored id or a name some model publishes.
export function modelIdTaken(
  models: readonly string[],
  modelSettings: Readonly<Record<string, { readonly alias?: string }>> | undefined,
  id: string,
): boolean {
  return models.includes(id) || Object.values(modelSettings ?? {}).some((s) => s.alias === id)
}

export function clineCatalogModels(models: readonly string[], catalog: 'free' | 'pass'): readonly string[] {
  const prefix = catalog === 'free' ? 'cline-free/' : 'cline-pass/'
  return models.filter((model) => model.startsWith(prefix))
}

export function disabledAfterCatalogToggle(
  disabled: readonly string[],
  visible: readonly string[],
  turnOff: boolean,
): string[] {
  const shown = new Set(visible)
  const kept = disabled.filter((model) => !shown.has(model))
  return turnOff ? [...kept, ...visible] : kept
}

// Prism did not answer: status 0 when nothing did, a success status when another
// program did. Such an error says nothing about the change itself.
function unanswered(error: Error): boolean {
  return error instanceof ApiError && error.status < 300
}

interface SyncFailure {
  readonly error: Error
  // The provider the failed refresh ran against.
  readonly provider: ProviderView
}

// A failed model refresh stops mattering once the provider connects differently
// or a later listing got through. Lists of different model modes hold different
// ids for the same models, so they prove nothing.
export function syncFailureOutdated(failed: ProviderView, now: ProviderView): boolean {
  if (
    failed.wire !== now.wire ||
    failed.baseURL !== now.baseURL ||
    failed.credential.state !== now.credential.state ||
    failed.credential.revision !== now.credential.revision
  ) return true
  if ((failed.modelMode ?? 'logical') !== (now.modelMode ?? 'logical')) return false
  const listed = new Set(failed.syncedModels)
  return (now.syncedModels ?? []).some((model) => !listed.has(model)) ||
    Object.entries(now.discovered ?? {}).some(
      ([model, facts]) => JSON.stringify(facts) !== JSON.stringify(failed.discovered?.[model]),
    )
}

interface DetailProps {
  readonly provider: ProviderView
  readonly data: ProvidersViewData
  // The latest reload failed and data is what loaded before it.
  readonly stale: boolean
  readonly modelFilter: string
  // Shows patch while save runs, then the saved provider, or the loaded one again when save fails.
  readonly onChange: (id: string, patch: Partial<ProviderView>, save: () => Promise<ProviderMutationResponse>) => Promise<void>
  readonly onSaved: (saved: ProviderMutationResponse) => void
  readonly onReload: () => void
  readonly onEdit: () => void
  readonly onDelete: () => void
  readonly onToggleProvider: (provider: ProviderView) => void
}
function ProviderDetail({ provider, data, stale, modelFilter, onChange, onSaved, onReload, onEdit, onDelete, onToggleProvider }: DetailProps): JSX.Element {
  const { generation } = data
  const [confirming, setConfirming] = useState(false)
  const [addModel, setAddModel] = useState('')
  const [editor, setEditor] = useState<{ model: string; adding: boolean; base: ProviderView; generation: number } | null>(null)
  const modalModel = editor?.model
  const [modelError, setModelError] = useState<Error | null>(null)
  const [savingModel, setSavingModel] = useState(false)
  const [toggleError, setToggleError] = useState<Error | null>(null)
  const [syncFailure, setSyncFailure] = useState<SyncFailure | null>(null)
  const [syncing, setSyncing] = useState(false)
  const [freshModels, setFreshModels] = useState<readonly string[]>([])
  const [sortDisabled, setSortDisabled] = useState<readonly string[]>(provider.disabledModels ?? [])
  const [catalog, setCatalog] = useState<'free' | 'pass'>('free')
  const task = useTask()
  const models = provider.models ?? []
  const disabledModels = provider.disabledModels ?? []
  const syncedModels = provider.syncedModels ?? []
  const modelSettings = provider.modelSettings
  const rawMode = provider.modelMode === 'raw'
  const hasFamilies = (provider.rawModels ?? []).length > 0 && provider.wire === 'antigravity'

  const { dismiss } = task
  const wasStaleRef = useRef(stale)
  useEffect(() => {
    if (stale) {
      wasStaleRef.current = true
      return
    }
    setToggleError((prev) => (prev !== null && unanswered(prev) ? null : prev))
    setModelError((prev) => (prev !== null && unanswered(prev) ? null : prev))
    dismiss(unanswered)
    // A provider that lists slowly times out the refresh while Prism itself answers,
    // so this error goes only after Prism was really away.
    if (wasStaleRef.current) setSyncFailure((prev) => (prev !== null && unanswered(prev.error) ? null : prev))
    wasStaleRef.current = false
  }, [data, stale, dismiss])

  useEffect(() => {
    if (syncFailure !== null && syncFailureOutdated(syncFailure.provider, provider)) setSyncFailure(null)
  }, [syncFailure, provider])

  async function switchMode(mode: 'logical' | 'raw'): Promise<void> {
    try {
      onSaved(await withProvider(provider, generation, (current, version) => api.setProviderModelMode(current.id, mode, version)))
      setToggleError(null)
      setFreshModels([])
    } catch (err: unknown) {
      setToggleError(err instanceof Error ? err : new Error(String(err)))
      onReload()
    }
  }

  async function toggleModel(model: string): Promise<void> {
    const turnOff = !disabledModels.includes(model)
    const patch = { disabledModels: disabledAfterCatalogToggle(disabledModels, [model], turnOff) }
    try {
      await onChange(provider.id, patch, () => editProvider(provider, generation, (current) => {
        if (!current.models?.includes(model)) throw new EditConflict(`Model ${model}`)
        return { disabledModels: disabledAfterCatalogToggle(current.disabledModels ?? [], [model], turnOff) }
      }))
      setToggleError(null)
    } catch (err: unknown) {
      setToggleError(err instanceof Error ? err : new Error(String(err)))
    }
  }

  async function setAllModelsDisabled(disabled: boolean): Promise<void> {
    const scope = provider.wire === 'cline' ? cataloged : models
    const next = disabledAfterCatalogToggle(disabledModels, scope, disabled)
    if (next.length === disabledModels.length && next.every((model, i) => model === disabledModels[i])) return
    try {
      await onChange(provider.id, { disabledModels: next }, () => editProvider(provider, generation, (current) => {
        if (current === provider) return { disabledModels: next }
        const listed = new Set(current.models)
        const off = new Set(disabledModels)
        const changed = scope.filter((model) => listed.has(model) && off.has(model) !== disabled)
        return { disabledModels: disabledAfterCatalogToggle(current.disabledModels ?? [], changed, disabled) }
      }))
      setToggleError(null)
    } catch (err: unknown) {
      setToggleError(err instanceof Error ? err : new Error(String(err)))
    }
  }

  async function syncModels(): Promise<void> {
    if (syncing) return
    setSyncing(true)
    setSyncFailure(null)
    try {
      const before = new Set(models)
      const result = await api.syncProviderModels(provider.id, generation)
      setSortDisabled(result.provider.disabledModels ?? [])
      setFreshModels((result.provider.models ?? []).filter((m) => !before.has(m)))
      onSaved(result)
    } catch (err: unknown) {
      setSyncFailure({ error: err instanceof Error ? err : new Error(String(err)), provider })
      setFreshModels([])
      onReload()
    }
    setSyncing(false)
  }

  async function addModelSubmit(): Promise<void> {
    const value = addModel.trim()
    if (value === '' || modelIdTaken(models, provider.modelSettings, value)) return
    const saved = await task.run(() => editProvider(provider, generation, (current) => {
      const listed = current.models ?? []
      if (modelIdTaken(listed, current.modelSettings, value)) throw new EditConflict(`Model ${value}`)
      return { models: [...listed, value] }
    }))
    if (saved === undefined) {
      onReload()
      return
    }
    setAddModel('')
    onSaved(saved)
  }

  async function saveModelSettings(draft: ModelSettingsDraft): Promise<void> {
    if (!editor) return
    const { base, generation: version, model, adding } = editor
    const mine = draftToSettings(draft, base.wire)
    setSavingModel(true)
    try {
      onSaved(await editProvider(base, version, (current) => modelEdit(base, current, model, mine, adding)))
    } catch (err: unknown) {
      const error = err instanceof Error ? err : new Error(String(err))
      setModelError(error)
      if (unanswered(error)) onReload()
      return
    } finally {
      setSavingModel(false)
    }
    setModelError(null)
    setEditor(null)
    if (adding) setAddModel('')
  }

  async function removeModel(model: string): Promise<void> {
    const settings = { ...provider.modelSettings }
    delete settings[model]
    const patch = {
      models: models.filter((m) => m !== model),
      disabledModels: disabledModels.filter((m) => m !== model),
    }
    try {
      await onChange(provider.id, patch, () => api.replaceProvider(provider.id, {
        id: provider.id,
        expectedGeneration: generation,
        ...patch,
        modelSettings: settings,
      }))
      setToggleError(null)
    } catch (err: unknown) {
      setToggleError(err instanceof Error ? err : new Error(String(err)))
    }
  }

  const settings = provider.modelSettings ?? {}
  const needle = modelFilter.trim().toLowerCase()
  const cataloged = provider.wire === 'cline' ? clineCatalogModels(models, catalog) : models
  const listedModels = visibleModelRows(cataloged, needle, settings)
  // Refreshes bring a listed model back, so only the ones added by hand can be removed.
  const removable = new Set(listedModels.filter((model) => !syncedModels.includes(model)))

  const visibleCount = needle === '' ? cataloged.length : listedModels.length
  const allOff = cataloged.length === 0 || cataloged.every((model) => disabledModels.includes(model))
  const allOn = cataloged.length === 0 || cataloged.every((model) => !disabledModels.includes(model))
  const duplicate = addModel.trim() === '' || modelIdTaken(models, provider.modelSettings, addModel.trim())
  const enabled = provider.enabled ?? true

  return (
    <section className="panel prov-detail">
      <div className="prov-detail__head">
        <div>
          <h2 className="prov-detail__name">
            {provider.id}
            <StatusChip tone={enabled ? 'ok' : 'muted'}>{enabled ? 'Enabled' : 'Disabled'}</StatusChip>
          </h2>
          <p className="prov-detail__wire">
            {wireLabel(provider.wire)}
            {provider.baseURL ? ` · ${provider.baseURL}` : ''}
          </p>
        </div>
        <div className="ctl-row prov-detail__acts">
          <Toggle
            checked={enabled}
            onChange={() => onToggleProvider(provider)}
            label={enabled ? 'Enabled' : 'Disabled'}
            visuallyHidden
          />
          <Button tone="ghost" onClick={onEdit} disabled={task.running}>
            Edit
          </Button>
          <Button tone="danger" onClick={() => setConfirming(true)} disabled={task.running || confirming}>
            Delete
          </Button>
        </div>
      </div>
      {confirming ? (
        <div className="prov-detail__confirm">
          <Confirm
            title={`Delete ${provider.id}?`}
            detail="The provider leaves the config immediately."
            confirmLabel="Delete"
            busy={task.running}
            onCancel={() => setConfirming(false)}
            onConfirm={() => {
              setConfirming(false)
              onDelete()
            }}
          />
        </div>
      ) : null}
      <div className="prov-models__bar ctl-row ctl-row--sm">
        <span>Models</span>
        {provider.wire === 'cline' ? (
          <span className="seg" role="group" aria-label="Cline catalog">
            <button type="button" className="seg-btn" aria-pressed={catalog === 'free'} onClick={() => setCatalog('free')}>free</button>
            <button type="button" className="seg-btn" aria-pressed={catalog === 'pass'} onClick={() => setCatalog('pass')}>pass</button>
          </span>
        ) : null}
        <span className="num">
          {(needle === '' ? cataloged.length : listedModels.length + ' of ' + cataloged.length) +
            (hasFamilies ? (rawMode ? ' raw' : ' logical') : '')}
          {' · '}
          {disabledModels.length} off
        </span>
        <span className="ctl-row ctl-row--sm prov-models__tools">
          {hasFamilies ? (
            <button
              type="button"
              className="btn btn--ghost"
              onClick={() => void switchMode(rawMode ? 'logical' : 'raw')}
              aria-pressed={rawMode}
              aria-label={rawMode ? 'Switch to logical models' : 'Switch to raw models'}
              title={rawMode
                ? 'Switch the provider to the collapsed logical model ids'
                : 'Switch the provider to the raw wire model ids'}
            >
              <svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round"><path d="M4 6h16"/><path d="M4 12h10"/><path d="M4 18h13"/></svg>
              <span>{rawMode ? 'logical models' : 'raw models'}</span>
            </button>
          ) : null}
          <button
            type="button"
            className="ibtn"
            onClick={() => void syncModels()}
            disabled={syncing || task.running}
            aria-label="Refresh models from provider"
            title="Refresh models from provider"
          >
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" className={syncing ? 'spin' : ''}><path d="M21 12a9 9 0 1 1-2.64-6.36L21 8"/><path d="M21 3v5h-5"/></svg>
          </button>
          <button
            type="button"
            className="ibtn"
            onClick={() => void setAllModelsDisabled(true)}
            disabled={task.running || allOff}
            aria-label="Disable all models"
            title="Disable all"
          >
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round"><circle cx="12" cy="12" r="9"/><path d="M5.6 5.6l12.8 12.8"/></svg>
          </button>
          <button
            type="button"
            className="ibtn"
            onClick={() => void setAllModelsDisabled(false)}
            disabled={task.running || allOn}
            aria-label="Enable all models"
            title="Enable all"
          >
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round"><path d="M20 6L9 17l-5-5"/></svg>
          </button>
        </span>
      </div>
      {syncFailure !== null || toggleError !== null ? (
        <div className="prov-models__errors">
          {syncFailure !== null ? (
            <Banner
              tone="error"
              title="Couldn’t refresh models"
              action={<Button tone="ghost" size="sm" onClick={() => void syncModels()}>Try again</Button>}
            >
              {describeError(syncFailure.error)}
            </Banner>
          ) : null}
          {toggleError !== null ? (
            <Banner
              tone="error"
              title="Couldn’t change the model"
              action={(
                <Button
                  tone="ghost"
                  size="sm"
                  onClick={() => {
                    setToggleError(null)
                    onReload()
                  }}
                >
                  Reload settings
                </Button>
              )}
            >
              {describeError(toggleError)}
            </Banner>
          ) : null}
        </div>
      ) : null}
      {visibleCount > 0 ? (
        <div className="prov-models__list" aria-label={`Models for ${provider.id}`}>
          {listedModels.slice().sort((a, b) => {
            const oa = sortDisabled.includes(a) ? 1 : 0
            const ob = sortDisabled.includes(b) ? 1 : 0
            if (oa !== ob) return oa - ob
            const fa = freshModels.includes(a) ? 0 : 1
            const fb = freshModels.includes(b) ? 0 : 1
            return fa - fb
          }).map((model) => {
            const off = disabledModels.includes(model)
            const manual = syncedModels.length > 0 && !syncedModels.includes(model)
            const fresh = freshModels.includes(model)
            const rungs = rungChips(model, modelSettings)
            const facts = provider.resolvedFacts?.[model]
            const wireTag = facts?.wireSource === 'model' && facts.wire !== undefined ? wireLabel(facts.wire) : null
            return (
              <div
                className={`lrow lrow--click${off ? ' lrow--off' : ''}${fresh ? ' lrow--new' : ''}`}
                key={model}
                role="button"
                tabIndex={0}
                onClick={() => void toggleModel(model)}
                onKeyDown={(event) => {
                  if (event.target !== event.currentTarget) return
                  if (event.key !== 'Enter' && event.key !== ' ') return
                  event.preventDefault()
                  void toggleModel(model)
                }}
                aria-pressed={!off}
              >
                <span className="lrow__lead"><span className="mdot" aria-hidden="true" /></span>
                <div className="lrow__main">
                  <div className="lrow__title">
                    <span className="num" title={model}>{modelSettings?.[model]?.alias ?? model}</span>
                    {modelSettings?.[model]?.alias !== undefined ? (
                      <span className="badge badge--muted num" title={`Upstream id ${model}`}>{model}</span>
                    ) : null}
                    {fresh ? <span className="badge badge--ok">new</span> : null}
                    {manual ? <span className="badge badge--muted">manual</span> : null}
                    {wireTag !== null ? <span className="badge badge--muted">{wireTag}</span> : null}
                    {facts?.kind === 'image' ? <span className="badge badge--muted">image</span> : null}
                  </div>
                  {rungs.length > 0 ? (
                    <span className="pm-rungs" aria-label={`Efforts for ${model}`}>
                      {rungs.map((rung) => (
                        <span className={`pm-rung${rung.defaultRung ? ' pm-rung--def' : ''}`} key={rung.effort}>
                          {rung.effort}
                        </span>
                      ))}
                    </span>
                  ) : null}
                </div>
                <div
                  className="lrow__side model-toggles"
                  onClick={(event) => event.stopPropagation()}
                  onKeyDown={(event) => event.stopPropagation()}
                >
                  <Toggle
                    checked={!off}
                    onChange={() => void toggleModel(model)}
                    label={`${model} enabled`}
                    visuallyHidden
                  />
                  <button
                    type="button"
                    className="ibtn"
                    onClick={() => setEditor({ model, adding: false, base: provider, generation })}
                    disabled={task.running}
                    aria-label={'Edit ' + model}
                    title={'Edit ' + model}
                  >
                    <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round"><path d="M12 20h9"/><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4Z"/></svg>
                  </button>
                  {removable.has(model) ? (
                    <button
                      type="button"
                      className="ibtn ibtn--danger"
                      onClick={() => void removeModel(model)}
                      disabled={task.running}
                      aria-label={`Remove ${model}`}
                      title={`Remove ${model}`}
                    >
                      <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round"><path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13"/></svg>
                    </button>
                  ) : removable.size > 0 ? (
                    <span className="prov-models__no-remove" aria-hidden="true" />
                  ) : null}
                </div>
              </div>
            )
          })}
        </div>
      ) : (
        <p className="prov-models__empty">{needle === '' ? 'No models yet. Refresh the list or add a model below.' : 'No models match the current filter.'}</p>
      )}
      <div className="ctl-row prov-detail__add">
        <input
          className="text-input text-input--mono"
          value={addModel}
          onChange={(event) => setAddModel(event.target.value)}
          onKeyDown={(event) => {
            if (event.key === 'Enter') void addModelSubmit()
          }}
          placeholder="model id, e.g. gpt-5.3"
          aria-label="New model id"
          spellCheck={false}
        />
        <Button tone="primary" onClick={() => void addModelSubmit()} disabled={task.running || duplicate}>
          Add
        </Button>
        <Button
          tone="ghost"
          onClick={() => setEditor({ model: addModel.trim(), adding: true, base: provider, generation })}
          disabled={task.running || duplicate}
        >
          Configure
        </Button>
      </div>
      {editor && modalModel !== undefined ? (
        <ModelSettingsModal
          providerId={provider.id}
          model={modalModel}
          isNew={editor.adding}
          fallbackContextWindow={provider.resolvedFacts?.[modalModel]?.contextWindow ?? data.contextWindow}
          providerWire={editor.base.wire}
          contextSource={provider.resolvedFacts?.[modalModel]?.contextSource ?? 'global'}
          imageDefault={provider.resolvedFacts?.[modalModel]?.imageDefault ?? provider.resolvedImage?.[modalModel] === true}
          audioDefault={provider.resolvedFacts?.[modalModel]?.audioDefault}
          videoDefault={provider.resolvedFacts?.[modalModel]?.videoDefault}
          fallbackMaxOutput={provider.resolvedFacts?.[modalModel]?.maxOutput ?? 0}
          maxOutputSource={provider.resolvedFacts?.[modalModel]?.maxOutputSource ?? 'none'}
          fallbackCost={catalogCostFallback(provider, modalModel)}
          costSource={provider.resolvedFacts?.[modalModel]?.costSource ?? 'none'}
          takenNames={takenModelNames(provider, modalModel)}
          initial={editor.base.modelSettings?.[modalModel]}
          busy={savingModel}
          error={modelError}
          onCancel={() => {
            if (savingModel) return
            setEditor(null)
            setModelError(null)
            if (modelError) onReload()
          }}
          onSave={(draft) => void saveModelSettings(draft)}
        />
      ) : null}
      <div className="prov-detail__notes">
        {task.error !== null ? (
          <Banner tone="error" title="Couldn’t save changes">
            {describeError(task.error)}
            {task.error instanceof EditConflict || (task.error instanceof ApiError && task.error.code === 'stale_generation') ? (
              <Button tone="ghost" size="sm" onClick={onReload}>Reload settings</Button>
            ) : null}
          </Banner>
        ) : null}
      </div>
    </section>
  )
}

function PasteLinkDialog({ onCancel, onSubmit }: { readonly onCancel: () => void; readonly onSubmit: (link: string) => void }): JSX.Element {
  const [value, setValue] = useState('')
  const link = value.trim()

  return (
    <Dialog
      label="Add provider from link"
      title="Add provider from link"
      onClose={onCancel}
      footer={
        <>
          <span className="ctl-spacer" />
          <Button tone="ghost" onClick={onCancel}>Cancel</Button>
          <Button tone="primary" disabled={link === ''} onClick={() => onSubmit(link)}>Continue</Button>
        </>
      }
    >
      <DialogSection>
        <textarea
          className="st-input st-input--mono st-input--area"
          value={value}
          rows={5}
          spellCheck={false}
          autoFocus
          aria-label="Connect link"
          placeholder={'prism://connect?v=1&id=edge&… or https://connect.delise.cyou/connect#v=1&id=edge&…'}
          onChange={(event) => setValue(event.target.value)}
        />
      </DialogSection>
    </Dialog>
  )
}

export interface ProvidersViewProps {
  // Provider to select once, set after a connect link added it from another view.
  readonly focus: string | null
  readonly onFocused: () => void
  // Opens the connect dialog for a pasted link; the app owns that dialog.
  readonly onConnectLink: (link: string) => void
}

export function ProvidersView({ focus, onFocused, onConnectLink }: ProvidersViewProps): JSX.Element {
  const providers = useAsync<ProvidersViewData>(() => api.providers(), [])
  const [creating, setCreating] = useState(false)
  const [editing, setEditing] = useState<string | null>(null)
  const [selected, setSelected] = useState<string | null>(focus)
  const [query, setQuery] = useState('')
  const [pastingLink, setPastingLink] = useState(false)
  const providerTask = useTask()
  const focusOnMountRef = useRef(true)
  useEffect(() => {
    const onMount = focusOnMountRef.current
    focusOnMountRef.current = false
    if (focus === null) return
    setSelected(focus)
    setQuery('')
    if (!onMount) providers.refresh()
    onFocused()
  }, [focus])
  // Ordering snapshot mirrors the model list: taken when the rail first gets
  // data, never on toggles. Toggling a provider only flips its switch; the
  // order updates when the view next mounts (tab switch).
  const [sortDisabled, setSortDisabled] = useState<Readonly<Record<string, boolean>>>({})
  const snapshotTakenRef = useRef(false)
  const takeSortSnapshot = useCallback((list: readonly ProviderView[]): void => {
    const next: Record<string, boolean> = {}
    for (const provider of list) next[provider.id] = !(provider.enabled ?? true)
    setSortDisabled(next)
  }, [])
  // Changes still being saved, laid over the loaded data. One that fails is just
  // dropped, so the screen falls back to what Prism last reported.
  const [pending, setPending] = useState<readonly { readonly id: string; readonly patch: Partial<ProviderView> }[]>([])
  const loaded = providers.state.kind === 'ready' ? providers.state.value : null
  const stale = providers.state.kind === 'ready' && providers.state.stale !== undefined
  const list = useMemo(
    () => (loaded?.providers ?? []).map((provider) =>
      pending.reduce((row, change) => (change.id === row.id ? { ...row, ...change.patch } : row), provider),
    ),
    [loaded, pending],
  )
  useEffect(() => {
    if (loaded === null || snapshotTakenRef.current) return
    snapshotTakenRef.current = true
    takeSortSnapshot(loaded.providers)
  }, [loaded, takeSortSnapshot])

  const { dismiss } = providerTask
  useEffect(() => {
    if (loaded !== null && !stale) dismiss(unanswered)
  }, [loaded, stale, dismiss])

  function showSaved(generation: number, change: (list: readonly ProviderView[]) => readonly ProviderView[]): void {
    providers.set((current) => {
      if (generation <= current.generation) return current
      return {
        ...current,
        // A bigger step means changes this list has not loaded yet; keeping the old
        // generation makes the next save read them first.
        generation: generation === current.generation + 1 ? generation : current.generation,
        providers: change(current.providers),
      }
    })
    providers.refresh()
  }

  function onSaved(saved: ProviderMutationResponse): void {
    showSaved(saved.generation, (rows) => rows.map((row) => (row.id === saved.provider.id ? saved.provider : row)))
  }

  async function changeProvider(
    id: string,
    patch: Partial<ProviderView>,
    save: () => Promise<ProviderMutationResponse>,
  ): Promise<void> {
    const change = { id, patch }
    setPending((prev) => [...prev, change])
    try {
      onSaved(await save())
    } catch (err: unknown) {
      providers.refresh()
      throw err
    } finally {
      setPending((prev) => prev.filter((entry) => entry !== change))
    }
  }
  const needle = query.trim().toLowerCase()
  const filtered = useMemo(
    () =>
      list.filter(
        (provider) =>
          needle === '' ||
          provider.id.toLowerCase().includes(needle) ||
          wireLabel(provider.wire).toLowerCase().includes(needle) ||
          (provider.models ?? []).some((model) => model.toLowerCase().includes(needle)),
      ),
    [list, needle],
  )
  const activeId = useMemo(() => {
    if (selected !== null && filtered.some((p) => p.id === selected)) return selected
    return filtered[0]?.id ?? null
  }, [filtered, selected])
  const active = activeId === null ? null : list.find((p) => p.id === activeId) ?? null

  async function remove(id: string, generation: number): Promise<void> {
    const deleted = await providerTask.run(() => api.deleteProvider(id, generation))
    if (deleted === undefined) {
      providers.refresh()
      return
    }
    setSelected(null)
    showSaved(deleted.generation, (rows) => rows.filter((row) => row.id !== id))
  }

  async function toggleProvider(provider: ProviderView, generation: number): Promise<void> {
    if (providerTask.running) return
    const next = !(provider.enabled ?? true)
    await providerTask.run(() =>
      changeProvider(provider.id, { enabled: next }, () => editProvider(provider, generation, () => ({ enabled: next }))),
    )
  }

  return (
    <section className="screen" aria-labelledby="h-providers">
      <PageHeader
        id="h-providers"
        icon="#i-plug"
        title="Providers"
        actions={
          <>
            <Button tone="ghost" onClick={() => setPastingLink(true)}>
              Add from link
            </Button>
            <Button tone="primary" onClick={() => setCreating(true)}>
              New provider
            </Button>
          </>
        }
      />
      <StaleNotice state={providers.state} />
      {providerTask.error && <Banner tone="error" title="Couldn’t change the provider">{describeError(providerTask.error)}</Banner>}
      <AsyncBoundary<ProvidersViewData>
        state={providers.state}
        loadingLabel="Loading providers…"
        empty={<Empty icon="#i-plug" title="No providers configured." />}
        onRetry={() => providers.refresh()}
      >
        {(all) => {
          const detail: ReactNode = active === null ? (
            <Empty icon="#i-plug" title="No provider matches the current filter.">Clear the search to see every provider.</Empty>
          ) : (
            <div key={`detail-${active.id}`} className="prov-detail-wrap">
              <ProviderDetail
                provider={active}
                data={all}
                stale={stale}
                modelFilter={query}
                onChange={changeProvider}
                onSaved={onSaved}
                onReload={() => providers.refresh()}
                onEdit={() => setEditing(active.id)}
                onDelete={() => void remove(active.id, all.generation)}
                onToggleProvider={(p) => void toggleProvider(p, all.generation)}
              />
            </div>
          )
          if (all.providers.length === 0) {
            return (
              <Empty
                icon="#i-plug"
                title="No providers configured."
                action={
                  <div className="ctl-row">
                    <Button tone="ghost" onClick={() => setPastingLink(true)}>Add from link</Button>
                    <Button tone="primary" onClick={() => setCreating(true)}>New provider</Button>
                  </div>
                }
              >
                Add a provider to start routing requests.
              </Empty>
            )
          }
          return (
            <div className="prov-split">
              <aside className="panel prov-rail" aria-label="Provider list">
                <div className="prov-rail__head">
                  <SearchInput
                    id="provider-search"
                    value={query}
                    onChange={setQuery}
                    placeholder="Filter by id, wire, or model"
                    hotkey
                  />
                  <div className="prov-rail__count">
                    <span>providers</span>
                    <span className="num">{filtered.length}</span>
                  </div>
                </div>
                <div className="prov-rail__list">
                  {filtered.length === 0 ? <p className="prov-models__empty">No providers match.</p> : null}
                  {sortProviders(filtered, sortDisabled).map((provider) => {
                    const isActive = provider.id === activeId
                    const on = provider.enabled ?? true
                    return (
                      <div
                        key={provider.id}
                        className={`lrow lrow--click${isActive ? ' lrow--sel' : ''}${on ? '' : ' lrow--off'}`}
                        role="button"
                        tabIndex={0}
                        onClick={() => {
                          setSelected(provider.id)
                          setEditing(null)
                        }}
                        onKeyDown={(event) => {
                          if (event.target !== event.currentTarget) return
                          if (event.key !== 'Enter' && event.key !== ' ') return
                          event.preventDefault()
                          setSelected(provider.id)
                          setEditing(null)
                        }}
                        aria-current={isActive ? 'true' : undefined}
                      >
                        <span className="lrow__lead"><span className={`dot ${on ? 'dot-ok' : 'dot-muted'}`} aria-hidden="true" /></span>
                        <div className="lrow__main">
                          <div className="lrow__title"><span>{provider.id}</span></div>
                          <div className="lrow__sub lrow__sub--mono">
                            {wireLabel(provider.wire)} · {enabledModelCount(provider)} models
                          </div>
                        </div>
                        <div
                          className="lrow__side"
                          onClick={(event) => event.stopPropagation()}
                          onKeyDown={(event) => event.stopPropagation()}
                        >
                          <Toggle
                            checked={on}
                            onChange={() => void toggleProvider(provider, all.generation)}
                            label={`${provider.id} enabled`}
                            visuallyHidden
                          />
                        </div>
                      </div>
                    )
                  })}
                </div>
              </aside>
              {detail}
            </div>
          )
        }}
      </AsyncBoundary>
      {creating || editing !== null ? (
        <AsyncBoundary<ProvidersViewData>
          state={providers.state}
          loadingLabel="Preparing form…"
          empty={null}
        >
          {(all) => {
            const target = editing === null ? null : all.providers.find((p) => p.id === editing) ?? null
            return (
              <ProviderModal
                existing={creating ? null : target}
                generation={all.generation}
                onCancel={() => {
                  setCreating(false)
                  setEditing(null)
                }}
                onSaved={(savedId) => {
                  setCreating(false)
                  setEditing(null)
                  setSelected(savedId)
                  providers.refresh()
                }}
              />
            )
          }}
        </AsyncBoundary>
      ) : null}
      {pastingLink ? (
        <PasteLinkDialog
          onCancel={() => setPastingLink(false)}
          onSubmit={(link) => {
            setPastingLink(false)
            onConnectLink(link)
          }}
        />
      ) : null}
    </section>
  )
}
