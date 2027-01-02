package providersetup

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestErrorsNeverShowTheKey(t *testing.T) {
	const key = "sk-very-secret"
	srv := httptest.NewServer(http.NotFoundHandler())
	gone := srv.URL
	defer srv.Close()
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	home := t.TempDir()
	for name, link := range map[string]string{
		"replaced key":  gone + "/u/" + key,
		"no answer":     closed.URL + "/u/" + key,
		"plain http":    "http://edge.example/u/" + key,
		"not a link":    "https://edge.example/" + key,
		"query in link": "https://edge.example/u/" + key + "?a=b",
	} {
		var out bytes.Buffer
		err := Add(context.Background(), Options{Home: home, Out: &out, LookPath: func(string) (string, error) { return "", errors.New("none") }}, link)
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		if strings.Contains(err.Error()+out.String(), key) {
			t.Errorf("%s: the key is in the output: %v %s", name, err, out.String())
		}
	}
}

func TestRemoveWorksWithAReplacedKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/u/new" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"id":"acme","base_url":"http://` + r.Host + `/v1","api_key":"new","model_apis":{"claude-*":"messages"}}`))
	}))
	defer srv.Close()
	home := t.TempDir()
	path := filepath.Join(home, ".omp", "agent", "models.yml")
	before := "providers:\n  mine:\n    baseUrl: http://x/v1\n    apiKey: a\n"
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	o := Options{Home: home, Out: &bytes.Buffer{}, LookPath: func(string) (string, error) { return "", errors.New("none") }}
	if err := Add(context.Background(), o, srv.URL+"/u/new"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); !strings.Contains(string(got), "acme:") {
		t.Fatalf("not added:\n%s", got)
	}
	if err := Remove(context.Background(), o, srv.URL+"/u/old"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != before {
		t.Fatalf("not restored:\n%s", got)
	}
}
