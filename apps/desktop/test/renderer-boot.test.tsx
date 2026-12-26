// @vitest-environment jsdom
import { describe, expect, it, vi } from 'vitest'
import { act, type ReactNode } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToString } from 'react-dom/server'
import type { DaemonStatus } from '@prism/contracts'
import { BootScreen, resolveBootPhase } from '../renderer/src/boot'
import { App } from '../renderer/src/App'
import { bridge } from '../renderer/src/bridge'
import { api } from '../renderer/src/api'

vi.mock('../renderer/src/useAppearance', () => ({ AppearanceProvider: ({ children }: { children: ReactNode }) => children }))

function status(state: DaemonStatus['state'], attempt = 0): DaemonStatus {
  return {
    state,
    attempt,
    pid: null,
    endpoint: 'http://127.0.0.1:10200',
    startedAt: null,
    lastExit: null,
    lastError: null,
    blockedPort: null,
  }
}

it('replaces the requested view whenever the port is blocked and restores it on ready', async () => {
  Reflect.set(globalThis, 'IS_REACT_ACT_ENVIRONMENT', true)
  const element = document.createElement('div')
  const root = createRoot(element)
  const initial = Promise.withResolvers<DaemonStatus>()
  let publish!: (next: DaemonStatus) => void
  vi.spyOn(bridge.daemon, 'status').mockReturnValue(initial.promise)
  vi.spyOn(bridge.daemon, 'onStatus').mockImplementation((listener) => {
    publish = listener
    return () => {}
  })
  vi.spyOn(api, 'experimental').mockResolvedValue({ flags: {} })
  window.history.replaceState(null, '', '#/experimental')
  try {
    await act(async () => root.render(<App />))
    const pane = element.querySelector('main')!
    expect(pane.textContent).not.toContain('RC update channel')
    const blocked = { ...status('failed'), blockedPort: 4931 }
    act(() => publish(blocked))
    await act(async () => initial.resolve(status('starting')))
    expect(pane.textContent).toContain('Port 4931 is taken')
    expect(pane.textContent).toContain('Prism will start by itself')
    act(() => publish(status('ready')))
    expect(pane.textContent).toContain('RC update channel')
    act(() => publish(blocked))
    expect(pane.textContent).not.toContain('RC update channel')
    expect(pane.textContent).toContain('Waiting for port 4931')
    act(() => publish(status('ready')))
    expect(pane.textContent).toContain('RC update channel')
  } finally {
    act(() => root.unmount())
    window.history.replaceState(null, '', '/')
    window.localStorage.clear()
    vi.restoreAllMocks()
  }
})

describe('resolveBootPhase', () => {
  it('boots while the status is still unknown', () => {
    expect(resolveBootPhase(null, false, false)).toEqual({ kind: 'booting', label: 'waking up…' })
  })

  it('boots through idle, starting, and backoff with live labels', () => {
    expect(resolveBootPhase(status('idle'), false, false)).toEqual({ kind: 'booting', label: 'waking up…' })
    expect(resolveBootPhase(status('starting', 1), false, false)).toEqual({ kind: 'booting', label: 'starting daemon…' })
    expect(resolveBootPhase(status('backoff', 2), false, false)).toEqual({ kind: 'booting', label: 'restarting (attempt 3)…' })
  })

  it('gives up on ready, failed, unreachable, or timeout', () => {
    expect(resolveBootPhase(status('ready'), false, false)).toEqual({ kind: 'gave-up' })
    expect(resolveBootPhase(status('failed'), false, false)).toEqual({ kind: 'gave-up' })
    expect(resolveBootPhase(status('starting'), true, false)).toEqual({ kind: 'gave-up' })
    expect(resolveBootPhase(status('starting'), false, true)).toEqual({ kind: 'gave-up' })
  })
})

describe('BootScreen', () => {
  it('renders the waking-up label before the first status', () => {
    const html = renderToString(<BootScreen phase={{ kind: 'booting', label: 'waking up…' }} />)
    expect(html).toContain('waking up')
    expect(html).toContain('aria-busy')
    expect(html).toContain('boot-mark')
  })

  it('renders the restart attempt label during backoff', () => {
    const html = renderToString(<BootScreen phase={{ kind: 'booting', label: 'restarting (attempt 3)…' }} />)
    expect(html).toContain('restarting (attempt 3)')
  })

  it('renders nothing once the gate has opened', () => {
    const html = renderToString(<BootScreen phase={{ kind: 'gave-up' }} />)
    expect(html).toBe('')
  })
})
