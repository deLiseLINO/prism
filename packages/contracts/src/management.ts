export type ManagementMethod = 'GET' | 'POST' | 'PUT' | 'DELETE'

export interface ManagementCall {
  readonly method: ManagementMethod
  readonly path: string
  readonly body?: unknown
  readonly host?: string
}


export interface ManagementReply {
  readonly ok: boolean
  readonly status: number
  readonly body?: unknown
  readonly error?: string
}

// Pool fields rendered from internal/config.PoolSettings. Optional fields use `?` to mirror the
// `omitempty` JSON tags on the daemon side.
export interface PoolSettingsView {
  readonly pinnedAccount?: string
  readonly accountsPath?: string
}

// Mirrors internal/config.WaitSettings. An absent field takes the daemon default, 0 disables that
// budget, and positive values are milliseconds. Sending `wait: {}` on a write resets both to defaults.
export interface WaitSettingsView {
  readonly firstProgressMs?: number
  readonly idleMs?: number
}

export type ProviderModelMode = 'logical' | 'raw'

export interface ProviderView {
  readonly id: string
  readonly wire: string
  readonly baseURL?: string
  readonly defaultModel?: string
  // Antigravity-only: the stored model list is collapsed family ids (logical)
  // or raw wire ids (raw). Absent means logical on old daemons.
  readonly modelMode?: ProviderModelMode
  readonly models?: readonly string[]
  readonly disabledModels?: readonly string[]
  readonly syncedModels?: readonly string[]
  // Antigravity-only extra: rawModels carries the raw wire ids behind each
  // logical id (in raw mode it equals models); it stays absent for every
  // other wire, so old clients parse unchanged.
  readonly rawModels?: readonly string[]
  readonly discovered?: Readonly<Record<string, DiscoveredFacts>>
  // GET /api/v1/providers fills these two only with ?verbose=true; provider
  // mutation responses always carry them.
  readonly resolvedImage?: Readonly<Record<string, boolean>>
  readonly resolvedFacts?: Readonly<Record<string, ResolvedFacts>>
  readonly modelSettings?: Readonly<Record<string, ModelSettingsView>>
  readonly enabled?: boolean
  // Overrides the directProviders flag for this provider; absent follows the flag.
  readonly direct?: boolean
  readonly pool?: PoolSettingsView
  readonly wait?: WaitSettingsView
  readonly credential: { readonly state: 'set' | 'unset' | 'unknown'; readonly revision?: string }
}

export interface ProviderModeWrite {
  readonly mode: ProviderModelMode
  readonly expectedGeneration: number
}

export interface ProvidersView {
  readonly generation: number
  readonly contextWindow: number
  readonly visionSidecar: VisionSidecarView
  readonly providers: readonly ProviderView[]
}

// Mirrors internal/management/schema.go VisionSidecarWrite (PUT) and the
// visionSidecar object embedded in GET /api/v1/providers. Target is
// `provider/model` naming an enabled model whose resolved image is true, or empty.
export interface VisionSidecarView {
  readonly enabled?: boolean
  readonly target?: string
}

export interface VisionSidecarWrite {
  readonly enabled: boolean
  readonly target?: string
  readonly expectedGeneration: number
}

// Mirrors internal/management/schema.go ContextWindowWrite (PUT /api/v1/context-window).
// A value of 0 resets to the daemon default (256k).
export interface ContextWindowWrite {
  readonly contextWindow: number
  readonly expectedGeneration: number
}

// Mirrors internal/management/experimental.go ExperimentalResponse, returned by
// GET /api/v1/experimental and PUT /api/v1/experimental/{flag}. A flag nobody switched is absent.
export interface ExperimentalView {
  readonly flags: Readonly<Record<string, boolean>>
}

export interface DiscoveredFacts {
  readonly contextWindow?: number
  readonly maxOutput?: number
  readonly image?: boolean
  readonly kind?: 'image'
}

// List price in USD per million tokens. ResolvedFacts.cost is the catalog price the model returns
// to when its manual price is cleared.
export interface ModelCostView {
  readonly input: number
  readonly output: number
  readonly cacheRead: number
  readonly cacheWrite: number
}

export interface ResolvedFacts {
  readonly contextWindow: number
  readonly contextSource: 'listing' | 'catalog' | 'global'
  readonly maxOutput: number
  readonly maxOutputSource: 'listing' | 'catalog' | 'none'
  readonly image: boolean
  readonly imageSource: 'manual' | 'listing' | 'catalog' | 'none'
  // Image input without the manual override; absent on older daemons.
  readonly imageDefault?: boolean
  // The same for sound and video.
  readonly audioDefault?: boolean
  readonly videoDefault?: boolean
  readonly wire?: string
  readonly wireSource?: 'model' | 'provider'
  readonly kind?: 'image'
  readonly cost?: ModelCostView
  readonly costSource?: 'catalog' | 'none'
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

// Response of POST /api/v1/providers and PUT /api/v1/providers/{id}: the new generation plus
// the merged provider, whose hidden pool durations survive the write.
export interface ProviderMutationResponse {
  readonly generation: number
  readonly provider: ProviderView
}

// Body of POST /api/v1/connect. Without `dryRun` the daemon adds the provider the link describes.
export interface ConnectRequest {
  readonly link: string
  readonly dryRun?: boolean
}

// The provider a connect link describes. The key itself never leaves the daemon; `keyPreview`
// is its masked form and `exists` tells whether the id is already configured. `modelWires`
// are the per-model wire overrides the link sets.
export interface ConnectPlan {
  readonly id: string
  readonly wire: ConnectWire
  readonly baseURL: string
  readonly fallbackBaseURLs: readonly string[]
  readonly endpointMode: 'failover' | 'spread'
  // Absent on daemons that do not know direct providers.
  readonly direct?: boolean
  readonly models: readonly string[]
  readonly modelWires: readonly ConnectModelWire[]
  readonly defaultModel: string
  readonly keyPreview: string
  readonly hasKey: boolean
  readonly exists: boolean
}

export type ConnectWire = 'responses' | 'chat' | 'messages' | 'google'

export interface ConnectModelWire {
  readonly model: string
  readonly wire: ConnectWire
}

// Response of POST /api/v1/connect. `provider` is set only once the plan is applied; `warning`
// explains a model discovery that failed after the provider was saved.
export interface ConnectResponse {
  readonly applied: boolean
  readonly generation: number
  readonly plan: ConnectPlan
  readonly provider: ProviderView | null
  readonly warning: string
}

// Body of POST /api/v1/providers/{id}/rename. `dryRun` runs every check and reports the plan
// without changing anything.
export interface ProviderRenameWrite {
  readonly to: string
  readonly expectedGeneration: number
  readonly dryRun?: boolean
}

export type RenameConflictKind =
  | 'not_found'
  | 'invalid_id'
  | 'same_id'
  | 'provider_exists'
  | 'dir_collision'
  | 'reserved_login_id'
  | 'model_shadowed'
  | 'credentials_orphan'
  | 'accounts_orphan'
  | 'auth_in_progress'
  | 'rename_in_progress'

export type RenameWarningKind = 'usage_merge' | 'client_model_ids'

export interface RenameIssueView<K extends string = string> {
  readonly kind: K
  readonly detail: string
}

export interface RenamePlanView {
  readonly configRefs: number
  readonly accounts: readonly string[]
  readonly usageAttempts: number
}

// 200 answer of a rename or its dry run. `provider` is the renamed provider, absent on a dry
// run; `alreadyApplied` marks a repeated request for a rename the config already shows.
export interface ProviderRenameResponse {
  readonly generation: number
  readonly from: string
  readonly to: string
  readonly dryRun?: boolean
  readonly alreadyApplied?: boolean
  readonly plan: RenamePlanView
  readonly warnings?: readonly RenameIssueView<RenameWarningKind>[]
  readonly provider?: ProviderView
}

// 409 body of a refused rename; nothing changed.
export interface RenameConflictBody {
  readonly error: { readonly code: 'rename_conflict'; readonly message: string }
  readonly generation: number
  readonly conflicts: readonly RenameIssueView<RenameConflictKind>[]
}

// Quota snapshot rendered by the daemon for a single account (and embedded in every account
// view). `limit` is omitted by the daemon when unknown; `windowEnd` is always serialized and
// is the Go zero time ("0001-01-01T00:00:00Z") when never observed.
export interface QuotaWindowView {
  readonly label: string
  readonly used: number
  readonly limit?: number
  readonly windowEnd: string
}

export interface QuotaView {
  readonly used: number
  readonly limit?: number
  readonly windowEnd: string
  readonly source: 'header' | 'endpoint' | 'report' | 'probe' | 'unknown'
  readonly windows?: readonly QuotaWindowView[]
}

// Response of GET /api/v1/accounts/{id}/quota.
export interface QuotaResponse {
  readonly account: string
  readonly quota: QuotaView
}

export interface AccountView {
  readonly id: string
  readonly provider: string
  readonly state: 'active' | 'cooling_down' | 'needs_reauth' | 'soft_avoid' | 'paused' | 'unknown'
  readonly priority: number
  readonly version: number
  readonly credentialGeneration: number
  readonly quota: QuotaView
  readonly cooldownUntil?: string
  readonly softAvoidUntil?: string
  readonly inFlight: number
}

export interface AccountsView {
  readonly accounts: readonly AccountView[]
}

export interface ComboView {
  readonly id: string
  readonly targets: readonly { readonly provider: string; readonly model: string; readonly weight: number }[]
  readonly strategy: 'failover' | 'round_robin'
  readonly stickyLimit: number
  readonly alias?: string
  readonly nativeAlias?: string
  readonly displayName?: string
  readonly imageInput?: boolean
}

export interface CombosView {
  readonly generation: number
  readonly combos: readonly ComboView[]
}

export interface RoutesView {
  readonly generation: number
  readonly routes: Readonly<Record<string, string>>
}

export interface UsageAccountView {
  readonly account: string
  readonly provider: string
  readonly state: string
  readonly email?: string
  readonly quota: QuotaView
}

export interface UsageView {
  readonly accounts: readonly UsageAccountView[]
}

// Response of GET /api/v1/stats. Mirrors internal/management/schema.go. Unlike the other
// views here, the keys are snake_case because the daemon's JSON tags are snake_case and the
// embedded StatsOverview flattens its totals into each model/provider row.
export type StatsRange = '1h' | '24h' | '7d' | '30d' | 'all'

export interface StatsOverviewView {
  readonly requests: number
  readonly completed: number
  readonly failed: number
  readonly input_tokens: number
  readonly output_tokens: number
  readonly cached_tokens: number
  readonly reasoning_tokens: number
  readonly total_tokens: number
  readonly measured: number
}

export interface StatsModelView extends StatsOverviewView {
  readonly model: string
  readonly provider: string
}

export interface StatsProviderView extends StatsOverviewView {
  readonly provider: string
}

export interface StatsResponseView {
  readonly range: StatsRange
  readonly overview: StatsOverviewView
  readonly models: readonly StatsModelView[]
  readonly providers: readonly StatsProviderView[]
}

export interface AuthStartView {
  readonly session: string
  readonly url: string
  readonly userCode?: string
}

export type AuthSessionState =
  | 'pending'
  | 'complete'
  | 'failed'
  | 'authorized'
  | 'unauthorized'
  | 'unknown'

export interface AuthStatusView {
  readonly provider: string
  readonly state: AuthSessionState
}

export interface ModelCapsView {
  readonly reasoning: boolean
  readonly customTools: boolean
  readonly localShell: boolean
  readonly toolSearch: boolean
  readonly compaction: boolean
  readonly countTokens: boolean
  readonly parallelTools: boolean
}

export interface ModelView {
  readonly id: string
  readonly alias?: string
  readonly caps: ModelCapsView
}

export interface RouteWrite {
  readonly value: string
  readonly expectedGeneration: number
}

// Response of GET /api/v1/requests: the daemon's in-memory request journal, newest first.
// `error` on an attempt is the classified/shortened message only; upstream bodies never appear.
export interface UsageBreakdownView {
  readonly input: number
  readonly output: number
  readonly cached: number
  readonly reasoning: number
  readonly total: number
}

export interface AttemptView {
  readonly provider: string
  readonly account: string
  readonly model: string
  readonly startedAt: string
  readonly durationMs: number
  readonly outcome: string
  readonly error?: string
}

export interface RequestView {
  readonly seq: number
  readonly requestId?: string
  readonly client: string
  readonly session?: string
  readonly model: string
  readonly startedAt: string
  readonly durationMs: number
  readonly status: 'open' | 'completed' | 'incomplete' | 'failed'
  readonly reason?: string
  readonly usage: UsageBreakdownView
  readonly attempts: readonly AttemptView[]
}

export interface RequestsView {
  readonly requests: readonly RequestView[]
  readonly dropped: number
}
