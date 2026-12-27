package customchat

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ingresschat "github.com/deLiseLINO/prism/internal/ingress/chat"
)

func TestAudioAndVideoReachTheChatUpstream(t *testing.T) {
	// The payloads have spare bits set in the last base64 character, so decoding
	// and encoding them again would change the text.
	const (
		text      = `{"type":"text","text":"look"}`
		wav       = `{"type":"input_audio","input_audio":{"data":"UklG+/Zm9=","format":"wav"}}`
		mp3       = `{"type":"input_audio","input_audio":{"data":"SUQz+/Zm9=","format":"mp3"}}`
		video     = `{"type":"video_url","video_url":{"url":"data:video/mp4;base64,AAAA+/Zm9="}}`
		image     = `{"type":"image_url","image_url":{"url":"data:image/png;base64,iVA="}}`
		calls     = `{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"read","arguments":"{}"}},{"id":"b","type":"function","function":{"name":"read","arguments":"{}"}}]}`
		files     = `{"type":"text","text":"Files returned by the tool calls above:"}`
		imageOnly = `"The tool returned an image. It is attached in the next user message."`
		mediaOnly = `"The tool returned a media file. It is attached in the next user message."`
	)
	user := func(content string) string { return `{"role":"user","content":` + content + `}` }
	tool := func(id, content string) string {
		return `{"role":"tool","content":` + content + `,"tool_call_id":"` + id + `"}`
	}
	for _, tc := range []struct {
		name       string
		sent, want []string
	}{
		{
			"user message",
			[]string{user(`[` + text + `,` + wav + `,` + mp3 + `,` + video + `]`)},
			[]string{user(`[` + text + `,` + wav + `,` + mp3 + `,` + video + `]`)},
		},
		{
			"tool results",
			[]string{calls, tool("a", `[`+text+`,`+wav+`,`+mp3+`]`), tool("b", `[`+video+`]`), user(`"go on"`)},
			[]string{calls, tool("a", `"look"`), tool("b", mediaOnly), user(`[` + files + `,` + wav + `,` + mp3 + `,` + video + `]`), user(`"go on"`)},
		},
		{
			"an image result keeps its text beside a sound result",
			[]string{calls, tool("a", `[`+image+`]`), tool("b", `[`+wav+`]`)},
			[]string{calls, tool("a", imageOnly), tool("b", mediaOnly), user(`[` + files + `,` + image + `,` + wav + `]`)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := `{"model":"m","messages":[` + strings.Join(tc.sent, ",") + `]}`
			hr := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(client))
			req, facts, err := ingresschat.Ingress{}.Parse(t.Context(), hr)
			if err != nil {
				t.Fatal(err)
			}
			up, err := New(staticKey, Options{}).buildUpstream(testTarget("https://example.com"), "sk-test", req, facts)
			if err != nil {
				t.Fatal(err)
			}
			var body struct {
				Messages json.RawMessage `json:"messages"`
			}
			if err := json.Unmarshal(up.Body, &body); err != nil {
				t.Fatal(err)
			}
			if want := `[` + strings.Join(tc.want, ",") + `]`; string(body.Messages) != want {
				t.Fatalf("messages =\n%s\nwant\n%s", body.Messages, want)
			}
		})
	}
}
