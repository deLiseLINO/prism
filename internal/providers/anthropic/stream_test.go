package anthropic

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/provider"
	"github.com/deLiseLINO/prism/internal/providers/openaierr"
)

type collectingSink struct {
	events []canon.Event
}

func (s *collectingSink) Emit(ev canon.Event) error {
	s.events = append(s.events, ev)
	return nil
}

func terminalEvents(events []canon.Event) int {
	count := 0
	for _, ev := range events {
		switch ev.(type) {
		case canon.TurnFinished, canon.TurnFailed:
			count++
		}
	}
	return count
}

func ssePart(event, data string) string {
	return "event: " + event + "\ndata: " + data + "\n\n"
}

func sse(parts ...string) string {
	return strings.Join(parts, "")
}

func runAgainst(t *testing.T, payload string) (*collectingSink, *Runner) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte(payload))
	}))
	t.Cleanup(server.Close)
	runner := New(Options{BaseURL: server.URL})
	sink := &collectingSink{}
	request := baseRequest()
	request.Model = "claude-sonnet-4-5"
	err := runner.Run(t.Context(), provider.RunRequest{
		Request: request,
		Target:  provider.Target{BaseURL: server.URL, APIKeyRef: "k"},
	}, sink)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return sink, runner
}

func fullStreamPayload() string {
	return sse(
		ssePart("message_start", `{"type":"message_start","message":{"id":"msg_a","usage":{"input_tokens":100,"cache_read_input_tokens":10,"cache_creation_input_tokens":5}}}`),
		ssePart("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text"}}`),
		ssePart("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello"}}`),
		ssePart("content_block_stop", `{"type":"content_block_stop","index":0}`),
		ssePart("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"thinking"}}`),
		ssePart("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"thinking_delta","thinking":"pondering"}}`),
		ssePart("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"signature_delta","signature":"sig-abc"}}`),
		ssePart("content_block_stop", `{"type":"content_block_stop","index":1}`),
		ssePart("content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_1","name":"get_weather"}}`),
		ssePart("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"city\":"}}`),
		ssePart("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"Paris\"}"}}`),
		ssePart("content_block_stop", `{"type":"content_block_stop","index":2}`),
		ssePart("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":25}}`),
		ssePart("message_stop", `{"type":"message_stop"}`),
	)
}

func TestFullStreamVocabulary(t *testing.T) {
	sink, _ := runAgainst(t, fullStreamPayload())
	if n := terminalEvents(sink.events); n != 1 {
		t.Fatalf("terminal events = %d, want exactly 1", n)
	}
	want := []canon.Event{
		canon.ItemStarted{Item: canon.Message{ID: "msg_a-block-0", Role: canon.RoleAssistant}},
		canon.TextDelta{ItemID: "msg_a-block-0", Text: "Hello"},
		canon.ItemFinished{Item: canon.Message{ID: "msg_a-block-0", Role: canon.RoleAssistant, Content: []canon.Content{canon.TextContent{Text: "Hello"}}}},
		canon.ItemStarted{Item: canon.ReasoningItem{ID: "msg_a-block-1"}},
		canon.ReasoningDelta{ItemID: "msg_a-block-1", Text: "pondering"},
		canon.ItemStateAvailable{ItemID: "msg_a-block-1", State: canon.OpaqueRef{Store: stateStoreName, Key: "msg_a-block-1"}},
		canon.ItemFinished{Item: canon.ReasoningItem{ID: "msg_a-block-1", Content: "pondering", Signature: "sig-abc", State: canon.OpaqueRef{Store: stateStoreName, Key: "msg_a-block-1"}}},
		canon.ItemStarted{Item: canon.FunctionCall{ID: "toolu_1", CallID: "toolu_1", Name: "get_weather"}},
		canon.ToolArgumentsDelta{ItemID: "toolu_1", Bytes: []byte(`{"city":`)},
		canon.ToolArgumentsDelta{ItemID: "toolu_1", Bytes: []byte(`"Paris"}`)},
		canon.ItemFinished{Item: canon.FunctionCall{ID: "toolu_1", CallID: "toolu_1", Name: "get_weather", Arguments: []byte(`{"city":"Paris"}`)}},
		canon.TurnFinished{Status: canon.Completed(), Usage: canon.Usage{InputTokens: 115, OutputTokens: 25, CachedInputTokens: 10, CacheWriteInputTokens: 5, TotalTokens: 140}},
	}
	if len(sink.events) != len(want) {
		t.Fatalf("events = %d, want %d", len(sink.events), len(want))
	}
	for i := range want {
		gotJSON, _ := json.Marshal(sink.events[i])
		wantJSON, _ := json.Marshal(want[i])
		if !bytes.Equal(gotJSON, wantJSON) {
			t.Fatalf("event[%d] = %s, want %s", i, gotJSON, wantJSON)
		}
	}
}

func TestThinkingSignatureCapturedInProviderStore(t *testing.T) {
	_, runner := runAgainst(t, fullStreamPayload())
	blob, ok := runner.state.get("msg_a-block-1")
	if !ok {
		t.Fatalf("signature not stored for block-1")
	}
	if string(blob) != "sig-abc" {
		t.Fatalf("signature = %q", blob)
	}
}

func TestStopReasonMapping(t *testing.T) {
	cases := []struct {
		stop string
		kind canon.StatusKind
		why  canon.IncompleteReason
	}{
		{"end_turn", canon.StatusCompleted, 0},
		{"stop_sequence", canon.StatusCompleted, 0},
		{"tool_use", canon.StatusCompleted, 0},
		{"max_tokens", canon.StatusIncomplete, canon.IncompleteMaxOutputTokens},
		{"model_context_window_exceeded", canon.StatusIncomplete, canon.IncompleteMaxOutputTokens},
		{"refusal", canon.StatusIncomplete, canon.IncompleteContentFilter},
		{"content_filter", canon.StatusIncomplete, canon.IncompleteContentFilter},
		{"sensitive", canon.StatusIncomplete, canon.IncompleteContentFilter},
		{"weird", canon.StatusCompleted, 0},
	}
	for _, tc := range cases {
		t.Run(tc.stop, func(t *testing.T) {
			payload := sse(
				ssePart("message_start", `{"type":"message_start","message":{}}`),
				ssePart("message_delta", fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q}}`, tc.stop)),
				ssePart("message_stop", `{"type":"message_stop"}`),
			)
			sink, _ := runAgainst(t, payload)
			if n := terminalEvents(sink.events); n != 1 {
				t.Fatalf("terminal events = %d", n)
			}
			terminal := sink.events[len(sink.events)-1].(canon.TurnFinished)
			if terminal.Status.Kind() != tc.kind {
				t.Fatalf("kind = %d, want %d", terminal.Status.Kind(), tc.kind)
			}
			if tc.kind == canon.StatusIncomplete {
				reason, ok := terminal.Status.Reason()
				if !ok || reason != tc.why {
					t.Fatalf("reason = %d %t, want %d", reason, ok, tc.why)
				}
			}
		})
	}
}

func TestRefusalKeepsStopDetails(t *testing.T) {
	const details = `{"type":"refusal","category":"cyber","explanation":"blocked","fallback_credit_token":"tok","fallback_has_prefill_claim":false}`
	bodies := map[string]struct{ contentType, body string }{
		"stream": {"text/event-stream", sse(
			ssePart("message_start", `{"type":"message_start","message":{}}`),
			ssePart("message_delta", `{"type":"message_delta","delta":{"stop_reason":"refusal","stop_details":`+details+`}}`),
			ssePart("message_stop", `{"type":"message_stop"}`),
		)},
		"document": {"application/json", `{"type":"message","id":"m","content":[],"stop_reason":"refusal","stop_details":` + details + `}`},
	}
	for name, tc := range bodies {
		t.Run(name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				io.WriteString(w, tc.body)
			}))
			defer up.Close()
			sink := &collectingSink{}
			if err := New(Options{HTTP: up.Client()}).Run(t.Context(), provider.RunRequest{Request: baseRequest(), Target: provider.Target{BaseURL: up.URL}}, sink); err != nil {
				t.Fatal(err)
			}
			terminal := sink.events[len(sink.events)-1].(canon.TurnFinished)
			if reason, _ := terminal.Status.Reason(); reason != canon.IncompleteContentFilter {
				t.Fatalf("status = %+v", terminal.Status)
			}
			var got, want any
			if err := json.Unmarshal([]byte(terminal.StopDetails), &got); err != nil {
				t.Fatalf("stop details %q: %v", terminal.StopDetails, err)
			}
			json.Unmarshal([]byte(details), &want)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("stop details = %v, want %v", got, want)
			}
		})
	}
}

func TestStreamEOFWithoutTerminal(t *testing.T) {
	payload := ssePart("message_start", `{"type":"message_start","message":{}}`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte(payload))
	}))
	defer server.Close()
	runner := New(Options{BaseURL: server.URL})
	err := runner.Run(t.Context(), provider.RunRequest{
		Request: baseRequest(),
		Target:  provider.Target{BaseURL: server.URL, APIKeyRef: "k"},
	}, &collectingSink{})
	var re *provider.RunError
	if err == nil {
		t.Fatalf("expected RunError, got nil")
	}
	if !errors.As(err, &re) {
		t.Fatalf("error = %T, want *provider.RunError", err)
	}
	if re.Kind != provider.TerminalOmitted || re.Class != provider.ClassTransport {
		t.Fatalf("run error = kind %d class %d", re.Kind, re.Class)
	}
}

func TestMalformedToolArgumentsFailTurn(t *testing.T) {
	start := ssePart("message_start", `{"type":"message_start","message":{}}`) +
		ssePart("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_x","name":"f"}}`) +
		ssePart("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{oops"}}`) +
		ssePart("content_block_stop", `{"type":"content_block_stop","index":0}`)
	for name, tail := range map[string]string{
		"normal stop": ssePart("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`),
		"a later block was cut, not this one": ssePart("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`) +
			ssePart("message_delta", `{"type":"message_delta","delta":{"stop_reason":"max_tokens"}}`),
	} {
		t.Run(name, func(t *testing.T) {
			payload := sse(start, tail, ssePart("message_stop", `{"type":"message_stop"}`))
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte(payload))
			}))
			defer server.Close()
			sink := &collectingSink{}
			err := New(Options{BaseURL: server.URL}).Run(t.Context(), provider.RunRequest{
				Request: baseRequest(),
				Target:  provider.Target{BaseURL: server.URL, APIKeyRef: "k"},
			}, sink)
			var re *provider.RunError
			if !errors.As(err, &re) {
				t.Fatalf("error = %v, want *provider.RunError", err)
			}
			if re.Class != provider.ClassServer || re.Kind != provider.TerminalOmitted {
				t.Fatalf("class %d kind %d", re.Class, re.Kind)
			}
			if terminalEvents(sink.events) != 0 {
				t.Fatalf("terminal emitted before failure")
			}
		})
	}
}

func TestTurnCutInsideABlockReportsTheStopReason(t *testing.T) {
	args := func(partial string) string {
		raw, _ := json.Marshal(partial)
		return ssePart("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":`+string(raw)+`}}`)
	}
	open := func(block string) string {
		return ssePart("content_block_start", `{"type":"content_block_start","index":1,"content_block":`+block+`}`)
	}
	write, exec := open(`{"type":"tool_use","id":"cut","name":"write"}`), open(`{"type":"tool_use","id":"cut","name":"exec"}`)
	closed := ssePart("content_block_stop", `{"type":"content_block_stop","index":1}`)
	limit, refused := canon.Incomplete(canon.IncompleteMaxOutputTokens), canon.Incomplete(canon.IncompleteContentFilter)
	for _, tt := range []struct {
		name, cut, stop string
		status          canon.Status
		thinking        string
	}{
		{"call left open", write + args(`{"path":"a.txt","content":"half`), "max_tokens", limit, ""},
		{"call closed", write + args(`{"path":"a.txt","content":"half`) + closed, "max_tokens", limit, ""},
		{"call closed before its arguments", write + closed, "max_tokens", limit, ""},
		{"context window", write + args(`{"path":`), "model_context_window_exceeded", limit, ""},
		{"refusal", write + args(`{"path":`) + closed, "refusal", refused, ""},
		{"freeform call left open", exec + args(`{"input":"rm -r build/ca`), "max_tokens", limit, ""},
		{"freeform call closed", exec + args(`{"input":"rm -r build/ca`) + closed, "max_tokens", limit, ""},
		{"text", open(`{"type":"text","text":""}`) + ssePart("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"half"}}`), "max_tokens", limit, ""},
		{"thinking", open(`{"type":"thinking","thinking":""}`) + ssePart("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"thinking_delta","thinking":"half"}}`), "max_tokens", limit, "half"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sink := runWithTools(t, sse(
				ssePart("message_start", `{"type":"message_start","message":{}}`),
				ssePart("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"done","name":"write"}}`),
				ssePart("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}}`),
				ssePart("content_block_stop", `{"type":"content_block_stop","index":0}`),
				tt.cut,
				ssePart("message_delta", `{"type":"message_delta","delta":{"stop_reason":"`+tt.stop+`"},"usage":{"output_tokens":7}}`),
				ssePart("message_stop", `{"type":"message_stop"}`),
			), []canon.Tool{canon.FunctionTool{Name: "write"}, canon.CustomToolDef{Name: "exec"}})
			var calls []canon.Item
			var thinking string
			for _, ev := range sink.events {
				if done, ok := ev.(canon.ItemFinished); ok {
					if r, ok := done.Item.(canon.ReasoningItem); ok {
						thinking += r.Content
						continue
					}
					calls = append(calls, done.Item)
				}
			}
			want := []canon.Item{canon.FunctionCall{ID: "done", CallID: "done", Name: "write", Arguments: []byte("{}")}}
			if !reflect.DeepEqual(calls, want) || thinking != tt.thinking {
				t.Fatalf("finished items = %+v, thinking = %q", calls, thinking)
			}
			last := sink.events[len(sink.events)-1]
			if end, ok := last.(canon.TurnFinished); !ok || end.Status != tt.status || end.Usage.OutputTokens != 7 {
				t.Fatalf("terminal = %+v, want %+v", last, tt.status)
			}
		})
	}
}

func TestUpstreamSSEErrorEvent(t *testing.T) {
	payload := sse(
		ssePart("message_start", `{"type":"message_start","message":{}}`),
		ssePart("error", `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`),
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(payload))
	}))
	defer server.Close()
	runner := New(Options{BaseURL: server.URL})
	err := runner.Run(t.Context(), provider.RunRequest{
		Request: baseRequest(),
		Target:  provider.Target{BaseURL: server.URL, APIKeyRef: "k"},
	}, &collectingSink{})
	var re *provider.RunError
	if !errors.As(err, &re) {
		t.Fatalf("error = %T, want *provider.RunError", err)
	}
	if re.Class != provider.ClassServer {
		t.Fatalf("class = %d", re.Class)
	}
	if !strings.Contains(re.Unwrap().Error(), "busy") {
		t.Fatalf("cause = %v", re.Cause)
	}
}

func TestUpstreamSSERateLimitRetryable(t *testing.T) {
	payload := sse(
		ssePart("message_start", `{"type":"message_start","message":{}}`),
		ssePart("error", `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`),
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(payload))
	}))
	defer server.Close()
	runner := New(Options{BaseURL: server.URL})
	err := runner.Run(t.Context(), provider.RunRequest{
		Request: baseRequest(),
		Target:  provider.Target{BaseURL: server.URL, APIKeyRef: "k"},
	}, &collectingSink{})
	var re *provider.RunError
	if !errors.As(err, &re) {
		t.Fatalf("error = %T, want *provider.RunError", err)
	}
	if re.Class != provider.ClassRateLimited || re.Kind != provider.TerminalEmitted {
		t.Fatalf("got kind=%d class=%d, want terminal rate limited", re.Kind, re.Class)
	}
}

func runWithTools(t *testing.T, payload string, tools []canon.Tool) *collectingSink {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte(payload))
	}))
	t.Cleanup(server.Close)
	runner := New(Options{BaseURL: server.URL})
	sink := &collectingSink{}
	request := baseRequest()
	request.Tools = tools
	if err := runner.Run(t.Context(), provider.RunRequest{
		Request: request,
		Target:  provider.Target{BaseURL: server.URL, APIKeyRef: "k"},
	}, sink); err != nil {
		t.Fatalf("Run: %v", err)
	}
	return sink
}

func assertEvents(t *testing.T, got, want []canon.Event) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("events = %d, want %d", len(got), len(want))
	}
	for i := range want {
		gotJSON, _ := json.Marshal(got[i])
		wantJSON, _ := json.Marshal(want[i])
		if !bytes.Equal(gotJSON, wantJSON) {
			t.Fatalf("event[%d] = %s, want %s", i, gotJSON, wantJSON)
		}
	}
}

func toolUseStream(name string, fragments ...string) string {
	parts := []string{
		ssePart("message_start", `{"type":"message_start","message":{}}`),
		ssePart("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_c1","name":"`+name+`"}}`),
	}
	for _, fragment := range fragments {
		parts = append(parts, ssePart("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":`+fragment+`}}`))
	}
	parts = append(parts,
		ssePart("content_block_stop", `{"type":"content_block_stop","index":0}`),
		ssePart("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":7}}`),
		ssePart("message_stop", `{"type":"message_stop"}`),
	)
	return sse(parts...)
}

var customFinish = canon.TurnFinished{Status: canon.Completed(), Usage: canon.Usage{OutputTokens: 7, TotalTokens: 7}}

func TestCustomToolStream(t *testing.T) {
	tools := []canon.Tool{canon.CustomToolDef{Name: "apply_patch"}}
	cases := []struct {
		name      string
		fragments []string
		input     string
	}{
		{
			name:      "fragmented across escape",
			fragments: []string{`"{\"inp"`, `"ut\":\"a\\"`, `"nb \\\"q\\\" é\"}"`},
			input:     "a\nb \"q\" é",
		},
		{
			name:      "single fragment",
			fragments: []string{`"{\"input\":\"*** Begin Patch\"}"`},
			input:     "*** Begin Patch",
		},
		{
			name:      "empty input string",
			fragments: []string{`"{\"input\":\"\"}"`},
			input:     "",
		},
		{
			name:      "empty buffer",
			fragments: nil,
			input:     "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sink := runWithTools(t, toolUseStream("apply_patch", tc.fragments...), tools)
			want := []canon.Event{
				canon.ItemStarted{Item: canon.CustomToolCall{ID: "toolu_c1", CallID: "toolu_c1", Name: "apply_patch"}},
			}
			if tc.input != "" {
				want = append(want, canon.CustomToolInputDelta{ItemID: "toolu_c1", Text: tc.input})
			}
			want = append(want,
				canon.ItemFinished{Item: canon.CustomToolCall{ID: "toolu_c1", CallID: "toolu_c1", Name: "apply_patch", Input: tc.input}},
				customFinish,
			)
			assertEvents(t, sink.events, want)
		})
	}
}

func TestCustomToolStreamRawFallback(t *testing.T) {
	tools := []canon.Tool{canon.CustomToolDef{Name: "exec"}}
	cases := []struct {
		name      string
		fragments []string
		input     string
	}{
		{"plain text", []string{`"print("`, `"1)"`}, "print(1)"},
		{"malformed json", []string{`"{oops"`}, "{oops"},
		{"object without recognized key", []string{`"{\"foo\":\"ls\"}"`}, `{"foo":"ls"}`},
		{"non string input", []string{`"{\"input\":5}"`}, `{"input":5}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sink := runWithTools(t, toolUseStream("exec", tc.fragments...), tools)
			assertEvents(t, sink.events, []canon.Event{
				canon.ItemStarted{Item: canon.CustomToolCall{ID: "toolu_c1", CallID: "toolu_c1", Name: "exec"}},
				canon.CustomToolInputDelta{ItemID: "toolu_c1", Text: tc.input},
				canon.ItemFinished{Item: canon.CustomToolCall{ID: "toolu_c1", CallID: "toolu_c1", Name: "exec", Input: tc.input}},
				customFinish,
			})
		})
	}
}

func quotedFragment(t *testing.T, raw string) string {
	t.Helper()
	encoded, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshal fragment: %v", err)
	}
	return string(encoded)
}

func TestCustomToolInputRepair(t *testing.T) {
	const body = "*** Begin Patch\n*** Add File: a.txt\n+hi\n*** End Patch"
	const decorated = "*** Begin Patch ***\n*** Add File: a.txt\n+hi\n*** End Patch ***"
	const noFile = "*** Begin Patch ***\n*** End Patch ***"
	cases := []struct {
		name   string
		tool   canon.ToolName
		buffer string
		want   string
	}{
		{"input key", "apply_patch", `{"input":"*** Begin Patch\n*** Add File: a.txt\n+hi\n*** End Patch"}`, body},
		{"patch alternate key", "apply_patch", `{"patch":"*** Begin Patch\n*** Add File: a.txt\n+hi\n*** End Patch"}`, body},
		{"content alternate key", "apply_patch", `{"content":"*** Begin Patch\n*** Add File: a.txt\n+hi\n*** End Patch"}`, body},
		{"two candidate keys", "apply_patch", `{"patch":"a","content":"b"}`, `{"patch":"a","content":"b"}`},
		{"input wins over alternate", "apply_patch", `{"input":"x","patch":"y"}`, "x"},
		{"fenced body", "apply_patch", `{"input":"` + "```\\n" + `*** Begin Patch\n*** Add File: a.txt\n+hi\n*** End Patch\n` + "```" + `"}`, body},
		{"fenced body with language", "apply_patch", `{"input":"` + "```diff\\n" + `*** Begin Patch\n*** Add File: a.txt\n+hi\n*** End Patch\n` + "```" + `"}`, body},
		{"decorated markers", "apply_patch", `{"input":"*** Begin Patch ***\n*** Add File: a.txt\n+hi\n*** End Patch ***"}`, body},
		{"decorated markers without file line", "apply_patch", `{"input":"*** Begin Patch ***\n*** End Patch ***"}`, noFile},
		{"non apply_patch byte exact", "other", `{"input":"*** Begin Patch ***\n*** Add File: a.txt\n+hi\n*** End Patch ***"}`, decorated},
		{"non apply_patch no alternate", "other", `{"patch":"x"}`, `{"patch":"x"}`},
		{"non apply_patch no fence strip", "other", `{"input":"` + "```\\nx\\n```" + `"}`, "```\nx\n```"},
		{"exec alternate cmd", "exec", `{"cmd":"ls"}`, "ls"},
		{"exec fenced", "exec", `{"input":"` + "```js\\nlet a = 1;\\n```" + `"}`, "let a = 1;"},
		{"exec keeps decorated markers", "exec", `{"input":"*** Begin Patch ***\n*** Add File: a.txt\n+hi\n*** End Patch ***"}`, decorated},
		{"truncated json", "apply_patch", `{"input":"*** Begin`, `{"input":"*** Begin`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tools := []canon.Tool{canon.CustomToolDef{Name: tc.tool}}
			sink := runWithTools(t, toolUseStream(string(tc.tool), quotedFragment(t, tc.buffer)), tools)
			assertEvents(t, sink.events, []canon.Event{
				canon.ItemStarted{Item: canon.CustomToolCall{ID: "toolu_c1", CallID: "toolu_c1", Name: tc.tool}},
				canon.CustomToolInputDelta{ItemID: "toolu_c1", Text: tc.want},
				canon.ItemFinished{Item: canon.CustomToolCall{ID: "toolu_c1", CallID: "toolu_c1", Name: tc.tool, Input: tc.want}},
				customFinish,
			})
		})
	}
}

func TestCustomToolStreamMixedWithFunctionCall(t *testing.T) {
	payload := sse(
		ssePart("message_start", `{"type":"message_start","message":{}}`),
		ssePart("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_f1","name":"get_weather"}}`),
		ssePart("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"city\":\"Paris\"}"}}`),
		ssePart("content_block_stop", `{"type":"content_block_stop","index":0}`),
		ssePart("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_c2","name":"exec"}}`),
		ssePart("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"input\":\"ls\"}"}}`),
		ssePart("content_block_stop", `{"type":"content_block_stop","index":1}`),
		ssePart("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":7}}`),
		ssePart("message_stop", `{"type":"message_stop"}`),
	)
	sink := runWithTools(t, payload, []canon.Tool{
		canon.FunctionTool{Name: "get_weather"},
		canon.CustomToolDef{Name: "exec"},
	})
	assertEvents(t, sink.events, []canon.Event{
		canon.ItemStarted{Item: canon.FunctionCall{ID: "toolu_f1", CallID: "toolu_f1", Name: "get_weather"}},
		canon.ToolArgumentsDelta{ItemID: "toolu_f1", Bytes: []byte(`{"city":"Paris"}`)},
		canon.ItemFinished{Item: canon.FunctionCall{ID: "toolu_f1", CallID: "toolu_f1", Name: "get_weather", Arguments: []byte(`{"city":"Paris"}`)}},
		canon.ItemStarted{Item: canon.CustomToolCall{ID: "toolu_c2", CallID: "toolu_c2", Name: "exec"}},
		canon.CustomToolInputDelta{ItemID: "toolu_c2", Text: "ls"},
		canon.ItemFinished{Item: canon.CustomToolCall{ID: "toolu_c2", CallID: "toolu_c2", Name: "exec", Input: "ls"}},
		customFinish,
	})
}

func TestFunctionToolUseUnchangedWithCustomToolsDeclared(t *testing.T) {
	sink := runWithTools(t, toolUseStream("get_weather", `"{\"input\":\"x\"}"`), []canon.Tool{canon.CustomToolDef{Name: "exec"}})
	assertEvents(t, sink.events, []canon.Event{
		canon.ItemStarted{Item: canon.FunctionCall{ID: "toolu_c1", CallID: "toolu_c1", Name: "get_weather"}},
		canon.ToolArgumentsDelta{ItemID: "toolu_c1", Bytes: []byte(`{"input":"x"}`)},
		canon.ItemFinished{Item: canon.FunctionCall{ID: "toolu_c1", CallID: "toolu_c1", Name: "get_weather", Arguments: []byte(`{"input":"x"}`)}},
		customFinish,
	})
}

func TestItemIDsAreUniqueAcrossStreams(t *testing.T) {
	ids := func() map[canon.ItemID]bool {
		sink, _ := runAgainst(t, sse(
			ssePart("message_start", `{"type":"message_start","message":{}}`),
			ssePart("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text"}}`),
			ssePart("content_block_stop", `{"type":"content_block_stop","index":0}`),
			ssePart("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`),
			ssePart("message_stop", `{"type":"message_stop"}`),
		))
		out := map[canon.ItemID]bool{}
		for _, ev := range sink.events {
			if started, ok := ev.(canon.ItemStarted); ok {
				if m, ok := started.Item.(canon.Message); ok {
					out[m.ID] = true
				}
			}
		}
		return out
	}
	first, second := ids(), ids()
	for id := range first {
		if second[id] {
			t.Fatalf("message id %q repeated across streams", id)
		}
	}
}

func TestUpstreamSSEErrorEventClassAndReportedError(t *testing.T) {
	cases := []struct {
		typ   string
		class provider.ErrorClass
	}{
		{"overloaded_error", provider.ClassServer},
		{"api_error", provider.ClassServer},
		{"rate_limit_error", provider.ClassRateLimited},
		{"invalid_request_error", provider.ClassInvalidRequest},
		{"authentication_error", provider.ClassUnauthorized},
		{"permission_error", provider.ClassForbidden},
		{"not_found_error", provider.ClassNotFound},
		{"request_too_large", provider.ClassContextLength},
	}
	for _, tc := range cases {
		t.Run(tc.typ, func(t *testing.T) {
			payload := sse(
				ssePart("message_start", `{"type":"message_start","message":{}}`),
				ssePart("error", `{"type":"error","error":{"type":"`+tc.typ+`","message":"upstream says no"}}`),
			)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte(payload))
			}))
			defer server.Close()
			err := New(Options{BaseURL: server.URL}).Run(t.Context(), provider.RunRequest{
				Request: baseRequest(),
				Target:  provider.Target{BaseURL: server.URL, APIKeyRef: "k"},
			}, &collectingSink{})
			var re *provider.RunError
			if !errors.As(err, &re) {
				t.Fatalf("error = %T, want *provider.RunError", err)
			}
			if re.Class != tc.class {
				t.Fatalf("class = %d, want %d", re.Class, tc.class)
			}
			if re.Reported == nil || !strings.Contains(string(re.Reported.Error), tc.typ) || openaierr.Text(*re.Reported) != "upstream says no" {
				t.Fatalf("provider error not carried to the client: %+v", re.Reported)
			}
		})
	}
}
