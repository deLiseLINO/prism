package customresponses

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/egress"
	egressresponses "github.com/deLiseLINO/prism/internal/egress/responses"
	"github.com/deLiseLINO/prism/internal/execution"
	ingressresponses "github.com/deLiseLINO/prism/internal/ingress/responses"
	"github.com/deLiseLINO/prism/internal/provider"
)

// decodeWire keeps numbers as they were written, so 0.05 and integers above
// 2^53 only compare equal when nothing rewrote them.
func decodeWire(t *testing.T, raw string) any {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var out any
	if err := decoder.Decode(&out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return out
}

// sentUpstream parses a client request and returns the body the upstream gets.
func sentUpstream(t *testing.T, client string) map[string]any {
	t.Helper()
	hr := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(client))
	req, facts, err := ingressresponses.New(func(ingressresponses.Warning) {}).Parse(t.Context(), hr)
	if err != nil {
		t.Fatal(err)
	}
	up, err := New(staticKey, Options{}).buildUpstream(testTarget("https://example.com/v1"), "sk-test", req, facts)
	if err != nil {
		t.Fatal(err)
	}
	return decodeWire(t, string(up.Body)).(map[string]any)
}

func TestAudioAndVideoReadHistoryReachTheUpstreamUnchanged(t *testing.T) {
	// The last base64 character of the payload has spare bits set: decoding and
	// encoding it again would give Zm8=.
	const input = `[
		{"type":"message","role":"user","content":[
			{"type":"input_text","text":"what is said?"},
			{"type":"input_audio","audio_url":"data:audio/wav;base64,UklG+/Zm9="},
			{"type":"input_video_reference","execution":"client","video_id":"checkout"},
			{"type":"input_video_reference","execution":"server","file_id":"file-abc123"}]},
		{"type":"function_call","call_id":"c1","name":"record","arguments":"{}"},
		{"type":"function_call_output","call_id":"c1","output":[
			{"type":"input_text","text":"clip"},
			{"type":"input_audio","audio_url":"data:audio/mp4;base64,AAAA+/Zm9="}]},
		{"type":"video_metadata_call","id":"vmc_1","call_id":"call_meta","execution":"client","status":"completed","video_id":"checkout"},
		{"type":"video_metadata_call_output","execution":"client","call_id":"call_meta","output":{"duration_seconds":12.0,"width":1920,"height":1080,"source_fps":29.97,"has_audio":true}},
		{"type":"video_read_call","id":"vrc_123","call_id":"call_123","execution":"client","status":"completed","video_id":"checkout","start_seconds":1,"end_seconds":3,"modalities":["frames","audio"],"frames":{"fps":2,"size":{"width":768,"height":432}},"compression":0.05,"unknown":[null,9007199254740993]},
		{"type":"video_read_call_output","call_id":"call_123","execution":"client","status":"completed","output":{"frames":[{"timestamp_seconds":1.50,"image_url":"data:image/jpeg;base64,/9g="}],"audio":{"start_seconds":1,"audio_url":"data:audio/wav;base64,UklG+/Zm9="}}},
		{"type":"video_read_call_output","call_id":"call_124","execution":"client","status":"completed","output":"interval <too> large"}]`
	body := sentUpstream(t, `{"model":"m","tools":[{"type":"video_read","execution":"client"}],"input":`+input+`}`)
	want := decodeWire(t, input).([]any)
	got, _ := body["input"].([]any)
	if len(got) != len(want) {
		t.Fatalf("input = %v", got)
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Errorf("input[%d] =\n%v\nwant\n%v", i, got[i], want[i])
		}
	}
	if want := decodeWire(t, `[{"type":"video_read","execution":"client"}]`); !reflect.DeepEqual(body["tools"], want) {
		t.Errorf("tools = %v, want %v", body["tools"], want)
	}
}

func TestVideoReadToolMakesTheRequestStateless(t *testing.T) {
	body := sentUpstream(t, `{"model":"m","input":"hi","tools":[{"type":"function","name":"f"},{"type":"video_read","execution":"client"}]}`)
	if body["store"] != false || !reflect.DeepEqual(body["include"], []any{"reasoning.encrypted_content"}) {
		t.Errorf("with video_read: store = %v, include = %v", body["store"], body["include"])
	}
	body = sentUpstream(t, `{"model":"m","input":"hi","tools":[{"type":"function","name":"f"}]}`)
	for _, field := range []string{"store", "include"} {
		if value, sent := body[field]; sent {
			t.Errorf("without video_read: %s = %v, want it absent", field, value)
		}
	}
}

// runUpstreamAnswer runs a turn against an upstream that answers with body.
func runUpstreamAnswer(t *testing.T, stream bool, body string) ([]canon.Event, error) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
		}
		fmt.Fprint(w, body)
	}))
	defer upstream.Close()
	sink := &collector{}
	err := New(staticKey, Options{}).Run(t.Context(), provider.RunRequest{Target: testTarget(upstream.URL), Request: testRequest(stream)}, sink)
	return sink.All(), err
}

func sseBody(frames ...string) string {
	return "data: " + strings.Join(frames, "\n\ndata: ") + "\n\n"
}

func TestVideoCallsReachTheClientUnchanged(t *testing.T) {
	for _, call := range []struct{ kind, added, done string }{
		{
			"video_metadata_call",
			`{"type":"video_metadata_call","id":"vmc_1","status":"in_progress","execution":"client"}`,
			`{"type":"video_metadata_call","id":"vmc_1","call_id":"call_meta","execution":"client","status":"completed","video_id":"checkout"}`,
		},
		{
			"video_read_call",
			`{"type":"video_read_call","id":"vrc_123","call_id":"call_123","status":"in_progress","execution":"client"}`,
			`{"type":"video_read_call","id":"vrc_123","call_id":"call_123","execution":"client","status":"completed","video_id":"checkout","start_seconds":1.50,"end_seconds":3,"modalities":["frames","audio"],"frames":{"fps":2,"size":{"width":768,"height":432}},"compression":0.05}`,
		},
	} {
		response := `{"id":"r","status":"completed","output":[` + call.done + `]}`
		completed := `{"type":"response.completed","response":` + response + `}`
		for _, tc := range []struct {
			name, upstream string
			stream         bool
			added          string
		}{
			{"stream", sseBody(
				`{"type":"response.output_item.added","output_index":0,"item":`+call.added+`}`,
				`{"type":"response.output_item.done","output_index":0,"item":`+call.done+`}`,
				completed,
			), true, call.added},
			{"stream with the call only in the terminal", sseBody(completed), true, call.done},
			{"json", response, false, ""},
		} {
			t.Run(call.kind+"/"+tc.name, func(t *testing.T) {
				events, err := runUpstreamAnswer(t, tc.stream, tc.upstream)
				if err != nil {
					t.Fatal(err)
				}
				var client bytes.Buffer
				facts := execution.Facts{Client: execution.ClientCodex}
				eg := egressresponses.NewBuffered(&client, facts, nil)
				if tc.stream {
					eg = egressresponses.New(&client, facts, nil)
				}
				defer eg.Close()
				if err := eg.Begin(egress.ResponseHeader{ID: "resp_1", Model: "m", CreatedAt: time.Unix(1700000000, 0)}); err != nil {
					t.Fatal(err)
				}
				for _, event := range events {
					if err := eg.Frame(event); err != nil {
						t.Fatalf("%T: %v", event, err)
					}
				}
				if err := eg.Flush(); err != nil {
					t.Fatal(err)
				}
				done := decodeWire(t, call.done)
				if !tc.stream {
					if got := decodeWire(t, client.String()).(map[string]any)["output"]; !reflect.DeepEqual(got, []any{done}) {
						t.Fatalf("output = %v, want [%v]", got, done)
					}
					return
				}
				seen := map[string]any{}
				for line := range strings.Lines(client.String()) {
					data, ok := strings.CutPrefix(line, "data: ")
					if !ok || strings.TrimSpace(data) == "[DONE]" {
						continue
					}
					frame := decodeWire(t, data).(map[string]any)
					switch name := frame["type"].(string); name {
					case "response.output_item.added", "response.output_item.done":
						seen[name] = frame["item"]
					case "response.completed":
						seen[name] = frame["response"].(map[string]any)["output"]
					}
				}
				want := map[string]any{
					"response.output_item.added": decodeWire(t, tc.added),
					"response.output_item.done":  done,
					"response.completed":         []any{done},
				}
				if !reflect.DeepEqual(seen, want) {
					t.Fatalf("client saw\n%v\nwant\n%v", seen, want)
				}
			})
		}
	}
}

func TestFinishedVideoCallWithoutCallIDFailsTheTurn(t *testing.T) {
	for _, kind := range []string{"video_metadata_call", "video_read_call"} {
		item := `{"type":"` + kind + `","id":"v1","status":"completed","video_id":"checkout"}`
		response := `{"status":"completed","output":[` + item + `]}`
		for _, tc := range []struct {
			name, upstream string
			stream         bool
		}{
			{"stream", sseBody(`{"type":"response.output_item.done","output_index":0,"item":` + item + `}`), true},
			{"terminal", sseBody(`{"type":"response.completed","response":` + response + `}`), true},
			{"json", response, false},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				events, err := runUpstreamAnswer(t, tc.stream, tc.upstream)
				var runErr provider.RunError
				if !errors.As(err, &runErr) {
					t.Fatalf("err = %v (%T), want provider.RunError", err, err)
				}
				// The JSON path wraps the decoder's RunError in its own.
				for inner := runErr; errors.As(runErr.Cause, &inner); {
					runErr = inner
				}
				if runErr.Cause == nil || !strings.Contains(runErr.Cause.Error(), "finished video call lacks identity") {
					t.Fatalf("cause = %v", runErr.Cause)
				}
				for _, event := range events {
					switch event.(type) {
					case canon.ItemFinished, canon.TurnFinished:
						t.Errorf("the client got %T", event)
					}
				}
			})
		}
	}
}
