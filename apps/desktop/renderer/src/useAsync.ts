import { useCallback, useEffect, useRef, useState } from 'react'

export type AsyncState<T> =
  | { readonly kind: 'idle' }
  | { readonly kind: 'loading' }
  // stale is the error of the latest reload; value is what loaded before it.
  | { readonly kind: 'ready'; readonly value: T; readonly stale?: Error }
  | { readonly kind: 'error'; readonly error: Error }

export interface UseAsyncResult<T> {
  readonly state: AsyncState<T>
  readonly refresh: () => void
  // Puts in data known to be newer than any load already running; that load's
  // answer is dropped and asked for again. A function gets the current value
  // and does nothing before the first one arrived.
  readonly set: (next: T | ((current: T) => T)) => void
}

const RETRY_BASE_MS = 500
const RETRY_MAX_MS = 8_000
const RETRY_MAX_ATTEMPTS = 7
// How long the previous selection stays visible while the new one loads.
const PREVIOUS_KEY_MS = 600

export function useAsync<T>(load: () => Promise<T>, deps: readonly unknown[]): UseAsyncResult<T> {
  const [state, setState] = useState<AsyncState<T>>({ kind: 'idle' })
  const [tick, setTick] = useState(0)
  // Whether the value on screen belongs to the current deps.
  const hasValueRef = useRef(false)
  const failuresRef = useRef(0)
  const writesRef = useRef(0)
  const depsRef = useRef(deps)
  const loadRef = useRef(load)
  loadRef.current = load

  useEffect(() => {
    let active = true
    let retryTimer: number | undefined
    const previousDeps = depsRef.current
    const rekeyed = deps.some((dep, index) => !Object.is(dep, previousDeps[index]))
    depsRef.current = deps
    if (rekeyed) {
      hasValueRef.current = false
      failuresRef.current = 0
    }
    const writes = writesRef.current
    setState((prev) => (prev.kind === 'ready' || (prev.kind === 'error' && !rekeyed) ? prev : { kind: 'loading' }))
    const previousKeyTimer = window.setTimeout(() => {
      if (!hasValueRef.current) setState((prev) => (prev.kind === 'ready' ? { kind: 'loading' } : prev))
    }, PREVIOUS_KEY_MS)
    loadRef.current().then(
      (value) => {
        if (!active) return
        failuresRef.current = 0
        if (writesRef.current !== writes) {
          setTick((n) => n + 1)
          return
        }
        hasValueRef.current = true
        setState({ kind: 'ready', value })
      },
      (error: unknown) => {
        if (!active) return
        const failure = error instanceof Error ? error : new Error(String(error))
        const hasValue = hasValueRef.current
        setState((prev) => (hasValue && prev.kind === 'ready' ? { ...prev, stale: failure } : { kind: 'error', error: failure }))
        const attempt = failuresRef.current++
        // A screen that already showed data keeps trying, so it recovers on its own.
        if (!hasValue && attempt >= RETRY_MAX_ATTEMPTS) return
        const delay = Math.min(RETRY_BASE_MS * 2 ** attempt, RETRY_MAX_MS)
        retryTimer = window.setTimeout(() => {
          if (active) setTick((n) => n + 1)
        }, delay)
      },
    )
    return () => {
      active = false
      window.clearTimeout(previousKeyTimer)
      if (retryTimer !== undefined) window.clearTimeout(retryTimer)
    }
  }, [...deps, tick])

  const refresh = useCallback(() => {
    // Asked for again after giving up, a screen without data gets a full set of retries.
    if (!hasValueRef.current) failuresRef.current = 0
    setTick((n) => n + 1)
  }, [])

  const set = useCallback((next: T | ((current: T) => T)) => {
    if (typeof next === 'function') {
      if (!hasValueRef.current) return
      const update = next as (current: T) => T
      writesRef.current++
      setState((prev) => (prev.kind === 'ready' ? { ...prev, value: update(prev.value) } : prev))
      return
    }
    writesRef.current++
    hasValueRef.current = true
    setState((prev) => (prev.kind === 'ready' ? { ...prev, value: next } : { kind: 'ready', value: next }))
  }, [])

  return { state, refresh, set }
}

export interface UseTaskResult {
  readonly running: boolean
  readonly error: Error | null
  readonly run: <T>(task: () => Promise<T>) => Promise<T | undefined>
  // Drops the error when drop says it no longer applies.
  readonly dismiss: (drop: (error: Error) => boolean) => void
}

export function useTask(): UseTaskResult {
  const [running, setRunning] = useState(false)
  const [error, setError] = useState<Error | null>(null)
  const runningRef = useRef(false)
  const mountedRef = useRef(true)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  const run = useCallback(async <T>(task: () => Promise<T>): Promise<T | undefined> => {
    if (runningRef.current) return undefined
    runningRef.current = true
    setRunning(true)
    setError(null)
    try {
      return await task()
    } catch (err: unknown) {
      const normalized = err instanceof Error ? err : new Error(String(err))
      if (mountedRef.current) setError(normalized)
      return undefined
    } finally {
      runningRef.current = false
      if (mountedRef.current) setRunning(false)
    }
  }, [])

  const dismiss = useCallback((drop: (error: Error) => boolean) => {
    setError((prev) => (prev !== null && drop(prev) ? null : prev))
  }, [])

  return { running, error, run, dismiss }
}

// The window is Prism, so the name in front of a daemon message says nothing.
export function describeError(err: Error): string {
  return err.message.replace(/^prism: /, '')
}
