package gemini_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/deLiseLINO/prism/internal/account"
	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/provider"
	"github.com/deLiseLINO/prism/internal/providers/gemini"
	"github.com/deLiseLINO/prism/internal/reasonenv"
)

const testSignature = "CiQBjz1rX3NpZ25hdHVyZS1mb3ItYS10ZXN0LWNhbGw="

type upstream struct {
	mu      sync.Mutex
	bodies  []map[string]any
	headers []http.Header
	paths   []string
	respond func(n int, w http.ResponseWriter)
}

func (u *upstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	u.mu.Lock()
	n := len(u.bodies)
	u.bodies = append(u.bodies, body)
	u.headers = append(u.headers, r.Header.Clone())
	u.paths = append(u.paths, r.URL.RequestURI())
	u.mu.Unlock()
	u.respond(n, w)
}

func sse(body string) func(int, http.ResponseWriter) {
	return func(_ int, w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, body)
	}
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

type collector struct{ events []canon.Event }

func (c *collector) Emit(ev canon.Event) error {
	c.events = append(c.events, ev)
	return nil
}

func newRunner(t *testing.T, up *upstream) (*gemini.Runner, string) {
	t.Helper()
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	resolve := func(context.Context, provider.Target, account.Lease) (string, error) { return "test-key", nil }
	return gemini.New(resolve, srv.Client()), srv.URL + "/v1beta"
}

func run(t *testing.T, r *gemini.Runner, base string, req canon.Request) (*collector, error) {
	t.Helper()
	sink := &collector{}
	err := r.Run(context.Background(), provider.RunRequest{
		Target:  provider.Target{Provider: "g", Wire: provider.WireGoogle, BaseURL: base, APIKeyRef: "key", Model: req.Model},
		Request: req,
	}, sink)
	return sink, err
}

func userTurn(text string) canon.Request {
	return canon.Request{
		Model:  "gemini-test",
		Stream: true,
		Input:  []canon.Item{canon.Message{Role: canon.RoleUser, Content: []canon.Content{canon.TextContent{Text: text}}}},
		Tools: []canon.Tool{
			canon.FunctionTool{Name: "edit", Parameters: []byte(`{"type":"object"}`)},
			canon.FunctionTool{Name: "write", Parameters: []byte(`{"type":"object"}`)},
			canon.FunctionTool{Name: "todo", Parameters: []byte(`{"type":"object"}`)},
		},
	}
}

func TestVerbosityLeavesTheRequestUnchanged(t *testing.T) {
	req := userTurn("hi")
	plain, err := gemini.BuildRequest(req, "", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	req.Text.Verbosity = canon.VerbosityHigh
	hinted, err := gemini.BuildRequest(req, "", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(hinted, plain) {
		t.Fatalf("request = %+v, want %+v", hinted, plain)
	}
}

type streamedCall struct {
	name   string
	callID canon.CallID
	deltas []string
	final  canon.FunctionCall
}

func calls(t *testing.T, events []canon.Event) []*streamedCall {
	t.Helper()
	var out []*streamedCall
	byID := map[canon.ItemID]*streamedCall{}
	for _, ev := range events {
		switch e := ev.(type) {
		case canon.ItemStarted:
			if call, ok := e.Item.(canon.FunctionCall); ok {
				c := &streamedCall{name: string(call.Name), callID: call.CallID}
				byID[call.ID] = c
				out = append(out, c)
			}
		case canon.ToolArgumentsDelta:
			byID[e.ItemID].deltas = append(byID[e.ItemID].deltas, string(e.Bytes))
		case canon.ItemFinished:
			if call, ok := e.Item.(canon.FunctionCall); ok {
				byID[call.ID].final = call
			}
		}
	}
	return out
}

func decode(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("not JSON: %v: %s", err, s)
	}
	return v
}

func TestStreamedCallArgumentsArriveInPiecesAndAssembleExactly(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		want    []struct{ name, id, args string }
	}{
		{"streamed-calls.sse", []struct{ name, id, args string }{
			{"todo", "SG986ERH", `{"items":[
				{"content":"Review project requirements","note":null,"priority":1,"status":"pending","urgent":true},
				{"content":"Update documentation","note":null,"priority":2,"status":"in_progress","urgent":false},
				{"content":"Run unit tests","note":null,"priority":3,"status":"pending","urgent":false}]}`},
			{"write", "rMr6USgc", `{"content":"Line 1\nLine 2\nLine 3\nLine 4\nLine 5\n","path":"/tmp/y.txt"}`},
		}},
		{"streamed-nested-calls.sse", []struct{ name, id, args string }{
			{"edit", "MU8gqflV", `{"edits":[
				{"new":"const msg = \"Hello \\\"World\\\"\\nLine 2\\\\end\";\nconsole.log(msg);","old":"const msg = \"Hello\\nWorld\";\nconsole.log(msg);"},
				{"new":"function getPath() {\n  return \"C:\\\\Users\\\\admin\\\\'docs'\";\n}","old":"function getPath() {\n  return 'C:\\\\Users\\\\test';\n}"},
				{"new":"const re = /[\\w\\s\\\\\"]+/g;\nconst str = \"abc \\\"123\\\" \\\\\";","old":"const re = /\\d+/g;\nconst str = '123';"}],
				"opts":{"dry":true,"tags":["a","b"]},"path":"/tmp/g.js"}`},
			{"write", "7ENbh5g7", `{"content":"# Notes\nLine 2\nLine 3\nLine 4\nLine 5\nLine 6\nLine 7\nLine 8\nLine 9\nLine 10","path":"/tmp/n.md"}`},
		}},
	} {
		for _, framing := range []string{"sse", "json-lines"} {
			t.Run(tc.fixture+"/"+framing, func(t *testing.T) {
				stream := fixture(t, tc.fixture)
				if framing == "json-lines" {
					// The way one console gateway streams: a bare JSON response per line.
					stream = strings.ReplaceAll(strings.ReplaceAll(stream, "data: ", ""), "\n\n", "\n")
				}
				up := &upstream{respond: sse(stream)}
				r, base := newRunner(t, up)
				sink, err := run(t, r, base, userTurn("go"))
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := sink.events[len(sink.events)-1].(canon.TurnFinished); !ok {
					t.Fatalf("last event = %#v", sink.events[len(sink.events)-1])
				}
				got := calls(t, sink.events)
				if len(got) != len(tc.want) {
					t.Fatalf("calls = %d, want %d", len(got), len(tc.want))
				}
				for i, want := range tc.want {
					c := got[i]
					if c.name != want.name || string(c.callID) != want.id {
						t.Fatalf("call %d = %s %s", i, c.name, c.callID)
					}
					if len(c.deltas) < 3 {
						t.Fatalf("call %d arrived in %d pieces, want it streamed", i, len(c.deltas))
					}
					joined := strings.Join(c.deltas, "")
					if joined != string(c.final.Arguments) {
						t.Fatalf("call %d deltas %s != final %s", i, joined, c.final.Arguments)
					}
					if !reflect.DeepEqual(decode(t, joined), decode(t, want.args)) {
						t.Fatalf("call %d args = %s", i, joined)
					}
				}
				if got[0].final.State.Key != testSignature {
					t.Fatalf("first call signature = %+v", got[0].final.State)
				}
				body := up.bodies[0]
				fcc := body["toolConfig"].(map[string]any)["functionCallingConfig"].(map[string]any)
				if fcc["streamFunctionCallArguments"] != true {
					t.Fatalf("toolConfig = %v", body["toolConfig"])
				}
				if up.headers[0].Get("x-goog-api-key") != "test-key" || up.paths[0] != "/v1beta/models/gemini-test:streamGenerateContent?alt=sse" {
					t.Fatalf("request %s %v", up.paths[0], up.headers[0])
				}
			})
		}
	}
}

func TestStreamedArgumentsOutOfOrderFailTheTurn(t *testing.T) {
	frames := []string{
		`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"write","id":"c1","willContinue":true}}]}}]}`,
		`{"candidates":[{"content":{"parts":[{"functionCall":{"partialArgs":[{"jsonPath":"$.path","stringValue":"a"}],"willContinue":true}}]}}]}`,
		`{"candidates":[{"content":{"parts":[{"functionCall":{"partialArgs":[{"jsonPath":"$.content","stringValue":"x"}],"willContinue":true}}]}}]}`,
		`{"candidates":[{"content":{"parts":[{"functionCall":{"partialArgs":[{"jsonPath":"$.path","stringValue":"b"}]}}]}}]}`,
		`{"candidates":[{"content":{"parts":[{"text":""}]},"finishReason":"STOP"}]}`,
	}
	up := &upstream{respond: sse("data: " + strings.Join(frames, "\n\ndata: ") + "\n\n")}
	r, base := newRunner(t, up)
	sink, err := run(t, r, base, userTurn("go"))
	failed, ok := sink.events[len(sink.events)-1].(canon.TurnFailed)
	if !ok || failed.Failure.Reason != canon.FailToolArgsMalformed || err == nil {
		t.Fatalf("err = %v last = %#v", err, sink.events[len(sink.events)-1])
	}
}

func TestCallCutBeforeTheTurnEndsFailsTheTurn(t *testing.T) {
	frames := []string{
		`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"write","id":"c1","willContinue":true}}]}}]}`,
		`{"candidates":[{"content":{"parts":[{"functionCall":{"partialArgs":[{"jsonPath":"$.content","stringValue":"half a file","willContinue":true}],"willContinue":true}}]}}]}`,
	}
	up := &upstream{respond: sse("data: " + strings.Join(frames, "\n\ndata: ") + "\n\n")}
	r, base := newRunner(t, up)
	sink, err := run(t, r, base, userTurn("go"))
	for _, ev := range sink.events {
		if f, ok := ev.(canon.ItemFinished); ok {
			if _, isCall := f.Item.(canon.FunctionCall); isCall {
				t.Fatalf("a cut call must not finish: %#v", f)
			}
		}
	}
	if _, ok := sink.events[len(sink.events)-1].(canon.TurnFailed); !ok || err == nil {
		t.Fatalf("err = %v last = %#v", err, sink.events[len(sink.events)-1])
	}
}

func TestThoughtSignatureComesBackForCallsReplayedWithoutIt(t *testing.T) {
	up := &upstream{respond: func(n int, w http.ResponseWriter) {
		if n == 0 {
			sse(fixture(t, "streamed-calls.sse"))(n, w)
			return
		}
		sse(`data: {"candidates":[{"content":{"parts":[{"text":"done"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1}}`+"\n\n")(n, w)
	}}
	r, base := newRunner(t, up)
	if _, err := run(t, r, base, userTurn("go")); err != nil {
		t.Fatal(err)
	}
	// A Chat Completions client sends the calls back with ids and arguments only.
	next := userTurn("go")
	next.Input = append(next.Input,
		canon.FunctionCall{CallID: "SG986ERH", Name: "todo", Arguments: []byte(`{}`)},
		canon.FunctionCall{CallID: "rMr6USgc", Name: "write", Arguments: []byte(`{}`)},
		canon.FunctionOutput{CallID: "SG986ERH", Output: []canon.Content{canon.TextContent{Text: "ok"}}},
		canon.FunctionOutput{CallID: "rMr6USgc", Output: []canon.Content{canon.TextContent{Text: "ok"}}},
		canon.Message{Role: canon.RoleUser, Content: []canon.Content{canon.TextContent{Text: "and now"}}},
		canon.FunctionCall{CallID: "unknown", Name: "write", Arguments: []byte(`{}`)},
		canon.FunctionOutput{CallID: "unknown", Output: []canon.Content{canon.TextContent{Text: "ok"}}},
	)
	if _, err := run(t, r, base, next); err != nil {
		t.Fatal(err)
	}
	var sigs []any
	for _, c := range up.bodies[1]["contents"].([]any) {
		for _, p := range c.(map[string]any)["parts"].([]any) {
			if part := p.(map[string]any); part["functionCall"] != nil {
				sigs = append(sigs, part["thoughtSignature"])
			}
		}
	}
	want := []any{testSignature, nil, gemini.SignatureSentinel}
	if !reflect.DeepEqual(sigs, want) {
		t.Fatalf("signatures = %v, want %v", sigs, want)
	}
}

func TestCustomToolCallSurvivesARoundTrip(t *testing.T) {
	const patch = "*** Begin Patch\n*** Add File: a.txt\n+say \"hi\"\n*** End Patch"
	up := &upstream{respond: sse(strings.Join([]string{
		`data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"apply_patch","id":"c1","willContinue":true},"thoughtSignature":"` + testSignature + `"}]}}]}`,
		`data: {"candidates":[{"content":{"parts":[{"functionCall":{"partialArgs":[{"jsonPath":"$.input","stringValue":"*** Begin Patch\n*** Add File: a.txt\n","willContinue":true}],"willContinue":true}}]}}]}`,
		`data: {"candidates":[{"content":{"parts":[{"functionCall":{"partialArgs":[{"jsonPath":"$.input","stringValue":"+say \"hi\"\n*** End Patch"}]}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1}}`,
	}, "\n\n") + "\n\n")}
	r, base := newRunner(t, up)
	req := userTurn("go")
	req.Tools = []canon.Tool{canon.CustomToolDef{Name: "apply_patch", Description: "edit files"}}
	sink, err := run(t, r, base, req)
	if err != nil {
		t.Fatal(err)
	}
	var call canon.CustomToolCall
	var deltas strings.Builder
	for _, ev := range sink.events {
		switch e := ev.(type) {
		case canon.CustomToolInputDelta:
			deltas.WriteString(e.Text)
		case canon.ItemFinished:
			call = e.Item.(canon.CustomToolCall)
		}
	}
	if call.CallID != "c1" || call.Input != patch || deltas.String() != patch {
		t.Fatalf("call = %+v, deltas = %q", call, deltas.String())
	}

	// The client sends the call back without the thought signature.
	call.State = canon.OpaqueRef{}
	req.Input = append(req.Input, call, canon.CustomToolOutput{CallID: "c1", Output: "Done!"})
	if _, err := run(t, r, base, req); err != nil {
		t.Fatal(err)
	}
	contents := up.bodies[1]["contents"].([]any)
	replayed := contents[1].(map[string]any)["parts"].([]any)[0].(map[string]any)
	if args := replayed["functionCall"].(map[string]any)["args"].(map[string]any); args["input"] != patch || replayed["thoughtSignature"] != testSignature {
		t.Fatalf("replayed call = %v", replayed)
	}
	result := contents[2].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)
	if result["id"] != "c1" || result["response"].(map[string]any)["result"] != "Done!" {
		t.Fatalf("replayed result = %v", result)
	}
}

func TestThoughtSignaturesGoBackOnlyToTheModelThatIssuedThem(t *testing.T) {
	const claudeSignature = "EqoBCkYIBhgCKkCq1v2JQ0m8n3Xr7dUeYt5bLwPzHc9sAoFgKiVjNxTRe4MhDl6uZaWyB0Sp1QfGtCk2OvEnI8rXbJmHdLs3UwYa"
	up := &upstream{respond: sse(`data: {"candidates":[{"content":{"parts":[{"text":"a thought","thought":true,"thoughtSignature":"` + testSignature + `"},{"functionCall":{"name":"todo","id":"c1","args":{}},"thoughtSignature":"` + testSignature + `"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1}}` + "\n\n")}
	r, base := newRunner(t, up)
	first, err := run(t, r, base, userTurn("go"))
	if err != nil {
		t.Fatal(err)
	}
	var issued canon.ReasoningItem
	for _, ev := range first.events {
		if f, ok := ev.(canon.ItemFinished); ok {
			if thought, ok := f.Item.(canon.ReasoningItem); ok {
				issued = thought
			}
		}
	}
	for _, tc := range []struct {
		name    string
		model   canon.ModelID
		thought canon.ReasoningItem
		want    []any
	}{
		{"same model", "gemini-test", issued, []any{testSignature, testSignature}},
		{"another model", "gemini-other", issued, []any{gemini.SignatureSentinel}},
		{"bare signature of another vendor", "gemini-third", canon.ReasoningItem{Content: "a thought", Signature: claudeSignature}, []any{gemini.SignatureSentinel}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := userTurn("go")
			next.Model = tc.model
			next.Input = append(next.Input, tc.thought,
				canon.FunctionCall{CallID: "c1", Name: "todo", Arguments: []byte(`{}`)},
				canon.FunctionOutput{CallID: "c1", Output: []canon.Content{canon.TextContent{Text: "ok"}}},
			)
			if _, err := run(t, r, base, next); err != nil {
				t.Fatal(err)
			}
			var sigs []any
			for _, c := range up.bodies[len(up.bodies)-1]["contents"].([]any) {
				for _, p := range c.(map[string]any)["parts"].([]any) {
					if sig := p.(map[string]any)["thoughtSignature"]; sig != nil {
						sigs = append(sigs, sig)
					}
				}
			}
			if !reflect.DeepEqual(sigs, tc.want) {
				t.Fatalf("signatures = %v, want %v", sigs, tc.want)
			}
		})
	}
}

func TestRefusalsAreReplaySafeForTheNextProvider(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		class  provider.ErrorClass
	}{
		{429, `{"error":{"code":429,"message":"Resource exhausted. Please try again later.","status":"RESOURCE_EXHAUSTED"}}`, provider.ClassRateLimited},
		{503, `{"error":{"code":503,"message":"The model is overloaded. Please try again later.","status":"UNAVAILABLE"}}`, provider.ClassServer},
		{400, `{"error":{"code":400,"message":"The input token count (1200000) exceeds the maximum number of tokens allowed (1048576).","status":"INVALID_ARGUMENT"}}`, provider.ClassContextLength},
	} {
		up := &upstream{respond: func(_ int, w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}}
		r, base := newRunner(t, up)
		sink, err := run(t, r, base, userTurn("go"))
		var re provider.RunError
		if !errors.As(err, &re) || re.Class != tc.class || !re.ReplaySafe || !re.Kind.FailoverAllowed() || len(sink.events) != 0 {
			t.Fatalf("status %d: err = %#v events = %v", tc.status, err, sink.events)
		}
	}
}

func TestEndpointWithoutStreamedArgumentsGetsWholeCalls(t *testing.T) {
	up := &upstream{respond: func(n int, w http.ResponseWriter) {
		if n == 0 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"code":400,"message":"Invalid JSON payload received. Unknown name \"streamFunctionCallArguments\" at 'tool_config.function_calling_config': Cannot find field.","status":"INVALID_ARGUMENT"}}`)
			return
		}
		sse(`data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"write","args":{"path":"a"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1}}`+"\n\n")(n, w)
	}}
	r, base := newRunner(t, up)
	sink, err := run(t, r, base, userTurn("go"))
	if err != nil {
		t.Fatal(err)
	}
	if len(up.bodies) != 2 || up.bodies[1]["toolConfig"] != nil {
		t.Fatalf("retry body = %v", up.bodies[len(up.bodies)-1]["toolConfig"])
	}
	got := calls(t, sink.events)
	if len(got) != 1 || string(got[0].final.Arguments) != `{"path":"a"}` || got[0].callID == "" {
		t.Fatalf("calls = %+v", got)
	}
}

func TestUsageCountsThoughtsAsOutputAndKeepsCache(t *testing.T) {
	up := &upstream{respond: sse(`data: {"candidates":[{"content":{"parts":[{"text":"hm","thought":true},{"text":"hi"}]}}],"usageMetadata":{"promptTokenCount":1000,"cachedContentTokenCount":600,"candidatesTokenCount":2}}` + "\n\n" +
		`data: {"candidates":[{"content":{"parts":[{"text":"!"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1000,"cachedContentTokenCount":600,"candidatesTokenCount":10,"thoughtsTokenCount":5,"totalTokenCount":1015}}` + "\n\n")}
	r, base := newRunner(t, up)
	sink, err := run(t, r, base, userTurn("go"))
	if err != nil {
		t.Fatal(err)
	}
	done := sink.events[len(sink.events)-1].(canon.TurnFinished)
	want := canon.Usage{InputTokens: 1000, CachedInputTokens: 600, OutputTokens: 15, ReasoningTokens: 5, TotalTokens: 1015}
	if done.Usage != want {
		t.Fatalf("usage = %+v, want %+v", done.Usage, want)
	}
}

func TestRequestCarriesEffortHistoryAndInstructionsAsSent(t *testing.T) {
	for _, tc := range []struct {
		effort canon.ReasoningEffort
		want   string
	}{
		{0, `{"includeThoughts":true}`},
		{canon.EffortMinimal, `{"includeThoughts":true,"thinkingLevel":"MINIMAL"}`},
		{canon.EffortMedium, `{"includeThoughts":true,"thinkingLevel":"MEDIUM"}`},
		{canon.EffortXHigh, `{"includeThoughts":true,"thinkingLevel":"XHIGH"}`},
		{canon.EffortMax, `{"includeThoughts":true,"thinkingLevel":"MAX"}`},
		{canon.EffortOff, `{"includeThoughts":false}`},
	} {
		up := &upstream{respond: sse(`data: {"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1}}` + "\n\n")}
		r, base := newRunner(t, up)
		req := userTurn("go")
		req.Reasoning.Effort = tc.effort
		req.Instructions = []canon.Content{canon.TextContent{Text: "system prompt"}}
		req.Input = append(req.Input,
			canon.ReasoningItem{Content: "thinking it over", Signature: reasonenv.EncodeSignature("gemini/g/gemini-test", testSignature, "thinking it over")},
			canon.Message{Role: canon.RoleAssistant, Content: []canon.Content{canon.TextContent{Text: "answer"}}},
			canon.Message{Role: canon.RoleSystem, Content: []canon.Content{canon.TextContent{Text: "reminder"}}},
		)
		if _, err := run(t, r, base, req); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(up.bodies[0])
		var body struct {
			Contents          []gemini.Content        `json:"contents"`
			SystemInstruction gemini.Content          `json:"systemInstruction"`
			GenerationConfig  gemini.GenerationConfig `json:"generationConfig"`
		}
		_ = json.Unmarshal(raw, &body)
		if string(body.GenerationConfig.ThinkingConfig) != tc.want {
			t.Fatalf("effort %d: thinkingConfig = %s", tc.effort, body.GenerationConfig.ThinkingConfig)
		}
		if body.SystemInstruction.Parts[0].Text != "system prompt" {
			t.Fatalf("system = %+v", body.SystemInstruction)
		}
		roles := []string{}
		for _, c := range body.Contents {
			roles = append(roles, c.Role)
		}
		thought := body.Contents[1].Parts[0]
		last := body.Contents[len(body.Contents)-1]
		if !reflect.DeepEqual(roles, []string{"user", "model", "user"}) || !thought.Thought || thought.ThoughtSignature != testSignature ||
			last.Parts[0].Text != "reminder" {
			t.Fatalf("contents = %+v", body.Contents)
		}
	}
}
