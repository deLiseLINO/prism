package management

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/deLiseLINO/prism/internal/config"
)

// The settings page offers a manual value next to the default it returns to,
// so a manual value must reach the model and leave the default alone.
func TestMediaDefaultsFollowTheListing(t *testing.T) {
	on := boolPtr(true)
	env, syncer := syncModelsEnv(t, config.Document{
		Version: config.SchemaVersion,
		Providers: map[string]config.Provider{
			"chat": {Wire: config.WireOpenAIChat, BaseURL: "https://chat.example/v1"},
			"resp": {Wire: config.WireOpenAIResponses, BaseURL: "https://resp.example/v1"},
		},
	})
	models := []string{"media", "silent"}
	for _, id := range []string{"chat", "resp"} {
		syncer.models[id] = []ListedModel{{ID: "media", Audio: on, Video: on}, {ID: "silent"}}
		syncModelsRequest(t, env, id, models, models)
	}
	check := func(id, model string, audio, video bool) {
		t.Helper()
		body := decodeBody[ProvidersResponse](t, env.do(t, http.MethodGet, "/api/v1/providers?verbose=true", ""))
		for _, p := range body.Providers {
			if p.ID != id {
				continue
			}
			if f := p.ResolvedFacts[model]; f.AudioDefault != audio || f.VideoDefault != video {
				t.Errorf("%s/%s defaults = %v, %v; want %v, %v", id, model, f.AudioDefault, f.VideoDefault, audio, video)
			}
			return
		}
		t.Fatalf("no provider %s", id)
	}
	check("chat", "media", true, true)
	check("chat", "silent", false, false)
	check("resp", "media", true, false)

	body := fmt.Sprintf(`{"modelSettings":{"media":{"audioInput":false,"videoInput":true}},"expectedGeneration":%d}`, env.cfg.Get().Generation)
	if rec := env.do(t, http.MethodPut, "/api/v1/providers/resp", body); rec.Code != http.StatusOK {
		t.Fatalf("settings status = %d, body = %s", rec.Code, rec.Body)
	}
	doc := env.cfg.Get().Config
	if doc.ResolveAudioInput("resp", "media") || !doc.ResolveVideoInput("resp", "media") {
		t.Fatalf("manual settings = %+v", doc.Providers["resp"].ModelSettings["media"])
	}
	check("resp", "media", true, false)
}
