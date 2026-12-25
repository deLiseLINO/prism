import { createContext, useContext, useEffect, useState, type ReactNode } from 'react'
import { api } from './api'
import { bridge } from './bridge'

// Before the daemon stored the flags, each window kept them under this key.
// The first load moves them to the daemon and drops the key.
const LEGACY_STORAGE_KEY = 'prism-experimental'
const RETRY_MS = 2000

export type ExperimentalFlag = 'remoteInstall' | 'agentActions' | 'visionSidecar' | 'otherAgents' | 'rcChannel' | 'splitProviders' | 'directProviders'

const FLAGS: readonly ExperimentalFlag[] = ['remoteInstall', 'agentActions', 'visionSidecar', 'otherAgents', 'rcChannel', 'splitProviders', 'directProviders']

export const EXPERIMENTAL_FLAGS: readonly { flag: ExperimentalFlag; label: string }[] = [
  {
    flag: 'agentActions',
    label: 'Agent install and update',
  },
  {
    flag: 'otherAgents',
    label: 'Other agents',
  },
  {
    flag: 'visionSidecar',
    label: 'Vision sidecar',
  },
  {
    flag: 'remoteInstall',
    label: 'Remote machines and daemon install',
  },
  {
    flag: 'rcChannel',
    label: 'RC update channel',
  },
  {
    flag: 'splitProviders',
    label: 'Separate providers in agents, through Prism',
  },
  {
    flag: 'directProviders',
    label: 'Separate providers in agents, bypassing Prism',
  },
]

type ExperimentalState = Record<ExperimentalFlag, boolean>

// Flags someone has switched, as the daemon stores them.
type StoredFlags = Readonly<Record<string, boolean>>

const DISABLED: ExperimentalState = { remoteInstall: false, agentActions: false, visionSidecar: false, otherAgents: false, rcChannel: false, splitProviders: false, directProviders: false }

function fromStored(stored: Readonly<Record<string, unknown>>): ExperimentalState {
  const state = { ...DISABLED }
  for (const flag of FLAGS) {
    if (stored[flag] === true) state[flag] = true
  }
  return state
}

function legacyFlags(): ExperimentalFlag[] {
  try {
    const raw = window.localStorage.getItem(LEGACY_STORAGE_KEY)
    if (raw === null) return []
    const parsed: unknown = JSON.parse(raw)
    if (typeof parsed !== 'object' || parsed === null) return []
    const state = fromStored(parsed as Record<string, unknown>)
    return FLAGS.filter((flag) => state[flag])
  } catch {
    return []
  }
}

function dropLegacyFlags(): void {
  try {
    window.localStorage.removeItem(LEGACY_STORAGE_KEY)
  } catch {
    return
  }
}

async function loadFlags(): Promise<StoredFlags> {
  let view = await api.experimental()
  if (typeof view.flags !== 'object' || view.flags === null) throw new Error('The answer did not come from Prism')
  for (const flag of legacyFlags()) {
    if (view.flags[flag] === undefined) view = await api.setExperimentalFlag(flag, true)
  }
  dropLegacyFlags()
  return view.flags
}

export interface ExperimentalFlagsValue {
  readonly flags: ExperimentalState
  // False until the daemon has reported the stored flags.
  readonly loaded: boolean
  readonly saving: boolean
  readonly setFlag: (flag: ExperimentalFlag, on: boolean) => void
}

const ExperimentalFlagsContext = createContext<ExperimentalFlagsValue>({
  flags: DISABLED,
  loaded: false,
  saving: false,
  setFlag: () => {},
})

// The local daemon stores the flags, so the desktop app and the web UI of one
// machine show the same set. Until the daemon answers, every flag reads off.
// An installed RC build follows the RC channel until someone switches it off.
export function ExperimentalFlagsProvider({ children, appVersion = '' }: {
  readonly children: ReactNode
  readonly appVersion?: string
}): JSX.Element {
  const [stored, setStored] = useState<StoredFlags | null>(null)
  const [saving, setSaving] = useState(false)

  useEffect(() => {
    let active = true
    let timer: number | undefined
    const load = (): void => {
      loadFlags().then(
        (loaded) => {
          if (active) setStored(loaded)
        },
        () => {
          if (active) timer = window.setTimeout(load, RETRY_MS)
        },
      )
    }
    load()
    return () => {
      active = false
      window.clearTimeout(timer)
    }
  }, [])

  const loaded = stored !== null
  const flags = stored === null ? DISABLED : fromStored(stored)
  if (stored !== null && stored.rcChannel === undefined) flags.rcChannel = /-rc\.[0-9]+$/.test(appVersion)
  useEffect(() => {
    // Only the desktop has an app version and an updater.
    if (loaded && appVersion !== '') void bridge.updater.setRcChannel(flags.rcChannel)
  }, [loaded, appVersion, flags.rcChannel])

  const value: ExperimentalFlagsValue = {
    flags,
    loaded,
    saving,
    setFlag: (flag, on) => {
      if (!loaded || saving) return
      setSaving(true)
      api.setExperimentalFlag(flag, on).then(
        (view) => {
          setStored(view.flags)
          setSaving(false)
        },
        () => setSaving(false),
      )
    },
  }
  return <ExperimentalFlagsContext.Provider value={value}>{children}</ExperimentalFlagsContext.Provider>
}

export function useExperimentalFlags(): ExperimentalFlagsValue {
  return useContext(ExperimentalFlagsContext)
}
