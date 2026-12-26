// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createRoot, type Root } from 'react-dom/client'
import { act } from 'react'
import { createElement, type ReactNode } from 'react'
import { useAsync, type AsyncState, type UseAsyncResult } from '../renderer/src/useAsync'

let container: HTMLDivElement | null = null
let root: Root | null = null

beforeEach(() => {
  ;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
  container = document.createElement('div')
  root = createRoot(container)
})

afterEach(() => {
  act(() => { root?.unmount() })
  root = null
  container = null
})

async function settle(): Promise<void> {
  await act(async () => { await vi.advanceTimersByTimeAsync(1_200) })
}

function renderProbe(load: () => Promise<string>, onState: (s: AsyncState<string>) => void): void {
  act(() => {
    root?.render(createElement(Probe, { load, onState }))
  })
}

function Probe({ load, onState }: { load: () => Promise<string>; onState: (s: AsyncState<string>) => void }): ReactNode {
  const { state } = useAsync(load, [])
  onState(state)
  return null
}

describe('useAsync error retry', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('retries on its own after a failure until the load answers', async () => {
    let attempts = 0
    const load = () => {
      attempts++
      if (attempts < 3) return Promise.reject(new Error('daemon not up yet'))
      return Promise.resolve('accounts')
    }
    const states: AsyncState<string>[] = []
    renderProbe(load, (s) => states.push(s))

    await settle()
    await settle()

    expect(attempts).toBe(3)
    expect(states.at(-1)?.kind).toBe('ready')
    expect(states.at(-1)?.kind === 'ready' ? states.at(-1).value : '').toBe('accounts')
  })

  it('stops retrying once the first value arrived', async () => {
    let attempts = 0
    const load = () => {
      attempts++
      return Promise.resolve('accounts')
    }
    const states: AsyncState<string>[] = []
    renderProbe(load, (s) => states.push(s))

    for (let i = 0; i < 8; i++) await settle()

    expect(attempts).toBe(1)
    expect(states.at(-1)?.kind).toBe('ready')
  })

  it('gives up retrying after the attempt budget is spent', async () => {
    let attempts = 0
    const load = () => {
      attempts++
      return Promise.reject(new Error('down'))
    }
    const states: AsyncState<string>[] = []
    renderProbe(load, (s) => states.push(s))

    for (let i = 0; i < 32; i++) await settle()
    const bounded = attempts
    expect(bounded).toBeLessThanOrEqual(8)
    expect(bounded).toBeGreaterThan(1)

    for (let i = 0; i < 6; i++) await settle()

    expect(attempts).toBe(bounded)
    expect(states.at(-1)?.kind).toBe('error')
  })

  it('keeps the value while reloads fail and recovers by itself', async () => {
    let answer: () => Promise<string> = () => Promise.resolve('old')
    let hook: UseAsyncResult<string> | undefined
    function Screen(): ReactNode {
      hook = useAsync(() => answer(), [])
      return null
    }
    await act(async () => root?.render(createElement(Screen)))
    answer = () => Promise.reject(new Error('down'))
    await act(async () => hook?.refresh())
    expect(hook?.state).toEqual({ kind: 'ready', value: 'old', stale: new Error('down') })

    // Longer than the budget of a screen that never had data.
    await act(async () => { await vi.advanceTimersByTimeAsync(120_000) })
    answer = () => Promise.resolve('new')
    await act(async () => { await vi.advanceTimersByTimeAsync(8_000) })
    expect(hook?.state).toEqual({ kind: 'ready', value: 'new' })
  })

  it('does not let an answer asked for before set replace the newer data', async () => {
    const early = Promise.withResolvers<string>()
    const answers = [Promise.resolve('first'), early.promise, Promise.resolve('reloaded')]
    const seen: AsyncState<string>[] = []
    let hook: UseAsyncResult<string> | undefined
    function Screen(): ReactNode {
      hook = useAsync(() => answers.shift() ?? Promise.reject(new Error('too many loads')), [])
      seen.push(hook.state)
      return null
    }
    await act(async () => root?.render(createElement(Screen)))
    await act(async () => hook?.refresh())
    act(() => hook?.set('saved'))
    await act(async () => early.resolve('before the save'))
    expect(seen).not.toContainEqual({ kind: 'ready', value: 'before the save' })
    expect(hook?.state).toEqual({ kind: 'ready', value: 'reloaded' })
  })

  it('does not pass off data of the previous selection as current', async () => {
    let state: AsyncState<string> | undefined
    function Screen({ machine }: { machine: string }): ReactNode {
      state = useAsync(() => {
        if (machine === 'one') return Promise.resolve('data of one')
        return machine === 'slow' ? new Promise<string>(() => undefined) : Promise.reject(new Error('down'))
      }, [machine]).state
      return null
    }
    await act(async () => root?.render(createElement(Screen, { machine: 'one' })))
    await act(async () => root?.render(createElement(Screen, { machine: 'slow' })))
    await settle()
    expect(state).toEqual({ kind: 'loading' })

    await act(async () => root?.render(createElement(Screen, { machine: 'one' })))
    await act(async () => root?.render(createElement(Screen, { machine: 'broken' })))
    expect(state).toEqual({ kind: 'error', error: new Error('down') })
  })
})
