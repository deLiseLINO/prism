package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"github.com/deLiseLINO/prism/internal/catalog"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/deLiseLINO/prism/internal/account"
	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/config"
	"github.com/deLiseLINO/prism/internal/provider"
	"github.com/deLiseLINO/prism/internal/providers/customimages"
	"github.com/deLiseLINO/prism/internal/routing"
)

type imageRunner struct {
	*fakeRunner
	*customimages.Generator
}

func imageDoc(baseURL string) config.Document {
	return config.Document{
		Version: config.SchemaVersion,
		Providers: map[string]config.Provider{
			"gw": {
				Wire:      config.WireOpenAIChat,
				BaseURL:   baseURL + "/v1",
				APIKeyRef: "gw-key",
				Models:    []string{"chat-a", "img-model-a"},
				Discovered: map[string]config.DiscoveredFacts{
					"img-model-a": {Kind: config.ModelKindImage},
				},
			},
		},
	}
}

// newImageServer wires the images route to a real generator aimed at the
// given upstream, so the test covers request mapping end to end.
func newImageServer(t *testing.T, upstream *httptest.Server) *harness {
	t.Helper()
	resolve := func(ctx context.Context, target provider.Target, lease account.Lease) (string, error) {
		if target.APIKeyRef != "gw-key" || lease.Account != "gw:default" {
			t.Errorf("credential resolved for %q lease %+v", target.APIKeyRef, lease)
		}
		return "sk-upstream", nil
	}
	h := newTestServer(t, nil, map[canon.ModelID]routing.Plan{}, func(reg *provider.Registry) {
		if err := reg.Register("gw", imageRunner{fakeRunner: &fakeRunner{}, Generator: customimages.New(resolve, upstream.Client())}); err != nil {
			t.Fatal(err)
		}
	})
	h.pool.(interface{ Register(account.Account) }).Register(activeAccount("gw:default", "gw"))
	if _, err := h.cfg.Update(imageDoc(upstream.URL), 0); err != nil {
		t.Fatalf("update config: %v", err)
	}
	return h
}

func TestImageGenerationsForwardsAndRelays(t *testing.T) {
	const answer = `{"created":1767225600,"data":[{"b64_json":"iVBORw0KGgo="}],"model":"img-model-a"}`
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/images/generations" {
			t.Errorf("upstream request %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sk-upstream" {
			t.Errorf("Authorization = %q", got)
		}
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("upstream body %s: %v", raw, err)
		}
		if body["model"] != "img-model-a" || body["prompt"] != "a red cube" || body["size"] != "1024x1024" || body["n"] != float64(1) {
			t.Errorf("upstream body = %v", body)
		}
		images, _ := body["images"].([]any)
		if len(images) != 1 {
			t.Errorf("reference images not forwarded: %v", body["images"])
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer)
	}))
	defer upstream.Close()
	h := newImageServer(t, upstream)

	rec := postJSON(t, h, "/v1/images/generations", `{"model":"gw/img-model-a","prompt":"a red cube","n":1,"size":"1024x1024","response_format":"b64_json","images":[{"image_url":"data:image/png;base64,iVBORw0KGgo="}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != answer {
		t.Fatalf("body = %s, want upstream body verbatim", rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1", calls.Load())
	}
}

func TestImageGenerationsRelaysUpstreamErrorWithoutRetry(t *testing.T) {
	const failure = `{"error":{"message":"slow down","type":"rate_limit_error"}}`
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, failure)
	}))
	defer upstream.Close()
	h := newImageServer(t, upstream)

	rec := postJSON(t, h, "/v1/images/generations", `{"model":"gw/img-model-a","prompt":"a red cube"}`)
	if rec.Code != http.StatusTooManyRequests || rec.Body.String() != failure {
		t.Fatalf("status = %d body %s, want upstream 429 relayed", rec.Code, rec.Body.String())
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want exactly one paid attempt", calls.Load())
	}
}

func TestImageGenerationsRejectsBeforeUpstream(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
	}))
	defer upstream.Close()
	h := newImageServer(t, upstream)

	cases := []struct {
		name   string
		body   string
		status int
		code   string
		param  string
	}{
		{"missing model", `{"prompt":"a red cube"}`, http.StatusBadRequest, "invalid_request", "model"},
		{"missing prompt", `{"model":"gw/img-model-a"}`, http.StatusBadRequest, "invalid_request", "prompt"},
		{"several images", `{"model":"gw/img-model-a","prompt":"x","n":2}`, http.StatusBadRequest, "invalid_request", "n"},
		{"url format", `{"model":"gw/img-model-a","prompt":"x","response_format":"url"}`, http.StatusBadRequest, "invalid_request", "response_format"},
		{"stream", `{"model":"gw/img-model-a","prompt":"x","stream":true}`, http.StatusBadRequest, "invalid_request", "stream"},
		{"chat model", `{"model":"gw/chat-a","prompt":"x"}`, http.StatusNotFound, "model_not_found", "model"},
		{"unknown model", `{"model":"gw/img-model-z","prompt":"x"}`, http.StatusNotFound, "model_not_found", "model"},
		{"no provider", `{"model":"img-model-a","prompt":"x"}`, http.StatusNotFound, "model_not_found", "model"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := postJSON(t, h, "/v1/images/generations", tc.body)
			if rec.Code != tc.status {
				t.Fatalf("status = %d body %s, want %d", rec.Code, rec.Body.String(), tc.status)
			}
			var env chatErrorEnvelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("body %s: %v", rec.Body.String(), err)
			}
			if env.Error.Code != tc.code || env.Error.Param != tc.param || env.Error.Type != "invalid_request_error" || env.Error.Message == "" {
				t.Fatalf("error = %+v", env.Error)
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatalf("upstream calls = %d, want none", calls.Load())
	}
}

func TestModelsListsImageModelsWithOutputModalities(t *testing.T) {
	upstream := httptest.NewServer(http.NotFoundHandler())
	defer upstream.Close()
	h := newImageServer(t, upstream)

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	byID := map[string]map[string]any{}
	for _, row := range list.Data {
		byID[row["id"].(string)] = row
	}
	img, ok := byID["gw/img-model-a"]
	if !ok {
		t.Fatalf("image model not listed: %s", rec.Body.String())
	}
	if mods, _ := img["output_modalities"].([]any); len(mods) != 1 || mods[0] != "image" || img["owned_by"] != "gw" || img["object"] != "model" {
		t.Fatalf("image row = %v", img)
	}
	if _, ok := byID["claude-gw--img-model-a"]; ok {
		t.Fatalf("image model offered as a chat alias: %s", rec.Body.String())
	}
	chat, ok := byID["claude-gw--chat-a"]
	if !ok {
		t.Fatalf("chat alias missing: %s", rec.Body.String())
	}
	if _, marked := chat["output_modalities"]; marked {
		t.Fatalf("chat row carries output_modalities: %v", chat)
	}
	if _, ok := byID["gw/chat-a"]; ok {
		t.Fatalf("chat model listed under its plain id: %s", rec.Body.String())
	}
}

func TestModelsCarriesChatModelFacts(t *testing.T) {
	upstream := httptest.NewServer(http.NotFoundHandler())
	defer upstream.Close()
	h := newImageServer(t, upstream)
	doc := imageDoc(upstream.URL)
	gw := doc.Providers["gw"]
	gw.Models = append(gw.Models, "chat-b", "unknown-x")
	gw.ModelSettings = map[string]config.ModelSettings{
		"chat-a": {ContextWindow: 500000, ReasoningEfforts: []string{"low", "medium", "high"}},
		"chat-b": {ContextWindow: 200000, ReasoningEfforts: []string{"low", "high"}},
	}
	gw.Discovered["chat-a"] = config.DiscoveredFacts{MaxOutput: new(64000)}
	gw.Discovered["chat-b"] = config.DiscoveredFacts{MaxOutput: new(32000)}
	doc.Providers["gw"] = gw
	doc.Routes = map[string]string{"r-a": "gw/chat-a"}
	doc.Combos = map[string]config.Combo{
		"c-ab": {Targets: []config.Target{{Provider: "gw", Model: "chat-a"}, {Provider: "gw", Model: "chat-b"}}, Strategy: config.ComboFailover, DisplayName: "Team"},
		"c-ax": {Targets: []config.Target{{Provider: "gw", Model: "chat-a"}, {Provider: "gw", Model: "unknown-x"}}, Strategy: config.ComboFailover},
	}
	if _, err := h.cfg.Update(doc, h.cfg.Get().Generation); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var list modelsWire
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	byID := map[string]modelWire{}
	for _, row := range list.Data {
		byID[row.ID] = row
	}
	want := func(id string, window, maxOutput int, efforts, def, name string) {
		t.Helper()
		row, ok := byID[id]
		if !ok {
			t.Fatalf("%s missing from %s", id, rec.Body.String())
		}
		gotName := ""
		if row.Metadata != nil {
			gotName = row.Metadata.DisplayName
		}
		var top modelTopProviderWire
		if row.TopProvider != nil {
			top = *row.TopProvider
		}
		if row.ContextLength != window || top.ContextLength != window || row.MaxOutputTokens != maxOutput || top.MaxCompletionTokens != maxOutput ||
			(row.TopProvider == nil) != (window == 0 && maxOutput == 0) ||
			strings.Join(row.SupportedReasoningLevels, ",") != efforts || row.DefaultReasoningLevel != def || gotName != name {
			t.Fatalf("%s = %+v, top_provider %+v", id, row, row.TopProvider)
		}
	}
	want("claude-gw--chat-a", 500000, 64000, "low,medium,high", "medium", "gw/chat-a")
	// Prism only knows its global default window here, so the row says nothing.
	want("claude-gw--unknown-x", 0, 0, "", "", "gw/unknown-x")
	want("r-a", 500000, 64000, "low,medium,high", "medium", "")
	want("c-ab", 200000, 32000, "low,high", "high", "Team")
	want("c-ax", 0, 0, "", "", "")
	want("gw/img-model-a", 0, 0, "", "", "")
}

func TestPlannerRefusesImageModelsForChat(t *testing.T) {
	doc := imageDoc("http://up.example")
	p := &ConfigPlanner{get: func() config.Document { return doc }}
	if _, ok := p.Plan("gw/img-model-a"); ok {
		t.Fatal("image model planned as a chat target")
	}
	if _, ok := p.Plan("claude-gw--img-model-a"); ok {
		t.Fatal("image model planned through its claude alias")
	}
	if plan, ok := p.Plan("gw/chat-a"); !ok || len(plan.Targets) != 1 {
		t.Fatalf("chat model plan = %+v ok=%v", plan, ok)
	}
	target, err := imageTargetFor(doc, "gw", "img-model-a")
	if err != nil || target.Model != "img-model-a" || target.APIKeyRef != "gw-key" {
		t.Fatalf("image target = %+v err=%v", target, err)
	}
	if _, err := imageTargetFor(doc, "gw", "chat-a"); err == nil {
		t.Fatal("chat model resolved as an image target")
	}
}

func postMultipartImageEdit(t *testing.T, h http.Handler, fields map[string]string, files map[string][]byte) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	form := multipart.NewWriter(&buf)
	for name, value := range fields {
		if err := form.WriteField(name, value); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range files {
		part, err := form.CreateFormFile(name, "image-0")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(data)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", &buf)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.RemoteAddr = "127.0.0.1:1234"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

var pngHeader = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")

func TestImageEditsMapsMultipartOntoGeneration(t *testing.T) {
	const answer = `{"created":1767225600,"data":[{"b64_json":"iVBORw0KGgo="}]}`
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/images/generations" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("upstream request %s %s", r.URL.Path, r.Header.Get("Content-Type"))
		}
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("upstream body %s: %v", raw, err)
		}
		want := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngHeader)
		images, _ := body["images"].([]any)
		if body["model"] != "img-model-a" || body["prompt"] != "make it red" || body["n"] != float64(1) || body["response_format"] != "b64_json" ||
			len(images) != 1 || images[0].(map[string]any)["image_url"] != want {
			t.Errorf("upstream body = %v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer)
	}))
	defer upstream.Close()
	h := newImageServer(t, upstream)

	rec := postMultipartImageEdit(t, h, map[string]string{"model": "gw/img-model-a", "prompt": "make it red", "n": "1", "response_format": "b64_json"}, map[string][]byte{"image[]": pngHeader})
	if rec.Code != http.StatusOK || rec.Body.String() != answer {
		t.Fatalf("status = %d body %s", rec.Code, rec.Body.String())
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1", calls.Load())
	}
}

func TestImageEditsRejectsBeforeUpstream(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer upstream.Close()
	h := newImageServer(t, upstream)

	base := map[string]string{"model": "gw/img-model-a", "prompt": "x"}
	cases := []struct {
		name  string
		files map[string][]byte
		extra map[string]string
		param string
	}{
		{"no image", nil, nil, "image"},
		{"mask", map[string][]byte{"image": pngHeader, "mask": pngHeader}, nil, "mask"},
		{"not an image", map[string][]byte{"image": []byte("plain text")}, nil, "image"},
		{"bad n", map[string][]byte{"image": pngHeader}, map[string]string{"n": "two"}, "n"},
		{"several images", map[string][]byte{"image": pngHeader}, map[string]string{"n": "2"}, "n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fields := map[string]string{}
			for k, v := range base {
				fields[k] = v
			}
			for k, v := range tc.extra {
				fields[k] = v
			}
			rec := postMultipartImageEdit(t, h, fields, tc.files)
			var env chatErrorEnvelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || rec.Code != http.StatusBadRequest || env.Error.Param != tc.param {
				t.Fatalf("status = %d body %s, want 400 on %q", rec.Code, rec.Body.String(), tc.param)
			}
		})
	}
	rec := postJSON(t, h, "/v1/images/edits", `{"model":"gw/img-model-a","prompt":"x"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("json edit without images: status = %d body %s", rec.Code, rec.Body.String())
	}
	if calls.Load() != 0 {
		t.Fatalf("upstream calls = %d, want none", calls.Load())
	}
}

func TestModelsExposeAliasWithUpstreamFacts(t *testing.T) {
	upstream := httptest.NewServer(http.NotFoundHandler())
	defer upstream.Close()
	h := newImageServer(t, upstream)
	doc := imageDoc(upstream.URL)
	gw := doc.Providers["gw"]
	gw.Models = append(gw.Models, "vendor/chat-b-free")
	gw.ModelSettings = map[string]config.ModelSettings{
		"vendor/chat-b-free": {Alias: "chat-b", ContextWindow: 123000, MaxOutput: 7000, ImageInput: boolPtr(true), Cost: &config.ModelCost{Input: 2, Output: 8, CacheRead: 0.5}},
		"img-model-a":        {Alias: "img-a"},
	}
	doc.Providers["gw"] = gw
	if _, err := h.cfg.Update(doc, h.cfg.Get().Generation); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var list modelsWire
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	byID := map[string]modelWire{}
	for _, row := range list.Data {
		byID[row.ID] = row
	}
	row, ok := byID["claude-gw--chat-b"]
	if !ok {
		t.Fatalf("aliased row missing: %s", rec.Body.String())
	}
	if _, raw := byID["claude-gw--vendor/chat-b-free"]; raw {
		t.Fatalf("stored id still listed: %s", rec.Body.String())
	}
	if row.ContextLength != 123000 || row.MaxOutputTokens != 7000 || row.Capabilities == nil || row.Capabilities.SupportsVision == nil || !*row.Capabilities.SupportsVision {
		t.Fatalf("aliased row facts = %+v", row)
	}
	if row.Metadata == nil || row.Metadata.DisplayName != "gw/chat-b" {
		t.Fatalf("display name = %+v", row.Metadata)
	}
	if p := row.Pricing; p == nil || p.Prompt != "0.000002" || p.Completion != "0.000008" || p.InputCacheRead != "0.0000005" || p.InputCacheWrite != "0" {
		t.Fatalf("pricing = %+v", row.Pricing)
	}
	img, ok := byID["gw/img-a"]
	if !ok {
		t.Fatalf("aliased image model missing: %s", rec.Body.String())
	}
	if img.Pricing != nil || img.ContextLength != 0 || img.Metadata != nil {
		t.Fatalf("image row carries chat facts: %+v", img)
	}
	if _, ok := byID["gw/img-model-a"]; ok {
		t.Fatalf("stored image id still listed: %s", rec.Body.String())
	}
}

func TestPricingWireHasNoFloatNoise(t *testing.T) {
	p := pricingWire(&catalog.Cost{Input: 0.1, Output: 2.5, CacheRead: 0.3}, true)
	if p.Prompt != "0.0000001" || p.Completion != "0.0000025" || p.InputCacheRead != "0.0000003" || p.InputCacheWrite != "0" {
		t.Fatalf("pricing = %+v", p)
	}
	if p := pricingWire(&catalog.Cost{Input: 1500000}, false); p.Prompt != "1.5" || p.InputCacheRead != "" {
		t.Fatalf("pricing = %+v", p)
	}
}
