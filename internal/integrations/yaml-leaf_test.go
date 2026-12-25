package integrations

import (
	"strings"
	"testing"
)

const userYAML = "theme: dark\n" +
	"providers:\n" +
	"  openai:\n" +
	"    baseUrl: https://api.openai.com/v1\n" +
	"    api: openai-completions\n" +
	"    apiKey: sk-user\n" +
	"    models: []\n" +
	"\n"

func testModels() []Model {
	return []Model{{ID: "gpt-5.2", Name: "GPT-5.2"}}
}

func TestYamlLeafInsertIntoExistingProviders(t *testing.T) {
	res := UpsertProviderLeaf(userYAML, "prism", NewOmpSpec(testPort, testModels()))
	if res.Kind != "written" || !res.Changed {
		t.Fatalf("expected written+changed, got %+v", res)
	}
	if !strings.Contains(res.Next, "theme: dark") {
		t.Fatalf("user bytes lost:\n%s", res.Next)
	}
	if !strings.Contains(res.Next, "openai:") {
		t.Fatalf("sibling provider lost:\n%s", res.Next)
	}
}

func TestYamlLeafIdempotent(t *testing.T) {
	first := UpsertProviderLeaf(userYAML, "prism", NewOmpSpec(testPort, testModels()))
	if first.Kind != "written" {
		t.Fatalf("expected written, got %+v", first)
	}
	second := UpsertProviderLeaf(first.Next, "prism", NewOmpSpec(testPort, testModels()))
	if second.Kind != "written" || second.Changed {
		t.Fatalf("expected no change, got %+v", second)
	}
}

func TestYamlLeafRewritesOwnRegion(t *testing.T) {
	first := UpsertProviderLeaf(userYAML, "prism", NewOmpSpec(testPort, testModels()))
	edited := strings.Replace(first.Next, "baseUrl: http://127.0.0.1:8787/v1", "baseUrl: http://mutated", 1)
	res := UpsertProviderLeaf(edited, "prism", NewOmpSpec(testPort, testModels()))
	if res.Kind != "written" || !res.Changed {
		t.Fatalf("expected rewrite-in-place, got %+v", res)
	}
	if !strings.Contains(res.Next, "theme: dark") || !strings.Contains(res.Next, "apiKey: sk-user") || strings.Contains(res.Next, "mutated") {
		t.Fatalf("rewrite lost user bytes or kept foreign edit:\n%s", res.Next)
	}
	again := UpsertProviderLeaf(res.Next, "prism", NewOmpSpec(testPort, testModels()))
	if again.Changed {
		t.Fatal("rewrite is not idempotent")
	}
}

func TestYamlLeafNormalizesEmptyFlowProviders(t *testing.T) {
	res := UpsertProviderLeaf("providers: {}\n", "prism", NewOmpSpec(testPort, testModels()))
	if res.Kind != "written" || !res.Changed {
		t.Fatalf("expected written+changed for empty flow providers, got %+v", res)
	}
	if !strings.HasPrefix(res.Next, "providers:\n") || strings.Contains(res.Next, "{}") {
		t.Fatalf("expected normalized block providers, got:\n%s", res.Next)
	}
	if !strings.Contains(res.Next, "  prism:\n") {
		t.Fatalf("prism leaf missing:\n%s", res.Next)
	}
	again := UpsertProviderLeaf(res.Next, "prism", NewOmpSpec(testPort, testModels()))
	if again.Kind != "written" || again.Changed {
		t.Fatalf("normalization not idempotent: %+v", again)
	}
}

func TestYamlLeafRefusesNonEmptyFlow(t *testing.T) {
	res := UpsertProviderLeaf("providers: {openai: {api: x}}\n", "prism", NewOmpSpec(testPort, testModels()))
	if res.Kind != "refused" || !strings.Contains(res.Reason, "models.yml has `providers` written on one line") {
		t.Fatalf("expected flow refusal for non-empty mapping, got %+v", res)
	}
}

func TestYamlLeafRemoveLeavesEmptyFlowUntouched(t *testing.T) {
	res := RemoveProviderLeaf("providers: {}\n", "prism")
	if res.Kind != "written" || res.Changed {
		t.Fatalf("rollback must not touch user bytes, got %+v", res)
	}
	if res.Next != "providers: {}\n" {
		t.Fatalf("rollback rewrote flow container: %q", res.Next)
	}
}

func TestYamlLeafRefusesTabs(t *testing.T) {
	res := UpsertProviderLeaf("providers:\n\topenai:\n\t\t models: []\n", "prism", NewOmpSpec(testPort, testModels()))
	if res.Kind != "refused" || !strings.Contains(res.Reason, "models.yml is indented with tabs") {
		t.Fatalf("expected tab refusal, got %+v", res)
	}
}

func TestYamlLeafRefusesDuplicateTop(t *testing.T) {
	src := "providers:\n  a: {}\n---\nproviders:\n  b: {}\n"
	res := UpsertProviderLeaf(src, "prism", NewOmpSpec(testPort, testModels()))
	if res.Kind != "refused" || !strings.Contains(res.Reason, "more than one `providers` section") {
		t.Fatalf("expected duplicate refusal, got %+v", res)
	}
}

func TestYamlLeafRemovePrunesEmptyContainer(t *testing.T) {
	res := UpsertProviderLeaf("", "prism", NewOmpSpec(testPort, testModels()))
	if res.Kind != "written" {
		t.Fatalf("expected written, got %+v", res)
	}
	strip := RemoveProviderLeaf(res.Next, "prism")
	if strip.Kind != "written" {
		t.Fatalf("expected written remove, got %+v", strip)
	}
	if strip.Next != "" {
		t.Fatalf("expected empty after rollback of fresh doc, got %q", strip.Next)
	}
}

func TestYamlLeafReadEndpoint(t *testing.T) {
	res := UpsertProviderLeaf(userYAML, "prism", NewOmpSpec(testPort, testModels()))
	if res.Kind != "written" {
		t.Fatalf("expected written, got %+v", res)
	}
	read := ReadProviderLeaf(res.Next, "prism")
	if read.Kind != "present" || read.BaseURL == nil || *read.BaseURL != "http://127.0.0.1:8787/v1" {
		t.Fatalf("expected present+url, got %+v", read)
	}
	missing := ReadProviderLeaf("providers:\n  openai: {}\n", "prism")
	if missing.Kind != "absent" {
		t.Fatalf("expected absent, got %+v", missing)
	}
}

func TestYamlLeafPerModelAPI(t *testing.T) {
	models := []Model{
		{ID: "router/claude", Name: "router/claude", API: "anthropic-messages"},
		{ID: "router/gpt", Name: "router/gpt"},
	}
	got := RenderProviderLeaf("prism", NewOmpSpec(testPort, models), 2)
	claude := "      - id: router/claude\n        name: router/claude\n        api: anthropic-messages\n        input:\n"
	gpt := "      - id: router/gpt\n        name: router/gpt\n        input:\n"
	if !strings.Contains(got, claude) || !strings.Contains(got, gpt) {
		t.Fatalf("per-model api misplaced:\n%s", got)
	}
	if strings.Count(got, "api: anthropic-messages") != 1 {
		t.Fatalf("api leaked to other models:\n%s", got)
	}
	if !strings.Contains(got, "\n    auth: apiKey\n") {
		t.Fatalf("provider auth mode missing:\n%s", got)
	}
}

func TestYamlLeafNoAuthWithoutPerModelAPI(t *testing.T) {
	got := RenderProviderLeaf("prism", NewOmpSpec(testPort, testModels()), 2)
	if strings.Contains(got, "auth:") {
		t.Fatalf("auth written without a per-model api:\n%s", got)
	}
}

func TestYamlLeafImageModelsOnly(t *testing.T) {
	spec := NewOmpSpec(testPort, nil)
	spec.ImageModels = []Model{{ID: "gw/img-model-a", Name: "gw/img-model-a", ContextWindow: 128000, API: "anthropic-messages"}}
	got := RenderProviderLeaf("prism", spec, 2)
	want := strings.Join([]string{
		"  prism:",
		"    baseUrl: http://127.0.0.1:8787/v1",
		"    api: openai-completions",
		"    apiKey: prism-loopback",
		"    models:",
		"      - id: gw/img-model-a",
		"        name: gw/img-model-a",
		"        api: openai-images",
		"        input:",
		"          - text",
		"          - image",
	}, "\n")
	if got != want {
		t.Fatalf("image-only leaf:\n%s\nwant:\n%s", got, want)
	}
}
