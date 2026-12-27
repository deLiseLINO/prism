import { describe, expect, it } from 'vitest'
import type { ProviderView } from '@prism/contracts'
import { modelEdit } from '../renderer/src/configEdits'

const cost = { input: 1, output: 2, cacheRead: 0, cacheWrite: 0 }
const original = { alias: 'before', cost, maxOutput: 100 }
const base: ProviderView = {
  id: 'edge', wire: 'messages', credential: { state: 'unset' }, models: ['a'], modelSettings: { a: original },
}

describe('model settings after a concurrent change', () => {
  it('keeps independent edits to the same model, a cleared limit and a new model', () => {
    const current = { ...base, models: ['a', 'b'], modelSettings: {
      a: { ...original, cost: { ...cost, input: 3 }, imageInput: true }, b: { alias: 'added' },
    } }
    const edit = modelEdit(base, current, 'a', { alias: 'after', cost: { ...cost, output: 4 } }, false)
    expect(edit.modelSettings.a).toEqual({ alias: 'after', cost: { ...cost, input: 3, output: 4 }, imageInput: true })
    expect(edit.modelSettings.b).toEqual({ alias: 'added' })
    expect(edit).not.toHaveProperty('models')
  })

  it('merges audio and video input changed on two machines and reports a real conflict', () => {
    const opened = { ...base, modelSettings: { a: { audioInput: false, videoInput: false } } }
    const current = { ...base, modelSettings: { a: { audioInput: true, videoInput: false } } }
    const edit = modelEdit(opened, current, 'a', { audioInput: false, videoInput: true }, false)
    expect(edit.modelSettings.a).toEqual({ audioInput: true, videoInput: true })

    const cleared = { ...base, modelSettings: { a: {} } }
    expect(() => modelEdit(opened, cleared, 'a', { audioInput: true, videoInput: false }, false)).toThrow('Audio input changed')
    expect(() => modelEdit(opened, cleared, 'a', { videoInput: true }, false)).toThrow('Video input changed')
  })

  it('cannot overwrite a different alias or restore a deleted model', () => {
    const current = { ...base, modelSettings: { a: { ...original, alias: 'other' } } }
    expect(() => modelEdit(base, current, 'a', { ...original, alias: 'mine' }, false)).toThrow('Alias changed')
    expect(() => modelEdit(base, { ...base, models: [] }, 'a', original, false)).toThrow('Model a changed')
  })

  it('accepts the same edit from two machines', () => {
    const draft = { ...original, alias: 'after' }
    const current = { ...base, modelSettings: { a: draft } }
    expect(modelEdit(base, current, 'a', draft, false).modelSettings.a?.alias).toBe('after')
  })

  it('drops every cleared field when another machine saved first', () => {
    const saved = { ...original, contextWindow: 1000, imageInput: true, audioInput: true, videoInput: false, reasoningEfforts: ['low'], wire: 'chat' } as const
    const opened = { ...base, modelSettings: { a: saved } }
    const current = { ...base, modelSettings: { a: { ...saved, reasoningEfforts: ['low'], cost: { ...cost } } } }
    const edit = modelEdit(opened, current, 'a', {}, false)
    expect(JSON.parse(JSON.stringify(edit))).toEqual({ modelSettings: { a: {} } })
  })
})
