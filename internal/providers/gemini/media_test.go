package gemini_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/deLiseLINO/prism/internal/ingress/chat"
	"github.com/deLiseLINO/prism/internal/providers/gemini"
)

func TestChatAudioAndVideoBecomeInlineData(t *testing.T) {
	const client = `{"model":"m","messages":[
		{"role":"user","content":[
			{"type":"text","text":"look"},
			{"type":"input_audio","input_audio":{"data":"UklG+/Zm9=","format":"wav"}},
			{"type":"input_audio","input_audio":{"data":"SUQz+/Zm9=","format":"mp3"}},
			{"type":"video_url","video_url":{"url":"data:video/mp4;base64,AAAA+/Zm9="}}]},
		{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"read","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"c1","content":[
			{"type":"text","text":"clip"},
			{"type":"input_audio","input_audio":{"data":"SUQz+/Zm9=","format":"mp3"}},
			{"type":"video_url","video_url":{"url":"data:video/webm;base64,GkXf+/Zm9="}}]}]}`
	want := []string{
		`{"role":"user","parts":[{"text":"look"},{"inline_data":{"mime_type":"audio/wav","data":"UklG+/Zm9="}},{"inline_data":{"mime_type":"audio/mpeg","data":"SUQz+/Zm9="}},{"inline_data":{"mime_type":"video/mp4","data":"AAAA+/Zm9="}}]}`,
		`{"role":"user","parts":[{"functionResponse":{"name":"read","response":{"result":"clip"},"id":"c1"}},{"inline_data":{"mime_type":"audio/mpeg","data":"SUQz+/Zm9="}},{"inline_data":{"mime_type":"video/webm","data":"GkXf+/Zm9="}}]}`,
	}
	hr := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(client))
	req, _, err := chat.Ingress{}.Parse(t.Context(), hr)
	if err != nil {
		t.Fatal(err)
	}
	_, contents, err := gemini.BuildContents(nil, req.Input, gemini.ContentsOptions{Wire: "gemini", Origin: "s"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, content := range contents {
		if content.Role != "user" {
			continue
		}
		raw, err := json.Marshal(content)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, string(raw))
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("user turns =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
