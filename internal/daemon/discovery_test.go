package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/deLiseLINO/prism/internal/config"
)

func TestReconcileLocalRegistersProvidersWithoutWaitingOnListings(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"m2"}]}`))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })

	env, _ := testEnv(t, config.Document{
		Version: config.SchemaVersion,
		Providers: map[string]config.Provider{
			"edge": {Wire: config.WireOpenAIChat, BaseURL: srv.URL + "/v1", Models: []string{"m1"}},
		},
	})
	start := time.Now()
	due := env.reconcileLocal(context.Background())
	if took := time.Since(start); took > time.Second {
		t.Fatalf("local pass took %s, want it to skip the stalled listing", took)
	}
	if _, ok := env.registry.Lookup("edge"); !ok {
		t.Fatal("runner missing after the local pass")
	}
	if !slices.Equal(due, []string{"edge"}) {
		t.Fatalf("due = %v, want edge", due)
	}
}

func TestDiscoverListsProvidersInParallel(t *testing.T) {
	var inflight, peak atomic.Int32
	gate := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := inflight.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		if n == 3 {
			close(gate)
		}
		select {
		case <-gate:
		case <-time.After(5 * time.Second):
		}
		inflight.Add(-1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
	}))
	t.Cleanup(srv.Close)

	providers := map[string]config.Provider{}
	for _, id := range []string{"a", "b", "c"} {
		providers[id] = config.Provider{Wire: config.WireOpenAIChat, BaseURL: srv.URL + "/v1"}
	}
	env, mgr := testEnv(t, config.Document{Version: config.SchemaVersion, Providers: providers})
	env.reconcileOnce(context.Background())

	if got := peak.Load(); got != 3 {
		t.Fatalf("peak concurrent listings = %d, want all three at once", got)
	}
	for id, p := range mgr.Get().Config.Providers {
		if !slices.Equal(p.Models, []string{"m1"}) {
			t.Fatalf("provider %s models = %v, want m1", id, p.Models)
		}
	}
}

func TestDiscoveryLedgerSkipsListingAfterRestart(t *testing.T) {
	var calls atomic.Int32
	srv := modelsServer(t, `{"data":[{"id":"m1"}]}`, func(*http.Request) { calls.Add(1) })
	t.Cleanup(srv.Close)

	ledger := filepath.Join(t.TempDir(), "discovery.json")
	doc := config.Document{
		Version: config.SchemaVersion,
		Providers: map[string]config.Provider{
			"edge": {Wire: config.WireOpenAIChat, BaseURL: srv.URL + "/v1"},
		},
	}
	now := time.Now()
	first, mgr := testEnv(t, doc)
	first.discovery = newDiscoveryLedger(ledger)
	first.now = func() time.Time { return now }
	first.reconcileOnce(context.Background())

	listed := mgr.Get().Config
	restarted, _ := testEnv(t, listed)
	restarted.discovery = newDiscoveryLedger(ledger)
	restarted.now = func() time.Time { return now.Add(10 * time.Minute) }
	restarted.reconcileOnce(context.Background())
	if got := calls.Load(); got != 1 {
		t.Fatalf("listing read %d times, want the restart to reuse the stored listing", got)
	}

	later, _ := testEnv(t, listed)
	later.discovery = newDiscoveryLedger(ledger)
	later.now = func() time.Time { return now.Add(discoverEvery + time.Minute) }
	later.reconcileOnce(context.Background())
	if got := calls.Load(); got != 2 {
		t.Fatalf("listing read %d times, want one more listing after the hour", got)
	}
}

func TestDiscoveryLedgerListsAgainWhenConfigLostModels(t *testing.T) {
	var calls atomic.Int32
	srv := modelsServer(t, `{"data":[{"id":"m1"}]}`, func(*http.Request) { calls.Add(1) })
	t.Cleanup(srv.Close)

	ledger := filepath.Join(t.TempDir(), "discovery.json")
	doc := config.Document{
		Version: config.SchemaVersion,
		Providers: map[string]config.Provider{
			"edge": {Wire: config.WireOpenAIChat, BaseURL: srv.URL + "/v1"},
		},
	}
	now := time.Now()
	first, _ := testEnv(t, doc)
	first.discovery = newDiscoveryLedger(ledger)
	first.now = func() time.Time { return now }
	first.reconcileOnce(context.Background())

	restarted, mgr := testEnv(t, doc)
	restarted.discovery = newDiscoveryLedger(ledger)
	restarted.now = func() time.Time { return now.Add(time.Minute) }
	restarted.reconcileOnce(context.Background())
	if got := calls.Load(); got != 2 {
		t.Fatalf("listing read %d times, want a fresh listing for a provider without models", got)
	}
	if got := mgr.Get().Config.Providers["edge"].Models; !slices.Equal(got, []string{"m1"}) {
		t.Fatalf("models = %v, want m1", got)
	}
}

func TestDiscoveryLedgerListsAgainAfterBaseURLChange(t *testing.T) {
	var calls atomic.Int32
	srv := modelsServer(t, `{"data":[{"id":"m1"}]}`, func(*http.Request) { calls.Add(1) })
	t.Cleanup(srv.Close)

	env, mgr := testEnv(t, config.Document{
		Version: config.SchemaVersion,
		Providers: map[string]config.Provider{
			"edge": {Wire: config.WireOpenAIChat, BaseURL: srv.URL + "/v1"},
		},
	})
	env.reconcileOnce(context.Background())

	snap := mgr.Get()
	doc := snap.Config
	p := doc.Providers["edge"]
	p.BaseURL = srv.URL + "/v2"
	doc.Providers["edge"] = p
	if _, err := mgr.Update(doc, snap.Generation); err != nil {
		t.Fatalf("move provider: %v", err)
	}
	env.reconcileOnce(context.Background())
	if got := calls.Load(); got != 2 {
		t.Fatalf("listing read %d times, want a new listing for the new base URL", got)
	}
}

func TestDiscoverStopsWithContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)

	env, _ := testEnv(t, config.Document{
		Version: config.SchemaVersion,
		Providers: map[string]config.Provider{
			"edge": {Wire: config.WireOpenAIChat, BaseURL: srv.URL + "/v1", Models: []string{"m1"}},
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	due := env.reconcileLocal(ctx)
	done := make(chan struct{})
	go func() {
		env.discover(ctx, due)
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("discover kept running after its context ended")
	}
	if !env.discovery.claim("edge", srv.URL+"/v1", false, time.Now()) {
		t.Fatal("cancelled listing stayed claimed, want the next pass to list again")
	}
}
