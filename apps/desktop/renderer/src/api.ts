import { currentHost } from './ActiveHost'
import type {
  AccountView,
  AccountsView,
  AuthStartView,
  ConnectRequest,
  ConnectResponse,
  AuthStatusView,
  HostAutoSyncWrite,
  HostId,
  HostInstallStatus,
  HostMutationResponse,
  HostsView,
  HostWrite,
  IntegrationApplyResult,
  IntegrationsView,
  IntegrationToggleResponse,
  IntegrationToggleWrite,
  ManagementReply,
  ModelCostView,
  ModelView,
  PoolSettingsView,
  ProviderModelMode,
  ProviderMutationResponse,
  ProviderRenameResponse,
  ProviderRenameWrite,
  ProvidersView,
  RenameConflictBody,

  QuotaResponse,
  StatsRange,
  StatsResponseView,
  RequestsView,
  UsageAccountView,
  UsageView,
  VisionSidecarWrite,
  ContextWindowWrite,
  ExperimentalView,
} from '@prism/contracts'
import { noteFailedRequest } from './diagnostics'

import { bridge } from './bridge'

export class ApiError extends Error {
  constructor(
    public readonly status: number,
    public readonly code: string,
    message: string,
  ) {
    super(message)
    this.name = 'ApiError'
  }
}

function asError(reply: ManagementReply): ApiError {
  if (typeof reply.body === 'object' && reply.body !== null && 'error' in reply.body) {
    const body = reply.body as { error?: { code?: string; message?: string } }
    const code = body.error?.code ?? 'unknown'
    const message = body.error?.message ?? reply.error ?? `prism: management call failed with status ${reply.status}`
    return new ApiError(reply.status, code, message)
  }
  const message = reply.error ?? `prism: management call failed with status ${reply.status}`
  return new ApiError(reply.status, 'unknown', message)
}

function errorCode(reply: ManagementReply): string {
  if (typeof reply.body === 'object' && reply.body !== null && 'error' in reply.body) {
    const body = reply.body as { error?: { code?: string } }
    return body.error?.code ?? 'unknown'
  }
  return 'unknown'
}


function unwrap<T>(reply: ManagementReply, expected = 200): T {
  if (reply.ok && reply.status === expected) {
    return reply.body as T
  }
  throw asError(reply)
}

function call<T>(
  method: 'GET' | 'POST' | 'PUT' | 'DELETE',
  path: string,
  body?: unknown,
  expectedStatus = 200,
): Promise<T> {
  return callOn(currentHost(), method, path, body, expectedStatus)
}

async function callOn<T>(
  host: HostId,
  method: 'GET' | 'POST' | 'PUT' | 'DELETE',
  path: string,
  body?: unknown,
  expectedStatus = 200,
): Promise<T> {
  const reply = await bridge.management.call({
    method,
    path,
    ...(body === undefined ? {} : { body }),
    ...(host !== 'local' ? { host } : {}),
  })
  if (!reply.ok || reply.status !== expectedStatus) noteFailedRequest({ method, path, status: reply.status, code: errorCode(reply) })
  return unwrap<T>(reply, expectedStatus)
}

// A rename the daemon refused comes back as its conflict list rather than
// an error, so the rename dialog can show every reason at once.
export type RenameOutcome =
  | { readonly kind: 'ok'; readonly response: ProviderRenameResponse }
  | { readonly kind: 'blocked'; readonly conflicts: RenameConflictBody['conflicts'] }

function isRenameConflict(body: unknown): body is RenameConflictBody {
  if (typeof body !== 'object' || body === null) return false
  const value = body as { error?: { code?: unknown }; conflicts?: unknown }
  return value.error?.code === 'rename_conflict' && Array.isArray(value.conflicts)
}

async function renameOn(host: HostId, id: string, body: ProviderRenameWrite): Promise<RenameOutcome> {
  const path = `/api/v1/providers/${encodeURIComponent(id)}/rename`
  const reply = await bridge.management.call({ method: 'POST', path, body, ...(host !== 'local' ? { host } : {}) })
  if (reply.status === 409 && isRenameConflict(reply.body)) return { kind: 'blocked', conflicts: reply.body.conflicts }
  if (!reply.ok || reply.status !== 200) noteFailedRequest({ method: 'POST', path, status: reply.status, code: errorCode(reply) })
  return { kind: 'ok', response: unwrap<ProviderRenameResponse>(reply) }
}


interface AccountMutationWrite {
  readonly version: number
}

interface PriorityWrite {
  readonly version: number
  readonly priority: number
}

export const api = {
  health(): Promise<{ status: string }> {
    return call('GET', '/api/v1/health')
  },
  models(): Promise<{ models: readonly ModelView[] }> {
    return call('GET', '/api/v1/models')
  },
  providers(): Promise<ProvidersView> {
    return call('GET', '/api/v1/providers?verbose=true')
  },
  createProvider(body: ProviderWrite & { readonly wire: string }): Promise<ProviderMutationResponse> {
    return call('POST', '/api/v1/providers', body)
  },
  replaceProvider(id: string, body: ProviderWrite): Promise<ProviderMutationResponse> {
    return call('PUT', `/api/v1/providers/${encodeURIComponent(id)}`, body)
  },
  connect(host: HostId, link: string, dryRun: boolean): Promise<ConnectResponse> {
    const body: ConnectRequest = { link, dryRun }
    return callOn(host, 'POST', '/api/v1/connect', body)
  },
  setProviderModelMode(
    id: string,
    mode: ProviderModelMode,
    expectedGeneration: number,
  ): Promise<ProviderMutationResponse> {
    return call(
      'PUT',
      `/api/v1/providers/${encodeURIComponent(id)}/model-mode?expectedGeneration=${expectedGeneration}`,
      { mode, expectedGeneration },
    )
  },
  syncProviderModels(id: string, expectedGeneration: number): Promise<ProviderMutationResponse> {
    return call(
      'POST',
      `/api/v1/providers/${encodeURIComponent(id)}/sync-models?expectedGeneration=${expectedGeneration}`,
    )
  },
  deleteProvider(id: string, expectedGeneration: number): Promise<{ generation: number }> {
    return call(
      'DELETE',
      `/api/v1/providers/${encodeURIComponent(id)}?expectedGeneration=${expectedGeneration}`,
    )
  },
  renameProvider(id: string, body: ProviderRenameWrite): Promise<RenameOutcome> {
    return renameOn(currentHost(), id, body)
  },
  visionSidecar(body: VisionSidecarWrite): Promise<VisionSidecarWrite> {
    return call('PUT', '/api/v1/vision-sidecar', body)
  },
  contextWindow(body: ContextWindowWrite): Promise<ContextWindowWrite> {
    return call('PUT', '/api/v1/context-window', body)
  },
  // Experimental flags describe this window's machine, so they always go to the local daemon.
  experimental(): Promise<ExperimentalView> {
    return callOn('local', 'GET', '/api/v1/experimental')
  },
  setExperimentalFlag(flag: string, enabled: boolean): Promise<ExperimentalView> {
    return callOn('local', 'PUT', `/api/v1/experimental/${encodeURIComponent(flag)}`, { enabled })
  },
  accounts(): Promise<AccountsView> {
    return call('GET', '/api/v1/accounts')
  },
  pauseAccount(id: string, version: number): Promise<AccountView> {
    const body: AccountMutationWrite = { version }
    return call('POST', `/api/v1/accounts/${encodeURIComponent(id)}/pause`, body)
  },
  resumeAccount(id: string, version: number): Promise<AccountView> {
    const body: AccountMutationWrite = { version }
    return call('POST', `/api/v1/accounts/${encodeURIComponent(id)}/resume`, body)
  },
  setPriority(id: string, version: number, priority: number): Promise<AccountView> {
    const body: PriorityWrite = { version, priority }
    return call('POST', `/api/v1/accounts/${encodeURIComponent(id)}/priority`, body)
  },
  deleteAccount(id: string): Promise<void> {
    return call('DELETE', `/api/v1/accounts/${encodeURIComponent(id)}`, undefined, 204)
  },
  quota(id: string): Promise<QuotaResponse> {
    return call('GET', `/api/v1/accounts/${encodeURIComponent(id)}/quota`)
  },
  refreshQuota(id: string): Promise<QuotaResponse> {
    return call('POST', `/api/v1/accounts/${encodeURIComponent(id)}/quota/refresh`)
  },
  usage(): Promise<UsageView> {
    return call('GET', '/api/v1/usage')
  },
  hosts(): Promise<HostsView> {
    return call('GET', '/api/v1/hosts')
  },
  createHost(body: HostWrite): Promise<HostMutationResponse> {
    return call('POST', '/api/v1/hosts', body)
  },
  deleteHost(id: string, expectedGeneration: number): Promise<{ generation: number }> {
    return call('DELETE', `/api/v1/hosts/${encodeURIComponent(id)}?expectedGeneration=${expectedGeneration}`)
  },
  stats(range: StatsRange, host: HostId = currentHost()): Promise<StatsResponseView> {
    return callOn(host, 'GET', `/api/v1/stats?range=${encodeURIComponent(range)}`)
  },
  requests(limit?: number, host: HostId = currentHost()): Promise<RequestsView> {
    const query = limit === undefined ? '' : `?limit=${limit}`
    return callOn(host, 'GET', `/api/v1/requests${query}`)
  },

  authStart(provider: string): Promise<AuthStartView> {
    return call('POST', `/api/v1/auth/${encodeURIComponent(provider)}/start`)
  },
  authStatus(provider: string, session: string): Promise<AuthStatusView> {
    const query = session === '' ? '' : `?session=${encodeURIComponent(session)}`
    return call('GET', `/api/v1/auth/${encodeURIComponent(provider)}/status${query}`)
  },

  integrationsStatus(): Promise<IntegrationsView> {
    return call('GET', '/api/v1/integrations')
  },

  integrationToggle(id: string, body: IntegrationToggleWrite): Promise<IntegrationToggleResponse> {
    return call('PUT', `/api/v1/integrations/${encodeURIComponent(id)}/enabled`, body)
  },

  integrationApply(id: string, force: boolean): Promise<IntegrationApplyResult> {
    return call('POST', `/api/v1/integrations/${encodeURIComponent(id)}/apply${force ? '?force=true' : ''}`)
  },
  integrationRollback(id: string, force: boolean): Promise<IntegrationApplyResult> {
    return call('POST', `/api/v1/integrations/${encodeURIComponent(id)}/rollback${force ? '?force=true' : ''}`)
  },
  localHosts(): Promise<HostsView> {
    return localCall('GET', '/api/v1/hosts')
  },

  localProviders(): Promise<ProvidersView> {
    return localCall('GET', '/api/v1/providers')
  },

  localCreateHost(body: HostWrite): Promise<HostMutationResponse> {
    return localCall('POST', '/api/v1/hosts', body)
  },

  localDeleteHost(id: string, expectedGeneration: number): Promise<{ generation: number }> {
    return localCall('DELETE', `/api/v1/hosts/${encodeURIComponent(id)}?expectedGeneration=${expectedGeneration}`)
  },

  localSetHostAutoSync(id: string, body: HostAutoSyncWrite): Promise<HostMutationResponse> {
    return localCall('PUT', `/api/v1/hosts/${encodeURIComponent(id)}/auto-sync`, body)
  },

  localInstallHost(id: string): Promise<HostInstallStatus> {
    return localCall('POST', `/api/v1/hosts/${encodeURIComponent(id)}/install`, undefined, 202)
  },

  localHostInstall(id: string): Promise<HostInstallStatus> {
    return localCall('GET', `/api/v1/hosts/${encodeURIComponent(id)}/install`)
  },
}

async function localCall<T>(method: 'GET' | 'POST' | 'PUT' | 'DELETE', path: string, body?: unknown, expectedStatus = 200): Promise<T> {
  const reply = await bridge.management.call({ method, path, ...(body === undefined ? {} : { body }) })
  if (!reply.ok || reply.status !== expectedStatus) noteFailedRequest({ method, path, status: reply.status, code: errorCode(reply) })
  return unwrap<T>(reply, expectedStatus)
}

// DTOs the renderer ships to the daemon. Mirrors internal/management/schema.go shapes.
// Optional `| null` variants are deliberate: the daemon treats a JSON null exactly like an
// absent key for these pointer fields (non-destructive merge), and callers that round-trip a
// fetched provider keep their values byte-identical. Views omit keys the user did not touch.
export interface ProviderWrite {
  readonly id: string
  readonly wire?: string
  readonly baseURL?: string | null
  readonly apiKeyRef?: string | null
  readonly defaultModel?: string | null
  readonly models?: readonly string[]
  readonly disabledModels?: readonly string[]
  readonly syncedModels?: readonly string[] | null
  readonly modelSettings?: Readonly<Record<string, ModelSettingsView>> | null
  readonly enabled?: boolean | null
  readonly direct?: boolean | null
  readonly pool?: PoolSettingsView | null
  readonly credential?: string | null
  readonly expectedGeneration: number
}

export interface ModelSettingsView {
  readonly alias?: string
  readonly contextWindow?: number
  readonly maxOutput?: number
  readonly cost?: ModelCostView
  readonly imageInput?: boolean
  readonly audioInput?: boolean
  readonly videoInput?: boolean
  readonly reasoningEfforts?: readonly string[]
  readonly wire?: 'responses' | 'chat' | 'messages' | 'google'
}

// Internal narrowings consumed by the views.
export interface UsageAccountOut extends UsageAccountView {}
