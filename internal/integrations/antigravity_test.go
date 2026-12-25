package integrations

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func antigravityFile(t *testing.T, path string) (doc struct {
	Gateway      *antigravityGateway `json:"gateway"`
	Models       *antigravityModels  `json:"models"`
	UserSettings json.RawMessage     `json:"userSettings"`
}) {
	t.Helper()
	if err := json.Unmarshal([]byte(readFile(t, path)), &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestAntigravityWritesOneEntryPerEffort(t *testing.T) {
	path := tempFile(t, t.TempDir(), "config.json", "{\n  \"userSettings\": {\"voiceSpeed\": 1.75}\n}\n")
	module := NewAntigravity(AntigravityOptions{ConfigPath: path, Port: testPort, Models: []Model{
		{ID: "router/think", Name: "router/think", ContextWindow: 400000, MaxOutputTokens: 64000, ImageInput: true, ReasoningEfforts: []string{"off", "low", "high", "max"}, DefaultReasoningEffort: "high"},
		{ID: "edge/plain", Name: "edge/plain", ReasoningEfforts: []string{"off"}},
	}})
	if result := module.Apply(); !result.OK {
		t.Fatal(result)
	}
	doc := antigravityFile(t, path)
	if *doc.Gateway != (antigravityGateway{Enabled: true, URL: "http://127.0.0.1:8787", APIKey: prismApiKey, WireProtocol: "genai"}) {
		t.Errorf("gateway = %+v", *doc.Gateway)
	}
	var got []string
	for _, m := range doc.Models.List {
		got = append(got, m.ModelID+"|"+m.DisplayName)
		// The client refuses to send anything unless both limits fit.
		if m.MaxTokens <= 0 || m.MaxOutputTokens <= 0 || m.MaxOutputTokens*2 > m.MaxTokens {
			t.Errorf("limits of %s: %d/%d", m.ModelID, m.MaxTokens, m.MaxOutputTokens)
		}
	}
	want := "edge/plain|edge/plain,router/think@effort-low|router/think (Low),router/think@effort-high|router/think (High),router/think@effort-max|router/think (Max)"
	if strings.Join(got, ",") != want {
		t.Errorf("models = %v", got)
	}
	if !doc.Models.List[1].SupportsImages || doc.Models.List[0].SupportsImages {
		t.Error("image support does not follow the model")
	}
	if string(doc.UserSettings) != `{"voiceSpeed": 1.75}` {
		t.Errorf("user settings changed: %s", doc.UserSettings)
	}
}

func TestAntigravityAsksBeforeReplacingAnotherGateway(t *testing.T) {
	seed := "{\n  \"gateway\": {\n    \"enabled\": true,\n    \"url\": \"https://mock.invalid\",\n    \"apiKey\": \"user-key\"\n  }\n}\n"
	path := tempFile(t, t.TempDir(), "config.json", seed)
	module := NewAntigravity(AntigravityOptions{ConfigPath: path, Port: testPort, Models: []Model{{ID: "router/model"}}})
	if status := module.Status(); status.Managed || status.Blocked {
		t.Fatalf("foreign gateway status %+v", status)
	}
	if result := module.Apply(); result.OK || !result.Retryable || result.Conflict != "" {
		t.Fatalf("unconfirmed takeover %+v", result)
	}
	if readFile(t, path) != seed {
		t.Fatal("refusal changed the file")
	}
	if result := module.ApplyForced(); !result.OK {
		t.Fatal(result)
	}
	if result := module.Rollback(); !result.OK || readFile(t, path) != seed {
		t.Fatalf("rollback %+v\n%s", result, readFile(t, path))
	}
}

// The client rewrites the file with its own settings while Prism is applied.
func TestAntigravityRollbackKeepsSettingsSavedMeanwhile(t *testing.T) {
	path := tempFile(t, t.TempDir(), "config.json", "{\n  \"userSettings\": {\n    \"voiceSpeed\": 1\n  }\n}\n")
	module := NewAntigravity(AntigravityOptions{ConfigPath: path, Port: testPort, Models: []Model{{ID: "router/model"}}})
	if result := module.Apply(); !result.OK {
		t.Fatal(result)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(readFile(t, path)), &doc); err != nil {
		t.Fatal(err)
	}
	doc["userSettings"] = map[string]any{"voiceSpeed": 2}
	doc["sidecars"] = map[string]any{}
	raw, _ := json.Marshal(doc)
	writeFileOrDie(t, path, string(raw))
	if status := module.Status(); !status.Managed || status.Conflict != "" {
		t.Fatalf("status after client save %+v", status)
	}
	if result := module.Rollback(); !result.OK {
		t.Fatal(result)
	}
	var after map[string]any
	if err := json.Unmarshal([]byte(readFile(t, path)), &after); err != nil {
		t.Fatal(err)
	}
	if after["gateway"] != nil || after["models"] != nil || after["sidecars"] == nil || after["userSettings"].(map[string]any)["voiceSpeed"] != 2.0 {
		t.Fatalf("after rollback: %v", after)
	}
}

func TestAntigravityDetectsClientWithoutConfig(t *testing.T) {
	home := t.TempDir()
	module := NewAntigravity(AntigravityOptions{Home: home, Port: testPort, Models: []Model{{ID: "router/model"}}})
	if module.Status().Installed {
		t.Fatal("empty home reported as installed")
	}
	tempFile(t, filepath.Join(home, ".gemini", "antigravity"), "state", "")
	if !module.Status().Installed {
		t.Fatal("client data not detected")
	}
	path := AntigravityConfigPath(home)
	if result := module.Apply(); !result.OK || antigravityFile(t, path).Gateway == nil {
		t.Fatalf("apply without a file: %+v", result)
	}
	if result := module.Rollback(); !result.OK || localFileExists(path) {
		t.Fatalf("rollback left the created file: %+v", result)
	}
}
