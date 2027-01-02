package integrations

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOmpDiscoveryKeepsTheRestOfTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.yml")
	before := "# mine\nproviders:\n  prism: # keep\n    baseUrl: http://127.0.0.1:10200/v1\n    apiKey: a\n    models: [{id: q}]\n"
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := OmpDiscoverySpec{BaseURL: "https://edge.example/v1", APIKey: "sk-one", ModelAPIs: map[string]string{"claude-*": "messages"}}
	write := func(want string) string {
		t.Helper()
		out, err := WriteOmpDiscovery(LocalIO{}, path, "acme", spec)
		if err != nil || out.Kind != want {
			t.Fatalf("outcome %+v, error %v, want %s", out, err, want)
		}
		text, _ := os.ReadFile(path)
		return string(text)
	}
	if got := write(OutcomeWritten); !strings.HasPrefix(got, before) || !strings.Contains(got, "sk-one") {
		t.Fatalf("other providers changed:\n%s", got)
	}
	write(OutcomeUnchanged)
	spec.APIKey = "sk-two"
	if got := write(OutcomeWritten); strings.Contains(got, "sk-one") || strings.Count(got, "acme:") != 1 {
		t.Fatalf("old key or a second entry left:\n%s", got)
	}
	if _, err := RemoveOmpDiscovery(LocalIO{}, path, "acme"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != before {
		t.Fatalf("removal did not restore the file:\n%s", got)
	}
}

func TestOmpDiscoveryRefusesPrismProvider(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.yml")
	state := layoutState{Version: 1, Providers: map[string]layoutEntry{"acme": {ID: "acme"}}}
	if err := saveLayoutState(LocalIO{}, path, state); err != nil {
		t.Fatal(err)
	}
	out, err := WriteOmpDiscovery(LocalIO{}, path, "acme", OmpDiscoverySpec{BaseURL: "https://edge.example/v1", APIKey: "k"})
	if err != nil || out.Kind != OutcomeRefused {
		t.Fatalf("outcome %+v, error %v", out, err)
	}
}
