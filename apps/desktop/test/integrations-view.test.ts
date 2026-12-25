import { afterEach, describe, expect, it, vi } from 'vitest'
import { applyTargets, baseName, rollbackTargets, rowState, setIntegrationEnabled, visibleIntegrations } from '../renderer/src/views/IntegrationsView'
import type { IntegrationId, IntegrationStatus } from '@prism/contracts'
import { api, ApiError } from '../renderer/src/api'

vi.mock('../renderer/src/bridge', () => ({
  bridge: {
    agents: { status: vi.fn() },
    management: { call: vi.fn() },
    integrations: { apply: vi.fn(), rollback: vi.fn(), status: vi.fn(), hosts: vi.fn() },
    shell: { openExternal: vi.fn() },
    daemon: { status: vi.fn(), onStatus: vi.fn() },
  },
}))

function status(partial: Partial<IntegrationStatus>): IntegrationStatus {
  return {
    id: 'codex',
    installed: true,
    managed: false,
    enabled: false,
    targetPath: '~/.codex/config.toml',
    endpoint: null,
    drift: false,
    detail: 'installed; no prism-managed bytes present',
    ...partial,
  }
}

describe('integration card row state', () => {
  it('marks an absent client uninstalled when no config problem is reported', () => {
    expect(rowState(status({ installed: false }))).toBe('uninstalled')
  })

  it('derives damaged from the fence detail', () => {
    expect(rowState(status({
      managed: true,
      detail: 'prism: managed fence is damaged (orphaned markers); apply refuses to guess the block extent',
    }))).toBe('damaged')
  })

  it('puts drift above managed', () => {
    expect(rowState(status({ managed: true, drift: true, endpoint: 'http://127.0.0.1:1/v1', detail: 'managed endpoint drifted' }))).toBe('drift')
  })

  it('splits managed from unmanaged on installed clients', () => {
    expect(rowState(status({ managed: true, detail: 'managed by prism' }))).toBe('managed')
    expect(rowState(status({ managed: false }))).toBe('unmanaged')
  })

  it('does not mistake an ordinary fence mention for damage', () => {
    expect(rowState(status({ managed: true, detail: 'managed by prism; fence intact' }))).toBe('managed')
  })
})

describe('bulk targets', () => {
  it('keeps bulk actions within the visible agent set', () => {
    const list = [status({ id: 'codex' }), status({ id: 'omp' }), status({ id: 'opencode' }), status({ id: 'antigravity' })]
    expect(visibleIntegrations(list, false).map((s) => s.id)).toEqual(['omp', 'opencode', 'antigravity'])
    expect(applyTargets(visibleIntegrations(list, false)).map((s) => s.id)).toEqual(['omp', 'opencode', 'antigravity'])
    expect(visibleIntegrations(list, true)).toEqual(list)
  })
  it('apply targets installed non-managed cards and skips damaged and uninstalled ones', () => {
    const list = [
      status({ id: 'codex', managed: false }),
      status({ id: 'grok', managed: true, detail: 'managed by prism' }),
      status({ id: 'omp', managed: true, detail: 'prism: managed fence is damaged (orphaned markers)' }),
      status({ id: 'claude', installed: false }),
      status({ id: 'pi', managed: true, drift: true, endpoint: 'http://127.0.0.1:1/v1', detail: 'managed endpoint drifted' }),
    ]
    expect(applyTargets(list).map((s) => s.id)).toEqual(['codex', 'pi'])
  })

  it('rollback targets managed cards and skips damaged and unmanaged ones', () => {
    const list = [
      status({ id: 'codex', managed: false }),
      status({ id: 'grok', managed: true, detail: 'managed by prism' }),
      status({ id: 'omp', managed: true, detail: 'prism: managed fence is damaged (orphaned markers)' }),
      status({ id: 'pi', managed: true, drift: true, endpoint: 'http://127.0.0.1:1/v1', detail: 'managed endpoint drifted' }),
      status({ id: 'claude', installed: false, managed: true }),
    ]
    expect(rollbackTargets(list).map((s) => s.id)).toEqual(['grok', 'pi'])
  })

  it('empty lists disable both bulk buttons', () => {
    expect(applyTargets([status({ id: 'codex', managed: true, detail: 'managed by prism' })])).toEqual([])
    expect(rollbackTargets([status({ id: 'codex', managed: false })])).toEqual([])
  })
})

describe('integration repair states', () => {
  const clients: readonly IntegrationId[] = ['codex', 'grok', 'omp', 'claude', 'pi', 'opencode', 'hermes', 'antigravity']

  it.each(clients)('keeps %s journal conflicts above drift and out of both bulk actions', (id) => {
    const conflicted = status({ id, managed: true, drift: true, conflict: 'journal', detail: 'unsupported journal version' })
    expect(rowState(conflicted)).toBe('conflict')
    expect(applyTargets([conflicted])).toEqual([])
    expect(rollbackTargets([conflicted])).toEqual([])
  })

  it.each([
    { blocked: true, detail: 'cannot read config: permission denied', expected: 'blocked' },
    { detail: 'prism: managed fence is damaged', expected: 'damaged' },
  ])('prioritizes $expected over installation, conflict and drift', ({ expected, ...problem }) => {
    const row = status({ ...problem, installed: false, managed: true, conflict: 'journal', drift: true })
    expect(rowState(row)).toBe(expected)
    expect(applyTargets([{ ...row, installed: true }])).toEqual([])
    expect(rollbackTargets([{ ...row, installed: true }])).toEqual([])
  })

  it('shows config file names on either supported path separator', () => {
    expect(baseName('/home/u/config/settings.json')).toBe('settings.json')
    expect(baseName('C:\\u\\models.yml')).toBe('models.yml')
  })
})

describe('integration enable toggle flow', () => {
  const write = { enabled: true, expectedGeneration: 10 }

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('persists the toggle and leaves the refresh to the caller on a clean write', async () => {
    const toggle = vi.spyOn(api, 'integrationToggle').mockResolvedValue({ generation: 11, enabled: true })
    const notify = vi.fn()
    const out = await setIntegrationEnabled('codex', true, 10, notify)
    expect(out).toEqual({ generation: 11, enabled: true })
    expect(toggle).toHaveBeenCalledWith('codex', write)
    expect(notify).not.toHaveBeenCalled()
  })

  it('refreshes and retries once with the fresh generation when the token went stale', async () => {
    const toggle = vi
      .spyOn(api, 'integrationToggle')
      .mockRejectedValueOnce(new ApiError(409, 'stale_generation', 'config moved on'))
      .mockResolvedValueOnce({ generation: 12, enabled: true })
    const list = vi.spyOn(api, 'integrationsStatus').mockResolvedValue({ generation: 12, integrations: [] })
    const notify = vi.fn()
    const out = await setIntegrationEnabled('grok', true, 10, notify)
    expect(out).toEqual({ generation: 12, enabled: true })
    expect(toggle).toHaveBeenNthCalledWith(2, 'grok', { enabled: true, expectedGeneration: 12 })
    expect(list).toHaveBeenCalledTimes(1)
    expect(notify).toHaveBeenCalledTimes(1)
  })

  it('propagates a non-stale refusal without a refresh or a retry', async () => {
    const toggle = vi
      .spyOn(api, 'integrationToggle')
      .mockRejectedValue(new ApiError(404, 'not_found', 'unknown integration client'))
    const list = vi.spyOn(api, 'integrationsStatus')
    const notify = vi.fn()
    await expect(setIntegrationEnabled('codex', false, 10, notify)).rejects.toMatchObject({ code: 'not_found' })
    expect(toggle).toHaveBeenCalledTimes(1)
    expect(list).not.toHaveBeenCalled()
    expect(notify).not.toHaveBeenCalled()
  })

  it('gives up after one stale retry when the second write is stale too', async () => {
    const stale = new ApiError(409, 'stale_generation', 'config moved on')
    const toggle = vi.spyOn(api, 'integrationToggle').mockRejectedValue(stale)
    const list = vi.spyOn(api, 'integrationsStatus').mockResolvedValue({ generation: 13, integrations: [] })
    const notify = vi.fn()
    await expect(setIntegrationEnabled('omp', true, 10, notify)).rejects.toMatchObject({ code: 'stale_generation' })
    expect(toggle).toHaveBeenCalledTimes(2)
    expect(list).toHaveBeenCalledTimes(1)
  })
})
