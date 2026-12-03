package server

import (
	"net/http"
	"testing"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/config"
	"github.com/deLiseLINO/prism/internal/provider"
	"github.com/deLiseLINO/prism/internal/routing"
)

// Prism prepares OpenAI-protocol requests for implicit caching and leaves
// Messages requests to the client; Messages targets place the marks.
func TestPromptCachePreparedForOpenAIProtocols(t *testing.T) {
	finished := fakeScript{events: []canon.Event{canon.TurnFinished{Status: canon.Completed()}}}
	runner := &recordingRunner{runner: &fakeRunner{scripts: []fakeScript{finished, finished, finished, finished}}}
	h := newTestServer(t, nil, map[canon.ModelID]routing.Plan{"p1/m1": singlePlan("p1")}, func(reg *provider.Registry) {
		if err := reg.Register("p1", runner); err != nil {
			t.Fatal(err)
		}
	})
	send := func(path, body string) canon.Request {
		t.Helper()
		rec := postJSON(t, h, path, body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d body %s", path, rec.Code, rec.Body.String())
		}
		return runner.reqs[len(runner.reqs)-1].Request
	}
	if req := send("/v1/chat/completions", `{"model":"p1/m1","messages":[{"role":"user","content":"hi"}]}`); !req.PromptCache.Implicit {
		t.Fatal("chat request not prepared for implicit caching")
	}
	req := send("/v1/responses", `{"model":"p1/m1","prompt_cache_options":{"mode":"explicit","ttl":"12h"},"input":[{"role":"user","content":[{"type":"input_text","text":"hi","prompt_cache_breakpoint":{"mode":"explicit"}}]}]}`)
	if req.PromptCache.Implicit || req.Input[0].(canon.Message).Content[0].(canon.TextContent).Cache != canon.Cache1h {
		t.Fatalf("explicit responses request = %+v, want the client's mark at 1h and no implicit caching", req)
	}
	if req := send("/v1/messages", `{"model":"p1/m1","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`); req.PromptCache.Implicit {
		t.Fatal("messages request prepared for implicit caching")
	}
}

func TestPromptCacheOptionsRejectUnsupportedValues(t *testing.T) {
	h := newTestServer(t, nil, map[canon.ModelID]routing.Plan{"p1/m1": singlePlan("p1")}, nil)
	for _, tc := range []struct{ path, body string }{
		{"/v1/chat/completions", `{"model":"p1/m1","prompt_cache_options":{"mode":"always"},"messages":[{"role":"user","content":"hi"}]}`},
		{"/v1/chat/completions", `{"model":"p1/m1","messages":[{"role":"user","content":[{"type":"text","text":"hi","prompt_cache_breakpoint":{"mode":"explicit","ttl":"1d"}}]}]}`},
		{"/v1/responses", `{"model":"p1/m1","prompt_cache_options":{"ttl":"5m"},"input":"hi"}`},
	} {
		if rec := postJSON(t, h, tc.path, tc.body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s %s: status = %d, want 400", tc.path, tc.body, rec.Code)
		}
	}
}

// autoPromptCache resolves per provider, with the document's value as the default.
func TestPlannerResolvesAutoPromptCachePerProvider(t *testing.T) {
	doc := policyDoc()
	p3 := config.Provider{Wire: config.WireOpenAIResponses, BaseURL: "http://example.invalid", Models: []string{"m1"}, AutoPromptCache: new(false)}
	doc.Providers["p3"] = p3
	h := newTestServer(t, nil, nil, nil)
	setConfig(t, h, doc)
	planner := NewConfigPlanner(h.cfg)
	on, _ := planner.Plan("p1/m1")
	off, _ := planner.Plan("p3/m1")
	if !on.Targets[0].AutoPromptCache || off.Targets[0].AutoPromptCache {
		t.Fatalf("p1 = %t, p3 = %t; want the default on and p3's own setting off", on.Targets[0].AutoPromptCache, off.Targets[0].AutoPromptCache)
	}

	doc.AutoPromptCache = new(false)
	p3.AutoPromptCache = new(true)
	doc.Providers["p3"] = p3
	setConfig(t, h, doc)
	on, _ = planner.Plan("p3/m1")
	off, _ = planner.Plan("p1/m1")
	if !on.Targets[0].AutoPromptCache || off.Targets[0].AutoPromptCache {
		t.Fatalf("p3 = %t, p1 = %t; want p3's own setting on and the default off", on.Targets[0].AutoPromptCache, off.Targets[0].AutoPromptCache)
	}
}
