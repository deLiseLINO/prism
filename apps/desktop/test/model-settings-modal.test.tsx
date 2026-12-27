// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { ModelSettingsView } from '@prism/contracts'
import { ModelSettingsModal, draftToSettings, type ModelSettingsDraft, type ModelSettingsModalProps } from '../renderer/src/components/ModelSettingsModal'

vi.mock('../renderer/src/bridge', () => ({ bridge: {} }))

describe('model settings modal', () => {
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
  })

  function setValue(input: HTMLInputElement, value: string): void {
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set
    act(() => {
      setter?.call(input, value)
      input.dispatchEvent(new Event('input', { bubbles: true }))
    })
  }

  function field(label: string): HTMLInputElement {
    const input = document.body.querySelector<HTMLInputElement>(`input[aria-label="${label}"]`)
    if (input === null) throw new Error(`no field ${label}`)
    return input
  }

  function toggle(name: string): HTMLInputElement | null {
    const label = [...document.body.querySelectorAll('label.toggle')].find((l) => l.textContent === name)
    return label?.querySelector('input') ?? null
  }

  function pickApi(name: string): void {
    const button = [...document.body.querySelectorAll<HTMLButtonElement>('[aria-label="API"] button')].find((b) => b.textContent === name)
    if (button === undefined) throw new Error(`no API ${name}`)
    act(() => button.click())
  }

  function saveButton(): HTMLButtonElement {
    const btn = [...document.body.querySelectorAll('button')].find((b) => b.textContent === 'Save')
    if (btn === undefined) throw new Error('no save')
    return btn
  }

  function render(
    onSave: (d: ModelSettingsDraft) => void,
    takenNames: readonly string[] = [],
    initial?: ModelSettingsView,
    props: Partial<ModelSettingsModalProps> = {},
  ): void {
    act(() => {
      root.render(
        <ModelSettingsModal
          providerId="gw"
          model="google/gemini-4-neon-free"
          isNew={false}
          fallbackContextWindow={128000}
          providerWire="chat"
          fallbackMaxOutput={16000}
          maxOutputSource="catalog"
          fallbackCost={{ input: 3, output: 9, cacheRead: 0, cacheWrite: 0 }}
          costSource="catalog"
          takenNames={takenNames}
          initial={initial}
          busy={false}
          onCancel={() => undefined}
          onSave={onSave}
          {...props}
        />,
      )
    })
  }

  it('saves an alias, max output and a zero price', () => {
    const onSave = vi.fn()
    render(onSave)
    setValue(field('Model alias'), 'gemini-4-neon')
    for (const name of ['Override max output tokens', 'Override pricing']) {
      const label = [...document.body.querySelectorAll('label.toggle')].find((l) => l.textContent === name)
      const box = label?.querySelector('input')
      if (!box) throw new Error(`no toggle ${name}`)
      act(() => box.click())
    }
    expect(field('Custom max output tokens').value).toBe('16000')
    setValue(field('Custom max output tokens'), '4096')
    expect(field('Input price').value).toBe('3')
    setValue(field('Input price'), '0')
    setValue(field('Output price'), '0')
    setValue(field('Cache read price'), '0.25')
    act(() => saveButton().click())
    const draft = onSave.mock.calls[0]?.[0] as ModelSettingsDraft
    expect(draft.alias).toBe('gemini-4-neon')
    expect(draft.maxOutput).toBe(4096)
    expect(draft.cost).toEqual({ input: 0, output: 0, cacheRead: 0.25, cacheWrite: 0 })
  })

  it('blocks saving an alias another model already uses', () => {
    const onSave = vi.fn()
    render(onSave, ['gemini-4-neon'])
    setValue(field('Model alias'), 'gemini-4-neon')
    expect(saveButton().disabled).toBe(true)
    expect(document.body.textContent).toContain('Already used by another model')
    setValue(field('Model alias'), 'other')
    expect(saveButton().disabled).toBe(false)
  })

  it('rejects malformed price text and disables Save', () => {
    const onSave = vi.fn()
    render(onSave)
    const label = [...document.body.querySelectorAll('label.toggle')].find((l) => l.textContent === 'Override pricing')
    act(() => label?.querySelector('input')?.click())
    for (const bad of ['1e-3', '1.2.3', '-1', '1,5', '']) {
      setValue(field('Input price'), bad)
      expect(saveButton().disabled).toBe(true)
      expect(document.body.querySelector('[role="alert"]')).not.toBeNull()
    }
    setValue(field('Input price'), '0.5')
    expect(saveButton().disabled).toBe(false)
    act(() => saveButton().click())
    expect((onSave.mock.calls[0]?.[0] as ModelSettingsDraft).cost?.input).toBe(0.5)
  })

  it('blocks an alias with unsafe characters', () => {
    render(vi.fn())
    setValue(field('Model alias'), 'a: b')
    expect(saveButton().disabled).toBe(true)
    setValue(field('Model alias'), 'a:b')
    expect(saveButton().disabled).toBe(false)
  })

  it('resets every saved override and saves none of them', () => {
    const onSave = vi.fn()
    render(onSave, [], {
      alias: 'neon',
      contextWindow: 200000,
      maxOutput: 4096,
      cost: { input: 1, output: 2, cacheRead: 0, cacheWrite: 0 },
      imageInput: false,
      audioInput: false,
      videoInput: true,
      reasoningEfforts: ['low'],
      wire: 'responses',
    }, { imageDefault: true, audioDefault: true })
    const reset = [...document.body.querySelectorAll('button')].find((b) => b.textContent === 'Reset to defaults')
    expect(reset?.disabled).toBe(false)
    act(() => reset?.click())
    expect(reset?.disabled).toBe(true)
    expect(field('Model alias').value).toBe('')
    expect(field('Custom context window').value).toBe('')
    expect(toggle('Image input')?.checked).toBe(true)
    expect(toggle('Audio input')?.checked).toBe(true)
    expect(toggle('Video input')?.checked).toBe(false)
    act(() => saveButton().click())
    expect(draftToSettings(onSave.mock.calls[0]?.[0] as ModelSettingsDraft, 'chat')).toEqual({})
  })

  it('saves only the audio or video toggle the user touched', () => {
    const onSave = vi.fn()
    render(onSave, [], undefined, { audioDefault: true })
    expect(toggle('Audio input')?.checked).toBe(true)
    act(() => saveButton().click())
    expect(draftToSettings(onSave.mock.calls[0]?.[0] as ModelSettingsDraft, 'chat')).toEqual({})

    act(() => toggle('Video input')?.click())
    act(() => saveButton().click())
    expect(draftToSettings(onSave.mock.calls[1]?.[0] as ModelSettingsDraft, 'chat')).toEqual({ videoInput: true })

    act(() => toggle('Audio input')?.click())
    act(() => saveButton().click())
    expect(draftToSettings(onSave.mock.calls[2]?.[0] as ModelSettingsDraft, 'chat')).toEqual({ audioInput: false, videoInput: true })
  })

  it('offers audio and video only on an API that can carry them', () => {
    render(vi.fn(), [], undefined, { providerWire: 'messages' })
    expect(toggle('Image input')).not.toBeNull()
    expect(toggle('Audio input')).toBeNull()
    expect(toggle('Video input')).toBeNull()
    for (const name of ['openai-completions', 'openai-responses', 'google']) {
      pickApi(name)
      expect(toggle('Audio input')).not.toBeNull()
      expect(toggle('Video input')).not.toBeNull()
    }
    pickApi('anthropic')
    expect(toggle('Audio input')).toBeNull()
    expect(toggle('Video input')).toBeNull()
  })

  it('explains video_read only while video is on for the Responses API', () => {
    render(vi.fn(), [], { videoInput: true })
    expect(document.body.textContent).not.toContain('video_read')
    pickApi('openai-responses')
    expect(document.body.textContent).toContain('video_read')
    act(() => toggle('Video input')?.click())
    expect(document.body.textContent).not.toContain('video_read')
  })

  it('does not carry a default video input over to the Responses API', () => {
    const onSave = vi.fn()
    render(onSave, [], undefined, { videoDefault: true })
    expect(toggle('Video input')?.checked).toBe(true)
    pickApi('openai-responses')
    expect(toggle('Video input')?.checked).toBe(false)
    act(() => toggle('Video input')?.click())
    expect(toggle('Video input')?.checked).toBe(true)
    act(() => saveButton().click())
    expect(draftToSettings(onSave.mock.calls[0]?.[0] as ModelSettingsDraft, 'chat')).toEqual({ videoInput: true, wire: 'responses' })
  })
})
