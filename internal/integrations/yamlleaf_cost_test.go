package integrations

import (
	"strings"
	"testing"
)

func TestOmpMessagesSendsNamedEfforts(t *testing.T) {
	m := Model{ID: "gateway/example", API: "anthropic-messages", ReasoningEfforts: []string{"high", "max"}}
	got := RenderProviderLeaf("prism", NewOmpSpec(testPort, []Model{m}), 2)
	if !strings.Contains(got, "mode: anthropic-adaptive") || !strings.Contains(got, "- max") {
		t.Fatal(got)
	}
}

func TestYamlLeafWritesCost(t *testing.T) {
	models := []Model{
		{ID: "codex/model-alpha", Name: "codex/model-alpha", ContextWindow: 1050000, MaxOutputTokens: 128000, ReasoningEfforts: []string{"low"},
			Cost: &ModelCost{Input: 8, Output: 40, CacheRead: 0.4, CacheWrite: 10,
				LongContext: &ModelLongContext{InputThreshold: 272000, Input: 16, Output: 60, CacheRead: 0.8, CacheWrite: 20}}},
		{ID: "gw/free", Name: "gw/free", Cost: &ModelCost{Input: 0.15, Output: 0.6}},
		{ID: "gw/unpriced", Name: "gw/unpriced"},
	}
	got := RenderProviderLeaf("prism", NewOmpSpec(testPort, models), 2)
	priced := strings.Join([]string{
		"        contextWindow: 1050000",
		"        maxTokens: 128000",
		"        cost:",
		"          input: 8",
		"          output: 40",
		"          cacheRead: 0.4",
		"          cacheWrite: 10",
		"          longContext:",
		"            inputThreshold: 272000",
		"            input: 16",
		"            output: 60",
		"            cacheRead: 0.8",
		"            cacheWrite: 20",
		"        reasoning: true",
	}, "\n")
	if !strings.Contains(got, priced) {
		t.Fatalf("priced model block missing:\n%s", got)
	}
	partial := "        cost:\n          input: 0.15\n          output: 0.6\n          cacheRead: 0\n          cacheWrite: 0\n"
	if !strings.Contains(got, partial) {
		t.Fatalf("partial cost must still write all four rates:\n%s", got)
	}
	if strings.Count(got, "cost:") != 2 {
		t.Fatalf("cost written for an unpriced model:\n%s", got)
	}
}

func TestOmpApplyRewritesLeafWhenPriceChanges(t *testing.T) {
	models := []Model{{ID: "codex/model-alpha", Name: "codex/model-alpha"}}
	first := UpsertProviderLeaf("", "prism", NewOmpSpec(testPort, models))
	models[0].Cost = &ModelCost{Input: 8, Output: 40}
	second := UpsertProviderLeaf(first.Next, "prism", NewOmpSpec(testPort, models))
	if second.Kind != "written" || !second.Changed || !strings.Contains(second.Next, "input: 8") {
		t.Fatalf("price change not applied: %+v", second)
	}
	again := UpsertProviderLeaf(second.Next, "prism", NewOmpSpec(testPort, models))
	if again.Changed {
		t.Fatalf("same price rewrote the leaf")
	}
}
