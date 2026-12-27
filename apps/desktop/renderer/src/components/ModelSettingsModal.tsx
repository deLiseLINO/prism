import { useState, type MouseEvent } from 'react'
import type { ModelCostView, ModelSettingsView } from '@prism/contracts'
import { Button, Toggle } from './Ui'
import { Dialog, DialogSection } from './Patterns'
import { OVERRIDE_WIRES, isOverridableWire, wireLabel, type OverrideWire } from '../wires'

const CONTEXT_PRESETS: readonly { readonly value: number; readonly label: string }[] = [
  { value: 32000, label: '32k' },
  { value: 128000, label: '128k' },
  { value: 256000, label: '256k' },
  { value: 400000, label: '400k' },
  { value: 1000000, label: '1M' },
]

const EFFORTS: readonly string[] = ['minimal', 'low', 'medium', 'high', 'xhigh', 'max']

export type ContextSource = 'listing' | 'catalog' | 'global'
export type FactSource = 'listing' | 'catalog' | 'none'

const COST_LEGS: readonly { readonly key: keyof ModelCostView; readonly label: string }[] = [
  { key: 'input', label: 'Input' },
  { key: 'output', label: 'Output' },
  { key: 'cacheRead', label: 'Cache read' },
  { key: 'cacheWrite', label: 'Cache write' },
]

const ZERO_COST: ModelCostView = { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 }

function costText(cost: ModelCostView | null): Record<keyof ModelCostView, string> {
  const c = cost ?? ZERO_COST
  return { input: String(c.input), output: String(c.output), cacheRead: String(c.cacheRead), cacheWrite: String(c.cacheWrite) }
}

const PRICE_PATTERN = /^\d+(\.\d+)?$/

// A price is a plain non-negative decimal: no sign, comma or exponent.
export function priceProblem(raw: string): string | null {
  if (!PRICE_PATTERN.test(raw)) return 'Enter a non-negative number like 0.25'
  return Number.isFinite(Number(raw)) ? null : 'Number too large'
}

const ALIAS_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._:/+-]*$/

// A name clients may request: letters, digits and . _ : / + -, starting with a
// letter or digit, and not another model's id or alias.
export function aliasProblem(alias: string, model: string, takenNames: readonly string[]): string | null {
  if (alias === '' || alias === model) return null
  if (!ALIAS_PATTERN.test(alias) || alias.includes('//')) return 'Use letters, digits and . _ : / + - only'
  if (takenNames.includes(alias)) return 'Already used by another model'
  return null
}

export function contextCaption(source: ContextSource, n: number): string {
  return `${source} ${fmt(n)}`
}

function fmt(n: number): string {
  return n.toLocaleString('en-US')
}

// The APIs whose requests can hold sound and video.
function carriesMedia(wire: string): boolean {
  return wire === 'chat' || wire === 'responses' || wire === 'google'
}

export interface ModelSettingsDraft {
  readonly alias: string
  readonly contextWindow: number | null
  readonly maxOutput: number | null
  readonly cost: ModelCostView | null
  readonly imageInput: boolean
  readonly imageTouched: boolean
  readonly audioInput: boolean
  readonly audioTouched: boolean
  readonly videoInput: boolean
  readonly videoTouched: boolean
  readonly effortsOverride: boolean
  readonly efforts: ReadonlySet<string>
  readonly wireOverride: OverrideWire | null
}

export function draftFromSettings(
  settings: ModelSettingsView | undefined,
  imageDefault = false,
  audioDefault = false,
  videoDefault = false,
): ModelSettingsDraft {
  return {
    alias: settings?.alias ?? '',
    contextWindow: settings?.contextWindow ?? null,
    maxOutput: settings?.maxOutput ?? null,
    cost: settings?.cost ?? null,
    imageInput: settings?.imageInput ?? imageDefault,
    imageTouched: settings?.imageInput !== undefined,
    audioInput: settings?.audioInput ?? audioDefault,
    audioTouched: settings?.audioInput !== undefined,
    videoInput: settings?.videoInput ?? videoDefault,
    videoTouched: settings?.videoInput !== undefined,
    effortsOverride: (settings?.reasoningEfforts?.length ?? 0) > 0,
    efforts: new Set(settings?.reasoningEfforts ?? []),
    wireOverride: settings?.wire ?? null,
  }
}

export function draftToSettings(draft: ModelSettingsDraft, providerWire: string): ModelSettingsView {
  const alias = draft.alias.trim()
  return {
    ...(alias === '' ? {} : { alias }),
    ...(draft.contextWindow === null ? {} : { contextWindow: draft.contextWindow }),
    ...(draft.maxOutput === null ? {} : { maxOutput: draft.maxOutput }),
    ...(draft.cost === null ? {} : { cost: draft.cost }),
    ...(draft.imageTouched ? { imageInput: draft.imageInput } : {}),
    ...(draft.audioTouched ? { audioInput: draft.audioInput } : {}),
    ...(draft.videoTouched ? { videoInput: draft.videoInput } : {}),
    ...(draft.effortsOverride ? { reasoningEfforts: [...draft.efforts] } : {}),
    ...(draft.wireOverride === null || draft.wireOverride === providerWire ? {} : { wire: draft.wireOverride }),
  }
}

export interface ModelSettingsModalProps {
  readonly providerId: string
  readonly model: string
  readonly isNew: boolean
  readonly fallbackContextWindow: number
  readonly providerWire: string
  readonly contextSource?: ContextSource
  // Image, audio and video input the model has without a manual setting.
  readonly imageDefault?: boolean
  readonly audioDefault?: boolean
  readonly videoDefault?: boolean
  readonly fallbackMaxOutput?: number
  readonly maxOutputSource?: FactSource
  readonly fallbackCost?: ModelCostView
  readonly costSource?: FactSource
  readonly takenNames?: readonly string[]
  readonly initial: ModelSettingsView | undefined
  readonly busy: boolean
  readonly error?: Error | null
  readonly onCancel: () => void
  readonly onSave: (draft: ModelSettingsDraft) => void
}

function contextCustomText(initial: ModelSettingsView | undefined): string {
  const value = initial?.contextWindow
  const preset = CONTEXT_PRESETS.find((p) => p.value === value)
  return preset === undefined && value !== undefined ? String(value) : ''
}

function rowToggle(event: MouseEvent<HTMLDivElement>, apply: () => void): void {
  if ((event.target as HTMLElement).closest('.toggle') !== null) return
  apply()
}

function InputRow({ label, checked, onChange }: {
  readonly label: string
  readonly checked: boolean
  readonly onChange: (checked: boolean) => void
}): JSX.Element {
  return (
    <div className="msm-row msm-row--click" onClick={(event) => rowToggle(event, () => onChange(!checked))}>
      <span>
        <span className="msm-row-name">{label}</span>
      </span>
      <span className="msm-row-right">
        <Toggle checked={checked} onChange={onChange} label={label} visuallyHidden />
      </span>
    </div>
  )
}

export function ModelSettingsModal({
  providerId,
  model,
  isNew,
  fallbackContextWindow,
  providerWire,
  contextSource = 'global',
  imageDefault = false,
  audioDefault = false,
  videoDefault = false,
  fallbackMaxOutput = 0,
  maxOutputSource = 'none',
  fallbackCost,
  costSource = 'none',
  takenNames = [],
  initial,
  busy,
  error,
  onCancel,
  onSave,
}: ModelSettingsModalProps): JSX.Element {
  const [draft, setDraft] = useState<ModelSettingsDraft>(() => draftFromSettings(initial, imageDefault, audioDefault, videoDefault))
  const [custom, setCustom] = useState(() => contextCustomText(initial))

  const [maxText, setMaxText] = useState(() => (initial?.maxOutput === undefined ? '' : String(initial.maxOutput)))
  const [prices, setPrices] = useState(() => costText(initial?.cost ?? null))

  function setMaxOverride(on: boolean): void {
    if (!on) {
      setDraft((d) => ({ ...d, maxOutput: null }))
      setMaxText('')
      return
    }
    const start = fallbackMaxOutput > 0 ? fallbackMaxOutput : 4096
    setDraft((d) => ({ ...d, maxOutput: d.maxOutput ?? start }))
    setMaxText((t) => (t === '' ? String(start) : t))
  }

  function onMaxInput(raw: string): void {
    const digits = raw.replace(/[^0-9]/g, '').slice(0, 9)
    setMaxText(digits)
    setDraft((d) => ({ ...d, maxOutput: digits === '' || Number(digits) === 0 ? null : Number(digits) }))
  }

  function setCostOverride(on: boolean): void {
    if (!on) {
      setDraft((d) => ({ ...d, cost: null }))
      return
    }
    const start = fallbackCost ?? ZERO_COST
    setDraft((d) => ({ ...d, cost: d.cost ?? start }))
    setPrices(costText(start))
  }

  function onPriceInput(key: keyof ModelCostView, raw: string): void {
    setPrices((p) => ({ ...p, [key]: raw }))
    if (priceProblem(raw) === null) {
      setDraft((d) => ({ ...d, cost: { ...(d.cost ?? ZERO_COST), [key]: Number(raw) } }))
    }
  }

  function resetAll(): void {
    setDraft(draftFromSettings(undefined, imageDefault, audioDefault, videoDefault))
    setCustom('')
    setMaxText('')
    setPrices(costText(null))
  }

  function setContextOverride(on: boolean): void {
    if (!on) {
      setDraft((d) => ({ ...d, contextWindow: null }))
      setCustom('')
      return
    }
    setDraft((d) => ({ ...d, contextWindow: d.contextWindow ?? fallbackContextWindow }))
  }

  function setWireOverride(on: boolean): void {
    setDraft((d) => ({
      ...d,
      wireOverride: on ? (d.wireOverride ?? OVERRIDE_WIRES.find((w) => w.value !== providerWire)?.value ?? null) : null,
    }))
  }

  function pickPreset(value: number): void {
    setDraft((d) => ({ ...d, contextWindow: value }))
    setCustom('')
  }

  function pickEffort(effort: string): void {
    setDraft((d) => {
      const efforts = new Set(d.efforts)
      if (!d.effortsOverride) {
        efforts.clear()
        efforts.add(effort)
        return { ...d, effortsOverride: true, efforts }
      }
      if (efforts.has(effort)) efforts.delete(effort)
      else efforts.add(effort)
      return { ...d, efforts }
    })
  }

  function onCustomInput(raw: string): void {
    const digits = raw.replace(/[^0-9]/g, '').slice(0, 9)
    setCustom(digits)
    setDraft((d) => ({ ...d, contextWindow: digits === '' ? null : Number(digits) }))
  }

  const effective = draft.contextWindow ?? fallbackContextWindow
  const ctxOver = draft.contextWindow !== null
  const wireOver = draft.wireOverride !== null
  const wire = draft.wireOverride ?? providerWire
  // On the Responses API the daemon never turns video on by itself, so a
  // default resolved for another API does not carry over to it.
  const videoOn = draft.videoInput && (draft.videoTouched || wire !== 'responses')
  const isPreset = CONTEXT_PRESETS.some((p) => p.value === draft.contextWindow)
  const aliasError = aliasProblem(draft.alias.trim(), model, takenNames)
  const maxOver = draft.maxOutput !== null
  const costOver = draft.cost !== null
  const priceErrors = costOver ? COST_LEGS.filter((leg) => priceProblem(prices[leg.key]) !== null) : []
  const saveDisabled = busy || aliasError !== null || priceErrors.length > 0 || (draft.effortsOverride && draft.efforts.size === 0)
  const nothingToReset = draft.alias === '' && !ctxOver && !maxOver && maxText === '' && !costOver &&
    !draft.imageTouched && !draft.audioTouched && !draft.videoTouched && !draft.effortsOverride && !wireOver

  return (
    <Dialog
      label={isNew ? 'New model ' + model : 'Model settings ' + model}
      title={<span className="num">{model}</span>}
      subtitle={<span className="badge badge--muted">{providerId}</span>}
      onClose={onCancel}
      error={error && <p className="msm-note msm-error" role="alert">{error.message}</p>}
      footer={
        <>
          <Button tone="ghost" onClick={resetAll} disabled={busy || nothingToReset}>
            Reset to defaults
          </Button>
          <span className="ctl-spacer" />
          <Button tone="ghost" onClick={onCancel} disabled={busy}>
            Cancel
          </Button>
          <Button tone="primary" onClick={() => onSave(draft)} disabled={saveDisabled} busy={busy}>
            Save
          </Button>
        </>
      }
    >
          <DialogSection label="Name" meta={<span className="msm-tag num">{draft.alias.trim() === '' ? 'default' : 'alias'}</span>}>
            <div className="msm-ctx msm-ctx--over">
              <div className="msm-custom">
                <span className="msm-custom-k">Alias</span>
                <input
                  className="text-input text-input--mono msm-alias"
                  value={draft.alias}
                  onChange={(event) => setDraft((d) => ({ ...d, alias: event.target.value }))}
                  placeholder={model}
                  aria-label="Model alias"
                  aria-invalid={aliasError !== null}
                  spellCheck={false}
                />
              </div>
              <p className="msm-note">
                {aliasError ?? (draft.alias.trim() === ''
                  ? 'Clients see the provider id. Set a shorter name to publish instead.'
                  : <>Clients see <b className="num">{providerId}/{draft.alias.trim()}</b>; requests still go upstream as <b className="num">{model}</b>.</>)}
              </p>
            </div>
          </DialogSection>
          <DialogSection label="Input">
            <InputRow
              label="Image input"
              checked={draft.imageInput}
              onChange={(imageInput) => setDraft((d) => ({ ...d, imageTouched: true, imageInput }))}
            />
            {carriesMedia(wire) ? (
              <>
                <InputRow
                  label="Audio input"
                  checked={draft.audioInput}
                  onChange={(audioInput) => setDraft((d) => ({ ...d, audioTouched: true, audioInput }))}
                />
                <InputRow
                  label="Video input"
                  checked={videoOn}
                  onChange={(videoInput) => setDraft((d) => ({ ...d, videoTouched: true, videoInput }))}
                />
                {wire === 'responses' && videoOn ? (
                  <p className="msm-note">
                    The model will ask the client for frames through the video_read tool. Turn this on only if the upstream supports that tool.
                  </p>
                ) : null}
              </>
            ) : null}
          </DialogSection>
          <DialogSection label="Context window" meta={<>
                <span className="msm-tag num">{ctxOver ? 'custom' : 'default'}</span>
                <span className="msm-k">Effective</span>
                <span className="msm-v num">{fmt(effective)}</span>
              </>}>
            <div className={'msm-ctx' + (ctxOver ? ' msm-ctx--over' : '')}>
              <div
                className="msm-override msm-row--click"
                onClick={(event) => rowToggle(event, () => setContextOverride(!ctxOver))}
              >
                <span>
                  <span className="msm-row-name">Override context window</span>
                </span>
                <span className="msm-row-right">
                  <Toggle
                    checked={ctxOver}
                    onChange={setContextOverride}
                    label="Override context window"
                    visuallyHidden
                  />
                </span>
              </div>
              <div className="seg seg--wrap" role="group" aria-label="Context window presets">
                {CONTEXT_PRESETS.map((preset) => (
                  <button
                    key={preset.value}
                    type="button"
                    className="seg-btn num"
                    aria-pressed={draft.contextWindow === preset.value}
                    onClick={() => pickPreset(preset.value)}
                  >
                    {preset.label}
                  </button>
                ))}
              </div>
              <div className="msm-custom">
                <span className="msm-custom-k">Custom</span>
                <input
                  className="text-input text-input--num"
                  value={custom}
                  onChange={(event) => onCustomInput(event.target.value)}
                  inputMode="numeric"
                  placeholder={String(fallbackContextWindow)}
                  aria-label="Custom context window"
                />
                <span className="msm-suffix">tokens</span>
              </div>
              <p className="msm-note">
                Effective <b className="num">{fmt(effective)} tokens</b>
                {ctxOver
                  ? ' · applies to this model'
                  : ` · ${contextCaption(contextSource, fallbackContextWindow)}`}
              </p>
            </div>
          </DialogSection>
          <DialogSection label="Max output" meta={<>
                <span className="msm-tag num">{maxOver ? 'custom' : 'default'}</span>
                <span className="msm-k">Effective</span>
                <span className="msm-v num">{maxOver ? fmt(draft.maxOutput ?? 0) : fallbackMaxOutput > 0 ? fmt(fallbackMaxOutput) : 'unknown'}</span>
              </>}>
            <div className={'msm-ctx' + (maxOver ? ' msm-ctx--over' : '')}>
              <div
                className="msm-override msm-row--click"
                onClick={(event) => rowToggle(event, () => setMaxOverride(!maxOver))}
              >
                <span>
                  <span className="msm-row-name">Override max output tokens</span>
                </span>
                <span className="msm-row-right">
                  <Toggle checked={maxOver} onChange={setMaxOverride} label="Override max output tokens" visuallyHidden />
                </span>
              </div>
              <div className="msm-custom">
                <span className="msm-custom-k">Custom</span>
                <input
                  className="text-input text-input--num"
                  value={maxText}
                  onChange={(event) => onMaxInput(event.target.value)}
                  inputMode="numeric"
                  placeholder={fallbackMaxOutput > 0 ? String(fallbackMaxOutput) : 'unknown'}
                  aria-label="Custom max output tokens"
                />
                <span className="msm-suffix">tokens</span>
              </div>
              {!maxOver ? (
                <p className="msm-note">{fallbackMaxOutput > 0 ? `${maxOutputSource} ${fmt(fallbackMaxOutput)}` : 'No limit known'}</p>
              ) : null}
            </div>
          </DialogSection>
          <DialogSection label="Pricing" meta={<>
                <span className="msm-tag num">{costOver ? 'custom' : 'default'}</span>
                <span className="msm-k">USD / 1M tokens</span>
              </>}>
            <div className={'msm-ctx' + (costOver ? ' msm-ctx--over' : '')}>
              <div
                className="msm-override msm-row--click"
                onClick={(event) => rowToggle(event, () => setCostOverride(!costOver))}
              >
                <span>
                  <span className="msm-row-name">Override pricing</span>
                </span>
                <span className="msm-row-right">
                  <Toggle checked={costOver} onChange={setCostOverride} label="Override pricing" visuallyHidden />
                </span>
              </div>
              <div className="msm-prices">
                {COST_LEGS.map((leg) => (
                  <label className="msm-price" key={leg.key}>
                    <span className="msm-custom-k">{leg.label}</span>
                    <input
                      className="text-input text-input--num"
                      value={costOver ? prices[leg.key] : ''}
                      onChange={(event) => onPriceInput(leg.key, event.target.value)}
                      inputMode="decimal"
                      placeholder={fallbackCost === undefined ? '0' : String(fallbackCost[leg.key])}
                      aria-label={`${leg.label} price`}
                      disabled={!costOver}
                      aria-invalid={costOver && priceProblem(prices[leg.key]) !== null}
                    />
                  </label>
                ))}
              </div>
              {priceErrors.length > 0 ? (
                <p className="msm-note msm-error" role="alert">
                  {priceErrors.map((leg) => leg.label).join(', ')}: {priceProblem(prices[priceErrors[0]!.key])}
                </p>
              ) : null}
              {!costOver ? (
                <p className="msm-note">{fallbackCost === undefined ? 'No price known' : `${costSource} price shown as placeholders`}</p>
              ) : null}
            </div>
          </DialogSection>
          <DialogSection label="Reasoning">
            <div className={'msm-rea' + (draft.effortsOverride ? ' msm-rea--over' : '')}>
              <div
                className="msm-override msm-row--click"
                onClick={(event) =>
                  rowToggle(event, () =>
                    setDraft((d) => ({
                      ...d,
                      effortsOverride: !d.effortsOverride,
                      efforts: !d.effortsOverride ? d.efforts : new Set<string>(),
                    })),
                  )
                }
              >
                <span>
                  <span className="msm-row-name">Override reasoning efforts</span>
                </span>
                <span className="msm-row-right">
                  <Toggle
                    checked={draft.effortsOverride}
                    onChange={(effortsOverride) =>
                      setDraft((d) => ({
                        ...d,
                        effortsOverride,
                        efforts: effortsOverride ? d.efforts : new Set<string>(),
                      }))
                    }
                    label="Override reasoning efforts"
                    visuallyHidden
                  />
                </span>
              </div>
              <div className="msm-efforts" role="group" aria-label="Reasoning efforts">
                {EFFORTS.map((effort) => (
                  <button
                    key={effort}
                    type="button"
                    className={'msm-effort num' + (draft.efforts.has(effort) ? ' msm-effort--on' : '')}
                    aria-pressed={draft.efforts.has(effort)}
                    onClick={() => pickEffort(effort)}
                  >
                    {effort}
                  </button>
                ))}
              </div>
            </div>
          </DialogSection>
          {isOverridableWire(providerWire) ? (
            <DialogSection label="API" meta={<>
                  <span className="msm-tag num">{wireOver ? 'custom' : 'default'}</span>
                  <span className="msm-k">Effective</span>
                  <span className="msm-v num">{wireLabel(wire)}</span>
                </>}>
              <div className={'msm-ctx' + (wireOver ? ' msm-ctx--over' : '')}>
                <div
                  className="msm-override msm-row--click"
                  onClick={(event) => rowToggle(event, () => setWireOverride(!wireOver))}
                >
                  <span>
                    <span className="msm-row-name">Override provider API</span>
                  </span>
                  <span className="msm-row-right">
                    <Toggle
                      checked={wireOver}
                      onChange={setWireOverride}
                      label="Override provider API"
                      visuallyHidden
                    />
                  </span>
                </div>
                <div className="seg seg--wrap" role="group" aria-label="API">
                  {OVERRIDE_WIRES.map((option) => (
                    <button
                      key={option.value}
                      type="button"
                      className="seg-btn"
                      aria-pressed={draft.wireOverride === option.value}
                      onClick={() => setDraft((d) => ({ ...d, wireOverride: option.value }))}
                    >
                      {option.label}
                    </button>
                  ))}
                </div>
              </div>
            </DialogSection>
          ) : null}
    </Dialog>
  )
}
