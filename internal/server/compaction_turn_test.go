package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/provider"
	"github.com/deLiseLINO/prism/internal/providers/anthropic"
	"github.com/deLiseLINO/prism/internal/providers/codex"
	"github.com/deLiseLINO/prism/internal/providers/customchat"
	"github.com/deLiseLINO/prism/internal/providers/customresponses"
	"github.com/deLiseLINO/prism/internal/routing"
)

type compactionUpstream struct {
	wire      provider.Wire
	sent      []string
	stop      string
	omitState bool
}

func (u *compactionUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	u.sent = append(u.sent, string(raw))
	var asked struct{ Stream bool }
	_ = json.Unmarshal(raw, &asked)
	text := "ok"
	if strings.Contains(string(raw), "CONTEXT CHECKPOINT COMPACTION") {
		text = "SUMMARY"
	}
	var whole string
	var events []string
	switch u.wire {
	case provider.WireChat:
		const reply = `{"choices":[{"index":0,%q:{"role":"assistant","content":%q},"finish_reason":%q}]}`
		whole = fmt.Sprintf(reply, "message", text, u.stop)
		events = []string{fmt.Sprintf(reply, "delta", text, u.stop), "[DONE]"}
	case provider.WireMessages:
		whole = fmt.Sprintf(`{"id":"m1","type":"message","content":[{"type":"text","text":%q}],"stop_reason":"end_turn"}`, text)
		events = []string{
			`{"type":"message_start","message":{"id":"m1"}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`, text),
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`,
			`{"type":"message_stop"}`,
		}
	default:
		item := fmt.Sprintf(`{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":%q}]}`, text)
		if strings.Contains(string(raw), `"compaction_trigger"`) {
			item = `{"type":"compaction","id":"cmp_1","encrypted_content":"OPAQUE"}`
			if u.omitState {
				item = `{"type":"compaction","id":"cmp_1","encrypted_content":""}`
			}
		}
		whole = fmt.Sprintf(`{"id":"r1","status":"completed","output":[%s]}`, item)
		events = []string{
			fmt.Sprintf(`{"type":"response.output_item.done","output_index":0,"item":%s}`, item),
			fmt.Sprintf(`{"type":"response.completed","response":%s}`, whole),
		}
	}
	if !asked.Stream {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, whole)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range events {
		fmt.Fprintf(w, "data: %s\n\n", event)
	}
}

func compactionServer(t *testing.T, u *compactionUpstream) http.Handler {
	t.Helper()
	runners := map[provider.Wire]provider.Runner{
		provider.WireCodex:     &codex.Runner{Creds: contractCredentials{}},
		provider.WireResponses: customresponses.New(nil, customresponses.Options{}),
		provider.WireChat:      customchat.New(nil, customchat.Options{}),
		provider.WireMessages:  anthropic.New(anthropic.Options{}),
	}
	if u.stop == "" {
		u.stop = "stop"
	}
	up := httptest.NewServer(u)
	t.Cleanup(up.Close)
	target := provider.Target{Provider: "p1", Wire: u.wire, BaseURL: up.URL, Model: "m", MaxOutputTokens: 1000}
	return newTestServer(t, nil, map[canon.ModelID]routing.Plan{"p1/m": {Targets: []provider.Target{target}}}, func(reg *provider.Registry) {
		if err := reg.Register("p1", runners[u.wire]); err != nil {
			t.Fatal(err)
		}
	})
}

type compactionReply struct {
	Status string
	Output []json.RawMessage
}

func compactionReplyOf(t *testing.T, body string, streaming bool) compactionReply {
	t.Helper()
	var reply compactionReply
	if !streaming {
		if err := json.Unmarshal([]byte(body), &reply); err != nil {
			t.Fatalf("reply %s: %v", body, err)
		}
		return reply
	}
	for _, line := range strings.Split(body, "\n") {
		var event struct {
			Item     json.RawMessage
			Response compactionReply
			Type     string
		}
		if data, ok := strings.CutPrefix(line, "data: "); ok && json.Unmarshal([]byte(data), &event) == nil {
			switch event.Type {
			case "response.output_item.done":
				reply.Output = append(reply.Output, event.Item)
			case "response.completed", "response.incomplete", "response.failed":
				reply.Status = event.Response.Status
			}
		}
	}
	return reply
}

const compactionHistory = `"tools":[{"type":"function","name":"f","parameters":{"type":"object"}}],"tool_choice":"auto","parallel_tool_calls":true,` +
	`"input":[{"role":"user","content":[{"type":"input_text","text":"long history"},{"type":"input_image","image_url":"data:image/png;base64,iVA="}]}`

// The target takes no images, so no wire may forward the one in the history.
func TestCompactionTurnAnswersWithOneReplayableItem(t *testing.T) {
	for wire, want := range map[provider.Wire]string{
		provider.WireCodex:     "OPAQUE",
		provider.WireResponses: "SUMMARY",
		provider.WireChat:      "SUMMARY",
		provider.WireMessages:  "SUMMARY",
	} {
		for _, streaming := range []bool{true, false} {
			t.Run(fmt.Sprintf("%v/stream=%v", wire, streaming), func(t *testing.T) {
				u := &compactionUpstream{wire: wire}
				h := compactionServer(t, u)
				rec := postJSON(t, h, "/v1/responses", fmt.Sprintf(`{"model":"p1/m","stream":%v,%s,{"type":"compaction_trigger"}]}`, streaming, compactionHistory))
				reply := compactionReplyOf(t, rec.Body.String(), streaming)
				var item struct{ Type string }
				if reply.Status != "completed" || len(reply.Output) != 1 || json.Unmarshal(reply.Output[0], &item) != nil || item.Type != "compaction" {
					t.Fatalf("reply = %s", rec.Body)
				}
				if len(u.sent) != 1 {
					t.Fatalf("upstream got %d requests, want 1", len(u.sent))
				}
				extras := []string{"iVA="}
				if wire != provider.WireCodex {
					extras = append(extras, "compaction_trigger", "tool_choice", "parallel_tool_calls", `"tools"`)
				}
				for _, extra := range extras {
					if strings.Contains(u.sent[0], extra) {
						t.Errorf("compaction request carries %s: %s", extra, u.sent[0])
					}
				}

				postJSON(t, h, "/v1/responses", fmt.Sprintf(`{"model":"p1/m","stream":%v,"input":[%s,{"role":"user","content":"go on"}]}`, streaming, reply.Output[0]))
				if next := u.sent[len(u.sent)-1]; len(u.sent) != 2 || !strings.Contains(next, want) || !strings.Contains(next, "go on") {
					t.Fatalf("next turn sent %s, want it to carry %q", next, want)
				}
			})
		}
	}
}

// Accepting such an item would replace the whole conversation with nothing.
func TestCompactionWithoutStateFailsTheTurn(t *testing.T) {
	for _, streaming := range []bool{true, false} {
		u := &compactionUpstream{wire: provider.WireCodex, omitState: true}
		rec := postJSON(t, compactionServer(t, u), "/v1/responses", fmt.Sprintf(`{"model":"p1/m","stream":%v,%s,{"type":"compaction_trigger"}]}`, streaming, compactionHistory))
		if reply := compactionReplyOf(t, rec.Body.String(), streaming); reply.Status != "failed" || len(reply.Output) != 0 {
			t.Errorf("stream=%v: reply = %s", streaming, rec.Body)
		}
	}
}

func TestSummaryCutByTheLimitIsNotACompaction(t *testing.T) {
	u := &compactionUpstream{wire: provider.WireChat, stop: "length"}
	rec := postJSON(t, compactionServer(t, u), "/v1/responses", `{"model":"p1/m","stream":true,`+compactionHistory+`,{"type":"compaction_trigger"}]}`)
	if reply := compactionReplyOf(t, rec.Body.String(), true); reply.Status != "incomplete" || len(reply.Output) != 0 {
		t.Fatalf("reply = %s", rec.Body)
	}
}

func TestCompactionRequestBeforeAnotherMessageIsIgnored(t *testing.T) {
	u := &compactionUpstream{wire: provider.WireChat}
	rec := postJSON(t, compactionServer(t, u), "/v1/responses", `{"model":"p1/m","stream":false,"input":[{"role":"user","content":"a"},{"type":"compaction_trigger"},{"role":"user","content":"b"}]}`)
	if !strings.Contains(rec.Body.String(), `"ok"`) || strings.Contains(rec.Body.String(), `"compaction"`) {
		t.Fatalf("reply = %s", rec.Body)
	}
}
