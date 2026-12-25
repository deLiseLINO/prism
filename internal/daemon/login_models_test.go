package daemon

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/deLiseLINO/prism/internal/account"
	"github.com/deLiseLINO/prism/internal/auth"
	"github.com/deLiseLINO/prism/internal/config"
	"github.com/deLiseLINO/prism/internal/integrations"
	"github.com/deLiseLINO/prism/internal/management"
)

// listingStub answers every model listing with the stored body.
type listingStub struct {
	body  atomic.Value
	calls atomic.Int32
}

func (s *listingStub) RoundTrip(r *http.Request) (*http.Response, error) {
	s.calls.Add(1)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(s.body.Load().(string))),
		Request:    r,
	}, nil
}

func loginEnv(t *testing.T, doc config.Document, body string) (*daemonEnv, *config.Manager, *listingStub) {
	t.Helper()
	env, mgr := testEnv(t, doc)
	stub := &listingStub{}
	stub.body.Store(body)
	creds := &stubCreds{cred: account.Credential{Access: "tok", AccountID: "acct-1", ProjectID: "proj-1"}}
	env.refreshModels = management.New(nil, mgr, nil, nil, env.creds, nil, integrations.NewRegistry(),
		modelSyncer{creds: env.creds, pool: env.pool, refresher: creds, client: &http.Client{Transport: stub}}, nil).RefreshModels
	return env, mgr, stub
}

func TestSignInListsModelsAtOnce(t *testing.T) {
	env, mgr, stub := loginEnv(t, config.Document{Version: config.SchemaVersion},
		`{"models":[{"slug":"gpt-a","visibility":"list"}]}`)
	env.ensureFlows("codex", config.WireCodex)
	sink := auth.NewFileSink(env.creds.file, env.repos, env.pool)
	sink.OnSignIn(env.noteSignIn)
	signIn := func() {
		t.Helper()
		acct, err := sink.Persist(context.Background(), "codex", account.Credential{
			AccountID: "acct-1", Email: "a@b.c", Access: "tok", Refresh: "refresh", ExpiresAt: time.Now().Add(time.Hour),
		})
		if err != nil {
			t.Fatalf("persist: %v", err)
		}
		sink.Register(acct)
	}
	waitModels := func(want ...string) {
		t.Helper()
		deadline := time.Now().Add(reconcileInterval / 2)
		for {
			got := mgr.Get().Config.Providers["codex"].Models
			if slices.Equal(got, want) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("models = %v, want %v before the reconcile timer fires", got, want)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		<-done
	})
	changes := mgr.Subscribe()
	go func() {
		defer close(done)
		env.loop(ctx, changes)
	}()

	signIn()
	waitModels("gpt-a")

	// The last listing is fresh, so only the sign-in makes the next one due.
	stub.body.Store(`{"models":[{"slug":"gpt-a","visibility":"list"},{"slug":"gpt-b","visibility":"list"}]}`)
	signIn()
	waitModels("gpt-a", "gpt-b")
}

func TestLoginProviderWaitsForOneAccountToList(t *testing.T) {
	env, mgr, stub := loginEnv(t, config.Document{
		Version:   config.SchemaVersion,
		Providers: map[string]config.Provider{"codex": {Wire: config.WireCodex, Models: []string{"pinned"}}},
	}, `{"models":[{"slug":"gpt-a","visibility":"list"}]}`)

	env.reconcileOnce(context.Background())
	if got := stub.calls.Load(); got != 0 {
		t.Fatalf("listed %d times without an account", got)
	}
	env.pool.Register(account.Account{ID: "codex:a", Provider: "codex", State: account.Active, CredGen: 1, Version: 1})
	env.reconcileOnce(context.Background())
	if got := mgr.Get().Config.Providers["codex"].Models; !slices.Equal(got, []string{"gpt-a", "pinned"}) {
		t.Fatalf("models = %v, want the listed model next to the pinned one", got)
	}
}

func TestLoginProviderHourlyListingOnlyAddsModels(t *testing.T) {
	for _, mode := range []config.ModelMode{config.ModelModeLogical, config.ModelModeRaw} {
		t.Run(string(mode), func(t *testing.T) {
			env, mgr, stub := loginEnv(t, config.Document{
				Version:   config.SchemaVersion,
				Providers: map[string]config.Provider{"ag": {Wire: config.WireAntigravity, ModelMode: mode}},
				Combos: map[string]config.Combo{
					"pair": {Strategy: config.ComboFailover, Targets: []config.Target{{Provider: "ag", Model: "model-a"}}},
				},
			}, `{"models":{"model-a":{},"model-b":{}}}`)
			env.pool.Register(account.Account{ID: "ag:a", Provider: "ag", State: account.Active, CredGen: 1, Version: 1})
			now := time.Now()
			env.now = func() time.Time { return now }
			env.reconcileOnce(context.Background())
			if got := mgr.Get().Config.Providers["ag"].Models; !slices.Equal(got, []string{"model-a", "model-b"}) {
				t.Fatalf("first listing = %v", got)
			}

			stub.body.Store(`{"models":{"model-b":{},"model-c":{}}}`)
			now = now.Add(discoverEvery + time.Minute)
			env.reconcileOnce(context.Background())
			snap := mgr.Get()
			if got := snap.Config.Providers["ag"].Models; !slices.Equal(got, []string{"model-a", "model-b", "model-c"}) {
				t.Fatalf("models after the hour = %v, want model-c added and model-a kept", got)
			}
			if got := snap.Config.Combos["pair"].Targets; len(got) != 1 {
				t.Fatalf("combo targets = %v, want the model-a target kept", got)
			}

			now = now.Add(discoverEvery + time.Minute)
			env.reconcileOnce(context.Background())
			if got := mgr.Get().Generation; got != snap.Generation || stub.calls.Load() != 3 {
				t.Fatalf("generation %d -> %d after %d listings, want an unchanged listing to write nothing", snap.Generation, got, stub.calls.Load())
			}
		})
	}
}
