import { useState } from 'react'
import type {
  AgentStatus,
  AgentsView,
  IntegrationApplyResult,
  IntegrationId,
  IntegrationRefusal,
  IntegrationStatus,
  IntegrationToggleResponse,
  IntegrationsView as IntegrationsViewData,
} from '@prism/contracts'
import { AsyncBoundary, Button, Confirm, DetailsList, Empty, StaleNotice, Toggle } from '../components/Ui'
import { PageHeader, StatusChip, Toolbar, ToolbarSpacer } from '../components/Patterns'
import { InstallCell } from '../components/InstallCell'
import { useActiveHost } from '../ActiveHost'
import { useExperimentalFlags } from '../experimental'
import { bridge } from '../bridge'
import { api } from '../api'
import { saveConfig } from '../configEdits'
import { navigateTo } from '../routing'
import { useAsync, useTask, describeError } from '../useAsync'
import type { UseTaskResult } from '../useAsync'



export type RowState = 'managed' | 'unmanaged' | 'uninstalled' | 'drift' | 'blocked' | 'conflict'

export function rowState(status: IntegrationStatus): RowState {
  if (status.blocked === true) return 'blocked'
  if (!status.installed) return 'uninstalled'
  if (status.conflict === 'journal') return 'conflict'
  if (status.drift) return 'drift'
  return status.managed ? 'managed' : 'unmanaged'
}

type JournalAction = 'apply' | 'rollback'

export function baseName(path: string): string {
  return path.slice(Math.max(path.lastIndexOf('/'), path.lastIndexOf('\\')) + 1)
}

function journalDialogCopy(action: JournalAction, id: IntegrationId, fileName: string): {
  readonly title: string
  readonly detail: string
  readonly note: string
  readonly confirmLabel: string
} {
  const fields = id === 'claude' ? 'Prism environment fields' : id === 'codex' ? 'Prism routing fields and managed fence' : 'Prism provider block'
  if (action === 'apply') {
    return {
      title: `Reconnect ${fileName || id}?`,
      detail: `Prism cannot use its saved recovery metadata safely. This can follow config edits, damaged metadata, or an unsupported journal. Confirmed reconnect saves the current config, known cache or catalog files, and recovery metadata before updating the ${fields}. The current config becomes the new rollback baseline.`,
      note: 'Old originals remain in the saved backups but are not automatically restorable. New Rollback restores the pre-reconnect state, not those originals. Keep a separate copy of any config you want to preserve.',
      confirmLabel: 'Reconnect',
    }
  }
  return {
    title: `Remove Prism from ${fileName || id}?`,
    detail: `Prism saves the current config and recovery metadata, then removes only the ${fields}. Unrelated config is kept. Earlier originals are not restored.`,
    note: 'Unknown side files may remain. Keep a separate copy of any config you want to preserve. Saved backup paths will be shown after the operation, including if it fails.',
    confirmLabel: id === 'claude' ? 'Remove Prism fields' : id === 'codex' ? 'Remove Prism routing' : 'Remove Prism block',
  }
}

function savedPaths(result: IntegrationApplyResult): readonly string[] {
  return [...new Set([...(result.backups ?? []), ...(result.backup === undefined ? [] : [result.backup])])]
}

// Bulk targets mirror the per-card buttons except already-converged cards are
// excluded, so each bulk button disables itself when there is nothing to do.
export function applyTargets(list: readonly IntegrationStatus[]): readonly IntegrationStatus[] {
  return list.filter((status) => {
    const state = rowState(status)
    return status.installed && state !== 'blocked' && state !== 'conflict' && state !== 'managed'
  })
}

export function rollbackTargets(list: readonly IntegrationStatus[]): readonly IntegrationStatus[] {
  return list.filter((status) => status.installed && status.managed && rowState(status) !== 'blocked' && rowState(status) !== 'conflict')
}

export function visibleIntegrations(list: readonly IntegrationStatus[], showOtherAgents: boolean): readonly IntegrationStatus[] {
  return showOtherAgents ? list : list.filter((status) => status.id === 'omp' || status.id === 'opencode')
}

const stateTone: Record<RowState, 'ok' | 'warn' | 'danger' | 'muted'> = {
  managed: 'ok',
  unmanaged: 'muted',
  uninstalled: 'muted',
  drift: 'warn',
  blocked: 'danger',
  conflict: 'warn',
}

const stateLabel: Record<RowState, string> = {
  managed: 'managed',
  unmanaged: 'unmanaged',
  uninstalled: 'not found',
  drift: 'Needs update',
  blocked: 'Can’t edit',
  conflict: 'Needs repair',
}

interface RefusalNote {
  readonly title: string
  readonly refusals: readonly IntegrationRefusal[]
}

function refusalText(refusal: IntegrationRefusal): string {
  return refusal.reason === '' ? 'Prism gave no reason. Look in prism.log.' : refusal.reason
}

function RefusalBanner({ note, onDismiss }: { readonly note: RefusalNote; readonly onDismiss?: () => void }): JSX.Element {
  return (
    <div className="lrow-note" role="alert">
      <div className="lrow-note__body">
        <p className="lrow-note__title">{note.title}</p>
        {note.refusals.map((refusal, index) => <p key={index}>{refusalText(refusal)}</p>)}
      </div>
      {note.refusals.some((refusal) => refusal.code === 'no_models') ? (
        <Button tone="primary" size="sm" onClick={() => navigateTo('providers')}>
          Open Providers
        </Button>
      ) : null}
      {onDismiss !== undefined ? (
        <button type="button" className="lrow-note__close" aria-label="Dismiss" onClick={onDismiss}>
          ×
        </button>
      ) : null}
    </div>
  )
}

export async function setIntegrationEnabled(
  id: IntegrationId,
  next: boolean,
  expectedGeneration: number,
  notify: () => void,
): Promise<IntegrationToggleResponse> {
  return saveConfig({ generation: expectedGeneration }, () => {
    notify()
    return api.integrationsStatus()
  }, (latest) => api.integrationToggle(id, { enabled: next, expectedGeneration: latest.generation }))
}

interface IntegrationCardProps {
  readonly status: IntegrationStatus
  readonly agent: AgentStatus | undefined
  readonly bulkBusy: boolean
  readonly generation: number
  readonly synced: boolean
  readonly onChanged: () => void
}
function IntegrationCard({
  status,
  agent,
  bulkBusy,
  generation,
  synced,
  onChanged,
}: IntegrationCardProps): JSX.Element {

  const applyTask = useTask()
  const rollbackTask = useTask()
  const toggleTask = useTask()
  const busy = applyTask.running || rollbackTask.running || toggleTask.running || bulkBusy
  const taskError = applyTask.error ?? rollbackTask.error ?? toggleTask.error
  const [actionError, setActionError] = useState<RefusalNote | null>(null)
  const [pendingTakeover, setPendingTakeover] = useState<IntegrationApplyResult & { readonly ok: false } | null>(null)
  const [journalDialog, setJournalDialog] = useState<JournalAction | null>(null)
  const [receipt, setReceipt] = useState<{ readonly kind: JournalAction; readonly result: IntegrationApplyResult } | null>(null)
  const state = rowState(status)
  const blocked = state === 'blocked'
  const needsRepair = blocked || state === 'conflict'
  const configPath = status.targetPath ?? ''
  const fileName = baseName(configPath)
  const dialogCopy = journalDialog === null ? null : journalDialogCopy(journalDialog, status.id, fileName)
  const backups = receipt === null ? [] : savedPaths(receipt.result)

  function review(action: JournalAction): void {
    if (busy || blocked) return
    setPendingTakeover(null)
    setJournalDialog(action)
  }

  async function toggle(id: IntegrationId, next: boolean, expectedGeneration: number): Promise<void> {
    const result = await toggleTask.run(() =>
      setIntegrationEnabled(id, next, expectedGeneration, onChanged),
    )
    if (result === undefined) return
    onChanged()
  }

  async function apply(id: IntegrationId, force: boolean): Promise<void> {
    if (busy || blocked) return
    if (state === 'conflict' && !force) {
      review('apply')
      return
    }
    const result = await applyTask.run(() => api.integrationApply(id, force))
    if (result === undefined) return
    setReceipt({ kind: 'apply', result })
    onChanged()
    if (!result.ok) {
      if (result.conflict === 'journal' && !force) {
        setJournalDialog('apply')
        setPendingTakeover(null)
        setActionError(null)
        return
      }
      if (result.retryable === true && !force && result.conflict === undefined) {
        setPendingTakeover(result)
        setActionError(null)
        return
      }
      setPendingTakeover(null)
      setJournalDialog(null)
      setActionError({ title: result.code === 'no_models' ? 'No models to add yet' : `Couldn’t update ${id}`, refusals: [result] })
      return
    }
    setPendingTakeover(null)
    setJournalDialog(null)
    setActionError(null)
  }

  async function rollback(id: IntegrationId, force: boolean): Promise<void> {
    if (busy || blocked) return
    if (state === 'conflict' && !force) {
      review('rollback')
      return
    }
    const result = await rollbackTask.run(() => api.integrationRollback(id, force))
    if (result === undefined) return
    setReceipt({ kind: 'rollback', result })
    onChanged()
    if (!result.ok) {
      if (result.conflict === 'journal' && !force) {
        setJournalDialog('rollback')
        setActionError(null)
        return
      }
      setJournalDialog(null)
      setActionError({ title: `Couldn’t roll back ${id}`, refusals: [result] })
      return
    }
    setJournalDialog(null)
    setActionError(null)
  }

  return (
    <div className="int-item">
      <div className="lrow lrow--nolead int-row">
        <div className="lrow__main">
          <div className="lrow__title">
            <span>{status.id}</span>
            <StatusChip tone={stateTone[state]}>{stateLabel[state]}</StatusChip>
          </div>
          <div className="lrow__sub-line">
            {status.targetPath !== null && status.targetPath !== '' ? (
              <span className="int-path" title={status.targetPath}>{status.targetPath}</span>
            ) : (
              <span className="int-path int-path--empty">no config path</span>
            )}
            <span className="int-src">{needsRepair ? status.enabled ? 'auto-apply paused until repaired' : 'auto-apply off; repair needed' : status.endpoint ?? (status.managed ? 'calls the providers directly' : 'not connected')}</span>
          </div>
          {agent !== undefined ? (
            <InstallCell status={agent} onChanged={onChanged} />
          ) : (
            <span className="int-path int-path--empty">app not checked on this machine</span>
          )}
        </div>
        <div className="lrow__side">
          {synced ? <span className="note">Synced from this machine</span> : null}
          <Toggle
            checked={status.enabled}
            onChange={(next) => void toggle(status.id, next, generation)}
            label="Auto-apply"
            disabled={!status.installed || synced || busy}
          />
          <Button
            tone={status.managed ? 'ghost' : 'primary'}
            onClick={() => void apply(status.id, false)}
            busy={applyTask.running}
            disabled={!status.installed || blocked || busy}
          >
            Apply
          </Button>
          <Button
            tone="ghost"
            onClick={() => void rollback(status.id, false)}
            busy={rollbackTask.running}
            disabled={!status.installed || (!status.managed && state !== 'conflict') || blocked || busy}
          >
            Rollback
          </Button>
        </div>
      </div>
      {needsRepair ? (
        <div
          className={`lrow-note ${blocked ? '' : 'lrow-note--warn lrow-note--click'}`}
          role="status"
          onClick={() => review('apply')}
        >
          <div className="lrow-note__body">
            <p className="lrow-note__title">{blocked ? 'Can’t edit this config' : 'Needs repair'}</p>
            <p>{refusalText({ reason: status.detail })}</p>
            <p>{status.enabled ? 'Auto-apply is paused until this is repaired.' : 'Auto-apply is off. This still needs repair before applying.'}</p>
          </div>
          {!blocked ? (
            <Button tone="primary" size="sm" disabled={busy} onClick={() => review('apply')}>
              Review
            </Button>
          ) : null}
        </div>
      ) : null}
      {taskError !== null ? (
        <div className="lrow-note" role="alert">
          <span className="lrow-note__msg">{describeError(taskError)}</span>
        </div>
      ) : null}
      {taskError === null && actionError !== null ? (
        <RefusalBanner note={actionError} onDismiss={() => setActionError(null)} />
      ) : null}
      {taskError === null && actionError === null && pendingTakeover === null && journalDialog === null && !needsRepair && status.lastRefusal !== undefined ? (
        <RefusalBanner note={{ title: 'Auto-apply didn’t run', refusals: [status.lastRefusal] }} />
      ) : null}
      {!blocked && taskError === null && pendingTakeover !== null ? (
        <div className="lrow-confirm">
          <Confirm
            title={`Replace your settings in ${fileName || pendingTakeover.id}?`}
            detail={`${pendingTakeover.reason} Prism will save your values and put them back when you roll back.`}
            confirmLabel="Replace"
            busy={busy}
            onCancel={() => setPendingTakeover(null)}
            onConfirm={() => void apply(pendingTakeover.id, true)}
          />
        </div>
      ) : null}
      {!blocked && journalDialog !== null && dialogCopy !== null ? (
        <div className="lrow-confirm">
          <Confirm
            tone="warn"
            title={dialogCopy.title}
            detail={dialogCopy.detail}
            note={dialogCopy.note}
            details={configPath === '' ? undefined : [{ label: 'Config', value: configPath }]}
            confirmLabel={dialogCopy.confirmLabel}
            busy={busy}
            onCancel={() => setJournalDialog(null)}
            onConfirm={() => void (journalDialog === 'apply' ? apply(status.id, true) : rollback(status.id, true))}
          />
        </div>
      ) : null}
      {receipt !== null && backups.length > 0 ? (
        <div className={`lrow-note ${receipt.result.ok ? 'lrow-note--ok' : 'lrow-note--warn'}`} role="status">
          <div className="lrow-note__body">
            <p className="lrow-note__title">{receipt.result.ok ? receipt.kind === 'apply' ? 'Applied; backups saved' : 'Prism configuration removed; backups saved' : 'Operation failed; backups saved'}</p>
            <p>These paths were saved by the operation. Keep them if you need to recover earlier config or metadata.</p>
            <DetailsList rows={backups.map((path, index) => ({ label: `Backup ${index + 1}`, value: path }))} />
          </div>
          <button
            type="button"
            className="lrow-note__close"
            aria-label="Dismiss backups"
            onClick={() => setReceipt(null)}
          >
            ×
          </button>
        </div>
      ) : null}
    </div>
  )
}

interface IntegrationsBoardProps {
  readonly list: readonly IntegrationStatus[]
  readonly byAgent: ReadonlyMap<string, AgentStatus>
  readonly generation: number
  readonly synced: boolean
  readonly onChanged: () => void
}

function IntegrationsBoard({ list, byAgent, generation, synced, onChanged }: IntegrationsBoardProps): JSX.Element {
  const applyAllTask = useTask()
  const rollbackAllTask = useTask()
  const bulkBusy = applyAllTask.running || rollbackAllTask.running
  const bulkTaskError = applyAllTask.error ?? rollbackAllTask.error
  const [bulkError, setBulkError] = useState<RefusalNote | null>(null)
  const [bulkBackups, setBulkBackups] = useState<readonly { readonly label: string; readonly value: string }[]>([])
  const applies = applyTargets(list)
  const rollbacks = rollbackTargets(list)
  const installed = list.filter((s) => s.installed).length
  const managed = list.filter((s) => rowState(s) === 'managed').length
  const drift = list.filter((s) => rowState(s) === 'drift').length
  const blocked = list.filter((s) => rowState(s) === 'blocked').length
  const conflicts = list.filter((s) => rowState(s) === 'conflict').length

  async function runBulk(
    task: UseTaskResult,
    targets: readonly IntegrationStatus[],
    mode: 'apply' | 'rollback',
  ): Promise<void> {
    const failures: IntegrationRefusal[] = []
    setBulkBackups([])
    const refused = await task.run(async () => {
      for (const target of targets) {
        const result = mode === 'apply'
          ? await api.integrationApply(target.id, false)
          : await api.integrationRollback(target.id, false)
        const paths = savedPaths(result)
        if (paths.length > 0) {
          setBulkBackups((previous) => [...previous, ...paths.map((path, index) => ({ label: `${target.id} backup ${index + 1}`, value: path }))])
        }
        if (!result.ok) {
          const next = result.retryable === true && result.conflict === undefined ? ' Use Apply on its row to choose whether Prism replaces it.' : ''
          failures.push({ reason: `${target.id}: ${refusalText(result)}${next}`, code: result.code })
        }
        onChanged()
      }
      return failures.length
    })
    if (refused === undefined) return
    setBulkError(refused === 0 ? null : { title: `Couldn’t ${mode === 'apply' ? 'update' : 'roll back'} ${refused} of ${targets.length}`, refusals: failures })
  }

  return (
    <>
      <Toolbar label="Integration actions">
        <div className="int-stats" role="status">
          <span className="chip"><span className="int-stat__n">{installed}</span>{installed === 1 ? 'config found' : 'configs found'}</span>
          <span className="chip"><span className="int-stat__n">{managed}</span>managed</span>
          <span className="chip"><span className="int-stat__n">{drift}</span>needs update</span>
          <span className="chip"><span className="int-stat__n">{blocked}</span>can’t edit</span>
          <span className="chip"><span className="int-stat__n">{conflicts}</span>needs repair</span>
        </div>
        <ToolbarSpacer />
        <Button
          tone="ghost"
          busy={rollbackAllTask.running}
          disabled={bulkBusy || rollbacks.length === 0}
          onClick={() => void runBulk(rollbackAllTask, rollbacks, 'rollback')}
        >
          Rollback all
        </Button>
        <Button
          tone="primary"
          busy={applyAllTask.running}
          disabled={bulkBusy || applies.length === 0}
          onClick={() => void runBulk(applyAllTask, applies, 'apply')}
        >
          Apply all
        </Button>
      </Toolbar>
      {bulkTaskError !== null ? (
        <div className="lrow-note" role="alert">
          <span className="lrow-note__msg">{describeError(bulkTaskError)}</span>
        </div>
      ) : bulkError !== null ? (
        <RefusalBanner note={bulkError} onDismiss={() => setBulkError(null)} />
      ) : null}
      {bulkBackups.length > 0 ? (
        <div className="lrow-note" role="status">
          <div className="lrow-note__body">
            <p className="lrow-note__title">Bulk operation backups</p>
            <DetailsList rows={bulkBackups} />
          </div>
        </div>
      ) : null}
      <div className="list">
        {list.map((status) => (
          <IntegrationCard
            key={status.id}
            status={status}
            agent={byAgent.get(status.id)}
            bulkBusy={bulkBusy}
            generation={generation}
            synced={synced}
            onChanged={onChanged}
          />
        ))}
      </div>
    </>
  )
}

export function IntegrationsView(): JSX.Element {
  const { host: selected, hosts } = useActiveHost()
  const synced = selected !== 'local' && hosts.find((entry) => entry.id === selected)?.autoSync === true
  const { flags } = useExperimentalFlags()
  const statuses = useAsync<IntegrationsViewData>(() => api.integrationsStatus(), [selected])
  const agents = useAsync<AgentsView>(
    () => selected === 'local' ? bridge.agents.status() : Promise.resolve({ agents: [] }),
    [selected],
  )
  const agentList = agents.state.kind === 'ready' ? agents.state.value.agents : []
  const byAgent = new Map(agentList.map((a) => [a.id, a]))

  return (
    <section className="screen" aria-labelledby="h-integrations">
      <PageHeader id="h-integrations" icon="#i-puzzle" title="Integrations" />
      <StaleNotice state={statuses.state} />
      <AsyncBoundary<IntegrationsViewData>
        state={statuses.state}
        loadingLabel={`Loading integrations on ${selected}…`}
        empty={<Empty icon="#i-puzzle" title="No integrations reported." />}
        onRetry={() => statuses.refresh()}
      >
        {(all) => (
          <IntegrationsBoard
            key={selected}
            list={visibleIntegrations(all.integrations, flags.otherAgents)}
            byAgent={byAgent}
            generation={all.generation}
            synced={synced}
            onChanged={() => {
              statuses.refresh()
              agents.refresh()
            }}
          />
        )}
      </AsyncBoundary>
    </section>
  )
}
