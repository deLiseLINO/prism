// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { ProviderView } from '@prism/contracts'
import { ProviderModal } from '../renderer/src/components/ProviderModal'
import { api, ApiError } from '../renderer/src/api'

vi.mock('../renderer/src/bridge', () => ({ bridge: {} }))

const opened: ProviderView = {
  id: 'edge',
  wire: 'messages',
  baseURL: 'https://old.example/v1',
  models: ['a'],
  disabledModels: [],
  credential: { state: 'set' },
}

describe('provider modal save', () => {
  let root: Root
  let element: HTMLDivElement
  let prevAct: unknown

  beforeEach(() => {
    prevAct = Reflect.get(globalThis, 'IS_REACT_ACT_ENVIRONMENT')
    Reflect.set(globalThis, 'IS_REACT_ACT_ENVIRONMENT', true)
    element = document.createElement('div')
    document.body.appendChild(element)
    root = createRoot(element)
  })

  afterEach(() => {
    act(() => root.unmount())
    element.remove()
    Reflect.set(globalThis, 'IS_REACT_ACT_ENVIRONMENT', prevAct)
    vi.restoreAllMocks()
  })

  function setInput(value: string, selector = '#prov-base'): void {
    const input = document.body.querySelector<HTMLInputElement>(selector)
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set
    act(() => {
      setter?.call(input, value)
      input?.dispatchEvent(new Event('input', { bubbles: true }))
    })
  }

  async function clickSave(): Promise<void> {
    const button = [...document.body.querySelectorAll('button')].find((b) => b.textContent === 'Save changes')
    await act(async () => {
      button?.click()
    })
  }

  it('saves the new base URL over models another machine added while the form was open', async () => {
    const now = { ...opened, models: ['a', 'b'] }
    const replace = vi
      .spyOn(api, 'replaceProvider')
      .mockRejectedValueOnce(new ApiError(409, 'stale_generation', 'config: stale generation: expected 3704, current 3763'))
      .mockResolvedValueOnce({ generation: 3764, provider: now })
    vi.spyOn(api, 'providers').mockResolvedValue({ generation: 3763, contextWindow: 0, visionSidecar: { enabled: false }, providers: [now] })
    const onSaved = vi.fn()
    act(() => root.render(<ProviderModal existing={opened} generation={3704} onCancel={vi.fn()} onSaved={onSaved} />))

    setInput('https://new.example/v1')
    await clickSave()

    expect(replace.mock.calls[1]?.[1]).toEqual({ id: 'edge', baseURL: 'https://new.example/v1', expectedGeneration: 3763 })
    expect(onSaved).toHaveBeenCalledWith('edge')
  })

  it('saves only the direct connection when only its toggle moved', async () => {
    const replace = vi.spyOn(api, 'replaceProvider').mockResolvedValue({ generation: 8, provider: { ...opened, direct: true } })
    act(() => root.render(<ProviderModal existing={opened} generation={7} onCancel={vi.fn()} onSaved={vi.fn()} />))
    const toggle = document.body.querySelector<HTMLInputElement>('input[type="checkbox"]')
    act(() => toggle?.click())
    await clickSave()

    expect(replace.mock.calls).toEqual([['edge', { id: 'edge', direct: true, expectedGeneration: 7 }]])
  })

  it('names the field when another machine changed the same base URL', async () => {
    const now = { ...opened, baseURL: 'https://other.example/v1' }
    const replace = vi.spyOn(api, 'replaceProvider').mockRejectedValueOnce(new ApiError(409, 'stale_generation', 'moved on'))
    vi.spyOn(api, 'providers').mockResolvedValue({ generation: 3763, contextWindow: 0, visionSidecar: { enabled: false }, providers: [now] })
    const onSaved = vi.fn()
    act(() => root.render(<ProviderModal existing={opened} generation={3704} onCancel={vi.fn()} onSaved={onSaved} />))

    setInput('https://new.example/v1')
    await clickSave()

    expect(replace).toHaveBeenCalledTimes(1)
    expect(onSaved).not.toHaveBeenCalled()
    expect(document.body.textContent).toContain('Base URL changed elsewhere while you were editing')
    expect(document.querySelector<HTMLInputElement>('#prov-base')?.value).toBe('https://new.example/v1')
  })

  it('keeps the original baseline if the parent refreshes while the form is open', async () => {
    const now = { ...opened, wire: 'responses' }
    const replace = vi.spyOn(api, 'replaceProvider')
      .mockRejectedValueOnce(new ApiError(409, 'stale_generation', 'changed'))
      .mockResolvedValueOnce({ generation: 3, provider: now })
    vi.spyOn(api, 'providers').mockResolvedValue({ generation: 2, contextWindow: 0, visionSidecar: {}, providers: [now] })
    const handlers = { onCancel: vi.fn(), onSaved: vi.fn() }
    act(() => root.render(<ProviderModal existing={opened} generation={1} {...handlers} />))
    setInput('https://new.example/v1')
    act(() => root.render(<ProviderModal existing={now} generation={2} {...handlers} />))
    await clickSave()
    expect(replace.mock.calls[1]?.[1]).not.toHaveProperty('wire')
    expect(handlers.onSaved).toHaveBeenCalledWith('edge')
  })

  it.each(['rotated', 'missing', 'redirected', 'unchanged'])('checks the key on a stale save: %s', async (scenario) => {
    const revision = scenario === 'missing' ? undefined : 'first'
    const base = { ...opened, credential: { state: 'set' as const, revision } }
    const now = { ...base, credential: { ...base.credential, revision: scenario === 'rotated' ? 'second' : revision },
      baseURL: scenario === 'redirected' ? 'https://other.example/v1' : base.baseURL }
    const replace = vi.spyOn(api, 'replaceProvider')
      .mockRejectedValueOnce(new ApiError(409, 'stale_generation', 'changed'))
      .mockResolvedValueOnce({ generation: 3, provider: now })
    vi.spyOn(api, 'providers').mockResolvedValue({ generation: 2, providers: [now], contextWindow: 0, visionSidecar: {} })
    const onSaved = vi.fn()
    act(() => root.render(<ProviderModal existing={base} generation={1} onCancel={vi.fn()} onSaved={onSaved} />))
    setInput('example-value', '#prov-cred')
    await clickSave()
    if (scenario === 'unchanged') {
      expect(replace.mock.calls[1]?.[1]).toEqual({ id: 'edge', credential: 'example-value', expectedGeneration: 2 })
      expect(onSaved).toHaveBeenCalledWith('edge')
    } else {
      expect(replace).toHaveBeenCalledTimes(1)
      expect(onSaved).not.toHaveBeenCalled()
      expect(document.body.textContent).toContain(scenario === 'redirected' ? 'Base URL changed' : 'API key changed')
    }
  })

  it('does not recreate a provider that disappeared while the form was open', async () => {
    const replace = vi.spyOn(api, 'replaceProvider').mockRejectedValue(new ApiError(409, 'stale_generation', 'changed'))
    vi.spyOn(api, 'providers').mockResolvedValue({ generation: 2, providers: [], contextWindow: 0, visionSidecar: {} })
    const create = vi.spyOn(api, 'createProvider')
    act(() => root.render(<ProviderModal existing={opened} generation={1} onCancel={vi.fn()} onSaved={vi.fn()} />))
    setInput('https://new.example/v1')
    await clickSave()
    expect(replace).toHaveBeenCalledTimes(1)
    expect(create).not.toHaveBeenCalled()
    expect(document.body.textContent).toContain('Provider ID changed')
  })

  it('changes the API format without sending a key or the old address', async () => {
    const now = { ...opened, baseURL: 'https://updated.example/v1' }
    const replace = vi.spyOn(api, 'replaceProvider')
      .mockRejectedValueOnce(new ApiError(409, 'stale_generation', 'changed'))
      .mockResolvedValueOnce({ generation: 3, provider: now })
    vi.spyOn(api, 'providers').mockResolvedValue({ generation: 2, providers: [now], contextWindow: 0, visionSidecar: {} })
    act(() => root.render(<ProviderModal existing={opened} generation={1} onCancel={vi.fn()} onSaved={vi.fn()} />))
    const chat = [...document.querySelectorAll('button')].find((b) => b.textContent === 'openai-completions')
    act(() => chat?.click())
    await clickSave()
    expect(replace.mock.calls[1]?.[1]).toEqual({ id: 'edge', wire: 'chat', expectedGeneration: 2 })
  })
})
