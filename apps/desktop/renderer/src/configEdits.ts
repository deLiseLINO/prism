import type { ModelSettingsView, ProviderView } from '@prism/contracts'
import { currentHost } from './ActiveHost'
import { api, ApiError, type ProviderWrite } from './api'

export class EditConflict extends Error {
  constructor(field: string) {
    super(`${field} changed elsewhere while you were editing. Review the latest settings before saving.`)
  }
}

export async function saveConfig<S, T>(base: S, reload: () => Promise<NoInfer<S>>, save: (snapshot: S) => Promise<T>): Promise<T> {
  const host = currentHost()
  try {
    return await save(base)
  } catch (err) {
    if (!(err instanceof ApiError) || err.code !== 'stale_generation' || currentHost() !== host) throw err
    const latest = await reload()
    if (currentHost() !== host) throw err
    return save(latest)
  }
}

export function mergeField<T>(field: string, base: T, current: T, draft: T, equal: (a: T, b: T) => boolean = Object.is): T {
  if (equal(draft, base)) return current
  if (!equal(current, base) && !equal(current, draft)) throw new EditConflict(field)
  return draft
}

export function withProvider<T>(
  provider: ProviderView,
  generation: number,
  save: (current: ProviderView, generation: number) => Promise<T>,
): Promise<T> {
  return saveConfig({ provider, generation }, async () => {
    const latest = await api.providers()
    const current = latest.providers.find((row) => row.id === provider.id)
    if (!current) throw new EditConflict('Provider ID')
    return { provider: current, generation: latest.generation }
  }, (snapshot) => save(snapshot.provider, snapshot.generation))
}

export function editProvider(
  provider: ProviderView,
  generation: number,
  edit: (current: ProviderView) => Omit<ProviderWrite, 'id' | 'expectedGeneration'>,
) {
  return withProvider(provider, generation, async (current, expectedGeneration) => {
    const patch = edit(current)
    if (Object.keys(patch).length === 0) return { provider: current, generation: expectedGeneration }
    return api.replaceProvider(current.id, { id: current.id, ...patch, expectedGeneration })
  })
}

function mergeModelSettings(base: ModelSettingsView, current: ModelSettingsView, draft: ModelSettingsView): ModelSettingsView {
  if (base === current) return draft
  const before = base.cost
  const saved = current.cost
  const mine = draft.cost
  const cost = before && saved && mine ? {
    input: mergeField('Input price', before.input, saved.input, mine.input),
    output: mergeField('Output price', before.output, saved.output, mine.output),
    cacheRead: mergeField('Cache read price', before.cacheRead, saved.cacheRead, mine.cacheRead),
    cacheWrite: mergeField('Cache write price', before.cacheWrite, saved.cacheWrite, mine.cacheWrite),
  } : mergeField('Price', before, saved, mine, (a, b) => a?.input === b?.input && a?.output === b?.output &&
    a?.cacheRead === b?.cacheRead && a?.cacheWrite === b?.cacheWrite)
  return {
    ...current,
    alias: mergeField('Alias', base.alias, current.alias, draft.alias),
    contextWindow: mergeField('Context window', base.contextWindow, current.contextWindow, draft.contextWindow),
    maxOutput: mergeField('Max output', base.maxOutput, current.maxOutput, draft.maxOutput),
    imageInput: mergeField('Image input', base.imageInput, current.imageInput, draft.imageInput),
    audioInput: mergeField('Audio input', base.audioInput, current.audioInput, draft.audioInput),
    videoInput: mergeField('Video input', base.videoInput, current.videoInput, draft.videoInput),
    wire: mergeField('Model API', base.wire, current.wire, draft.wire),
    reasoningEfforts: mergeField('Reasoning efforts', base.reasoningEfforts, current.reasoningEfforts, draft.reasoningEfforts,
      (a, b) => a === b || (!!a && !!b && a.length === b.length && a.every((v, i) => v === b[i]))),
    cost,
  }
}

export function modelEdit(base: ProviderView, current: ProviderView, model: string, draft: ModelSettingsView, adding: boolean) {
  const models = current.models ?? []
  if (models.includes(model) === adding) throw new EditConflict(`Model ${model}`)
  const settings = mergeModelSettings(base.modelSettings?.[model] ?? {}, current.modelSettings?.[model] ?? {}, draft)
  return {
    ...(adding ? { models: [...models, model] } : {}),
    modelSettings: { ...current.modelSettings, [model]: settings },
  }
}
