package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/config"
	"github.com/deLiseLINO/prism/internal/provider"
	"github.com/deLiseLINO/prism/internal/routing"
)

func testVisionSidecarDoc() config.Document {
	return config.Document{
		Version: config.SchemaVersion,
		Providers: map[string]config.Provider{
			"p1": {
				Wire:    config.WireOpenAIChat,
				BaseURL: "http://localhost",
				ModelSettings: map[string]config.ModelSettings{
					"vision-model": {ImageInput: boolPtr(true)},
				},
			},
		},
		VisionSidecar: config.VisionSidecarSettings{Enabled: true, Target: "p1/vision-model"},
	}
}

func sequence(texts ...string) func(canon.ImageContent) string {
	i := 0
	return func(canon.ImageContent) string {
		text := texts[i]
		i++
		return text
	}
}

func TestApplyImageDescriptionsReplacesImages(t *testing.T) {
	req := canon.Request{
		Instructions: []canon.Content{canon.ImageContent{MIMEType: "image/png", Data: []byte{1}}},
		Input: []canon.Item{
			canon.Message{
				ID:   "m1",
				Role: canon.RoleUser,
				Content: []canon.Content{
					canon.TextContent{Text: "look"},
					canon.ImageContent{MIMEType: "image/png", Data: []byte{2}}},
			},
		},
	}
	out := applyImageDescriptions(req, sequence("first", "second"))
	if _, ok := out.Instructions[0].(canon.ImageContent); ok {
		t.Fatal("instructions image was not replaced")
	}
	m := out.Input[0].(canon.Message)
	if _, ok := m.Content[1].(canon.ImageContent); ok {
		t.Fatal("input image was not replaced")
	}
	text, ok := m.Content[1].(canon.TextContent)
	if !ok || !strings.HasPrefix(text.Text, "<image path=\"attachment://image-") || !strings.HasSuffix(text.Text, ".png\">\nsecond\n</image>") {
		t.Fatalf("replacement = %#v, want description block", m.Content[1])
	}
}

func TestApplyImageDescriptionsReplacesToolOutputImages(t *testing.T) {
	for _, custom := range []bool{false, true} {
		parts := []canon.Content{canon.ImageContent{MIMEType: "image/png"}}
		var item canon.Item = canon.FunctionOutput{ID: "o1", CallID: "c1", Output: parts}
		if custom {
			item = canon.CustomToolOutput{ID: "o1", CallID: "c1", Content: parts}
		}
		req := canon.Request{Input: []canon.Item{item}}
		if got := canon.CollectImages(req); len(got) != 1 {
			t.Fatalf("custom=%t images=%d", custom, len(got))
		}
		out := applyImageDescriptions(req, sequence("tool result"))
		var id canon.ItemID
		var callID canon.CallID
		var content []canon.Content
		switch v := out.Input[0].(type) {
		case canon.FunctionOutput:
			id, callID, content = v.ID, v.CallID, v.Output
		case canon.CustomToolOutput:
			id, callID, content = v.ID, v.CallID, v.Content
		}
		text, ok := content[0].(canon.TextContent)
		if !ok || !strings.HasPrefix(text.Text, "<image path=\"attachment://") || !strings.HasSuffix(text.Text, "\ntool result\n</image>") {
			t.Fatalf("custom=%t replacement=%#v", custom, content[0])
		}
		if id != "o1" || callID != "c1" {
			t.Fatalf("identity=%s/%s", id, callID)
		}
		if canon.HasImage(out) {
			t.Fatal("image remains after description")
		}
	}
}

func TestVisionSidecarRequiresImageCapableTarget(t *testing.T) {
	doc := testVisionSidecarDoc()
	doc.Providers["p1"].ModelSettings["vision-model"] = config.ModelSettings{}
	get := func() config.Document { return doc }
	s := &Server{cfg: staticConfig{get: get}, planner: &ConfigPlanner{get: get}}
	req := canon.Request{
		Model: "p2/text-model",
		Input: []canon.Item{canon.Message{Content: []canon.Content{canon.ImageContent{}}}},
	}
	if _, ok := s.visionSidecar(doc.VisionSidecar, req); ok {
		t.Fatal("sidecar resolved for text-only target")
	}
}

func TestApplyImageDescriptionsEscapesClosingTag(t *testing.T) {
	req := canon.Request{Input: []canon.Item{canon.Message{Content: []canon.Content{canon.ImageContent{}}}}}
	out := applyImageDescriptions(req, sequence("contains </image> marker"))
	text := out.Input[0].(canon.Message).Content[0].(canon.TextContent)
	if strings.Count(text.Text, "</image>") != 1 {
		t.Fatalf("replacement = %q, want escaped description and single closing tag", text.Text)
	}
}

type recordingRunner struct {
	runner *fakeRunner
	reqs   []provider.RunRequest
}

func (r *recordingRunner) Run(ctx context.Context, req provider.RunRequest, sink provider.Sink) error {
	r.reqs = append(r.reqs, req)
	return r.runner.Run(ctx, req, sink)
}

func visionSidecarAssistantEvent(text string) canon.Event {
	return canon.ItemFinished{Item: canon.Message{
		Role:    canon.RoleAssistant,
		Content: []canon.Content{canon.TextContent{Text: text}},
	}}
}

func TestVisionSidecarTurnReplacesImagesForTextOnlyMainModel(t *testing.T) {
	visionRunner := &recordingRunner{runner: &fakeRunner{scripts: []fakeScript{{events: []canon.Event{
		visionSidecarAssistantEvent("a red square"),
		canon.TurnFinished{Status: canon.Completed()},
	}}}}}
	mainRunner := &recordingRunner{runner: &fakeRunner{scripts: []fakeScript{{events: []canon.Event{
		canon.TurnFinished{Status: canon.Completed()},
	}}}}}
	plans := map[canon.ModelID]routing.Plan{
		"p1/vision-model": {Targets: []provider.Target{{Provider: "p1", Model: "vision-model", ImageInput: true}}},
		"main/text-model": {Targets: []provider.Target{{Provider: "p2", Model: "text-model"}}},
	}
	h := newTestServer(t, nil, plans, func(reg *provider.Registry) {
		if err := reg.Register("p1", visionRunner); err != nil {
			t.Fatal(err)
		}
		if err := reg.Register("p2", mainRunner); err != nil {
			t.Fatal(err)
		}
	})
	setConfig(t, h, testVisionSidecarDoc())
	img := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	body := fmt.Sprintf(`{"model":"main/text-model","stream":false,"input":[{"role":"user","content":[{"type":"input_text","text":"read"},{"type":"input_image","image_url":"data:image/png;base64,%s"}]},{"type":"custom_tool_call","id":"custom_1","call_id":"call_custom_1","name":"patch","input":"raw patch"},{"type":"custom_tool_call_output","call_id":"call_custom_1","output":"applied"}]}`, img)
	rec := postJSON(t, h, "/v1/responses", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(visionRunner.reqs) != 1 {
		t.Fatalf("vision calls = %d, want 1", len(visionRunner.reqs))
	}
	if len(mainRunner.reqs) != 1 {
		t.Fatalf("main calls = %d, want 1", len(mainRunner.reqs))
	}
	input := mainRunner.reqs[0].Request.Input
	if len(input) != 3 {
		t.Fatalf("main input = %#v, want message, custom call and custom output", input)
	}
	output, ok := input[2].(canon.CustomToolOutput)
	if !ok || output.CallID != "call_custom_1" || output.Output != "applied" || output.Content != nil {
		t.Fatalf("custom output = %#v, want original string output and nil content", input[2])
	}
	contents := mainRunner.reqs[0].Request.Input[0].(canon.Message).Content
	text, ok := contents[1].(canon.TextContent)
	if !ok || !strings.HasPrefix(text.Text, "<image path=\"attachment://image-") || !strings.HasSuffix(text.Text, ".png\">\na red square\n</image>") {
		t.Fatalf("main content = %#v, want sidecar description", contents[1])
	}
}
func TestVisionSidecarSkippedForVisionMainModel(t *testing.T) {
	sidecarRunner := &recordingRunner{runner: &fakeRunner{}}
	mainRunner := &recordingRunner{runner: &fakeRunner{scripts: []fakeScript{{events: []canon.Event{
		canon.TurnFinished{Status: canon.Completed()},
	}}}}}
	plans := map[canon.ModelID]routing.Plan{
		"p1/vision-model": {Targets: []provider.Target{{Provider: "p1", Model: "vision-model", ImageInput: true}}},
		"p2/vision-model": {Targets: []provider.Target{{Provider: "p2", Model: "vision-model", ImageInput: true}}},
	}
	h := newTestServer(t, nil, plans, func(reg *provider.Registry) {
		if err := reg.Register("p1", sidecarRunner); err != nil {
			t.Fatal(err)
		}
		if err := reg.Register("p2", mainRunner); err != nil {
			t.Fatal(err)
		}
	})
	setConfig(t, h, testVisionSidecarDoc())
	img := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	body := fmt.Sprintf(`{"model":"p2/vision-model","stream":false,"messages":[{"role":"user","content":[{"type":"text","text":"read"},{"type":"image_url","image_url":{"url":"data:image/png;base64,%s"}}]}]}`, img)
	rec := postJSON(t, h, "/v1/chat/completions", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(sidecarRunner.reqs) != 0 {
		t.Fatalf("sidecar calls = %d, want 0", len(sidecarRunner.reqs))
	}
	if len(mainRunner.reqs) != 1 {
		t.Fatalf("main calls = %d, want 1", len(mainRunner.reqs))
	}
	if _, ok := mainRunner.reqs[0].Request.Input[0].(canon.Message).Content[1].(canon.ImageContent); !ok {
		t.Fatal("main request lost original image")
	}
}

func TestVisionSidecarTurnFailsOpenPerImage(t *testing.T) {
	visionRunner := &recordingRunner{runner: &fakeRunner{scripts: []fakeScript{{err: errors.New("vision upstream down")}}}}
	mainRunner := &recordingRunner{runner: &fakeRunner{scripts: []fakeScript{{events: []canon.Event{canon.TurnFinished{Status: canon.Completed()}}}}}}
	plans := map[canon.ModelID]routing.Plan{
		"p1/vision-model": {Targets: []provider.Target{{Provider: "p1", Model: "vision-model", ImageInput: true}}},
		"main/text-model": {Targets: []provider.Target{{Provider: "p2", Model: "text-model"}}},
	}
	h := newTestServer(t, nil, plans, func(reg *provider.Registry) {
		if err := reg.Register("p1", visionRunner); err != nil {
			t.Fatal(err)
		}
		if err := reg.Register("p2", mainRunner); err != nil {
			t.Fatal(err)
		}
	})
	setConfig(t, h, testVisionSidecarDoc())
	img := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	body := fmt.Sprintf(`{"model":"main/text-model","stream":false,"messages":[{"role":"user","content":[{"type":"text","text":"read"},{"type":"image_url","image_url":{"url":"data:image/png;base64,%s"}}]}]}`, img)
	rec := postJSON(t, h, "/v1/chat/completions", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(mainRunner.reqs) != 1 {
		t.Fatalf("main calls = %d, want 1", len(mainRunner.reqs))
	}
	contents := mainRunner.reqs[0].Request.Input[0].(canon.Message).Content
	text, ok := contents[1].(canon.TextContent)
	if !ok || !strings.Contains(text.Text, "Image description unavailable") {
		t.Fatalf("main content = %#v, want unavailable note", contents[1])
	}
}

func TestVisionSidecarEmptyDescriptionFallsBackToNote(t *testing.T) {
	visionRunner := &recordingRunner{runner: &fakeRunner{scripts: []fakeScript{{events: []canon.Event{
		canon.TurnFinished{Status: canon.Completed()},
	}}}}}
	mainRunner := &recordingRunner{runner: &fakeRunner{scripts: []fakeScript{{events: []canon.Event{
		canon.TurnFinished{Status: canon.Completed()},
	}}}}}
	plans := map[canon.ModelID]routing.Plan{
		"p1/vision-model": {Targets: []provider.Target{{Provider: "p1", Model: "vision-model", ImageInput: true}}},
		"main/text-model": {Targets: []provider.Target{{Provider: "p2", Model: "text-model"}}},
	}
	h := newTestServer(t, nil, plans, func(reg *provider.Registry) {
		if err := reg.Register("p1", visionRunner); err != nil {
			t.Fatal(err)
		}
		if err := reg.Register("p2", mainRunner); err != nil {
			t.Fatal(err)
		}
	})
	setConfig(t, h, testVisionSidecarDoc())
	img := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	body := fmt.Sprintf(`{"model":"main/text-model","stream":false,"messages":[{"role":"user","content":[{"type":"text","text":"read"},{"type":"image_url","image_url":{"url":"data:image/png;base64,%s"}}]}]}`, img)
	rec := postJSON(t, h, "/v1/chat/completions", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	contents := mainRunner.reqs[0].Request.Input[0].(canon.Message).Content
	text, ok := contents[1].(canon.TextContent)
	if !ok || !strings.Contains(text.Text, "Image description unavailable") {
		t.Fatalf("main content = %#v, want unavailable note", contents[1])
	}
}

func TestApplyImageDescriptionsIsContentAddressed(t *testing.T) {
	img := canon.ImageContent{MIMEType: "image/png", Data: []byte{7}}
	req := canon.Request{Input: []canon.Item{canon.Message{Content: []canon.Content{img, img}}}}
	out := applyImageDescriptions(req, sequence("first", "second"))
	m := out.Input[0].(canon.Message)
	first := m.Content[0].(canon.TextContent).Text
	second := m.Content[1].(canon.TextContent).Text
	if first == second {
		t.Fatalf("descriptions collapsed: %q", first)
	}
	cut := func(block string) string {
		start := strings.Index(block, `path="`) + len(`path="`)
		end := strings.Index(block[start:], `"`)
		return block[start : start+end]
	}
	firstRef := cut(first)
	secondRef := cut(second)
	if firstRef != secondRef {
		t.Fatalf("image refs = %q and %q, want identical", firstRef, secondRef)
	}
}

func setConfig(t *testing.T, h *harness, doc config.Document) {
	t.Helper()
	snap := h.cfg.Get()
	if _, err := h.cfg.Update(doc, snap.Generation); err != nil {
		t.Fatalf("config update: %v", err)
	}
}

type staticConfig struct{ get func() config.Document }

func (c staticConfig) Get() config.Snapshot { return config.Snapshot{Config: c.get()} }

func TestVisionSidecarRunsForMixedVisionTextPlan(t *testing.T) {
	visionRunner := &recordingRunner{runner: &fakeRunner{scripts: []fakeScript{{events: []canon.Event{
		visionSidecarAssistantEvent("a blue circle"),
		canon.TurnFinished{Status: canon.Completed()},
	}}}}}
	mainRunner := &recordingRunner{runner: &fakeRunner{scripts: []fakeScript{{events: []canon.Event{
		canon.TurnFinished{Status: canon.Completed()},
	}}}}}
	plans := map[canon.ModelID]routing.Plan{
		"p1/vision-model": {Targets: []provider.Target{{Provider: "p1", Model: "vision-model", ImageInput: true}}},
		"main/mixed": {Targets: []provider.Target{
			{Provider: "p2", Model: "text-model"},
			{Provider: "p3", Model: "vision-model", ImageInput: true},
		}},
	}
	h := newTestServer(t, nil, plans, func(reg *provider.Registry) {
		if err := reg.Register("p1", visionRunner); err != nil {
			t.Fatal(err)
		}
		if err := reg.Register("p2", mainRunner); err != nil {
			t.Fatal(err)
		}
	})
	setConfig(t, h, testVisionSidecarDoc())
	img := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	body := fmt.Sprintf(`{"model":"main/mixed","stream":false,"messages":[{"role":"user","content":[{"type":"text","text":"read"},{"type":"image_url","image_url":{"url":"data:image/png;base64,%s"}}]}]}`, img)
	rec := postJSON(t, h, "/v1/chat/completions", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(visionRunner.reqs) != 1 {
		t.Fatalf("vision calls = %d, want 1", len(visionRunner.reqs))
	}
	contents := mainRunner.reqs[0].Request.Input[0].(canon.Message).Content
	text, ok := contents[1].(canon.TextContent)
	if !ok || !strings.Contains(text.Text, "a blue circle") {
		t.Fatalf("main content = %#v, want sidecar description", contents[1])
	}
}

func TestVisionSidecarDescribesHistoryOnceAcrossTurns(t *testing.T) {
	visionRunner := &recordingRunner{runner: &fakeRunner{scripts: []fakeScript{{events: []canon.Event{
		visionSidecarAssistantEvent("a red square"),
		canon.TurnFinished{Status: canon.Completed()},
	}}}}}
	done := fakeScript{events: []canon.Event{canon.TurnFinished{Status: canon.Completed()}}}
	mainRunner := &recordingRunner{runner: &fakeRunner{scripts: []fakeScript{done, done}}}
	plans := map[canon.ModelID]routing.Plan{
		"p1/vision-model": {Targets: []provider.Target{{Provider: "p1", Model: "vision-model", ImageInput: true}}},
		"main/text-model": {Targets: []provider.Target{{Provider: "p2", Model: "text-model"}}},
	}
	h := newTestServer(t, nil, plans, func(reg *provider.Registry) {
		if err := reg.Register("p1", visionRunner); err != nil {
			t.Fatal(err)
		}
		if err := reg.Register("p2", mainRunner); err != nil {
			t.Fatal(err)
		}
	})
	setConfig(t, h, testVisionSidecarDoc())
	img := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	body := fmt.Sprintf(`{"model":"main/text-model","stream":false,"messages":[{"role":"user","content":[{"type":"text","text":"read"},{"type":"image_url","image_url":{"url":"data:image/png;base64,%s"}}]}]}`, img)
	for turn := range 2 {
		rec := postJSON(t, h, "/v1/chat/completions", body)
		if rec.Code != http.StatusOK {
			t.Fatalf("turn %d status = %d, body = %s", turn, rec.Code, rec.Body.String())
		}
		contents := mainRunner.reqs[turn].Request.Input[0].(canon.Message).Content
		if text, ok := contents[1].(canon.TextContent); !ok || !strings.Contains(text.Text, "a red square") {
			t.Fatalf("turn %d content = %#v, want cached description", turn, contents[1])
		}
	}
	if len(visionRunner.reqs) != 1 {
		t.Fatalf("vision calls = %d, want 1", len(visionRunner.reqs))
	}
}
