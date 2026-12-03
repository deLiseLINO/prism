package anthropic

import (
	"strings"
	"testing"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/provider"
)

// A target that allows automatic caching sends Prism's implicit marks as
// block-level cache_control; a target that turns it off sends none.
func TestBuildRequestPlacesImplicitCacheMarksPerTarget(t *testing.T) {
	request := canon.Request{
		Model:        "m",
		PromptCache:  canon.PromptCacheOptions{Implicit: true},
		Instructions: []canon.Content{canon.TextContent{Text: "rules"}},
		Input:        []canon.Item{canon.Message{Role: canon.RoleUser, Content: []canon.Content{canon.TextContent{Text: "hi"}}}},
	}
	for _, tc := range []struct {
		auto  bool
		marks int
	}{{true, 2}, {false, 0}} {
		out, err := New(Options{}).buildRequest(provider.RunRequest{Request: request, Target: provider.Target{APIKeyRef: "k", AutoPromptCache: tc.auto}})
		if err != nil {
			t.Fatalf("buildRequest: %v", err)
		}
		body := decodeBody(t, out.body)
		if _, ok := body["cache_control"]; ok {
			t.Fatalf("auto=%t: request-level cache_control sent", tc.auto)
		}
		if got := strings.Count(string(out.body), `"cache_control"`); got != tc.marks {
			t.Fatalf("auto=%t: %d cache_control marks, want %d in %s", tc.auto, got, tc.marks, out.body)
		}
	}
}
