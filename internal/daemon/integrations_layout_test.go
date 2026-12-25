package daemon

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/deLiseLINO/prism/internal/config"
	"github.com/deLiseLINO/prism/internal/integrations"
)

func TestIntegrationLayoutFollowsTheFlags(t *testing.T) {
	off := false
	m, err := config.Open(filepath.Join(t.TempDir(), "prism.json"))
	if err != nil {
		t.Fatal(err)
	}
	doc := m.Get().Config
	doc.Providers = map[string]config.Provider{
		"chat":   {Wire: config.WireOpenAIChat, BaseURL: "https://chat.example", APIKeyRef: "chat:k", Models: []string{"m", "hidden"}, DisabledModels: []string{"hidden"}, ModelSettings: map[string]config.ModelSettings{"m": {Alias: "nice"}}},
		"claude": {Wire: config.WireAnthropicMessages, BaseURL: "https://claude.example/v1/messages", Models: []string{"c", "r"}, ModelSettings: map[string]config.ModelSettings{"r": {Wire: config.WireOpenAIResponses}}},
		"mixed":  {Wire: config.WireOpenAIChat, BaseURL: "https://mixed.example/v4", APIKeyRef: "mixed:k", Models: []string{"a", "b"}, ModelSettings: map[string]config.ModelSettings{"b": {Wire: config.WireAnthropicMessages}}},
		"locked": {Wire: config.WireOpenAIChat, BaseURL: "https://locked.example/v1", APIKeyRef: "locked:k", Models: []string{"m"}},
		"login":  {Wire: config.WireCodex, Models: []string{"g"}},
		"off":    {Wire: config.WireOpenAIChat, BaseURL: "https://off.example", Models: []string{"m"}, Enabled: &off},
	}
	if _, err := m.Update(doc, m.Get().Generation); err != nil {
		t.Fatal(err)
	}
	src := integrationLayout(m, func(id, ref string) (string, error) {
		if id == "locked" {
			return "", errors.New("unreadable")
		}
		return "key-" + id, nil
	})
	if layout := src(); layout.Split {
		t.Fatalf("layout without flags: %+v", layout)
	}
	set := func(flags map[string]bool) map[string]integrations.LayoutProvider {
		t.Helper()
		snap := m.Get()
		next := snap.Config
		next.Experimental = flags
		if _, err := m.Update(next, snap.Generation); err != nil {
			t.Fatal(err)
		}
		out := map[string]integrations.LayoutProvider{}
		for _, p := range src().Providers {
			out[p.ID] = p
		}
		if len(out) != 5 {
			t.Fatalf("providers = %v, want the five enabled ones", out)
		}
		return out
	}
	for id, p := range set(map[string]bool{config.FlagSplitProviders: true}) {
		if p.Upstream != nil {
			t.Errorf("%s bypasses the daemon in the split layout", id)
		}
	}
	// Both flags on: the direct layout wins.
	got := set(map[string]bool{config.FlagSplitProviders: true, config.FlagDirectProviders: true})
	want := map[string]integrations.Upstream{
		"chat":   {BaseURL: "https://chat.example/v1", APIKey: "key-chat", API: "openai-completions"},
		"claude": {BaseURL: "https://claude.example/v1", APIKey: "none", API: "anthropic-messages"},
	}
	for id, p := range got {
		up, direct := want[id]
		if direct != (p.Upstream != nil) || direct && *p.Upstream != up {
			t.Errorf("%s upstream = %+v, want %+v", id, p.Upstream, up)
		}
	}
	if models := got["chat"].Models; len(models) != 1 || models[0].ID != "m" || models[0].Name != "nice" {
		t.Errorf("chat models = %+v", models)
	}
	if models := got["claude"].Models; models[1].API != "openai-responses" {
		t.Errorf("claude models = %+v", models)
	}
}
