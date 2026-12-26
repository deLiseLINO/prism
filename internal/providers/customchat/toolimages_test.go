package customchat

import (
	"encoding/json"
	"testing"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/execution"
)

func TestToolResultImagesFollowAllResultsOfTheTurn(t *testing.T) {
	const (
		imageOnly = `"The tool returned an image. It is attached in the next user message."`
		pngPart   = `{"type":"image_url","image_url":{"url":"data:image/png;base64,iVA=","detail":"high"}}`
		jpegPart  = `{"type":"image_url","image_url":{"url":"data:image/jpeg;base64,/9g="}}`
	)
	attached := func(parts string) string {
		return `[{"type":"text","text":"Images returned by the tool calls above:"},` + parts + `]`
	}
	png := canon.ImageContent{MIMEType: "image/png", Data: []byte{0x89, 0x50}, Detail: "high"}
	jpeg := canon.ImageContent{MIMEType: "image/jpeg", Data: []byte{0xff, 0xd8}}
	text := func(s string) canon.Content { return canon.TextContent{Text: s} }
	say := func(role canon.Role, s string) canon.Item {
		return canon.Message{Role: role, Content: []canon.Content{text(s)}}
	}
	call := func(id canon.CallID) canon.Item {
		return canon.FunctionCall{CallID: id, Name: "read", Arguments: []byte(`{}`)}
	}
	result := func(id canon.CallID, output ...canon.Content) canon.Item {
		return canon.FunctionOutput{CallID: id, Output: output}
	}
	type sent struct{ role, call, content string }
	for _, tc := range []struct {
		name  string
		input []canon.Item
		want  []sent
	}{
		{"two results, one turn", []canon.Item{
			call("a"),
			canon.CustomToolCall{CallID: "b", Name: "shot", Input: "x"},
			result("a", text("a.png"), png),
			canon.CustomToolOutput{CallID: "b", Content: []canon.Content{jpeg}},
			say(canon.RoleUser, "go on"),
			call("c"),
			result("c", text("plain")),
		}, []sent{
			{"assistant", "", ``},
			{"tool", "a", `"a.png"`},
			{"tool", "b", imageOnly},
			{"user", "", attached(pngPart + "," + jpegPart)},
			{"user", "", `"go on"`},
			{"assistant", "", ``},
			{"tool", "c", `"plain"`},
		}},
		{"two turns in a row", []canon.Item{
			call("a"), result("a", png),
			call("b"), result("b", jpeg),
		}, []sent{
			{"assistant", "", ``},
			{"tool", "a", imageOnly},
			{"user", "", attached(pngPart)},
			{"assistant", "", ``},
			{"tool", "b", imageOnly},
			{"user", "", attached(jpegPart)},
		}},
		{"messages between results", []canon.Item{
			call("a"), call("b"),
			result("a", png),
			say(canon.RoleUser, "hurry"),
			say(canon.RoleDeveloper, "be brief"),
			result("b", text("done")),
			say(canon.RoleAssistant, "ok"),
		}, []sent{
			{"assistant", "", ``},
			{"tool", "a", imageOnly},
			{"tool", "b", `"done"`},
			{"user", "", attached(pngPart)},
			{"user", "", `"hurry"`},
			{"system", "", `"be brief"`},
			{"assistant", "", `"ok"`},
		}},
		{"blank text beside an image", []canon.Item{
			call("a"), result("a", text(""), png),
		}, []sent{
			{"assistant", "", ``},
			{"tool", "a", imageOnly},
			{"user", "", attached(pngPart)},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := canon.Request{Model: "m", Input: tc.input}
			up, err := New(staticKey, Options{}).buildUpstream(testTarget("https://example.com"), "sk-test", req, execution.Facts{})
			if err != nil {
				t.Fatal(err)
			}
			var body struct {
				Messages []struct {
					Role       string          `json:"role"`
					ToolCallID string          `json:"tool_call_id"`
					Content    json.RawMessage `json:"content"`
				} `json:"messages"`
			}
			if err := json.Unmarshal(up.Body, &body); err != nil {
				t.Fatal(err)
			}
			if len(body.Messages) != len(tc.want) {
				t.Fatalf("messages = %s", up.Body)
			}
			for i, m := range body.Messages {
				if got := (sent{m.Role, m.ToolCallID, string(m.Content)}); got != tc.want[i] {
					t.Errorf("message %d = %+v, want %+v", i, got, tc.want[i])
				}
			}
		})
	}
}
