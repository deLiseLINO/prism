package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/deLiseLINO/prism/internal/config"
	"github.com/deLiseLINO/prism/internal/integrations"
)

func TestReconcileStoresListedMedia(t *testing.T) {
	var body atomic.Value
	body.Store(`{"data":[
		{"id":"top","input_modalities":["text","audio","video"]},
		{"id":"arch","architecture":{"input_modalities":["text","audio"]}},
		{"id":"text","input_modalities":["text"]},
		{"id":"tool","input_modalities":["text","image","audio","video"],"supports_video_read":true},
		{"id":"odd","supports_video_read":"yes"},
		{"id":"silent"}
	]}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body.Load().(string)))
	}))
	defer srv.Close()
	env, mgr := testEnv(t, config.Document{
		Version:   config.SchemaVersion,
		Providers: map[string]config.Provider{"edge": {Wire: config.WireOpenAIChat, BaseURL: srv.URL + "/v1"}},
	})
	now := time.Now()
	env.now = func() time.Time { return now }
	on, off := boolPtr(true), boolPtr(false)
	want := map[string]config.DiscoveredFacts{
		"top":  {Image: off, Audio: on, Video: on},
		"arch": {Image: off, Audio: on, Video: off},
		"text": {Image: off, Audio: off, Video: off},
		"tool": {Image: on, Audio: on, Video: on, VideoRead: true},
	}
	env.reconcileOnce(context.Background())
	if got := mgr.Get().Config.Providers["edge"].Discovered; !reflect.DeepEqual(got, want) {
		t.Fatalf("discovered = %+v, want %+v", got, want)
	}

	// The hourly listing keeps a model the upstream stopped naming, with what
	// is known about it.
	body.Store(`{"data":[{"id":"text","input_modalities":["text","audio"]}]}`)
	now = now.Add(discoverEvery + time.Minute)
	env.reconcileOnce(context.Background())
	want["text"] = config.DiscoveredFacts{Image: off, Audio: on, Video: off}
	if got := mgr.Get().Config.Providers["edge"].Discovered; !reflect.DeepEqual(got, want) {
		t.Fatalf("discovered after the hour = %+v, want %+v", got, want)
	}
}

// A client reaches a model with video on a Responses upstream over the
// Responses API: Chat Completions cannot carry video_read.
func TestClientModelsCarryMedia(t *testing.T) {
	on := boolPtr(true)
	m, err := config.Open(filepath.Join(t.TempDir(), "prism.json"))
	if err != nil {
		t.Fatal(err)
	}
	media := func(wire config.Wire) config.ModelSettings {
		return config.ModelSettings{Wire: wire, AudioInput: on, VideoInput: on}
	}
	doc := m.Get().Config
	doc.Providers = map[string]config.Provider{"gw": {
		Wire:    config.WireOpenAIChat,
		BaseURL: "https://gw.example/v1",
		Models:  []string{"chat", "claude", "listed", "plain", "tool"},
		ModelSettings: map[string]config.ModelSettings{
			"chat":   media(""),
			"claude": media(config.WireAnthropicMessages),
			"listed": {Wire: config.WireOpenAIResponses},
			"plain":  {Wire: config.WireOpenAIResponses},
			"tool":   media(config.WireOpenAIResponses),
		},
		Discovered: map[string]config.DiscoveredFacts{"listed": {Audio: on, Video: on}},
	}}
	if _, err := m.Update(doc, m.Get().Generation); err != nil {
		t.Fatal(err)
	}

	type facts struct {
		api          string
		audio, video bool
	}
	check := func(layout, prefix string, models []integrations.Model, want map[string]facts) {
		t.Helper()
		got := map[string]facts{}
		for _, model := range models {
			got[model.Name] = facts{model.API, model.AudioInput, model.VideoInput}
		}
		for name, f := range want {
			if got[prefix+name] != f {
				t.Errorf("%s %s = %+v, want %+v", layout, name, got[prefix+name], f)
			}
		}
	}
	throughDaemon := map[string]facts{
		"chat":   {"", true, true},
		"claude": {"anthropic-messages", false, false},
		"listed": {"", true, false},
		"plain":  {"", false, false},
		"tool":   {"openai-responses", true, true},
	}
	check("shared", "gw/", integrationModels(m)(), throughDaemon)

	split := func(flag string) []integrations.Model {
		t.Helper()
		snap := m.Get()
		snap.Config.Experimental = map[string]bool{flag: true}
		if _, err := m.Update(snap.Config, snap.Generation); err != nil {
			t.Fatal(err)
		}
		layout := integrationLayout(m, func(string, string) (string, error) { return "key", nil })()
		if len(layout.Providers) != 1 {
			t.Fatalf("%s layout = %+v", flag, layout)
		}
		return layout.Providers[0].Models
	}
	check("split", "", split(config.FlagSplitProviders), throughDaemon)
	check("direct", "", split(config.FlagDirectProviders), map[string]facts{
		"chat":   {"openai-completions", true, true},
		"listed": {"openai-responses", true, false},
		"plain":  {"openai-responses", false, false},
		"tool":   {"openai-responses", true, true},
	})
}
