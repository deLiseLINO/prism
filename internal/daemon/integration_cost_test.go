package daemon

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	modelcat "github.com/deLiseLINO/prism/internal/catalog"
	"github.com/deLiseLINO/prism/internal/config"
	"github.com/deLiseLINO/prism/internal/integrations"
)

type costCatalog map[string]modelcat.Facts

func (c costCatalog) Lookup(id string) modelcat.Facts { return c[id] }

func TestIntegrationModelsCarryCatalogCost(t *testing.T) {
	m, err := config.Open(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	m.SetCatalog(costCatalog{"model-alpha": {Cost: &modelcat.Cost{Input: 8, Output: 40, CacheRead: 0.4, CacheWrite: 10}}})
	if _, err := m.Update(config.Document{
		Version:   config.SchemaVersion,
		Providers: map[string]config.Provider{"codex": {Wire: config.WireCodex, Models: []string{"model-alpha", "unknown"}}},
	}, 0); err != nil {
		t.Fatal(err)
	}
	got := map[string]*integrations.ModelCost{}
	for _, model := range integrationModels(m)() {
		got[model.ID] = model.Cost
	}
	want := map[string]*integrations.ModelCost{
		"codex/model-alpha": {Input: 8, Output: 40, CacheRead: 0.4, CacheWrite: 10},
		"codex/unknown":       nil,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("costs = %+v, want %+v", got, want)
	}
}

func TestWatchIntegrationsReappliesOnCatalogChange(t *testing.T) {
	mgr, registry, stub := watchEnv(t, config.Document{
		Version:      config.SchemaVersion,
		Integrations: map[string]config.IntegrationSettings{"codex": {Enabled: true}},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	catalogChanged := make(chan struct{}, 1)
	go watchIntegrations(ctx, mergeSignals(ctx, mgr.Subscribe(), catalogChanged), registry)
	waitFor(t, time.Second, func() bool { return stub.applyCount() >= 1 })
	catalogChanged <- struct{}{}
	waitFor(t, time.Second, func() bool { return stub.applyCount() >= 2 })
	doc := mgr.Get().Config
	if _, err := mgr.Update(doc, mgr.Get().Generation); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool { return stub.applyCount() >= 3 })
}
