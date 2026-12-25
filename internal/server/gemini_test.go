package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/config"
	"github.com/deLiseLINO/prism/internal/provider"
	"github.com/deLiseLINO/prism/internal/routing"
)

// geminiRunner answers with a script and keeps the requests it got.
type geminiRunner struct {
	fakeRunner
	requests []canon.Request
}

func (r *geminiRunner) Run(ctx context.Context, req provider.RunRequest, sink provider.Sink) error {
	r.requests = append(r.requests, req.Request)
	return r.fakeRunner.Run(ctx, req, sink)
}

func geminiServer(t *testing.T, scripts ...fakeScript) (*harness, *geminiRunner) {
	t.Helper()
	runner := &geminiRunner{fakeRunner: fakeRunner{scripts: scripts}}
	plan := singlePlan("p1")
	plan.Targets[0].ImageInput = true
	h := newTestServer(t, nil, map[canon.ModelID]routing.Plan{"p1/vendor/model": plan}, func(reg *provider.Registry) {
		if err := reg.Register("p1", runner); err != nil {
			t.Fatal(err)
		}
	})
	return h, runner
}

type geminiReply struct {
	Candidates []struct {
		Content struct {
			Role  string            `json:"role"`
			Parts []json.RawMessage `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
	UsageMetadata map[string]int64 `json:"usageMetadata"`
	Error         *struct {
		Code   int    `json:"code"`
		Status string `json:"status"`
	} `json:"error"`
}

func geminiChunks(t *testing.T, rec *httptest.ResponseRecorder) []geminiReply {
	t.Helper()
	var out []geminiReply
	for _, line := range strings.Split(rec.Body.String(), "\n\n") {
		if line == "" {
			continue
		}
		var r geminiReply
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &r); err != nil {
			t.Fatalf("chunk %q: %v", line, err)
		}
		out = append(out, r)
	}
	return out
}

// A tool turn has to survive a client that returns the signature but not the
// call id, and that sends an image inside the function response.
func TestGeminiToolTurnRoundTrip(t *testing.T) {
	call := canon.FunctionCall{ID: "i2", CallID: "toolu_1", Name: "read_file", State: canon.OpaqueRef{Store: "gemini", Key: "upstream-signature"}}
	done := call
	done.Arguments = []byte(`{"Path":"/w/pic.png"}`)
	h, runner := geminiServer(t,
		fakeScript{events: []canon.Event{
			canon.ItemStarted{Item: canon.ReasoningItem{ID: "i1"}},
			canon.ReasoningDelta{ItemID: "i1", Text: "hmm"},
			canon.ItemFinished{Item: canon.ReasoningItem{ID: "i1", Content: "hmm"}},
			canon.ItemStarted{Item: call},
			canon.ToolArgumentsDelta{ItemID: "i2", Bytes: []byte(`{"Path":`)},
			canon.ToolArgumentsDelta{ItemID: "i2", Bytes: []byte(`"/w/pic.png"}`)},
			canon.ItemFinished{Item: done},
			canon.TurnFinished{Status: canon.Completed(), Usage: canon.Usage{InputTokens: 100, CachedInputTokens: 40, OutputTokens: 12, ReasoningTokens: 7, TotalTokens: 112}},
		}},
		fakeScript{events: []canon.Event{
			canon.ItemStarted{Item: messageAssistant("m1", "")},
			canon.TextDelta{ItemID: "m1", Text: "It says "},
			canon.ItemFinished{Item: messageAssistant("m1", "It says 7391")},
			canon.TurnFinished{Status: canon.Completed()},
		}},
	)
	const path = "/v1beta/models/p1/vendor/model@effort-high:streamGenerateContent?alt=sse"
	const tools = `"tools":[{"functionDeclarations":[{"name":"read_file","parameters":{"type":"OBJECT","properties":{"Path":{"type":"STRING","minLength":"1"}},"required":["Path"]}}]}]`
	const settings = `"generationConfig":{"maxOutputTokens":32000,"thinkingConfig":{"includeThoughts":true,"thinkingBudget":1024}},"labels":{"cascade_id":"c1"}`
	rec := postJSON(t, h, path, `{"systemInstruction":{"role":"user","parts":[{"text":"rules"}]},"contents":[{"role":"user","parts":[{"text":"look"}]}],`+tools+`,`+settings+`}`)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status %d, headers %v, body %s", rec.Code, rec.Header(), rec.Body)
	}
	chunks := geminiChunks(t, rec)
	if len(chunks) != 3 {
		t.Fatalf("chunks: %s", rec.Body)
	}
	if string(chunks[0].Candidates[0].Content.Parts[0]) != `{"text":"hmm","thought":true}` {
		t.Errorf("thought = %s", chunks[0].Candidates[0].Content.Parts[0])
	}
	last := chunks[2]
	if last.Candidates[0].FinishReason != "STOP" || !reflect.DeepEqual(last.UsageMetadata, map[string]int64{
		"promptTokenCount": 100, "cachedContentTokenCount": 40, "candidatesTokenCount": 5, "thoughtsTokenCount": 7, "totalTokenCount": 112,
	}) {
		t.Errorf("last chunk %+v", last)
	}
	first := runner.requests[0]
	if first.Reasoning.Effort != canon.EffortHigh || first.MaxOutputTokens != 32000 {
		t.Errorf("request %+v", first)
	}
	if got := string(first.Tools[0].(canon.FunctionTool).Parameters); got != `{"properties":{"Path":{"minLength":1,"type":"string"}},"required":["Path"],"type":"object"}` {
		t.Errorf("schema = %s", got)
	}

	var part map[string]json.RawMessage
	if err := json.Unmarshal(chunks[1].Candidates[0].Content.Parts[0], &part); err != nil {
		t.Fatal(err)
	}
	var fc map[string]json.RawMessage
	if err := json.Unmarshal(part["functionCall"], &fc); err != nil {
		t.Fatal(err)
	}
	if string(fc["args"]) != `{"Path":"/w/pic.png"}` {
		t.Errorf("args = %s", fc["args"])
	}
	delete(fc, "id")
	echoed, _ := json.Marshal(map[string]any{"functionCall": fc, "thoughtSignature": part["thoughtSignature"]})
	rec = postJSON(t, h, path, `{"contents":[{"role":"user","parts":[{"text":"look"}]},{"role":"model","parts":[`+string(echoed)+`]},`+
		`{"role":"user","parts":[{"functionResponse":{"name":"read_file","response":{"output":"image"},"parts":[{"inlineData":{"mimeType":"image/png","data":"AQID"}}]}}]}],`+tools+`}`)
	if rec.Code != http.StatusOK || strings.Count(rec.Body.String(), "7391") != 1 {
		t.Fatalf("second turn %d %s", rec.Code, rec.Body)
	}
	input := runner.requests[1].Input
	want := []canon.Item{
		canon.FunctionCall{CallID: "toolu_1", Name: "read_file", Arguments: []byte(`{"Path":"/w/pic.png"}`), State: call.State},
		canon.FunctionOutput{CallID: "toolu_1", Output: []canon.Content{canon.TextContent{Text: "image"}, canon.ImageContent{MIMEType: "image/png", Data: []byte{1, 2, 3}}}},
	}
	if len(input) != 3 || !reflect.DeepEqual(input[1:], want) {
		t.Errorf("input = %+v", input)
	}
}

// Calls without ids or our signature are paired with results by name and order.
func TestGeminiPairsParallelResultsWithoutIDs(t *testing.T) {
	h, runner := geminiServer(t, fakeScript{events: []canon.Event{canon.TurnFinished{Status: canon.Completed()}}})
	postJSON(t, h, "/v1beta/models/p1/vendor/model:generateContent", `{"contents":[{"role":"model","parts":[
		{"functionCall":{"name":"a","args":{"n":1}}},{"text":"two reads"},{"functionCall":{"name":"b"}},{"functionCall":{"name":"a","args":{"n":2}}}]},
		{"role":"user","parts":[{"functionResponse":{"name":"b","response":{"error":"denied"}}},{"text":"note"},
		{"functionResponse":{"name":"a","response":{"output":"first"}}},{"functionResponse":{"name":"a","response":{"x":1,"y":2}}}]}]}`)
	var got []string
	calls := map[canon.CallID]string{}
	for _, item := range runner.requests[0].Input {
		switch it := item.(type) {
		case canon.Message:
			got = append(got, it.Content[0].(canon.TextContent).Text)
		case canon.FunctionCall:
			calls[it.CallID] = string(it.Name) + string(it.Arguments)
			got = append(got, "call")
		case canon.FunctionOutput:
			got = append(got, calls[it.CallID]+"="+it.Output[0].(canon.TextContent).Text)
		}
	}
	want := []string{"two reads", "call", "call", "call", `b{}=Error: denied`, `a{"n":1}=first`, `a{"n":2}={"x":1,"y":2}`, "note"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
}

func TestGeminiAggregateJoinsText(t *testing.T) {
	h, _ := geminiServer(t, fakeScript{events: []canon.Event{
		canon.ItemStarted{Item: messageAssistant("m1", "")},
		canon.TextDelta{ItemID: "m1", Text: "a"},
		canon.TextDelta{ItemID: "m1", Text: "b"},
		canon.ItemFinished{Item: messageAssistant("m1", "ab")},
		canon.TurnFinished{Status: canon.Incomplete(canon.IncompleteMaxOutputTokens)},
	}})
	rec := postJSON(t, h, "/v1beta/models/p1/vendor/model:generateContent", `{"contents":[{"parts":[{"text":"hi"}]}]}`)
	reply := geminiChunks(t, rec)[0]
	if rec.Code != http.StatusOK || len(reply.Candidates[0].Content.Parts) != 1 || string(reply.Candidates[0].Content.Parts[0]) != `{"text":"ab"}` || reply.Candidates[0].FinishReason != "MAX_TOKENS" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestGeminiErrorsUseHTTPStatusBeforeOutput(t *testing.T) {
	h, _ := geminiServer(t, fakeScript{err: provider.RunError{Kind: provider.TerminalOmitted, Class: provider.ClassInvalidRequest, Cause: context.Canceled}})
	const hi = `{"contents":[{"parts":[{"text":"hi"}]}]}`
	for _, tc := range []struct {
		name, path, body string
		code             int
	}{
		{"unknown model", "/v1beta/models/p1/other:streamGenerateContent?alt=sse", hi, http.StatusNotFound},
		{"upstream refusal", "/v1beta/models/p1/vendor/model:streamGenerateContent?alt=sse", hi, http.StatusBadRequest},
		{"unknown method", "/v1beta/models/p1/vendor/model:embedContent", hi, http.StatusBadRequest},
		{"no contents", "/v1beta/models/p1/vendor/model:generateContent", `{}`, http.StatusBadRequest},
		{"hosted tool", "/v1beta/models/p1/vendor/model:generateContent", `{"contents":[{"parts":[{"text":"hi"}]}],"tools":[{"googleSearch":{}}]}`, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := postJSON(t, h, tc.path, tc.body)
			reply := geminiChunks(t, rec)[0]
			if rec.Code != tc.code || reply.Error == nil || reply.Error.Code != tc.code || reply.Error.Status == "" || rec.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("status %d %v body %s", rec.Code, rec.Header(), rec.Body)
			}
		})
	}
}

func TestGeminiModelListNamesEveryChatModel(t *testing.T) {
	h, _ := geminiServer(t)
	snap := h.cfg.Get()
	d := snap.Config
	d.Providers = map[string]config.Provider{
		"router": {Wire: config.WireOpenAIChat, BaseURL: "http://localhost", Models: []string{"on", "off"}, DisabledModels: []string{"off"}},
	}
	d.Routes, d.Aliases, d.Combos = nil, map[string]string{"fast": "router/on", "gone": "router/off"}, nil
	_, err := h.cfg.Update(d, snap.Generation)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/v1beta/models?pageSize=1000", nil)
	req.RemoteAddr = "127.0.0.1:1"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var list geminiModelsWire
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range list.Models {
		names = append(names, m.Name)
	}
	if strings.Join(names, ",") != "models/fast,models/router/on" {
		t.Errorf("names = %v", names)
	}
}
