package server

import (
	"path/filepath"
	"testing"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/catalog"
	"github.com/deLiseLINO/prism/internal/config"
	"github.com/deLiseLINO/prism/internal/provider"
)

func TestTargetCarriesModelImageInput(t *testing.T) {
	doc := config.Document{
		Version: config.SchemaVersion,
		Providers: map[string]config.Provider{
			"p": {
				Wire:    config.WireOpenAIChat,
				BaseURL: "http://localhost",
				ModelSettings: map[string]config.ModelSettings{
					"vision-model": {ImageInput: boolPtr(true)},
				},
			},
		},
	}
	p := &ConfigPlanner{get: func() config.Document { return doc }}
	plan, ok := p.Plan("p/vision-model")
	if !ok {
		t.Fatal("plan not found")
	}
	if !plan.Targets[0].ImageInput {
		t.Fatal("ImageInput = false, want true")
	}
	plan, ok = p.Plan("p/text-model")
	if !ok {
		t.Fatal("plan not found")
	}
	if plan.Targets[0].ImageInput {
		t.Fatal("ImageInput = true, want false")
	}
}

func TestTargetUsesDiscoveredImage(t *testing.T) {
	on := true
	off := false
	doc := config.Document{
		Version: config.SchemaVersion,
		Providers: map[string]config.Provider{
			"p": {
				Wire:    config.WireOpenAIChat,
				BaseURL: "http://localhost",
				Discovered: map[string]config.DiscoveredFacts{
					"listed": {Image: &on},
					"forced": {Image: &on},
				},
				ModelSettings: map[string]config.ModelSettings{
					"forced": {ImageInput: &off},
				},
			},
		},
	}
	p := &ConfigPlanner{get: func() config.Document { return doc }}
	plan, ok := p.Plan("p/listed")
	if !ok || !plan.Targets[0].ImageInput {
		t.Fatal("discovered image did not make the target image-capable")
	}
	plan, ok = p.Plan("p/forced")
	if !ok || plan.Targets[0].ImageInput {
		t.Fatal("explicit false did not reject discovered image")
	}
}

func TestTargetPicksModelWireOverride(t *testing.T) {
	doc := config.Document{
		Version: config.SchemaVersion,
		Providers: map[string]config.Provider{
			"p": {
				Wire:    config.WireOpenAIResponses,
				BaseURL: "http://localhost",
				ModelSettings: map[string]config.ModelSettings{
					"chatty": {Wire: config.WireOpenAIChat},
				},
			},
		},
	}
	p := &ConfigPlanner{get: func() config.Document { return doc }}
	cases := map[string]provider.Wire{
		"p/chatty": provider.WireChat,
		"p/plain":  provider.WireResponses,
	}
	for ref, want := range cases {
		plan, ok := p.Plan(canon.ModelID(ref))
		if !ok {
			t.Fatalf("%s: plan not found", ref)
		}
		if got := plan.Targets[0].Wire; got != want {
			t.Fatalf("%s: wire = %d, want %d", ref, got, want)
		}
	}
}

type outputCatalog map[string]catalog.Facts

func (c outputCatalog) Lookup(id string) catalog.Facts { return c[id] }

func TestTargetCarriesCatalogMaxOutput(t *testing.T) {
	m, err := config.Open(filepath.Join(t.TempDir(), "prism.json"))
	if err != nil {
		t.Fatal(err)
	}
	m.SetCatalog(outputCatalog{"sonnet-x": {MaxOutput: 64000}})
	doc := m.Get().Config
	doc.Providers = map[string]config.Provider{"p": {Wire: config.WireOpenAIChat, BaseURL: "http://localhost"}}
	p := &ConfigPlanner{get: func() config.Document { return doc }}
	for model, want := range map[string]int{"sonnet-x": 64000, "unlisted": 0} {
		plan, ok := p.Plan(canon.ModelID("p/" + model))
		if !ok {
			t.Fatalf("%s: plan not found", model)
		}
		if got := plan.Targets[0].MaxOutputTokens; got != want {
			t.Fatalf("%s: MaxOutputTokens = %d, want %d", model, got, want)
		}
	}
}

func aliasDoc() config.Document {
	return config.Document{
		Version: config.SchemaVersion,
		Providers: map[string]config.Provider{
			"gw": {
				Wire:    config.WireOpenAIChat,
				BaseURL: "http://localhost",
				Models:  []string{"google/gemini-4-neon-free", "plain"},
				ModelSettings: map[string]config.ModelSettings{
					"google/gemini-4-neon-free": {Alias: "gemini-4-neon", ImageInput: boolPtr(true), MaxOutput: 9000},
				},
			},
		},
	}
}

func TestPlanRoutesModelAliasToUpstreamModel(t *testing.T) {
	doc := aliasDoc()
	p := &ConfigPlanner{get: func() config.Document { return doc }}
	for _, key := range []string{
		"gw/gemini-4-neon",
		"claude-gw--gemini-4-neon",
		"gw/google/gemini-4-neon-free",
		"claude-gw--google/gemini-4-neon-free",
	} {
		plan, ok := p.Plan(canon.ModelID(key))
		if !ok {
			t.Fatalf("%s: plan not found", key)
		}
		target := plan.Targets[0]
		if target.Model != "google/gemini-4-neon-free" || !target.ImageInput || target.MaxOutputTokens != 9000 {
			t.Fatalf("%s: target = %+v", key, target)
		}
	}
}

func TestPlanKeepsRoutesAndCombosOnStoredIDs(t *testing.T) {
	doc := aliasDoc()
	doc.Routes = map[string]string{"fast": "gw/google/gemini-4-neon-free"}
	doc.Combos = map[string]config.Combo{"c": {Strategy: config.ComboFailover, Targets: []config.Target{{Provider: "gw", Model: "google/gemini-4-neon-free"}}}}
	p := &ConfigPlanner{get: func() config.Document { return doc }}
	for _, key := range []string{"fast", "c"} {
		plan, ok := p.Plan(canon.ModelID(key))
		if !ok || plan.Targets[0].Model != "google/gemini-4-neon-free" {
			t.Fatalf("%s: plan = %+v ok=%v", key, plan, ok)
		}
	}
}

func TestPlanResolvesAliasInRoutesAndCombos(t *testing.T) {
	doc := aliasDoc()
	doc.Routes = map[string]string{"fast": "gw/gemini-4-neon"}
	doc.Combos = map[string]config.Combo{"c": {Strategy: config.ComboFailover, Targets: []config.Target{{Provider: "gw", Model: "gemini-4-neon"}}}}
	p := &ConfigPlanner{get: func() config.Document { return doc }}
	for _, key := range []string{"fast", "c"} {
		plan, ok := p.Plan(canon.ModelID(key))
		if !ok || len(plan.Targets) != 1 || plan.Targets[0].Model != "google/gemini-4-neon-free" {
			t.Fatalf("%s: plan = %+v ok=%v", key, plan, ok)
		}
	}
	if !targetDisabled(withDisabled(doc, "google/gemini-4-neon-free"), "gw", "gemini-4-neon") {
		t.Fatal("alias of a disabled model is not disabled")
	}
}

func withDisabled(d config.Document, model string) config.Document {
	p := d.Providers["gw"]
	p.DisabledModels = []string{model}
	d.Providers["gw"] = p
	return d
}
