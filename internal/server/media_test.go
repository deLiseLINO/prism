package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/config"
	"github.com/deLiseLINO/prism/internal/provider"
	"github.com/deLiseLINO/prism/internal/routing"
)

// encryptedStep is the reasoning that led to the video call.
const encryptedStep = "c3RlcA=="

const mediaHistory = `{"role":"user","content":[{"type":"input_text","text":"watch this"},{"type":"input_audio","audio_url":"data:audio/wav;base64,QVVESU8="},{"type":"input_video_reference","execution":"client","video_id":"vid_1"}]},` +
	`{"type":"function_call","call_id":"f1","name":"listen","arguments":"{}"},` +
	`{"type":"function_call_output","call_id":"f1","output":[{"type":"input_audio","audio_url":"data:audio/wav;base64,VE9PTA=="}]},` +
	`{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"` + encryptedStep + `"},` +
	`{"type":"video_read_call","id":"vr_1","call_id":"v1","video_id":"vid_1"},` +
	`{"type":"video_read_call_output","call_id":"v1","output":[]}`

func checkCompactedMedia(t *testing.T, sent string) {
	t.Helper()
	for _, want := range []string{"watch this", "[audio omitted for compaction]", "[video omitted for compaction]"} {
		if !strings.Contains(sent, want) {
			t.Errorf("compaction request lacks %q: %s", want, sent)
		}
	}
	for _, extra := range []string{"QVVESU8=", "VE9PTA==", "vid_1", "video_read", encryptedStep} {
		if strings.Contains(sent, extra) {
			t.Errorf("compaction request carries %q: %s", extra, sent)
		}
	}
}

// A conversation with sound and video must stay compactable after a switch to
// a model that takes neither.
func TestCompactionTurnLeavesOutMedia(t *testing.T) {
	for name, wire := range map[string]provider.Wire{
		"codex":     provider.WireCodex,
		"responses": provider.WireResponses,
		"chat":      provider.WireChat,
		"messages":  provider.WireMessages,
	} {
		t.Run(name, func(t *testing.T) {
			u := &compactionUpstream{wire: wire}
			rec := postJSON(t, compactionServer(t, u), "/v1/responses", fmt.Sprintf(`{"model":"p1/m","tools":[{"type":"video_read","execution":"client"}],"input":[%s,{"type":"compaction_trigger"}]}`, mediaHistory))
			reply := compactionReplyOf(t, rec.Body.String(), false)
			if rec.Code != http.StatusOK || reply.Status != "completed" || len(reply.Output) != 1 || len(u.sent) != 1 {
				t.Fatalf("status %d, %d upstream requests, reply = %s", rec.Code, len(u.sent), rec.Body)
			}
			checkCompactedMedia(t, u.sent[0])
		})
	}
}

func TestCompactLeavesOutMedia(t *testing.T) {
	comp := newCompactor("summary")
	h := newTestServer(t, nil, map[canon.ModelID]routing.Plan{"test-model": {Targets: []provider.Target{{Provider: "p1", Model: "m1"}}}}, func(reg *provider.Registry) {
		_ = reg.Register("p1", comp)
	})
	rec := postJSON(t, h, "/v1/responses/compact", `{"model":"test-model","input":[`+mediaHistory+`]}`)
	if rec.Code != http.StatusOK || comp.calls() != 1 {
		t.Fatalf("status = %d, calls = %d, body %s", rec.Code, comp.calls(), rec.Body)
	}
	checkCompactedMedia(t, fmt.Sprintf("%+v", comp.reqs[0].Input))
}

func TestModelsListsMediaInputs(t *testing.T) {
	on := boolPtr(true)
	h := newTestServer(t, nil, nil, nil)
	combo := func(models ...string) config.Combo {
		c := config.Combo{Strategy: config.ComboFailover}
		for _, model := range models {
			c.Targets = append(c.Targets, config.Target{Provider: "p1", Model: model})
		}
		return c
	}
	doc := config.Document{
		Version: config.SchemaVersion,
		Providers: map[string]config.Provider{
			"p1": {
				Wire:    config.WireOpenAIChat,
				BaseURL: "http://example.invalid",
				Models:  []string{"all", "sound", "tool", "text"},
				Discovered: map[string]config.DiscoveredFacts{
					"all":  {Image: on, Audio: on, Video: on},
					"tool": {Image: boolPtr(false), Audio: on, Video: on},
					"text": {Image: boolPtr(false), Audio: boolPtr(false), Video: boolPtr(false)},
				},
				ModelSettings: map[string]config.ModelSettings{
					"sound": {AudioInput: on},
					"tool":  {Wire: config.WireOpenAIResponses},
				},
			},
		},
		Routes: map[string]string{"r-all": "p1/all", "r-sound": "p1/sound", "r-tool": "p1/tool", "r-text": "p1/text"},
		Combos: map[string]config.Combo{
			"c-all":   combo("all"),
			"c-sound": combo("all", "tool"),
			"c-none":  combo("all", "text"),
		},
	}
	if _, err := h.cfg.Update(doc, 0); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var resp modelsWire
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("status %d: %v", rec.Code, err)
	}
	rows := map[string]modelWire{}
	for _, row := range resp.Data {
		rows[row.ID] = row
	}
	for id, want := range map[string]string{
		"r-all":   "text,image,audio,video",
		"r-sound": "text,audio",
		"r-tool":  "text,audio",
		"r-text":  "text",
		"c-all":   "text,image,audio,video",
		"c-sound": "text,audio",
		"c-none":  "text",
	} {
		row := rows[id]
		if got := strings.Join(row.InputModalities, ","); got != want {
			t.Errorf("%s input_modalities = %q, want %q", id, got, want)
		}
		if row.Architecture == nil || strings.Join(row.Architecture.InputModalities, ",") != want {
			t.Errorf("%s architecture = %+v, want %q", id, row.Architecture, want)
		}
	}
	// Known sound says nothing about images.
	if caps := rows["r-sound"].Capabilities; caps == nil || caps.SupportsVision != nil {
		t.Errorf("r-sound capabilities = %+v, want no answer about vision", caps)
	}
}
