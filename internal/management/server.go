package management

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/deLiseLINO/prism/internal/account"
	"github.com/deLiseLINO/prism/internal/auth"
	"github.com/deLiseLINO/prism/internal/buildinfo"
	"github.com/deLiseLINO/prism/internal/config"
	"github.com/deLiseLINO/prism/internal/hostsync"
	"github.com/deLiseLINO/prism/internal/integrations"
	"github.com/deLiseLINO/prism/internal/provider"
	"github.com/deLiseLINO/prism/internal/providers/antigravity"
	"github.com/deLiseLINO/prism/internal/quota"
	"github.com/deLiseLINO/prism/internal/requestlog"
)

type ConfigStore interface {
	Get() config.Snapshot
	Update(next config.Document, expected uint64) (config.Snapshot, error)
}

type Catalog interface {
	Models(ctx context.Context) ([]provider.Model, error)
}

type ModelSyncer interface {
	RemoteModels(ctx context.Context, id string, p config.Provider) (ModelListing, error)
}

type ModelListing struct {
	Models  []ListedModel
	Catalog *config.ModelCatalog
}

type CredentialStore interface {
	Stage(ctx context.Context, id, currentRef string, secret []byte) (string, error)
	Committed(ctx context.Context, id string, previous, next config.Provider) error
	Delete(ctx context.Context, id string) error
	Configured(ctx context.Context, id, ref string) (bool, error)
}

type Auth interface {
	Start(ctx context.Context, provider account.ProviderID) (auth.AuthStart, error)
	Complete(ctx context.Context, provider account.ProviderID, cb auth.AuthCallback) error
	Status(ctx context.Context, provider account.ProviderID, session auth.AuthSessionID) (auth.AuthStatus, error)
}

type AccountDeleter interface {
	DeleteAccount(ctx context.Context, id account.AccountID) error
}

type AccountStore interface {
	DeleteDurable(ctx context.Context, id account.AccountID) error
}

type Server struct {
	pool        account.Pool
	cfg         ConfigStore
	catalog     Catalog
	quota       provider.QuotaSource
	creds       CredentialStore
	auth        Auth
	ints        *integrations.Registry
	hostSync    HostSync
	syncBase    SyncBase
	syncSecrets hostsync.SecretSource
	replicas    AccountReplicas
	routes      [][]string
	store       AccountStore
	stats       UsageSource
	syncer      ModelSyncer
	reqlog      *requestlog.Journal
	renamer     ProviderRenamer
	installer   Installer
	id          string

	hostCtx       context.Context
	hostInstaller HostInstaller
	hostTransport hostsync.Transport
	installs      hostInstalls
}

func New(pool account.Pool, cfg ConfigStore, catalog Catalog, qs provider.QuotaSource, creds CredentialStore, auth Auth, ints *integrations.Registry, syncer ModelSyncer, installer Installer) *Server {
	return &Server{pool: pool, cfg: cfg, catalog: catalog, quota: qs, creds: creds, auth: auth, ints: ints, routes: [][]string{}, syncer: syncer, installer: installer}
}

func (s *Server) SetID(id string) {
	s.id = id
}

func (s *Server) SetAccountStore(store AccountStore) {
	s.store = store
}

func (s *Server) SetRequestLog(j *requestlog.Journal) {
	s.reqlog = j
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.health)
	mux.HandleFunc("GET /api/v1/models", s.models)
	mux.HandleFunc("GET /api/v1/providers", s.providersList)
	mux.HandleFunc("POST /api/v1/providers", s.providersCreate)
	mux.HandleFunc("PUT /api/v1/providers/{id}", s.providersReplace)
	mux.HandleFunc("POST /api/v1/providers/{id}/sync-models", s.providersSyncModels)
	mux.HandleFunc("POST /api/v1/connect", s.connect)
	mux.HandleFunc("PUT /api/v1/providers/{id}/model-mode", s.providersModelMode)
	mux.HandleFunc("POST /api/v1/providers/{id}/rename", s.providersRename)
	mux.HandleFunc("DELETE /api/v1/providers/{id}", s.providersDelete)
	mux.HandleFunc("PUT /api/v1/vision-sidecar", s.visionSidecarPut)
	mux.HandleFunc("PUT /api/v1/context-window", s.contextWindowPut)
	mux.HandleFunc("GET /api/v1/experimental", s.experimentalGet)
	mux.HandleFunc("PUT /api/v1/experimental/{flag}", s.experimentalFlagPut)
	mux.HandleFunc("GET /api/v1/accounts", s.accountsList)
	mux.HandleFunc("DELETE /api/v1/accounts/{id}", s.accountsDelete)
	mux.HandleFunc("POST /api/v1/accounts/{id}/pause", s.accountPause)
	mux.HandleFunc("POST /api/v1/accounts/{id}/resume", s.accountResume)
	mux.HandleFunc("POST /api/v1/accounts/{id}/priority", s.accountPriority)
	mux.HandleFunc("GET /api/v1/accounts/{id}/quota", s.accountQuota)
	mux.HandleFunc("POST /api/v1/accounts/{id}/quota/refresh", s.accountQuotaRefresh)
	mux.HandleFunc("GET /api/v1/combos", s.combosList)
	mux.HandleFunc("PUT /api/v1/combos/{id}", s.combosPut)
	mux.HandleFunc("DELETE /api/v1/combos/{id}", s.combosDelete)
	mux.HandleFunc("GET /api/v1/routes", s.routesList)
	mux.HandleFunc("PUT /api/v1/routes/{key}", s.routesPut)
	mux.HandleFunc("DELETE /api/v1/routes/{key}", s.routesDelete)
	mux.HandleFunc("GET /api/v1/stats", s.statsHandler)
	mux.HandleFunc("GET /api/v1/requests", s.requests)
	mux.HandleFunc("GET /api/v1/usage", s.usage)
	mux.HandleFunc("POST /api/v1/auth/{provider}/start", s.authStart)
	mux.HandleFunc("POST /api/v1/auth/{provider}/callback", s.authCallback)
	mux.HandleFunc("GET /api/v1/auth/{provider}/status", s.authStatus)
	mux.HandleFunc("GET /api/v1/hosts", s.hostsList)
	mux.HandleFunc("POST /api/v1/hosts", s.hostsCreate)
	mux.HandleFunc("PUT /api/v1/hosts/{host}", s.hostsReplace)
	mux.HandleFunc("DELETE /api/v1/hosts/{host}", s.hostsDelete)
	mux.HandleFunc("PUT /api/v1/hosts/{host}/auto-sync", s.hostsAutoSync)
	mux.HandleFunc("POST /api/v1/hosts/{host}/install", s.hostsInstallStart)
	mux.HandleFunc("GET /api/v1/hosts/{host}/install", s.hostsInstallStatus)
	mux.HandleFunc("PUT "+hostsync.ConfigPath, s.syncConfigApply)
	mux.HandleFunc("GET "+hostsync.EditsPath, s.syncEdits)

	mux.HandleFunc("GET /api/v1/integrations", s.integrationsList)
	mux.HandleFunc("GET /api/v1/integrations/{client}", s.integrationGet)
	mux.HandleFunc("POST /api/v1/integrations/{client}/apply", s.integrationApply)
	mux.HandleFunc("POST /api/v1/integrations/{client}/rollback", s.integrationRollback)
	mux.HandleFunc("PUT /api/v1/integrations/{client}/enabled", s.integrationToggle)
	mux.HandleFunc("GET /api/v1/agents", s.agentsList)
	mux.HandleFunc("GET /api/v1/agents/{id}", s.agentGet)
	mux.HandleFunc("POST /api/v1/agents/{id}/install", s.agentInstall)
	mux.HandleFunc("POST /api/v1/agents/{id}/update", s.agentUpdate)
	mux.HandleFunc("GET /api/v1/agents/{id}/job", s.agentJob)
	for _, tpl := range routeTemplates {
		s.routes = append(s.routes, splitPath(tpl))
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if s.matchesRoute(r.URL.Path) {
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method "+r.Method+" not allowed")
			return
		}
		writeError(w, http.StatusNotFound, "not_found", "unknown route")
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if host := r.Header.Get(HostHeader); host != "" && host != HostIDLocal {
			s.forwardToHost(w, r, host)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

var routeTemplates = []string{
	"/api/v1/health",
	"/api/v1/models",
	"/api/v1/providers",
	"/api/v1/providers/{id}",
	"/api/v1/providers/{id}/sync-models",
	"/api/v1/providers/{id}/rename",
	"/api/v1/providers/{id}/model-mode",
	"/api/v1/connect",
	"/api/v1/accounts",
	"/api/v1/accounts/{id}",
	"/api/v1/accounts/{id}/pause",
	"/api/v1/accounts/{id}/resume",
	"/api/v1/accounts/{id}/priority",
	"/api/v1/accounts/{id}/quota",
	"/api/v1/accounts/{id}/quota/refresh",
	"/api/v1/combos",
	"/api/v1/combos/{id}",
	"/api/v1/routes",
	"/api/v1/stats",
	"/api/v1/routes/{key}",
	"/api/v1/requests",
	"/api/v1/usage",
	"/api/v1/auth/{provider}/start",
	"/api/v1/auth/{provider}/callback",
	"/api/v1/auth/{provider}/status",
	"/api/v1/hosts",
	"/api/v1/hosts/{host}",
	"/api/v1/hosts/{host}/auto-sync",
	"/api/v1/hosts/{host}/install",
	"/api/v1/sync/config",
	"/api/v1/sync/edits",
	"/api/v1/integrations",
	"/api/v1/integrations/{client}",
	"/api/v1/integrations/{client}/apply",
	"/api/v1/integrations/{client}/rollback",
	"/api/v1/integrations/{client}/enabled",
	"/api/v1/agents",
	"/api/v1/agents/{id}",
	"/api/v1/agents/{id}/install",
	"/api/v1/agents/{id}/update",
	"/api/v1/agents/{id}/job",
}

func splitPath(p string) []string {
	return strings.Split(strings.Trim(p, "/"), "/")
}

func (s *Server) matchesRoute(path string) bool {
	segs := splitPath(path)
	for _, tpl := range s.routes {
		if len(tpl) != len(segs) {
			continue
		}
		ok := true
		for i, t := range tpl {
			if strings.HasPrefix(t, "{") {
				if segs[i] == "" {
					ok = false
					break
				}
				continue
			}
			if t != segs[i] {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, HealthResponse{Status: "ok", Version: buildinfo.Version, ID: s.id, PID: os.Getpid()})
}

func (s *Server) models(w http.ResponseWriter, r *http.Request) {
	ms, err := s.catalog.Models(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	out := make([]Model, 0, len(ms))
	for _, m := range ms {
		out = append(out, Model{
			ID:    string(m.ID),
			Alias: m.Alias,
			Caps: Caps{
				Reasoning:     m.Caps.Reasoning,
				CustomTools:   m.Caps.CustomTools,
				LocalShell:    m.Caps.LocalShell,
				ToolSearch:    m.Caps.ToolSearch,
				Compaction:    m.Caps.Compaction,
				CountTokens:   m.Caps.CountTokens,
				ParallelTools: m.Caps.ParallelTools,
			},
		})
	}
	slices.SortFunc(out, func(a, b Model) int {
		switch {
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		}
		return 0
	})
	writeJSON(w, http.StatusOK, ModelsResponse{Models: out})
}

// providersList answers without the per-model resolvedImage/resolvedFacts
// maps unless ?verbose=true: they are most of the body and only the desktop
// views that render model facts read them.
func (s *Server) providersList(w http.ResponseWriter, r *http.Request) {
	verbose := r.URL.Query().Get("verbose") == "true"
	snap := s.cfg.Get()
	out := make([]Provider, 0, len(snap.Config.Providers))
	for _, id := range sortedKeys(snap.Config.Providers) {
		view := s.providerSummary
		if verbose {
			view = s.providerView
		}
		v, err := view(r.Context(), snap.Config, id, snap.Config.Providers[id])
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		out = append(out, v)
	}
	globalCtx := snap.Config.ContextWindow
	if globalCtx <= 0 {
		globalCtx = config.DefaultContextWindow
	}
	writeJSON(w, http.StatusOK, ProvidersResponse{Generation: snap.Generation, ContextWindow: globalCtx, VisionSidecar: snap.Config.VisionSidecar, Providers: out})
}

func (s *Server) providersCreate(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSON[ProviderWrite](w, r)
	if !ok {
		return
	}
	if !config.ValidProviderID(body.ID) {
		writeError(w, http.StatusBadRequest, "invalid_document", "provider id may use only letters, digits, '_' and '-'")
		return
	}
	snap := s.cfg.Get()
	if _, exists := snap.Config.Providers[body.ID]; exists {
		writeError(w, http.StatusConflict, "already_exists", "provider "+body.ID+" exists")
		return
	}
	s.applyProvider(w, r, body.ID, body, body.ExpectedGeneration)
}

func (s *Server) contextWindowPut(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSON[ContextWindowWrite](w, r)
	if !ok {
		return
	}
	if body.ContextWindow < 0 {
		writeError(w, http.StatusBadRequest, "invalid_value", "contextWindow must be >= 0")
		return
	}
	snap := s.cfg.Get()
	doc := snap.Config
	doc.ContextWindow = body.ContextWindow
	updated, err := s.cfg.Update(doc, body.ExpectedGeneration)
	if err != nil {
		writeConfigError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ContextWindowWrite{ContextWindow: updated.Config.ContextWindow, ExpectedGeneration: updated.Generation})
}

func (s *Server) visionSidecarPut(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSON[VisionSidecarWrite](w, r)
	if !ok {
		return
	}
	snap := s.cfg.Get()
	doc := snap.Config
	doc.VisionSidecar = config.VisionSidecarSettings{Enabled: body.Enabled, Target: body.Target}
	updated, err := s.cfg.Update(doc, body.ExpectedGeneration)
	if err != nil {
		writeConfigError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, VisionSidecarWrite{Enabled: updated.Config.VisionSidecar.Enabled, Target: updated.Config.VisionSidecar.Target, ExpectedGeneration: updated.Generation})
}

func (s *Server) providersReplace(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSON[ProviderWrite](w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	snap := s.cfg.Get()
	if _, exists := snap.Config.Providers[id]; !exists {
		writeError(w, http.StatusNotFound, "not_found", "provider "+id+" not found")
		return
	}
	s.applyProvider(w, r, id, body, body.ExpectedGeneration)
}

func (s *Server) applyProvider(w http.ResponseWriter, r *http.Request, id string, body ProviderWrite, expected uint64) {
	updated, err := s.commitProvider(r.Context(), s.cfg.Get(), id, body, expected)
	if err != nil {
		writeMutationError(w, err)
		return
	}
	v, err := s.providerView(r.Context(), updated.Config, id, updated.Config.Providers[id])
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ProviderMutationResponse{Generation: updated.Generation, Provider: v})
}

// commitProvider lays body over provider id of snap, stages its credential,
// writes the document under expected and publishes the credential. A stale
// generation comes back as the config error so callers can retry.
func (s *Server) commitProvider(ctx context.Context, snap config.Snapshot, id string, body ProviderWrite, expected uint64) (config.Snapshot, error) {
	if expected != snap.Generation {
		return config.Snapshot{}, fmt.Errorf("%w: expected %d, current %d", config.ErrStaleGeneration, expected, snap.Generation)
	}
	doc := snap.Config
	if doc.Providers == nil {
		doc.Providers = map[string]config.Provider{}
	}
	next := doc.Providers[id]
	if body.Wire != "" {
		next.Wire = config.Wire(body.Wire)
	}
	if body.BaseURL != nil {
		next.BaseURL = *body.BaseURL
	}
	if body.FallbackBaseURLs != nil {
		next.FallbackBaseURLs = nil
		if len(*body.FallbackBaseURLs) > 0 {
			next.FallbackBaseURLs = *body.FallbackBaseURLs
		}
	}
	if body.EndpointMode != nil {
		next.EndpointMode = config.EndpointMode(*body.EndpointMode)
		if next.EndpointMode == config.EndpointModeFailover {
			next.EndpointMode = ""
		}
	}
	if body.APIKeyRef != nil {
		next.APIKeyRef = *body.APIKeyRef
	}
	if body.DefaultModel != nil {
		next.DefaultModel = *body.DefaultModel
	}
	if body.ModelMode != nil {
		next.ModelMode = config.ModelMode(*body.ModelMode)
	}
	if body.Models != nil {
		next.Models = body.Models
	}
	if body.DisabledModels != nil {
		next.DisabledModels = body.DisabledModels
	}
	if body.SyncedModels != nil {
		next.SyncedModels = *body.SyncedModels
	}
	if body.Models != nil {
		next.SyncedModels = slices.DeleteFunc(next.SyncedModels, func(model string) bool {
			return !slices.Contains(next.Models, model)
		})
	}
	if body.ModelSettings != nil {
		next.ModelSettings = normalizeModelAliases(*body.ModelSettings)
	}
	if body.Enabled != nil {
		next.Enabled = body.Enabled
	}
	if body.Discovery != nil {
		next.Discovery = nil
		if !*body.Discovery {
			next.Discovery = body.Discovery
		}
	}
	if body.Direct != nil {
		next.Direct = body.Direct
	}
	if body.Pool != nil {
		next.Pool = body.Pool
	}
	if body.Wait != nil {
		next.Wait = nil
		if !body.Wait.IsZero() {
			next.Wait = body.Wait
		}
	}
	previous := snap.Config.Providers[id]
	if body.Credential != "" {
		ref, err := s.creds.Stage(ctx, id, previous.APIKeyRef, []byte(body.Credential))
		if err != nil {
			return config.Snapshot{}, &httpError{status: http.StatusInternalServerError, code: "credential_store", message: err.Error()}
		}
		next.APIKeyRef = ref
	} else if body.APIKeyRef != nil {
		if next.APIKeyRef != previous.APIKeyRef && !(previous.APIKeyRef == "" && next.APIKeyRef == id+":default") {
			if next.APIKeyRef == "" {
				return config.Snapshot{}, &httpError{status: http.StatusBadRequest, code: "invalid_document", message: "cannot clear a published credential reference"}
			}
			return config.Snapshot{}, &httpError{status: http.StatusBadRequest, code: "invalid_document", message: "supply credential to publish a new credential reference"}
		}
		if next.APIKeyRef != "" {
			set, err := s.creds.Configured(ctx, id, next.APIKeyRef)
			if err != nil || !set {
				return config.Snapshot{}, &httpError{status: http.StatusBadRequest, code: "invalid_document", message: "credential reference is not available for provider"}
			}
		}
	}
	doc.Providers[id] = next
	updated, err := s.cfg.Update(doc, expected)
	if err != nil {
		return config.Snapshot{}, err
	}
	if err := s.creds.Committed(context.Background(), id, previous, next); err != nil {
		return config.Snapshot{}, &httpError{status: http.StatusInternalServerError, code: "credential_publication", message: err.Error()}
	}
	return updated, nil
}

func (s *Server) providersDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	expected, ok := generationFromQuery(w, r)
	if !ok {
		return
	}
	snap := s.cfg.Get()
	if _, exists := snap.Config.Providers[id]; !exists {
		writeError(w, http.StatusNotFound, "not_found", "provider "+id+" not found")
		return
	}
	doc := config.DeleteProvider(snap.Config, id)
	updated, err := s.cfg.Update(doc, expected)
	if err != nil {
		writeConfigError(w, err)
		return
	}
	if err := s.creds.Delete(r.Context(), id); err != nil {
		writeError(w, http.StatusInternalServerError, "credential_store", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, GenerationResponse{Generation: updated.Generation})
}

// foldRawModelSettings migrates a synced antigravity provider's state off raw
// family member ids: settings keys and disabled entries naming a raw wire id
// (say a tiered member id) fold onto the logical id the
// sync now stores. Validation requires settings keys and disabled entries to
// name configured models, and a synced logical id displacing its raw members
// would strand them. Other wires never fold — their ids only look raw by
// coincidence, and the logical target would not be in their Models list. An
// existing logical-keyed settings entry wins over the folded raw one;
// disabled entries dedupe after folding. Ids the reviewed family table does
// not own stay untouched.
func foldRawModelSettings(doc *config.Document, id string) {
	p := doc.Providers[id]
	if p.Wire != config.WireAntigravity {
		return
	}
	if len(p.ModelSettings) == 0 && len(p.DisabledModels) == 0 {
		return
	}
	if len(p.ModelSettings) > 0 {
		settings := make(map[string]config.ModelSettings, len(p.ModelSettings))
		for _, model := range slices.Sorted(maps.Keys(p.ModelSettings)) {
			s := p.ModelSettings[model]
			if logical := antigravity.LogicalModel(model); logical != "" && logical != model {
				if _, exists := settings[logical]; !exists {
					settings[logical] = s
				}
				continue
			}
			settings[model] = s
		}
		p.ModelSettings = settings
		dropUnusableAliases(&p)
	}
	if len(p.DisabledModels) > 0 {
		disabled := make([]string, 0, len(p.DisabledModels))
		for _, m := range p.DisabledModels {
			if logical := antigravity.LogicalModel(m); logical != "" && logical != m {
				m = logical
			}
			if !slices.Contains(disabled, m) {
				disabled = append(disabled, m)
			}
		}
		slices.Sort(disabled)
		p.DisabledModels = disabled
	}
	doc.Providers[id] = p
}

func (s *Server) providersSyncModels(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.syncer == nil {
		writeError(w, http.StatusNotImplemented, "unsupported", "model sync is not wired")
		return
	}
	updated, err := s.syncModelsLatest(r.Context(), id)
	if errors.Is(err, config.ErrStaleGeneration) {
		writeError(w, http.StatusConflict, "stale_generation", keptChanging)
		return
	}
	if err != nil {
		writeMutationError(w, err)
		return
	}
	v, err := s.providerView(r.Context(), updated.Config, id, updated.Config.Providers[id])
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ProviderMutationResponse{Generation: updated.Generation, Provider: v})
}

// syncModelsLatest syncs the models of provider id onto the current config.
// The sync only lays the provider's listing over whatever the config holds,
// so a config that moved on underneath, mostly through background discovery
// or host sync, is read again and the sync repeated instead of refused.
func (s *Server) syncModelsLatest(ctx context.Context, id string) (config.Snapshot, error) {
	for range 3 {
		snap := s.cfg.Get()
		updated, err := s.syncModels(ctx, snap, id, snap.Generation)
		if errors.Is(err, config.ErrStaleGeneration) {
			continue
		}
		return updated, err
	}
	return config.Snapshot{}, config.ErrStaleGeneration
}

// syncModels merges the provider's remote model listing into snap and
// writes it under expected. Models the listing no longer names leave the
// provider, and so do the combo, route and alias targets that used them.
// The caller makes sure a syncer is wired.
func (s *Server) syncModels(ctx context.Context, snap config.Snapshot, id string, expected uint64) (config.Snapshot, error) {
	p, exists := snap.Config.Providers[id]
	if !exists {
		return config.Snapshot{}, &httpError{status: http.StatusNotFound, code: "not_found", message: "provider " + id + " not found"}
	}
	listing, err := s.syncer.RemoteModels(ctx, id, p)
	if err != nil {
		return config.Snapshot{}, &httpError{status: http.StatusBadGateway, code: "upstream", message: err.Error()}
	}
	doc := snap.Config
	mergeListing(&doc, id, listing, nil)
	return s.cfg.Update(doc, expected)
}

// RefreshModels adds the models provider id lists now. Models it stopped
// listing stay, so a short or failed listing never drops the combos,
// routes and aliases that use them; the sync action removes them. Nothing
// is written when the listing changes nothing. It returns how many models
// the provider gained.
func (s *Server) RefreshModels(ctx context.Context, id string) (int, error) {
	p, exists := s.cfg.Get().Config.Providers[id]
	if !exists {
		return 0, nil
	}
	listing, err := s.syncer.RemoteModels(ctx, id, p)
	if err != nil {
		return 0, err
	}
	// Listings of other providers land while this one is read, so the merge
	// starts over on a newer config instead of throwing the listing away.
	for range refreshMergeTries - 1 {
		added, err := s.mergeRefresh(id, p.BaseURL, listing)
		if !errors.Is(err, config.ErrStaleGeneration) {
			return added, err
		}
	}
	return s.mergeRefresh(id, p.BaseURL, listing)
}

const refreshMergeTries = 3

// mergeRefresh lays listing over the current config of provider id. A
// provider removed or pointed elsewhere since the listing keeps its config.
func (s *Server) mergeRefresh(id, baseURL string, listing ModelListing) (int, error) {
	snap := s.cfg.Get()
	p, exists := snap.Config.Providers[id]
	if !exists || p.BaseURL != baseURL {
		return 0, nil
	}
	kept := make([]ListedModel, len(p.SyncedModels))
	for i, model := range p.SyncedModels {
		facts := p.Discovered[model]
		kept[i] = ListedModel{ID: model, ContextWindow: facts.ContextWindow, MaxOutput: facts.MaxOutput, Image: facts.Image, Audio: facts.Audio, Video: facts.Video, VideoRead: facts.VideoRead, Kind: facts.Kind}
	}
	before, err := json.Marshal(snap.Config)
	if err != nil {
		return 0, err
	}
	doc := snap.Config
	mergeListing(&doc, id, listing, kept)
	after, err := json.Marshal(doc)
	if err != nil {
		return 0, err
	}
	if bytes.Equal(before, after) {
		return 0, nil
	}
	if _, err := s.cfg.Update(doc, snap.Generation); err != nil {
		return 0, err
	}
	return len(doc.Providers[id].Models) - len(p.Models), nil
}

// mergeListing lays listing over provider id of doc. Models set by hand,
// the ones outside SyncedModels, stay, and so do the kept models the listing
// does not name.
func mergeListing(doc *config.Document, id string, listing ModelListing, kept []ListedModel) {
	p := doc.Providers[id]
	next := p
	if next.Wire == config.WireAntigravity && listing.Catalog != nil {
		c := *listing.Catalog
		c.RawModels = slices.Clone(c.RawModels)
		replaced := false
		for i, previous := range next.ModelCatalogs {
			if previous.BaseURL == c.BaseURL && previous.Account == c.Account && previous.Project == c.Project {
				next.ModelCatalogs[i] = c
				replaced = true
				break
			}
		}
		if !replaced {
			next.ModelCatalogs = append(next.ModelCatalogs, c)
		}
	}
	remote := slices.Clone(listing.Models)
	mergeMode := config.ModelModeLogical
	rawNative := next.Wire == config.WireAntigravity && next.ModelMode == config.ModelModeRaw && listing.Catalog != nil
	if rawNative {
		mergeMode = config.ModelModeRaw
		remote = make([]ListedModel, len(listing.Catalog.RawModels))
		for i, model := range listing.Catalog.RawModels {
			remote[i] = ListedModel{ID: model}
		}
	}
	for _, row := range kept {
		if !slices.ContainsFunc(remote, func(listed ListedModel) bool { return listed.ID == row.ID }) {
			remote = append(remote, row)
		}
	}
	catalog := providerModelCatalog(next)
	modelRows := func(model string, mode config.ModelMode) []string {
		if rawNative && mode == config.ModelModeRaw {
			return []string{model}
		}
		if next.Wire == config.WireAntigravity {
			return modeRow(model, mode, catalog)
		}
		return []string{model}
	}
	merged := make([]string, 0, len(next.Models)+len(remote))
	for _, m := range next.Models {
		if slices.Contains(next.SyncedModels, m) || antigravity.DeniedModel(m) {
			continue
		}
		for _, id := range modelRows(m, mergeMode) {
			if !slices.Contains(merged, id) {
				merged = append(merged, id)
			}
		}
	}
	for _, row := range remote {
		if antigravity.DeniedModel(row.ID) {
			continue
		}
		for _, model := range modelRows(row.ID, mergeMode) {
			if !slices.Contains(merged, model) {
				merged = append(merged, model)
			}
		}
	}
	slices.Sort(merged)
	next.Models = merged
	synced := make([]string, 0, len(remote))
	for _, row := range remote {
		if antigravity.DeniedModel(row.ID) {
			continue
		}
		for _, id := range modelRows(row.ID, next.ModelMode) {
			if !slices.Contains(synced, id) {
				synced = append(synced, id)
			}
		}
	}
	next.SyncedModels = synced
	next.Discovered = discoveredFromList(remote)
	doc.Providers[id] = next
	if !rawNative {
		foldRawModelSettings(doc, id)
		foldDiscovered(doc, id)
	}
	if next.ModelMode == config.ModelModeRaw && !rawNative {
		next = switchModelMode(doc.Providers[id], config.ModelModeRaw)
		doc.Providers[id] = next
	}
	next = doc.Providers[id]
	next.DisabledModels = slices.DeleteFunc(next.DisabledModels, func(model string) bool {
		return !slices.Contains(next.Models, model)
	})
	dropShadowedAliases(&next)
	removed := make(map[string]bool)
	for _, model := range p.Models {
		if !slices.Contains(next.Models, model) {
			removed[model] = true
			delete(next.ModelSettings, model)
			for _, logical := range modelRows(model, config.ModelModeLogical) {
				for _, projected := range modelRows(logical, next.ModelMode) {
					if !slices.Contains(next.Models, projected) {
						delete(next.ModelSettings, projected)
					}
				}
			}
		}
	}
	if removed[next.DefaultModel] {
		next.DefaultModel = ""
	}
	doc.Providers[id] = next
	// Image generation models cannot serve chat, so references to them in
	// combos, routes, aliases and the vision sidecar go the same way as
	// references to models the listing dropped.
	unroutable := make(map[string]bool, len(removed))
	for model := range removed {
		unroutable[model] = true
	}
	for _, model := range next.Models {
		if doc.ImageModel(id, model) {
			unroutable[model] = true
		}
	}
	if len(unroutable) > 0 {
		dropRemovedModelTargets(doc, id, unroutable)
	}
}

// dropShadowedAliases clears an alias a listing has since made the stored id
// of another model: the id keeps its name and the alias would be ambiguous.
func dropShadowedAliases(p *config.Provider) {
	for model, s := range p.ModelSettings {
		if s.Alias != "" && s.Alias != model && slices.Contains(p.Models, s.Alias) {
			s.Alias = ""
			p.ModelSettings[model] = s
		}
	}
}

// dropUnusableAliases clears aliases a model-id rewrite made invalid: one that
// now equals its own id or another model's id.
func dropUnusableAliases(p *config.Provider) {
	dropShadowedAliases(p)
	for model, s := range p.ModelSettings {
		if s.Alias == model {
			s.Alias = ""
			p.ModelSettings[model] = s
		}
	}
}

func dropRemovedModelTargets(doc *config.Document, providerID string, removed map[string]bool) {
	targets := make(map[string]bool, len(removed))
	for model := range removed {
		targets[providerID+"/"+model] = true
	}
	for id, combo := range doc.Combos {
		kept := slices.DeleteFunc(combo.Targets, func(target config.Target) bool {
			return target.Provider == providerID && removed[target.Model]
		})
		if len(kept) == len(combo.Targets) {
			continue
		}
		if len(kept) == 0 {
			delete(doc.Combos, id)
			targets[id] = true
		} else {
			combo.Targets = kept
			doc.Combos[id] = combo
		}
	}
	for _, references := range []map[string]string{doc.Routes, doc.Aliases} {
		for key, target := range references {
			if _, survives := doc.Combos[target]; !survives && targets[target] {
				delete(references, key)
			}
		}
	}
	if _, survives := doc.Combos[doc.VisionSidecar.Target]; !survives && targets[doc.VisionSidecar.Target] {
		doc.VisionSidecar = config.VisionSidecarSettings{}
	}
}

func resolvedImages(doc config.Document, id string, p config.Provider) map[string]bool {
	if len(p.Models) == 0 {
		return nil
	}
	out := make(map[string]bool, len(p.Models))
	for _, model := range p.Models {
		out[model] = doc.ResolveImageInput(id, model)
	}
	return out
}

func resolvedFacts(doc config.Document, id string, p config.Provider) map[string]ResolvedFacts {
	if len(p.Models) == 0 {
		return nil
	}
	out := make(map[string]ResolvedFacts, len(p.Models))
	for _, model := range p.Models {
		ctx := doc.ResolveContextSource(id, model)
		limit := doc.ResolveMaxOutputFallback(id, model)
		img := doc.ResolveImageSource(id, model)
		eff := doc.ResolveEffortsSource(id, model)
		cost := doc.ResolveCostFallback(model)
		facts := ResolvedFacts{
			CostSource:      cost.Source,
			ContextWindow:   ctx.Window,
			ContextSource:   ctx.Source,
			MaxOutput:       limit.MaxOutput,
			MaxOutputSource: limit.Source,
			Image:           img.Image,
			ImageSource:     img.Source,
			ImageDefault:    doc.ResolveImageFallback(id, model),
			AudioDefault:    doc.ResolveAudioFallback(id, model),
			VideoDefault:    doc.ResolveVideoFallback(id, model),
			Efforts:         eff.Efforts,
			EffortsSource:   eff.Source,
		}
		if c := cost.Cost; c != nil {
			facts.Cost = &config.ModelCost{Input: c.Input, Output: c.Output, CacheRead: c.CacheRead, CacheWrite: c.CacheWrite}
		}
		if p.Wire.Custom() {
			facts.Wire = string(doc.ResolveWire(id, model))
			facts.WireSource = "provider"
			if p.ModelSettings[model].Wire != "" {
				facts.WireSource = "model"
			}
		}
		if doc.ImageModel(id, model) {
			facts.Kind = string(config.ModelKindImage)
		}
		out[model] = facts
	}
	return out
}

func discoveredFromList(remote []ListedModel) map[string]config.DiscoveredFacts {
	out := map[string]config.DiscoveredFacts{}
	for _, row := range remote {
		if row.ID == "" {
			continue
		}
		facts := config.DiscoveredFacts{}
		if row.ContextWindow != nil && *row.ContextWindow > 0 {
			n := *row.ContextWindow
			facts.ContextWindow = &n
		}
		if row.MaxOutput != nil && *row.MaxOutput > 0 {
			n := *row.MaxOutput
			facts.MaxOutput = &n
		}
		if row.Image != nil {
			v := *row.Image
			facts.Image = &v
		}
		if row.Audio != nil {
			v := *row.Audio
			facts.Audio = &v
		}
		if row.Video != nil {
			v := *row.Video
			facts.Video = &v
		}
		facts.VideoRead = row.VideoRead
		facts.Kind = row.Kind
		if facts.ContextWindow == nil && facts.MaxOutput == nil && facts.Image == nil && facts.Audio == nil && facts.Video == nil && !facts.VideoRead && facts.Kind == "" {
			continue
		}
		out[row.ID] = facts
	}
	if len(out) == 0 {
		return map[string]config.DiscoveredFacts{}
	}
	return out
}

func foldDiscovered(doc *config.Document, id string) {
	p := doc.Providers[id]
	if p.Wire != config.WireAntigravity || len(p.Discovered) == 0 {
		return
	}
	logical := map[string]config.DiscoveredFacts{}
	raw := map[string]config.DiscoveredFacts{}
	for model, facts := range p.Discovered {
		if family := antigravity.LogicalModel(model); family != "" && family != model {
			raw[family] = fillUnknown(raw[family], facts)
			continue
		}
		logical[model] = facts
	}
	for model, facts := range raw {
		logical[model] = fillUnknown(facts, logical[model])
	}
	p.Discovered = logical
	doc.Providers[id] = p
}

func fillUnknown(base, overlay config.DiscoveredFacts) config.DiscoveredFacts {
	if overlay.ContextWindow != nil {
		base.ContextWindow = overlay.ContextWindow
	}
	if overlay.MaxOutput != nil {
		base.MaxOutput = overlay.MaxOutput
	}
	if overlay.Image != nil {
		base.Image = overlay.Image
	}
	if overlay.Audio != nil {
		base.Audio = overlay.Audio
	}
	if overlay.Video != nil {
		base.Video = overlay.Video
	}
	return base
}

func (s *Server) providerView(ctx context.Context, doc config.Document, id string, p config.Provider) (Provider, error) {
	v, err := s.providerSummary(ctx, doc, id, p)
	if err != nil {
		return Provider{}, err
	}
	doc.Providers = map[string]config.Provider{id: p}
	v.ResolvedImage = resolvedImages(doc, id, p)
	v.ResolvedFacts = resolvedFacts(doc, id, p)
	return v, nil
}

// providerSummary is providerView without the resolved per-model facts.
func (s *Server) providerSummary(ctx context.Context, _ config.Document, id string, p config.Provider) (Provider, error) {
	set, err := s.creds.Configured(ctx, id, p.APIKeyRef)
	if err != nil {
		return Provider{}, err
	}
	credential := ProviderCredential{State: "unset"}
	if set {
		credential.State = "set"
		if p.APIKeyRef == "" || p.APIKeyRef == id+":default" {
			credential.Revision = "default"
		} else {
			revision := sha256.Sum256([]byte(p.APIKeyRef))
			credential.Revision = hex.EncodeToString(revision[:])
		}
	}
	return Provider{
		ID:               id,
		Wire:             string(p.Wire),
		BaseURL:          p.BaseURL,
		FallbackBaseURLs: p.FallbackBaseURLs,
		EndpointMode:     string(p.EndpointMode),
		DefaultModel:     p.DefaultModel,
		ModelMode:        string(p.ModelMode),
		Models:           p.Models,
		DisabledModels:   p.DisabledModels,
		SyncedModels:     p.SyncedModels,
		RawModels:        rawModelsForProvider(p),
		Discovered:       p.Discovered,
		ModelSettings:    p.ModelSettings,
		Enabled:          p.Enabled,
		Discovery:        p.Discovery,
		Direct:           p.Direct,
		Pool:             p.Pool,
		Wait:             p.Wait,
		Credential:       credential,
	}, nil
}

// providersModelMode switches an antigravity provider between the logical
// family view and the raw wire view. The stored model list moves with the
// mode: logical keeps the collapsed family ids, raw expands them onto the
// live wire ids discovery reported. Disabled entries and per-model settings
// travel with their model, folding onto the family id when the raw side has
// no per-member state and back out to every member when it does not. The
// config write is one generation-bumped document, so routes, the catalog,
// and agent integrations all observe the same list atomically.
func (s *Server) providersModelMode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	body, ok := decodeJSON[ProviderModeWrite](w, r)
	if !ok {
		return
	}
	mode := config.ModelMode(body.Mode)
	if mode != config.ModelModeLogical && mode != config.ModelModeRaw {
		writeError(w, http.StatusBadRequest, "invalid_value", "modelMode must be logical or raw")
		return
	}
	expected, ok := generationFromQuery(w, r)
	if !ok {
		return
	}
	snap := s.cfg.Get()
	p, exists := snap.Config.Providers[id]
	if !exists {
		writeError(w, http.StatusNotFound, "not_found", "provider "+id+" not found")
		return
	}
	if p.Wire != config.WireAntigravity {
		writeError(w, http.StatusBadRequest, "invalid_value", "model modes apply to the antigravity wire only")
		return
	}
	if p.ModelMode == mode {
		v, err := s.providerView(r.Context(), snap.Config, id, p)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, ProviderMutationResponse{Generation: snap.Generation, Provider: v})
		return
	}
	doc := snap.Config
	doc.Providers[id] = switchModelMode(p, mode)
	updated, err := s.cfg.Update(doc, expected)
	if err != nil {
		writeConfigError(w, err)
		return
	}
	v, err := s.providerView(r.Context(), updated.Config, id, updated.Config.Providers[id])
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ProviderMutationResponse{Generation: updated.Generation, Provider: v})
}

// normalizeModelAliases trims every alias and drops one that is blank or
// equals the model's own id, so a client can clear an alias by sending either.
func normalizeModelAliases(settings map[string]config.ModelSettings) map[string]config.ModelSettings {
	for model, s := range settings {
		if alias := strings.TrimSpace(s.Alias); alias != s.Alias || alias == model {
			if alias == model {
				alias = ""
			}
			s.Alias = alias
			settings[model] = s
		}
	}
	return settings
}

func switchModelMode(p config.Provider, mode config.ModelMode) config.Provider {
	next := p
	next.ModelMode = mode
	catalog := providerModelCatalog(p)
	models := make([]string, 0, len(p.Models))
	disabled := make([]string, 0, len(p.DisabledModels))
	for _, m := range p.Models {
		row := modeRow(m, mode, catalog)
		for _, id := range row {
			if !slices.Contains(models, id) {
				models = append(models, id)
			}
		}
		if slices.Contains(p.DisabledModels, m) {
			for _, id := range row {
				if !slices.Contains(disabled, id) {
					disabled = append(disabled, id)
				}
			}
		}
	}
	slices.Sort(models)
	slices.Sort(disabled)
	next.Models = models
	next.DisabledModels = disabled
	synced := make([]string, 0, len(p.SyncedModels))
	for _, m := range p.SyncedModels {
		for _, id := range modeRow(m, mode, catalog) {
			if slices.Contains(models, id) && !slices.Contains(synced, id) {
				synced = append(synced, id)
			}
		}
	}
	if len(synced) == 0 {
		next.SyncedModels = nil
	} else {
		slices.Sort(synced)
		next.SyncedModels = synced
	}
	settings := make(map[string]config.ModelSettings, len(p.ModelSettings))
	for _, m := range slices.Sorted(maps.Keys(p.ModelSettings)) {
		s := p.ModelSettings[m]
		row := modeRow(m, mode, catalog)
		if len(row) > 1 {
			// One alias cannot name several wire ids.
			s.Alias = ""
		}
		for _, id := range row {
			if slices.Contains(models, id) {
				if _, exists := settings[id]; !exists {
					settings[id] = s
				}
			}
		}
	}
	if len(settings) == 0 {
		next.ModelSettings = nil
	} else {
		next.ModelSettings = settings
		dropUnusableAliases(&next)
	}
	discovered := make(map[string]config.DiscoveredFacts, len(p.Discovered))
	for m, facts := range p.Discovered {
		for _, id := range modeRow(m, mode, catalog) {
			if slices.Contains(models, id) {
				if _, exists := discovered[id]; !exists {
					discovered[id] = facts
				}
			}
		}
	}
	if len(discovered) == 0 {
		next.Discovered = nil
	} else {
		next.Discovered = discovered
	}
	return next
}

func modeRow(m string, mode config.ModelMode, catalog antigravity.ModelCatalog) []string {
	if mode == config.ModelModeRaw {
		if raws := catalog.RawModels(m); len(raws) > 0 {
			return raws
		}
		return []string{m}
	}
	if logical := antigravity.LogicalModel(m); logical != "" {
		return []string{logical}
	}
	return []string{m}
}

func providerModelCatalog(p config.Provider) antigravity.ModelCatalog {
	var raw []string
	known := false
	for _, c := range p.ModelCatalogs {
		if c.BaseURL != antigravity.EndpointKey(p.BaseURL) || p.Pool != nil && p.Pool.PinnedAccount != "" && c.Account != p.Pool.PinnedAccount {
			continue
		}
		known = true
		raw = append(raw, c.RawModels...)
	}
	if !known {
		return antigravity.ModelCatalog{}
	}
	return antigravity.NewModelCatalog(raw)
}

func rawModelsForProvider(p config.Provider) []string {
	if p.Wire != config.WireAntigravity {
		return nil
	}
	if p.ModelMode == config.ModelModeRaw {
		return p.Models
	}
	var out []string
	catalog := providerModelCatalog(p)
	for _, m := range p.Models {
		raws := catalog.RawModels(m)
		if len(raws) == 0 && antigravity.LogicalModel(m) == "" {
			raws = []string{m}
		}
		for _, raw := range raws {
			if !slices.Contains(out, raw) {
				out = append(out, raw)
			}
		}
	}
	slices.Sort(out)
	return out
}

func (s *Server) accountsList(w http.ResponseWriter, r *http.Request) {
	snap := s.pool.Snapshot()
	out := make([]Account, 0, len(snap.Accounts))
	for _, a := range snap.Accounts {
		out = append(out, accountView(a))
	}
	slices.SortFunc(out, func(a, b Account) int {
		switch {
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		}
		return 0
	})
	writeJSON(w, http.StatusOK, AccountsResponse{Accounts: out})
}

func (s *Server) accountPause(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSON[VersionWrite](w, r)
	if !ok {
		return
	}
	id := account.AccountID(r.PathValue("id"))
	if s.refuseReplica(w, id) {
		return
	}
	if err := s.pool.Pause(r.Context(), id, account.StateVersion(body.Version)); err != nil {
		writeAccountError(w, err)
		return
	}
	s.writeAccountAfter(w, id)
}

func (s *Server) accountResume(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSON[VersionWrite](w, r)
	if !ok {
		return
	}
	id := account.AccountID(r.PathValue("id"))
	if s.refuseReplica(w, id) {
		return
	}
	if err := s.pool.Resume(r.Context(), id, account.StateVersion(body.Version)); err != nil {
		writeAccountError(w, err)
		return
	}
	s.writeAccountAfter(w, id)
}

func (s *Server) accountPriority(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSON[PriorityWrite](w, r)
	if !ok {
		return
	}
	id := account.AccountID(r.PathValue("id"))
	if s.refuseReplica(w, id) {
		return
	}
	if err := s.pool.UpdatePriority(r.Context(), id, body.Priority, account.StateVersion(body.Version)); err != nil {
		writeAccountError(w, err)
		return
	}
	s.writeAccountAfter(w, id)
}

func (s *Server) refuseReplica(w http.ResponseWriter, id account.AccountID) bool {
	for _, a := range s.pool.Snapshot().Accounts {
		if a.ID == id && a.Origin == account.OriginMain {
			writeError(w, http.StatusConflict, "managed_by_main", "This account is managed on the main machine. Change it there.")
			return true
		}
	}
	return false
}

func (s *Server) writeAccountAfter(w http.ResponseWriter, id account.AccountID) {
	snap := s.pool.Snapshot()
	for _, a := range snap.Accounts {
		if a.ID == id {
			writeJSON(w, http.StatusOK, accountView(a))
			return
		}
	}
	writeError(w, http.StatusNotFound, "not_found", "account missing after mutation")
}

func (s *Server) accountsDelete(w http.ResponseWriter, r *http.Request) {
	ds, ok := s.pool.(AccountDeleter)
	if !ok {
		writeError(w, http.StatusNotImplemented, "unsupported", "account deletion not supported by pool")
		return
	}
	id := account.AccountID(r.PathValue("id"))
	if s.refuseReplica(w, id) {
		return
	}
	if err := ds.DeleteAccount(r.Context(), id); err != nil {
		writeAccountError(w, err)
		return
	}
	if s.store != nil {
		if err := s.store.DeleteDurable(r.Context(), id); err != nil {
			writeError(w, http.StatusInternalServerError, "durable_delete", err.Error())
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) accountQuota(w http.ResponseWriter, r *http.Request) {
	id := account.AccountID(r.PathValue("id"))
	q, err := s.quota.Quota(r.Context(), id)
	if err != nil {
		if errors.Is(err, account.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, QuotaResponse{Account: string(id), Quota: quotaView(q)})
}

func (s *Server) accountQuotaRefresh(w http.ResponseWriter, r *http.Request) {
	id := account.AccountID(r.PathValue("id"))
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	q, err := s.quota.RefreshQuota(ctx, id)
	if err != nil {
		if errors.Is(err, account.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", err.Error())
			return
		}
		writeError(w, http.StatusBadGateway, "quota_refresh_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, QuotaResponse{Account: string(id), Quota: quotaView(q)})
}

func (s *Server) combosList(w http.ResponseWriter, r *http.Request) {
	snap := s.cfg.Get()
	out := make([]Combo, 0, len(snap.Config.Combos))
	for _, id := range sortedKeys(snap.Config.Combos) {
		out = append(out, comboView(id, snap.Config.Combos[id]))
	}
	writeJSON(w, http.StatusOK, CombosResponse{Generation: snap.Generation, Combos: out})
}

func (s *Server) combosPut(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSON[ComboWrite](w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	snap := s.cfg.Get()
	doc := snap.Config
	if doc.Combos == nil {
		doc.Combos = map[string]config.Combo{}
	}
	var imageInput bool
	if body.ImageInput != nil {
		imageInput = *body.ImageInput
	}
	doc.Combos[id] = config.Combo{
		Targets:     targetsFrom(body.Targets),
		Strategy:    config.ComboStrategy(body.Strategy),
		StickyLimit: body.StickyLimit,
		Alias:       body.Alias,
		NativeAlias: body.NativeAlias,
		DisplayName: body.DisplayName,
		ImageInput:  imageInput,
	}
	updated, err := s.cfg.Update(doc, body.ExpectedGeneration)
	if err != nil {
		writeConfigError(w, err)
		return
	}
	out := make([]Combo, 0, len(updated.Config.Combos))
	for _, cid := range sortedKeys(updated.Config.Combos) {
		out = append(out, comboView(cid, updated.Config.Combos[cid]))
	}
	writeJSON(w, http.StatusOK, CombosResponse{Generation: updated.Generation, Combos: out})
}

func (s *Server) combosDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	expected, ok := generationFromQuery(w, r)
	if !ok {
		return
	}
	snap := s.cfg.Get()
	if _, exists := snap.Config.Combos[id]; !exists {
		writeError(w, http.StatusNotFound, "not_found", "combo "+id+" not found")
		return
	}
	doc := snap.Config
	delete(doc.Combos, id)
	updated, err := s.cfg.Update(doc, expected)
	if err != nil {
		writeConfigError(w, err)
		return
	}
	out := make([]Combo, 0, len(updated.Config.Combos))
	for _, cid := range sortedKeys(updated.Config.Combos) {
		out = append(out, comboView(cid, updated.Config.Combos[cid]))
	}
	writeJSON(w, http.StatusOK, CombosResponse{Generation: updated.Generation, Combos: out})
}

func (s *Server) routesList(w http.ResponseWriter, r *http.Request) {
	snap := s.cfg.Get()
	routes := snap.Config.Routes
	if routes == nil {
		routes = map[string]string{}
	}
	writeJSON(w, http.StatusOK, RoutesResponse{Generation: snap.Generation, Routes: routes})
}

func (s *Server) routesPut(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSON[RouteWrite](w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	snap := s.cfg.Get()
	doc := snap.Config
	if doc.Routes == nil {
		doc.Routes = map[string]string{}
	}
	doc.Routes[key] = body.Value
	updated, err := s.cfg.Update(doc, body.ExpectedGeneration)
	if err != nil {
		writeConfigError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, RoutesResponse{Generation: updated.Generation, Routes: updated.Config.Routes})
}

func (s *Server) routesDelete(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	expected, ok := generationFromQuery(w, r)
	if !ok {
		return
	}
	snap := s.cfg.Get()
	if _, exists := snap.Config.Routes[key]; !exists {
		writeError(w, http.StatusNotFound, "not_found", "route "+key+" not found")
		return
	}
	doc := snap.Config
	delete(doc.Routes, key)
	updated, err := s.cfg.Update(doc, expected)
	if err != nil {
		writeConfigError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, RoutesResponse{Generation: updated.Generation, Routes: updated.Config.Routes})
}

func (s *Server) usage(w http.ResponseWriter, r *http.Request) {
	snap := s.pool.Snapshot()
	out := make([]UsageAccount, 0, len(snap.Accounts))
	for _, a := range snap.Accounts {
		out = append(out, UsageAccount{
			Account:  string(a.ID),
			Provider: string(a.Provider),
			State:    stateName(a.State),
			Email:    a.Email,
			Quota:    quotaView(a.Quota),
		})
	}
	slices.SortFunc(out, func(a, b UsageAccount) int {
		switch {
		case a.Account < b.Account:
			return -1
		case a.Account > b.Account:
			return 1
		}
		return 0
	})
	writeJSON(w, http.StatusOK, UsageResponse{Accounts: out})
}

func (s *Server) requests(w http.ResponseWriter, r *http.Request) {
	if s.reqlog == nil {
		writeError(w, http.StatusServiceUnavailable, "not_available", "request journal not configured")
		return
	}
	limit := 0
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "invalid_limit", "limit must be a non-negative integer")
			return
		}
		limit = n
	}
	entries := s.reqlog.Snapshot()
	views := make([]RequestView, 0, len(entries))
	for i := len(entries) - 1; i >= 0; i-- {
		views = append(views, requestView(entries[i]))
	}
	if limit > 0 && limit < len(views) {
		views = views[:limit]
	}
	writeJSON(w, http.StatusOK, RequestsResponse{Requests: views, Dropped: s.reqlog.Dropped()})
}

func (s *Server) resolveAuthProvider(raw string) account.ProviderID {
	switch raw {
	case "codex", "antigravity", "cline":
	default:
		return account.ProviderID(raw)
	}
	d := s.cfg.Get().Config
	match := ""
	for id, p := range d.Providers {
		var wire string
		switch p.Wire {
		case config.WireCodex:
			wire = "codex"
		case config.WireAntigravity:
			wire = "antigravity"
		case config.WireCline:
			wire = "cline"
		}
		if wire == raw && match == "" {
			match = id
		}
	}
	if match == "" {
		return account.ProviderID(raw)
	}
	return account.ProviderID(match)
}

// clineLoginEnabled switches new Cline sign-ins. Stored accounts keep working either way.
const clineLoginEnabled = false

func (s *Server) authStart(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		writeError(w, http.StatusNotImplemented, "unsupported", "auth not configured")
		return
	}
	id := s.resolveAuthProvider(r.PathValue("provider"))
	if !clineLoginEnabled && (id == "cline" || s.cfg.Get().Config.Providers[string(id)].Wire == config.WireCline) {
		writeError(w, http.StatusBadRequest, "login_disabled", "Cline sign-in is switched off")
		return
	}
	start, err := s.auth.Start(r.Context(), id)
	if err != nil {
		writeAuthError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, AuthStartResponse{Session: string(start.Session), URL: start.URL, UserCode: start.UserCode})
}

func (s *Server) authCallback(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		writeError(w, http.StatusNotImplemented, "unsupported", "auth not configured")
		return
	}
	body, ok := decodeJSON[AuthCallbackWrite](w, r)
	if !ok {
		return
	}
	cb := auth.AuthCallback{
		Session: auth.AuthSessionID(body.Session),
		Code:    body.Code,
		State:   body.State,
	}
	if err := s.auth.Complete(r.Context(), s.resolveAuthProvider(r.PathValue("provider")), cb); err != nil {
		writeAuthError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) authStatus(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		writeError(w, http.StatusNotImplemented, "unsupported", "auth not configured")
		return
	}
	session := auth.AuthSessionID(r.URL.Query().Get("session"))
	st, err := s.auth.Status(r.Context(), s.resolveAuthProvider(r.PathValue("provider")), session)
	if err != nil {
		writeAuthError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, AuthStatusResponse{Provider: r.PathValue("provider"), State: st.State})
}

func writeAuthError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, auth.ErrUnknownProvider):
		writeError(w, http.StatusBadRequest, "unknown_provider", "unknown auth provider")
	case errors.Is(err, auth.ErrUnknownSession):
		writeError(w, http.StatusBadRequest, "unknown_session", "This sign-in is no longer active. Start a new one.")
	case errors.Is(err, auth.ErrStateMismatch):
		writeError(w, http.StatusBadRequest, "state_mismatch", "callback state mismatch")
	case errors.Is(err, auth.ErrSessionExpired):
		writeError(w, http.StatusBadRequest, "session_expired", "This sign-in expired. Start a new one.")
	case errors.Is(err, auth.ErrInvalidCallback):
		writeError(w, http.StatusBadRequest, "invalid_callback", "callback missing code")
	case errors.Is(err, auth.ErrLoopbackBind):
		writeError(w, http.StatusServiceUnavailable, "loopback_unavailable", "Another program uses the port the sign-in needs. Close it, then try again.")
	case errors.Is(err, auth.ErrAuthFailed):
		writeError(w, http.StatusBadGateway, "auth_failed", "The provider did not accept the sign-in. Start a new one.")
	default:
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
	}
}

func comboView(id string, c config.Combo) Combo {
	out := Combo{
		ID:          id,
		Strategy:    string(c.Strategy),
		StickyLimit: c.StickyLimit,
		Alias:       c.Alias,
		NativeAlias: c.NativeAlias,
		DisplayName: c.DisplayName,
	}
	if c.ImageInput {
		v := true
		out.ImageInput = &v
	}
	out.Targets = make([]Target, 0, len(c.Targets))
	for _, t := range c.Targets {
		out.Targets = append(out.Targets, Target{Provider: t.Provider, Model: t.Model, Weight: t.Weight})
	}
	return out
}

func targetsFrom(ts []Target) []config.Target {
	out := make([]config.Target, 0, len(ts))
	for _, t := range ts {
		out = append(out, config.Target{Provider: t.Provider, Model: t.Model, Weight: t.Weight})
	}
	return out
}

func accountView(a account.Account) Account {
	out := Account{
		ID:                   string(a.ID),
		Provider:             string(a.Provider),
		State:                stateName(a.State),
		Email:                a.Email,
		Origin:               a.Origin,
		Priority:             a.Priority,
		Version:              uint64(a.Version),
		CredentialGeneration: uint64(a.CredGen),
		Quota:                quotaView(a.Quota),
		InFlight:             a.InFlight,
	}
	if !a.CooldownUntil.IsZero() {
		t := a.CooldownUntil
		out.CooldownUntil = &t
	}
	if !a.SoftAvoidUntil.IsZero() {
		t := a.SoftAvoidUntil
		out.SoftAvoidUntil = &t
	}
	return out
}

func quotaView(q quota.Snapshot) QuotaView {
	out := QuotaView{Used: q.Used, Limit: q.Limit, WindowEnd: q.WindowEnd, Source: sourceName(q.Source)}
	for _, w := range q.Windows {
		out.Windows = append(out.Windows, QuotaWindowView{Label: w.Label, Used: w.Used, Limit: w.Limit, WindowEnd: w.WindowEnd})
	}
	return out
}

func stateName(s account.State) string {
	switch s {
	case account.Active:
		return "active"
	case account.CoolingDown:
		return "cooling_down"
	case account.NeedsReauth:
		return "needs_reauth"
	case account.SoftAvoid:
		return "soft_avoid"
	case account.Paused:
		return "paused"
	}
	return "unknown"
}

func sourceName(s quota.Source) string {
	switch s {
	case quota.SourceHeader:
		return "header"
	case quota.SourceEndpoint:
		return "endpoint"
	case quota.SourceReport:
		return "report"
	case quota.SourceProbe:
		return "probe"
	}
	return "unknown"
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// keptChanging answers a write that lost every retry to another change.
const keptChanging = "The settings kept changing, so nothing was saved. Try again."

func writeConfigError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, config.ErrStaleGeneration):
		writeError(w, http.StatusConflict, "stale_generation", "The settings changed while you were saving, so nothing was saved. Reload them, then try again.")
	case errors.Is(err, config.ErrCorrupt),
		errors.Is(err, config.ErrUnknownWire),
		errors.Is(err, config.ErrUnknownComboStrategy),
		errors.Is(err, config.ErrMalformedAlias),
		errors.Is(err, config.ErrInvalidTarget),
		errors.Is(err, config.ErrInvalidValue),
		errors.Is(err, config.ErrEmptyField):
		writeError(w, http.StatusBadRequest, "invalid_document", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

// httpError is a failure that already knows its HTTP status and code.
type httpError struct {
	status  int
	code    string
	message string
}

func (e *httpError) Error() string { return e.message }

func writeMutationError(w http.ResponseWriter, err error) {
	var he *httpError
	if errors.As(err, &he) {
		writeError(w, he.status, he.code, he.message)
		return
	}
	writeConfigError(w, err)
}

func writeAccountError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, account.ErrStale):
		writeError(w, http.StatusConflict, "stale_version", "This account changed while you were saving, so nothing was saved. Reload, then try again.")
	case errors.Is(err, account.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

func generationFromQuery(w http.ResponseWriter, r *http.Request) (uint64, bool) {
	raw := r.URL.Query().Get("expectedGeneration")
	if raw == "" {
		writeError(w, http.StatusBadRequest, "invalid_generation", "expectedGeneration query parameter required")
		return 0, false
	}
	v, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_generation", err.Error())
		return 0, false
	}
	return v, true
}

func decodeJSON[T any](w http.ResponseWriter, r *http.Request) (T, bool) {
	var v T
	err := json.NewDecoder(r.Body).Decode(&v)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", err.Error())
			return v, false
		}
		writeError(w, http.StatusBadRequest, "malformed_json", err.Error())
		return v, false
	}
	return v, true
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, ErrorBody{Error: ErrorDetail{Code: code, Message: message}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
