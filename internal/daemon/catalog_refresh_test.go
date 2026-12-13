package daemon

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	modelcat "github.com/deLiseLINO/prism/internal/catalog"
	"github.com/deLiseLINO/prism/internal/config"
	"github.com/deLiseLINO/prism/internal/integrations"
)

func TestPeriodicCatalogRefreshRequiresEnabledExactManagedBinding(t *testing.T) {
	for _, state := range []string{"disabled", "enabled", "foreign-path"} {
		t.Run(state, func(t *testing.T) {
			env, mgr := testEnv(t, config.Document{Version: config.SchemaVersion, Integrations: map[string]config.IntegrationSettings{"codex": {Enabled: state != "disabled"}}})
			path := filepath.Join(t.TempDir(), "config.toml")
			models := []integrations.Model{{ID: "edge/old", Name: "Old", ContextWindow: 16000}}
			integration := integrations.NewCodex(integrations.CodexOptions{Port: 4101, ConfigPath: path, ModelsSource: func() []integrations.Model { return models }})
			if result := integration.Apply(); !result.OK {
				t.Fatalf("apply=%+v", result)
			}
			catalogPath := integrations.CodexCatalogPath(path)
			before, err := os.ReadFile(catalogPath)
			if err != nil {
				t.Fatal(err)
			}
			if state == "foreign-path" {
				foreign := filepath.Join(filepath.Dir(path), "foreign.json")
				if err := os.WriteFile(path, []byte("model_catalog_json = \""+foreign+"\"\nopenai_base_url = \"http://localhost:4101/v1\"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			models = []integrations.Model{{ID: "edge/new", Name: "New", ContextWindow: 32000}}
			env.codex = integration
			env.reconcileOnce(context.Background())
			after, err := os.ReadFile(catalogPath)
			if err != nil {
				t.Fatal(err)
			}
			changed := string(before) != string(after)
			if changed != (state == "enabled") {
				t.Fatalf("catalog overwrite state=%s changed=%t generation=%d", state, changed, mgr.Get().Generation)
			}
		})
	}
}

func TestCatalogRefreshPublishesOmpRates(t *testing.T) {
	dir := t.TempDir()
	index, err := modelcat.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	mgr, registry, other := watchEnv(t, config.Document{
		Version: config.SchemaVersion,
		Providers: map[string]config.Provider{
			"gw": {Wire: config.WireOpenAIChat, BaseURL: "https://gw.example/v1", Models: []string{"chat", "unknown"}},
		},
		Integrations: map[string]config.IntegrationSettings{"omp": {Enabled: true}, "codex": {Enabled: true}},
	})
	mgr.SetCatalog(index)
	if err := registry.Register(integrations.NewOmp(integrations.OmpOptions{
		AgentDir: dir, Port: 4101, ModelsSource: integrationModels(mgr),
	})); err != nil {
		t.Fatal(err)
	}
	if r := registry.Apply(integrations.Omp); !r.OK {
		t.Fatal(r)
	}
	client := &http.Client{Transport: http.NewFileTransportFS(os.DirFS(dir))}
	refresh := func(cost string) {
		t.Helper()
		body := `{"source":{"models":{"chat":{"cost":` + cost + `}}}}`
		if err := os.WriteFile(filepath.Join(dir, "api.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		refreshCatalogOnce(t.Context(), index, client, registry)
	}
	check := func(want string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, "models.yml"))
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		chat, unknown, ok := strings.Cut(text, "- id: gw/unknown")
		if !ok || !strings.Contains(chat, want) || strings.Contains(unknown, "cost:") {
			t.Fatalf("expected rates only on gw/chat:\n%s", text)
		}
	}
	refresh(`{"input":1,"output":3}`)
	check("        cost:\n          input: 1\n          output: 3\n          cacheRead: 0\n          cacheWrite: 0\n")
	refresh(`{"input":8,"output":40,"cache_read":0.4,"cache_write":10,"tiers":[
		{"tier":{"type":"context","size":272000},"input":16,"output":60,"cache_read":0.8,"cache_write":20}
	]}`)
	const want = `        cost:
          input: 8
          output: 40
          cacheRead: 0.4
          cacheWrite: 10
          longContext:
            inputThreshold: 272000
            input: 16
            output: 60
            cacheRead: 0.8
            cacheWrite: 20
`
	check(want)
	if other.applyCount() != 0 {
		t.Fatal("catalog refresh rewrote another client")
	}
	reloaded, err := modelcat.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	mgr.SetCatalog(reloaded)
	if r := registry.Apply(integrations.Omp); !r.OK {
		t.Fatal(r)
	}
	check(want)
}
