package integrations

import (
	"strings"
	"testing"
)

// mediaModels are named with prefix. chat and responses are the apis of the
// models whose api depends on the layout.
func mediaModels(prefix, chat, responses string) []Model {
	high := []string{"high"}
	return []Model{
		{ID: prefix + "chat", Name: prefix + "chat", API: chat, ReasoningEfforts: high, AudioInput: true, VideoInput: true},
		{ID: prefix + "plain", Name: prefix + "plain", API: responses, ReasoningEfforts: high},
		{ID: prefix + "sound", Name: prefix + "sound", API: responses, ReasoningEfforts: high, AudioInput: true},
		{ID: prefix + "tool", Name: prefix + "tool", API: apiResponses, ReasoningEfforts: high, ImageInput: true, AudioInput: true, VideoInput: true},
	}
}

// ompMediaModels is the models list omp must get. The chat model gets the
// inputs alone, the one without media stays as it was, and only the Responses
// model with video offers video_read. The name always carries the provider.
func ompMediaModels(prefix string) string {
	const thinking = `        reasoning: true
        thinking:
          mode: effort
          efforts:
            - high
          defaultLevel: high`
	return strings.NewReplacer("@", prefix, "        $thinking", thinking).Replace(`    models:
      - id: @chat
        name: gw/chat
        input:
          - text
          - audio
          - video
        $thinking
      - id: @plain
        name: gw/plain
        input:
          - text
        $thinking
      - id: @sound
        name: gw/sound
        input:
          - text
          - audio
        $thinking
      - id: @tool
        name: gw/tool
        api: openai-responses
        input:
          - text
          - image
          - audio
          - video
        compat:
          supportsVideoRead: true
        $thinking`)
}

func TestOmpMediaModels(t *testing.T) {
	shared := mediaModels("gw/", "", "")
	split := LayoutProvider{ID: "gw", Models: mediaModels("", "", "")}
	// A direct provider names the api of every model.
	direct := LayoutProvider{ID: "gw", Models: mediaModels("", apiChat, apiResponses), Upstream: &Upstream{BaseURL: "https://gw.example/v1", APIKey: "sk-gw", API: apiChat}}
	header := func(name, base, key string) string {
		return "  " + name + ":\n    baseUrl: " + base + "\n    api: openai-completions\n    apiKey: " + key + "\n    auth: apiKey\n"
	}
	loopback := "http://127.0.0.1:" + itoa(testPort)
	directModels := strings.NewReplacer("name: gw/plain\n", "name: gw/plain\n        api: openai-responses\n", "name: gw/sound\n", "name: gw/sound\n        api: openai-responses\n").Replace(ompMediaModels(""))
	for _, c := range []struct {
		name   string
		layout Layout
		want   string
	}{
		{"shared", Layout{}, header("prism", loopback+"/v1", "prism-loopback") + ompMediaModels("gw/")},
		{"split", Layout{Split: true, Providers: []LayoutProvider{split}}, header("gw", loopback+"/providers/gw/v1", "prism-loopback") + ompMediaModels("")},
		{"direct", Layout{Split: true, Providers: []LayoutProvider{direct}}, header("gw", "https://gw.example/v1", "sk-gw") + directModels},
		{"direct served by the daemon", Layout{Split: true, Providers: []LayoutProvider{direct.throughDaemon()}}, header("gw", loopback+"/providers/gw/v1", "prism-loopback") + ompMediaModels("")},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := tempFile(t, t.TempDir(), "models.yml", "")
			outcome := WriteOmpConfig(LocalIO{}, OmpOptions{ModelsPath: path, Port: testPort, Models: shared, LayoutSource: func() Layout { return c.layout }})
			if outcome.Kind != OutcomeWritten {
				t.Fatalf("apply: %+v", outcome)
			}
			if got, want := readFile(t, path), "providers:\n"+c.want+"\n"; got != want {
				t.Fatalf("models.yml:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}
