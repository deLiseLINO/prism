import { useState } from 'react'
import type { ProviderView } from '@prism/contracts'
import { Banner, Button, Field, TextInput, Toggle } from './Ui'
import { Dialog, DialogSection } from './Patterns'
import { useTask, describeError } from '../useAsync'
import { ApiError, api } from '../api'
import { currentHost } from '../ActiveHost'
import { EditConflict, editProvider, mergeField, saveConfig, withProvider } from '../configEdits'
import { WIRE_CHOICES, wireLabel } from '../wires'
import { useExperimentalFlags } from '../experimental'
import { RenameChanges, useRenameDraft } from './ProviderRename'

const BASE_URL_WIRES: readonly string[] = ['responses', 'messages', 'chat', 'google']

export interface ProviderModalProps {
  readonly existing: ProviderView | null
  readonly generation: number
  readonly onCancel: () => void
  readonly onSaved: (id: string) => void
}

export function ProviderModal({ existing: initial, generation: initialGeneration, onCancel, onSaved }: ProviderModalProps): JSX.Element {
  const [{ existing, generation }, setBaseline] = useState({ existing: initial, generation: initialGeneration })
  const [id, setId] = useState(existing?.id ?? '')
  const [wire, setWire] = useState<string>(existing?.wire ?? 'responses')
  const [baseURL, setBaseURL] = useState(existing?.baseURL ?? '')
  const [apiKey, setApiKey] = useState('')
  const { flags } = useExperimentalFlags()
  const savedDirect = existing?.direct ?? flags.directProviders
  // null until the toggle leaves its saved position.
  const [directDraft, setDirectDraft] = useState<boolean | null>(null)
  const task = useTask()
  const rename = useRenameDraft(existing?.id ?? null, id, generation)

  const idMissing = id.trim() === ''
  const baseURLMissing =
    BASE_URL_WIRES.includes(wire) &&
    baseURL.trim() === '' &&
    (existing === null || (existing.baseURL ?? '') === '')
  const invalid = idMissing || baseURLMissing || rename.problem !== null || (rename.renaming && !rename.ready)

  async function save(): Promise<void> {
    if (invalid) return
    const host = currentHost()
    const trimmedBase = baseURL.trim()
    const trimmedKey = apiKey.trim()
    const credential = trimmedKey === '' ? {} : { credential: trimmedKey }
    const nextId = id.trim()
    if (existing === null) {
      const created = await task.run(() =>
        saveConfig({ generation }, api.providers, (latest) =>
          api.createProvider({
            id: nextId,
            wire,
            ...(trimmedBase === '' ? {} : { baseURL: trimmedBase }),
            ...(directDraft === null ? {} : { direct: directDraft }),
            ...credential,
            expectedGeneration: latest.generation,
          }),
        ),
      )
      if (created === undefined) return
    } else {
      const base = existing
      function changes(current: ProviderView) {
        if (currentHost() !== host) throw new EditConflict('Machine')
        const nextWire = mergeField('Wire', base.wire, current.wire, wire)
        const nextURL = mergeField('Base URL', base.baseURL, current.baseURL, trimmedBase || base.baseURL)
        const nextDirect = mergeField('Direct connection', base.direct, current.direct, directDraft ?? base.direct)
        if (current !== base && (trimmedKey || nextURL !== current.baseURL)) {
          if (trimmedKey && current.baseURL !== base.baseURL && current.baseURL !== trimmedBase) throw new EditConflict('Base URL')
          const before = base.credential
          const now = current.credential
          if (before.state !== now.state || before.revision !== now.revision || (trimmedKey && before.state !== 'unset' && !before.revision)) {
            throw new EditConflict('API key')
          }
        }
        return {
          ...(nextWire === current.wire ? {} : { wire: nextWire }),
          ...(nextURL === current.baseURL ? {} : { baseURL: nextURL }),
          ...(nextDirect === current.direct ? {} : { direct: nextDirect }),
          ...credential,
        }
      }
      let target = existing
      let version = generation
      if (rename.renaming) {
        const outcome = await task.run(() =>
          withProvider(existing, generation, (current, expectedGeneration) => {
            changes(current)
            return api.renameProvider(existing.id, { to: rename.to, expectedGeneration })
          }),
        )
        if (outcome === undefined) return
        if (outcome.kind === 'blocked') {
          rename.blockedOnCommit(outcome.conflicts)
          return
        }
        version = outcome.response.generation
        target = outcome.response.provider ?? { ...existing, id: rename.to }
        setBaseline({ existing: { ...base, id: rename.to }, generation: version })
      }
      if (wire !== existing.wire || (trimmedBase && trimmedBase !== existing.baseURL) || trimmedKey || directDraft !== null) {
        const saved = await task.run(() => editProvider(target, version, changes))
        if (saved === undefined) return
      }
    }
    setApiKey('')
    onSaved(nextId)
  }

  return (
    <Dialog
      label={existing === null ? 'New provider' : 'Edit provider ' + existing.id}
      title={<span className={existing === null ? undefined : 'num'}>{existing === null ? 'New provider' : existing.id}</span>}
      subtitle={<span className="badge badge--muted num">{wireLabel(existing === null ? wire : existing.wire)}</span>}
      onClose={onCancel}
      footer={
        <>
          <span className="ctl-spacer" />
          <Button tone="ghost" onClick={onCancel} disabled={task.running}>
            Cancel
          </Button>
          <Button tone="primary" onClick={() => void save()} disabled={task.running || invalid} busy={task.running}>
            {existing === null ? 'Create provider' : 'Save changes'}
          </Button>
        </>
      }
      error={
        task.error !== null ? (
          <Banner tone="error" title={task.error instanceof ApiError && task.error.code === 'rename_incomplete' ? 'Rename saved, data still moving' : 'Couldn’t save the provider'}>
            {describeError(task.error)}
            {(task.error instanceof ApiError && task.error.code === 'stale_generation') || task.error instanceof EditConflict ? (
              <Button tone="ghost" size="sm" onClick={() => onSaved(existing?.id ?? id.trim())}>Reload settings</Button>
            ) : null}
          </Banner>
        ) : undefined
      }
    >
      <DialogSection label="Identity">
        <Field
          label="ID"
          htmlFor="prov-id"
          hint={existing === null ? undefined : rename.problem ?? 'Clients see this provider’s models as <id>/<model>.'}
        >
          <TextInput id="prov-id" value={id} onChange={setId} autoComplete="off" spellCheck={false} />
        </Field>
        <div className="field">
          <span className="dlg__field-label">Wire</span>
          {existing !== null && WIRE_CHOICES.every((w) => w.value !== wire) ? (
            <span className="badge badge--muted num">{wireLabel(existing.wire)}</span>
          ) : (
            <div className="seg seg--wrap" role="group" aria-label="Provider wire">
              {WIRE_CHOICES.map((option) => (
                <button
                  key={option.value}
                  type="button"
                  className="seg-btn"
                  aria-pressed={wire === option.value}
                  onClick={() => setWire(option.value)}
                >
                  {option.label}
                </button>
              ))}
            </div>
          )}
          <select id="prov-wire" className="sr-only" value={wire} onChange={(e) => setWire(e.target.value)} tabIndex={-1} aria-hidden="true">
            {WIRE_CHOICES.map((option) => (
              <option key={option.value} value={option.value}>{option.label}</option>
            ))}
          </select>
        </div>
        <Field
          label="Base URL"
          htmlFor="prov-base"
          hint={existing === null ? undefined : 'Empty keeps the current value.'}
        >
          <TextInput id="prov-base" value={baseURL} onChange={setBaseURL} />
        </Field>
      </DialogSection>
      {existing !== null && rename.renaming && rename.problem === null ? <RenameChanges from={existing.id} rename={rename} /> : null}
      <DialogSection label="Credential">
        <Field
          label="API key"
          htmlFor="prov-cred"
          hint={existing === null ? undefined : 'Empty keeps the current value.'}
        >
          <TextInput
            id="prov-cred"
            type="password"
            value={apiKey}
            onChange={setApiKey}
            autoComplete="off"
            spellCheck={false}
            placeholder="paste key"
          />
        </Field>
      </DialogSection>
      {BASE_URL_WIRES.includes(wire) ? (
        <DialogSection label="Agents">
          <div className="field">
            <Toggle
              checked={directDraft ?? savedDirect}
              onChange={(next) => setDirectDraft(next === savedDirect ? null : next)}
              label="Connect directly, bypassing Prism"
            />
            <p className="field__hint">
              OMP, OpenCode, Pi and Hermes get this provider’s address and API key and call it themselves. Prism does no failover, usage or logs for those requests.
            </p>
          </div>
        </DialogSection>
      ) : null}
    </Dialog>
  )
}
