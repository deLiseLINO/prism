import { describe, expect, it } from 'vitest'
import { aliasProblem, contextCaption, draftFromSettings, draftToSettings, priceProblem } from '../renderer/src/components/ModelSettingsModal'

describe('model settings draft', () => {
  it('omits imageInput until the user touches the toggle', () => {
    const untouched = draftFromSettings(undefined, true)
    expect(untouched.imageInput).toBe(true)
    expect(draftToSettings(untouched, 'responses')).toEqual({})

    const touched = draftToSettings({ ...untouched, imageTouched: true, imageInput: false }, 'responses')
    expect(touched).toEqual({ imageInput: false })
  })

  it('keeps an explicit false override', () => {
    const draft = draftFromSettings({ imageInput: false }, true)
    expect(draft.imageInput).toBe(false)
    expect(draft.imageTouched).toBe(true)
    expect(draftToSettings(draft, 'responses')).toEqual({ imageInput: false })
  })

  it('saves audio and video input only once set by hand, each on its own', () => {
    const untouched = draftFromSettings(undefined, false, true, true)
    expect(untouched).toMatchObject({ audioInput: true, videoInput: true })
    expect(draftToSettings(untouched, 'chat')).toEqual({})
    expect(draftToSettings({ ...untouched, audioTouched: true, audioInput: false }, 'chat')).toEqual({ audioInput: false })

    const saved = draftFromSettings({ audioInput: true, videoInput: false }, false, false, true)
    expect(draftToSettings(saved, 'chat')).toEqual({ audioInput: true, videoInput: false })
  })

  it('omits an empty context field and keeps a set override', () => {
    const draft = draftFromSettings({ contextWindow: 128000, imageInput: true })
    expect(draftToSettings(draft, 'responses')).toEqual({ contextWindow: 128000, imageInput: true })
    expect(draftToSettings({ ...draft, contextWindow: null }, 'responses')).toEqual({ imageInput: true })
  })

  it('reset keeps a saved image override when the listing is silent', () => {
    const draft = draftFromSettings({ imageInput: true }, false)
    expect(draft.imageTouched).toBe(true)
    expect(draftToSettings(draft, 'responses')).toEqual({ imageInput: true })
  })

  it('round-trips a wire override and omits it when untouched', () => {
    const draft = draftFromSettings({ wire: 'chat', imageInput: true })
    expect(draft.wireOverride).toBe('chat')
    expect(draftToSettings(draft, 'responses')).toEqual({ wire: 'chat', imageInput: true })
    expect(draftFromSettings(undefined).wireOverride).toBeNull()
    expect(draftToSettings(draftFromSettings(undefined), 'responses')).toEqual({})
  })

  it('drops an override equal to the provider wire', () => {
    const draft = draftFromSettings({ wire: 'responses' })
    expect(draftToSettings(draft, 'responses')).toEqual({})
    expect(draftToSettings(draft, 'chat')).toEqual({ wire: 'responses' })
  })

  it('captions the non-manual source without recomputing it', () => {
    expect(contextCaption('catalog', 500000)).toBe('catalog 500,000')
    expect(contextCaption('listing', 128000)).toBe('listing 128,000')
    expect(contextCaption('global', 256000)).toBe('global 256,000')
  })

  it('round-trips alias, max output and a price, trimming the alias', () => {
    const cost = { input: 1.5, output: 6, cacheRead: 0.15, cacheWrite: 0 }
    const draft = draftFromSettings({ alias: 'neon', maxOutput: 8192, cost })
    expect(draft.alias).toBe('neon')
    expect(draftToSettings(draft, 'responses')).toEqual({ alias: 'neon', maxOutput: 8192, cost })
    expect(draftToSettings({ ...draft, alias: '  neon2 ' }, 'responses')).toMatchObject({ alias: 'neon2' })
  })

  it('clearing alias, max output or price drops the keys; an all-zero price stays', () => {
    const draft = draftFromSettings({ alias: 'neon', maxOutput: 8192, cost: { input: 1, output: 2, cacheRead: 0, cacheWrite: 0 } })
    expect(draftToSettings({ ...draft, alias: '   ', maxOutput: null, cost: null }, 'responses')).toEqual({})
    const free = { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 }
    expect(draftToSettings({ ...draft, cost: free }, 'responses').cost).toEqual(free)
  })

  it('parses price text and flags unusable aliases', () => {
    for (const ok of ['0', '0.05', '12']) expect(priceProblem(ok)).toBeNull()
    for (const bad of ['', '.', '1.2.3', '-1', '1e-3', '1,5', '.5', '5.']) expect(priceProblem(bad)).not.toBeNull()
    expect(aliasProblem('a/b', 'm', [])).toBeNull()
    expect(aliasProblem('a//b', 'm', [])).not.toBeNull()
    expect(aliasProblem('-a', 'm', [])).not.toBeNull()
    expect(aliasProblem('a\nb: c', 'm', [])).not.toBeNull()
    expect(aliasProblem('a"b', 'm', [])).not.toBeNull()
    expect(aliasProblem('', 'm', ['x'])).toBeNull()
    expect(aliasProblem('m', 'm', ['m'])).toBeNull()
    expect(aliasProblem('a b', 'm', [])).not.toBeNull()
    expect(aliasProblem('x', 'm', ['x'])).not.toBeNull()
    expect(aliasProblem('fresh', 'm', ['x'])).toBeNull()
  })
})
