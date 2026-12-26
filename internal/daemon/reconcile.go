package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/deLiseLINO/prism/internal/account"
	"github.com/deLiseLINO/prism/internal/auth"
	"github.com/deLiseLINO/prism/internal/config"
	"github.com/deLiseLINO/prism/internal/integrations"
	"github.com/deLiseLINO/prism/internal/provider"
	"github.com/deLiseLINO/prism/internal/providers/anthropic"
	"github.com/deLiseLINO/prism/internal/providers/antigravity"
	"github.com/deLiseLINO/prism/internal/providers/cline"
	"github.com/deLiseLINO/prism/internal/providers/codex"
	"github.com/deLiseLINO/prism/internal/providers/customchat"
	"github.com/deLiseLINO/prism/internal/providers/customimages"
	"github.com/deLiseLINO/prism/internal/providers/customresponses"
	"github.com/deLiseLINO/prism/internal/providers/gemini"
	"github.com/deLiseLINO/prism/internal/rename"
)

const (
	reconcileInterval  = 10 * time.Second
	discoverEvery      = time.Hour
	discoverRetryAfter = 5 * time.Minute
	discoverTimeout    = 15 * time.Second
	discoverWorkers    = 8
)

type daemonEnv struct {
	credentialPath string
	cfg            *config.Manager
	pool           auth.PoolRegistrar
	quotas         *quotaTable
	registry       *provider.Registry
	creds          credentialStore
	client         *http.Client
	streamClient   *http.Client
	repos          map[account.ProviderID]*account.Repository
	reposMu        sync.Mutex
	flows          map[account.ProviderID]auth.Flow
	refresher      *auth.Refresher
	wires          map[account.ProviderID]config.Wire
	discovery      *discoveryLedger
	// signedIn wakes the loop when an account signs in.
	signedIn chan struct{}
	// refreshModels adds the models a provider lists to its config and
	// returns how many it added.
	refreshModels func(ctx context.Context, id string) (int, error)
	codex         *integrations.CodexIntegration
	now           func() time.Time
	// renameMu orders rename cutovers and sign-ins against reconcile passes,
	// so a pass never builds a renamed provider before its data has moved
	// and never builds the same provider as a sign-in.
	renameMu sync.Mutex
	renames  rename.Stores
}

func newDaemonEnv(credentialPath string, cfg *config.Manager, pool auth.PoolRegistrar, quotas *quotaTable, registry *provider.Registry, creds credentialStore, client, streamClient *http.Client) *daemonEnv {
	return &daemonEnv{
		credentialPath: credentialPath,
		cfg:            cfg,
		pool:           pool,
		quotas:         quotas,
		registry:       registry,
		creds:          creds,
		client:         client,
		streamClient:   streamClient,
		repos:          map[account.ProviderID]*account.Repository{},
		flows:          map[account.ProviderID]auth.Flow{},
		wires:          map[account.ProviderID]config.Wire{},
		discovery:      newDiscoveryLedger(""),
		signedIn:       make(chan struct{}, 1),
		now:            time.Now,
	}
}

func (e *daemonEnv) ensureProvider(ctx context.Context, id string, p config.Provider) error {
	providerID := account.ProviderID(id)
	if _, ok := e.registry.Lookup(providerID); ok {
		return nil
	}
	repo := e.ensureRepo(providerID, p.Pool)
	accounts, err := repo.Load(providerID)
	if err != nil {
		return fmt.Errorf("prism: provider %s: %w", id, err)
	}
	if p.Wire.Custom() {
		defaultID := account.AccountID(id + ":default")
		gen, err := e.creds.file.CustomDefaultGeneration(ctx, providerID, p.APIKeyRef)
		if err != nil {
			return err
		}
		if len(accounts) == 0 {
			e.pool.Register(account.Account{ID: defaultID, Provider: providerID, StaticKey: true, State: account.Active, CredGen: gen, Version: 1})
		} else {
			for _, a := range accounts {
				if a.ID == defaultID {
					a.StaticKey = true
					a.CredGen = gen
					if a.State == account.NeedsReauth {
						a.State = account.Active
					}
				}
				e.pool.Register(a)
			}
		}
	} else {
		for _, a := range accounts {
			e.pool.Register(a)
		}
	}
	e.ensureFlows(providerID, p.Wire)
	runner, err := e.buildRunner(id, p)
	if err != nil {
		return err
	}
	if err := e.registry.Register(providerID, runner); err != nil {
		return err
	}
	e.wires[providerID] = p.Wire
	if e.creds.publication != nil && p.Wire.Custom() {
		e.creds.publication.mu.Lock()
		e.creds.publication.refs[id] = p.APIKeyRef
		e.creds.publication.mu.Unlock()
	}
	return nil
}

func (e *daemonEnv) ensureRepo(providerID account.ProviderID, pool *config.PoolSettings) *account.Repository {
	e.reposMu.Lock()
	defer e.reposMu.Unlock()
	if repo, ok := e.repos[providerID]; ok {
		return repo
	}
	repo := account.OpenMeta(e.accountsPath(string(providerID), pool))
	e.repos[providerID] = repo
	return repo
}

func (e *daemonEnv) accountsPath(provider string, pool *config.PoolSettings) string {
	if pool != nil && pool.AccountsPath != "" {
		return pool.AccountsPath
	}
	return filepath.Join(e.credentialPath, "accounts", provider+".json")
}

// noteSignIn makes the provider of a signed-in account ready and lists its
// models at once: a new account can offer other models than the last listing
// found.
func (e *daemonEnv) noteSignIn(providerID account.ProviderID) {
	e.renameMu.Lock()
	defer e.renameMu.Unlock()
	e.ensureSignedInProvider(providerID)
	e.discovery.expire(string(providerID))
	select {
	case e.signedIn <- struct{}{}:
	default:
	}
}

func (e *daemonEnv) ensureSignedInProvider(providerID account.ProviderID) {
	w, ok := loginWire(providerID)
	if !ok {
		return
	}
	e.ensureLoginProvider(string(providerID), w)
	snap := e.cfg.Get()
	p, ok := snap.Config.Providers[string(providerID)]
	if !ok {
		return
	}
	if err := e.ensureProvider(context.Background(), string(providerID), p); err != nil {
		log.Printf("prism: login provider %s: %v", providerID, err)
	}
}

func loginWire(providerID account.ProviderID) (config.Wire, bool) {
	switch providerID {
	case "codex":
		return config.WireCodex, true
	case "antigravity":
		return config.WireAntigravity, true
	case "cline":
		return config.WireCline, true
	default:
		return "", false
	}
}

func (e *daemonEnv) ensureLoginProvider(id string, w config.Wire) {
	snap := e.cfg.Get()
	if _, ok := snap.Config.Providers[id]; ok {
		return
	}
	doc := snap.Config
	if doc.Providers == nil {
		doc.Providers = map[string]config.Provider{}
	}
	card := config.Provider{Wire: w}
	if w == config.WireCline {
		card.BaseURL = cline.DefaultBaseURL
	}
	doc.Providers[id] = card
	if _, err := e.cfg.Update(doc, snap.Generation); err != nil && !errors.Is(err, config.ErrStaleGeneration) {
		log.Printf("prism: login provider %s: %v", id, err)
	}
}

func (e *daemonEnv) ensureFlows(providerID account.ProviderID, w config.Wire) {
	switch w {
	case config.WireCodex:
		e.ensureRepo(providerID, nil)
		flow, err := auth.NewCodexFlow(auth.CodexProduction, auth.Options{})
		if err != nil {
			log.Printf("prism: provider %s auth: %v", providerID, err)
			return
		}
		e.flows[providerID] = flow
	case config.WireAntigravity:
		e.ensureRepo(providerID, nil)
		flow, err := auth.NewAntigravityFlow(auth.AntigravityProduction, auth.Options{})
		if err != nil {
			log.Printf("prism: provider %s auth: %v", providerID, err)
			return
		}
		e.flows[providerID] = flow
	case config.WireCline:
		e.ensureRepo(providerID, nil)
		e.flows[providerID] = auth.NewClineFlow(auth.Options{})
	default:
		delete(e.flows, providerID)
	}
}

func (e *daemonEnv) buildRunner(id string, p config.Provider) (provider.Runner, error) {
	providerID := account.ProviderID(id)
	switch p.Wire {
	case config.WireCodex:
		return &codex.Runner{
			Creds:       codexCreds{ref: e.refresher},
			Client:      e.streamClient,
			Now:         time.Now,
			QuotaSink:   e.quotas.record,
			WarningSink: func(w string) { log.Printf("prism: codex %s warning: %s", id, w) },
		}, nil
	case config.WireAntigravity:
		return antigravity.NewRunner(antigravityCreds{ref: e.refresher}, e.streamClient, p.BaseURL, func() config.Provider { return e.cfg.Get().Config.Providers[id] })
	case config.WireOpenAIResponses, config.WireOpenAIChat, config.WireAnthropicMessages, config.WireGoogle:
		return wireDispatcher{
			creds:     &e.creds,
			responses: customresponses.New(customKey{e.creds}.Resolve, customresponses.Options{Client: e.streamClient}),
			chat:      customchat.New(customKey{e.creds}.Resolve, customchat.Options{Client: e.streamClient}),
			gemini:    gemini.New(customKey{e.creds}.Resolve, e.streamClient),
			messages:  anthropicRunner{runner: anthropic.New(anthropic.Options{BaseURL: p.BaseURL, HTTP: e.streamClient}), creds: e.creds, provider: providerID},
			images:    customimages.New(customKey{e.creds}.Resolve, e.streamClient),
		}, nil
	case config.WireCline:
		return clineRunner(e, p), nil
	default:
		return nil, fmt.Errorf("prism: provider %q has unknown wire %q", id, p.Wire)
	}
}

func clineRunner(e *daemonEnv, p config.Provider) provider.Runner {
	extra := make([]customchat.Header, 0, len(cline.ProductHeaders()))
	for name, value := range cline.ProductHeaders() {
		extra = append(extra, customchat.Header{Name: name, Value: value})
	}
	resolve := func(_ context.Context, target provider.Target, _ account.Lease) (string, error) {
		return target.APIKeyRef, nil
	}
	inner := customchat.New(resolve, customchat.Options{ExtraHeaders: extra, Client: &http.Client{Transport: cline.UnwrapTransport{}}})
	return clineAuthRunner{inner: inner, chatBase: cline.GatewayBase(p.BaseURL), env: e}
}

type clineAuthRunner struct {
	inner    provider.Runner
	chatBase string
	env      *daemonEnv
}

func (r clineAuthRunner) Run(ctx context.Context, req provider.RunRequest, sink provider.Sink) error {
	if r.env.refresher == nil {
		return provider.CredentialRunError(fmt.Errorf("credential refresher is not configured"))
	}
	cred, err := r.env.refresher.Credential(ctx, req.Lease)
	if err != nil {
		return provider.CredentialRunError(err)
	}
	req.Target.APIKeyRef = cred.Access
	if r.chatBase != "" {
		req.Target.BaseURL = r.chatBase + "/api/v1"
	}
	if req.CredentialObserver != nil {
		req.CredentialObserver(cred.Generation)
	}
	err = r.inner.Run(ctx, req, sink)
	var runErr provider.RunError
	if !errors.As(err, &runErr) || runErr.Class != provider.ClassUnauthorized || runErr.Kind == provider.TerminalEmitted || runErr.Kind == provider.UnsafeReplay {
		return err
	}
	cred, err = r.env.refresher.RefreshRejected(ctx, req.Lease, cred.Access)
	if err != nil {
		return provider.CredentialRenewalRunError(err, runErr)
	}
	req.Target.APIKeyRef = cred.Access
	if req.CredentialObserver != nil {
		req.CredentialObserver(cred.Generation)
	}
	return r.inner.Run(ctx, req, sink)
}

// reconcileOnce runs a local pass and then lists the models of every
// provider it found due, waiting for the listings.
func (e *daemonEnv) reconcileOnce(ctx context.Context) {
	e.discover(ctx, e.reconcileLocal(ctx))
}

// reconcileLocal builds, swaps and publishes providers from the config. It
// touches only local state, so it stays fast however many upstreams are
// slow or down, and returns the providers whose model listing is due.
func (e *daemonEnv) reconcileLocal(ctx context.Context) []string {
	e.renameMu.Lock()
	defer e.renameMu.Unlock()
	snap := e.cfg.Get()
	blocked := e.converge(ctx, snap.Config)
	if e.codex != nil && snap.Config.Integrations["codex"].Enabled && e.codex.ManagedBinding() {
		if err := e.codex.RefreshCatalog(); err != nil {
			log.Printf("prism: reconcile codex catalog: %v", err)
		}
	}
	var due []string
	for _, id := range slices.Sorted(maps.Keys(snap.Config.Providers)) {
		if blocked[id] != nil {
			continue
		}
		p := snap.Config.Providers[id]
		providerID := account.ProviderID(id)
		if _, ok := e.registry.Lookup(providerID); !ok {
			if err := e.ensureProvider(ctx, id, p); err != nil {
				log.Printf("prism: reconcile provider %s: %v", id, err)
				continue
			}
			log.Printf("prism: provider %s applied without restart", id)
		}
		if known, ok := e.wires[providerID]; ok && known != p.Wire {
			runner, err := e.buildRunner(id, p)
			if err != nil {
				log.Printf("prism: provider %s wire %q: %v", id, p.Wire, err)
				continue
			}
			if err := e.registry.Replace(providerID, runner); err != nil {
				log.Printf("prism: provider %s wire swap: %v", id, err)
				continue
			}
			e.ensureFlows(providerID, p.Wire)
			e.wires[providerID] = p.Wire
			log.Printf("prism: provider %s wire %q applied without restart", id, p.Wire)
		}
		if p.Wire.Custom() && p.BaseURL != "" {
			if err := e.creds.Committed(context.Background(), id, p, p); err != nil {
				log.Printf("prism: provider %s credential publication: %v", id, err)
				continue
			}
			if e.syncCustomProvider(ctx, id, p) {
				due = append(due, id)
			}
		}
		if e.listsByAccount(id, p) && e.listingDue(id, p) {
			due = append(due, id)
		}
	}
	return due
}

// syncCustomProvider backfills the key ref of provider id and reports
// whether its model listing is due.
func (e *daemonEnv) syncCustomProvider(ctx context.Context, id string, p config.Provider) bool {
	pid := account.ProviderID(id)
	snap := e.cfg.Get()
	current, ok := snap.Config.Providers[id]
	if !ok {
		return false
	}
	doc := snap.Config
	if current.APIKeyRef == "" && e.storedKey(ctx, pid, current.APIKeyRef) != "" {
		current.APIKeyRef = id + ":default"
		doc.Providers[id] = current
	}
	e.saveDoc(id, p, doc, snap.Generation)
	return e.listingDue(id, current)
}

// listsByAccount reports whether provider id lists the models of a signed-in
// account and has one to list them with. Without one it is not due, so the
// first sign-in does not wait out a failed listing.
func (e *daemonEnv) listsByAccount(id string, p config.Provider) bool {
	if p.Wire != config.WireCodex && p.Wire != config.WireAntigravity {
		return false
	}
	_, ok := modelSyncer{pool: e.pool}.leaseFor(id, p)
	return ok
}

// listingDue claims the model listing of provider id when it is due.
func (e *daemonEnv) listingDue(id string, p config.Provider) bool {
	return p.DiscoveryEnabled() && e.refreshModels != nil && e.discovery.claim(id, p.BaseURL, len(p.Models) == 0, e.now())
}

// discover lists the models of providers ids, discoverWorkers at a time,
// and returns once every listing finished or ctx ended.
func (e *daemonEnv) discover(ctx context.Context, ids []string) {
	if len(ids) == 0 {
		return
	}
	sem := make(chan struct{}, discoverWorkers)
	var wg sync.WaitGroup
	for i, id := range ids {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			for _, rest := range ids[i:] {
				e.discovery.release(rest)
			}
			wg.Wait()
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			e.discoverModels(ctx, id)
		}()
	}
	wg.Wait()
}

// discoverModels lists the models of a provider claimed as due. A provider
// that does not list its models keeps the ones set by hand; its failure is
// logged once until a listing works.
func (e *daemonEnv) discoverModels(ctx context.Context, id string) {
	listCtx, cancel := context.WithTimeout(ctx, discoverTimeout)
	defer cancel()
	added, err := e.refreshModels(listCtx, id)
	if errors.Is(err, config.ErrStaleGeneration) || ctx.Err() != nil {
		e.discovery.release(id)
		return
	}
	if _, ok := e.cfg.Get().Config.Providers[id]; !ok {
		e.discovery.forget(id)
		return
	}
	if err != nil {
		if e.discovery.finish(id, false) {
			log.Printf("prism: discover models for %s: %v; models set by hand stay, retrying every %s", id, err, discoverRetryAfter)
		}
		return
	}
	e.discovery.finish(id, true)
	if added > 0 {
		log.Printf("prism: provider %s models discovered (%d new)", id, added)
	}
}

func (e *daemonEnv) saveDoc(id string, prev config.Provider, doc config.Document, generation uint64) {
	current := doc.Providers[id]
	if current.APIKeyRef == prev.APIKeyRef {
		return
	}
	updated, err := e.cfg.Update(doc, generation)
	if err != nil {
		if !errors.Is(err, config.ErrStaleGeneration) {
			log.Printf("prism: provider %s sync: %v", id, err)
		}
		return
	}
	if err := e.creds.Committed(context.Background(), id, prev, updated.Config.Providers[id]); err != nil {
		log.Printf("prism: provider %s credential publication: %v", id, err)
	}
}

func (e *daemonEnv) storedKey(ctx context.Context, providerID account.ProviderID, ref string) string {
	b, _, err := e.creds.file.GetCustomDefaultSecret(ctx, providerID, ref)
	if err != nil {
		return ""
	}
	return string(b)
}

// loop reconciles on every config change, so a provider added through the
// management API serves at once, on every sign-in, and on a timer for state
// outside the config.
// Model listings run beside the loop, so a slow upstream never holds back
// the next pass.
func (e *daemonEnv) loop(ctx context.Context, changes <-chan struct{}) {
	ticker := time.NewTicker(reconcileInterval)
	defer ticker.Stop()
	var listings sync.WaitGroup
	defer listings.Wait()
	pass := func() {
		due := e.reconcileLocal(ctx)
		listings.Go(func() { e.discover(ctx, due) })
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-changes:
			pass()
		case <-e.signedIn:
			pass()
		case <-ticker.C:
			pass()
		}
	}
}
