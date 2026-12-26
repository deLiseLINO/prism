package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/deLiseLINO/prism/internal/account"
	"github.com/deLiseLINO/prism/internal/config"
	"github.com/deLiseLINO/prism/internal/provider"
)

// An older version stored a refused key as an account that needs a new login.
func TestStoredRefusalOfACustomKeyIsForgottenOnRestart(t *testing.T) {
	env, _, _, _ := credentialRuntime(t, "http://127.0.0.1:9")
	ctx := context.Background()
	lease, err := env.pool.Acquire(ctx, account.AcquireRequest{Provider: "edge"})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.pool.(interface{ MarkNeedsReauth(account.Lease) error }).MarkNeedsReauth(lease); err != nil {
		t.Fatal(err)
	}
	a := env.pool.Snapshot().Accounts[0]
	if err := env.pool.UpdatePriority(ctx, a.ID, 17, a.Version); err != nil {
		t.Fatal(err)
	}
	reopened, err := config.Open(filepath.Join(filepath.Dir(env.credentialPath), "prism.json"))
	if err != nil {
		t.Fatal(err)
	}
	pool := account.New()
	cs := credentialStore{file: env.creds.file, pool: pool, publication: &credentialPublication{cfg: reopened, refs: map[string]string{}}}
	restarted := newDaemonEnv(env.credentialPath, reopened, pool, newQuotaTable(pool, nil, nil), provider.NewRegistry(), cs, http.DefaultClient, http.DefaultClient)
	if err := restarted.ensureProvider(ctx, "edge", reopened.Get().Config.Providers["edge"]); err != nil {
		t.Fatal(err)
	}
	a = pool.Snapshot().Accounts[0]
	if a.State != account.Active || a.Priority != 17 || a.CredGen != 1 {
		t.Fatalf("restarted account=%+v", a)
	}
	lease, err = pool.Acquire(ctx, account.AcquireRequest{Provider: "edge"})
	if err != nil {
		t.Fatal(err)
	}
	key, err := cs.resolve(ctx, provider.Target{Provider: "edge", APIKeyRef: reopened.Get().Config.Providers["edge"].APIKeyRef}, lease)
	if err != nil || string(key) != "old-key" {
		t.Fatalf("key=%q error=%v", key, err)
	}
}

func TestCredentialReferenceClearCannotStrandLaterReplacement(t *testing.T) {
	env, mgr, mgmt, _ := credentialRuntime(t, "http://127.0.0.1:9")
	for _, secret := range []string{"second-key", "third-key"} {
		if out := credentialPut(mgmt, mgr.Get().Generation, secret); out.Code != http.StatusOK {
			t.Fatalf("replacement=%d %s", out.Code, out.Body)
		}
	}
	before := env.pool.Snapshot().Accounts[0]
	beforeConfig := mgr.Get()
	cleared := httptest.NewRecorder()
	mgmt.ServeHTTP(cleared, httptest.NewRequest(http.MethodPut, "/api/v1/providers/edge", strings.NewReader(fmt.Sprintf(`{"expectedGeneration":%d,"apiKeyRef":""}`, beforeConfig.Generation))))
	if cleared.Code != http.StatusBadRequest || mgr.Get().Generation != beforeConfig.Generation || mgr.Get().Config.Providers["edge"].APIKeyRef != beforeConfig.Config.Providers["edge"].APIKeyRef {
		t.Fatalf("clear=%d %s config=%+v", cleared.Code, cleared.Body, mgr.Get())
	}
	if out := credentialPut(mgmt, mgr.Get().Generation, "fourth-key"); out.Code != http.StatusOK {
		t.Fatalf("replacement=%d %s", out.Code, out.Body)
	}
	lease, err := env.pool.Acquire(context.Background(), account.AcquireRequest{Provider: "edge"})
	if err != nil {
		t.Fatal(err)
	}
	key, err := env.creds.resolve(context.Background(), provider.Target{Provider: "edge", APIKeyRef: mgr.Get().Config.Providers["edge"].APIKeyRef}, lease)
	if err != nil || string(key) != "fourth-key" || lease.CredGen <= before.CredGen {
		t.Fatalf("before=%d lease=%+v key=%q error=%v", before.CredGen, lease, key, err)
	}
}
