export type IntegrationId = 'codex' | 'grok' | 'omp' | 'claude' | 'pi' | 'opencode' | 'hermes'

export interface IntegrationRequest {
  readonly id: IntegrationId
  readonly force?: boolean
}

export type HostId = string

export type HostStatus = 'ok' | 'not_installed'

export type HostSyncState = 'pending' | 'synced' | 'failed' | 'off'

export interface HostSyncView {
  readonly state: HostSyncState
  readonly at?: string
  readonly error?: string
}

export interface HostView {
  readonly id: HostId
  readonly local: boolean
  readonly status: HostStatus
  readonly address?: string
  readonly daemonPort?: number
  readonly autoSync?: boolean
  readonly sync?: HostSyncView
}

export interface HostsView {
  readonly hosts: readonly HostView[]
}

export interface HostWrite {
  readonly id: string
  readonly address: string
  readonly expectedGeneration: number
  readonly daemonPort?: number
}

export interface HostMutationResponse {
  readonly generation: number
  readonly host: HostView
}

export interface HostAutoSyncWrite {
  readonly enabled: boolean
  readonly expectedGeneration: number
}

export type IntegrationConflict = 'journal'

// Set when the fix lives outside the client config, so the UI can link to it.
export type IntegrationRefusalCode = 'no_models'

export interface IntegrationRefusal {
  readonly reason: string
  readonly code?: IntegrationRefusalCode
}

export type IntegrationApplyResult =
  | { readonly ok: true; readonly id: IntegrationId; readonly backup?: string; readonly backups?: readonly string[] }
  | {
      readonly ok: false
      readonly id: IntegrationId
      readonly reason: string
      readonly code?: IntegrationRefusalCode
      readonly retryable?: boolean
      readonly conflict?: IntegrationConflict
      readonly backup?: string
      readonly backups?: readonly string[]
    }

export interface IntegrationStatus {
  readonly id: IntegrationId
  readonly installed: boolean
  readonly managed: boolean
  readonly enabled: boolean
  readonly targetPath: string | null
  readonly endpoint: string | null
  readonly drift: boolean
  readonly detail: string
  readonly conflict?: IntegrationConflict
  readonly blocked?: boolean
  readonly lastRefusal?: IntegrationRefusal
}

export interface IntegrationsView {
  readonly generation: number
  readonly integrations: readonly IntegrationStatus[]
}

export interface IntegrationToggleWrite {
  readonly enabled: boolean
  readonly expectedGeneration: number
}

export interface IntegrationToggleResponse {
  readonly generation: number
  readonly enabled: boolean
}
