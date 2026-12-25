package gemini_test

import (
	"encoding/json"
	"testing"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/providers/gemini"
	"github.com/deLiseLINO/prism/internal/reasonenv"
)

func TestResultsReachTheirCallsAcrossInterruptedTurns(t *testing.T) {
	text := func(role canon.Role, s string) canon.Item {
		return canon.Message{Role: role, Content: []canon.Content{canon.TextContent{Text: s}}}
	}
	call := func(id string) canon.Item {
		return canon.FunctionCall{CallID: canon.CallID(id), Name: "read", Arguments: []byte(`{}`), State: canon.OpaqueRef{Store: "s", Key: testSignature}}
	}
	result := func(id string) canon.Item {
		return canon.FunctionOutput{CallID: canon.CallID(id), Output: []canon.Content{canon.TextContent{Text: "result " + id}}}
	}
	const (
		c1      = `{"functionCall":{"name":"read","args":{},"id":"c1"},"thoughtSignature":"` + testSignature + `"}`
		c2      = `{"functionCall":{"name":"read","args":{},"id":"c2"},"thoughtSignature":"` + testSignature + `"}`
		r1      = `{"functionResponse":{"name":"read","response":{"result":"result c1"},"id":"c1"}}`
		r2      = `{"functionResponse":{"name":"read","response":{"result":"result c2"},"id":"c2"}}`
		missing = `{"functionResponse":{"name":"read","response":{"result":"[missing tool_result for this tool_use in history]"},"id":"c1"}}`
	)
	for _, tc := range []struct {
		name  string
		items []canon.Item
		want  string
	}{
		{
			"text between parallel calls",
			[]canon.Item{call("c1"), text(canon.RoleAssistant, "and the other"), call("c2"), result("c1"), result("c2")},
			`[{"role":"model","parts":[` + c1 + `,{"text":"and the other"},` + c2 + `]},{"role":"user","parts":[` + r1 + `,` + r2 + `]}]`,
		},
		{
			"thought between parallel calls",
			[]canon.Item{call("c1"), canon.ReasoningItem{Content: "hm", Signature: reasonenv.EncodeSignature("s", testSignature, "hm")}, call("c2"), result("c1"), result("c2")},
			`[{"role":"model","parts":[` + c1 + `,{"text":"hm","thought":true,"thoughtSignature":"` + testSignature + `"},` + c2 + `]},{"role":"user","parts":[` + r1 + `,` + r2 + `]}]`,
		},
		{
			"user note before the result",
			[]canon.Item{call("c1"), text(canon.RoleUser, "hurry"), result("c1")},
			`[{"role":"model","parts":[` + c1 + `]},{"role":"user","parts":[` + r1 + `]},{"role":"user","parts":[{"text":"hurry"}]}]`,
		},
		{
			"interrupted call without a result",
			[]canon.Item{call("c1"), text(canon.RoleAssistant, "stopped"), text(canon.RoleUser, "go on")},
			`[{"role":"model","parts":[` + c1 + `]},{"role":"user","parts":[` + missing + `]},{"role":"model","parts":[{"text":"stopped"}]},{"role":"user","parts":[{"text":"go on"}]}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, contents, err := gemini.BuildContents(nil, tc.items, gemini.ContentsOptions{Wire: "gemini", Origin: "s"})
			if err != nil {
				t.Fatal(err)
			}
			got, err := json.Marshal(contents)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Fatalf("contents =\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}
