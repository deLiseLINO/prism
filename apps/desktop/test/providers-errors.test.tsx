// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { ProviderView, ProvidersView as ProvidersViewData } from '@prism/contracts'
import { ProvidersView } from '../renderer/src/views/ProvidersView'
import { api, ApiError } from '../renderer/src/api'

vi.mock('../renderer/src/bridge', () => ({ bridge: {} }))

const edge: ProviderView = {
  id: 'edge',
  wire: 'chat',
  baseURL: 'https://old.example/v1',
  models: ['by-hand', 'listed'],
  syncedModels: ['listed'],
  disabledModels: [],
  credential: { state: 'set', revision: 'one' },
}

function data(provider: ProviderView, generation = 1): ProvidersViewData {
  return { generation, contextWindow: 128000, visionSidecar: { enabled: false }, providers: [provider] }
}

const away = new ApiError(0, 'unknown', 'Prism is not responding')

describe('providers screen', () => {
  let root: Root
  let element: HTMLDivElement
  let prevAct: unknown

  beforeEach(() => {
    prevAct = Reflect.get(globalThis, 'IS_REACT_ACT_ENVIRONMENT')
    Reflect.set(globalThis, 'IS_REACT_ACT_ENVIRONMENT', true)
    vi.useFakeTimers()
    element = document.createElement('div')
    document.body.appendChild(element)
    root = createRoot(element)
  })

  afterEach(() => {
    act(() => root.unmount())
    element.remove()
    Reflect.set(globalThis, 'IS_REACT_ACT_ENVIRONMENT', prevAct)
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  async function open(): Promise<void> {
    await act(async () => {
      root.render(<ProvidersView focus={null} onFocused={() => undefined} onConnectLink={() => undefined} />)
    })
  }

  async function press(target: HTMLElement | null | undefined): Promise<void> {
    if (!target) throw new Error('nothing to press')
    await act(async () => target.click())
  }

  function toggle(label: string): HTMLInputElement | null | undefined {
    return [...element.querySelectorAll('label.toggle')].find((l) => l.textContent === label)?.querySelector('input')
  }

  it('offers removal only for models added by hand', async () => {
    const load = vi.spyOn(api, 'providers').mockResolvedValue(data(edge))
    await open()
    expect(element.querySelector('[aria-label="Remove by-hand"]')).not.toBeNull()
    expect(element.querySelector('[aria-label="Remove listed"]')).toBeNull()

    act(() => root.unmount())
    root = createRoot(element)
    load.mockResolvedValue(data({ ...edge, syncedModels: undefined }))
    await open()
    expect(element.querySelector('[aria-label="Remove listed"]')).not.toBeNull()
    expect(element.textContent).not.toContain('manual')
  })

  it('puts an unsaved toggle back and recovers when Prism answers again', async () => {
    const load = vi.spyOn(api, 'providers').mockResolvedValue(data(edge))
    vi.spyOn(api, 'replaceProvider').mockRejectedValue(away)
    await open()

    load.mockRejectedValue(away)
    await press(toggle('listed enabled'))
    expect(toggle('listed enabled')?.checked).toBe(true)
    expect(element.textContent).toContain('Couldn’t change the model')
    expect(element.textContent).toContain('Showing the last loaded data')

    load.mockResolvedValue(data(edge))
    await act(async () => { await vi.advanceTimersByTimeAsync(10_000) })
    expect(element.textContent).not.toContain('Couldn’t change the model')
    expect(element.textContent).not.toContain('Showing the last loaded data')
  })

  it('shows a refresh error above the models until the connection changes', async () => {
    const load = vi.spyOn(api, 'providers').mockResolvedValue(data(edge))
    vi.spyOn(api, 'syncProviderModels').mockRejectedValue(new ApiError(502, 'discovery_failed', 'The key was refused'))
    vi.spyOn(api, 'replaceProvider').mockResolvedValue({ generation: 2, provider: { ...edge, disabledModels: ['listed'] } })
    await open()

    await press(element.querySelector<HTMLElement>('[aria-label="Refresh models from provider"]'))
    const list = element.querySelector('.prov-models__list')
    const alert = element.querySelector('[role="alert"]')
    expect(alert?.textContent).toContain('The key was refused')
    expect(alert?.textContent).toContain('Try again')
    expect(list && alert && alert.compareDocumentPosition(list) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()

    load.mockResolvedValue(data({ ...edge, disabledModels: ['listed'] }, 2))
    await press(toggle('listed enabled'))
    expect(element.textContent).toContain('The key was refused')

    load.mockResolvedValue(data({ ...edge, credential: { state: 'set', revision: 'two' } }, 3))
    await press(toggle('listed enabled'))
    expect(element.textContent).not.toContain('The key was refused')
  })

  it('clears the refresh error when Try again works', async () => {
    vi.spyOn(api, 'providers').mockResolvedValue(data(edge))
    const sync = vi.spyOn(api, 'syncProviderModels').mockRejectedValueOnce(new ApiError(502, 'discovery_failed', 'The key was refused'))
    await open()
    await press(element.querySelector<HTMLElement>('[aria-label="Refresh models from provider"]'))
    sync.mockResolvedValueOnce({ generation: 1, provider: edge })
    await press([...element.querySelectorAll('button')].find((b) => b.textContent === 'Try again'))
    expect(sync).toHaveBeenCalledTimes(2)
    expect(element.textContent).not.toContain('Couldn’t refresh models')
  })
})
