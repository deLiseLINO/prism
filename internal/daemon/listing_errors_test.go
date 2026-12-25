package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/deLiseLINO/prism/internal/config"
)

func TestListingFailureSaysWhatToCheck(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   []string
		hidden string
	}{
		{"rejected key", http.StatusUnauthorized, `{"error":{"message":"invalid key"}}`, []string{"401 Unauthorized", "Check the API key", "invalid key"}, `{"error"`},
		{"gateway page", http.StatusBadGateway, "\n<!doctype html><title>Bad gateway</title>", []string{"502 Bad Gateway"}, "doctype"},
		{"empty body", http.StatusNotFound, "", []string{"404 Not Found"}, "It said"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			err := listEdge(t, srv.URL)
			for _, want := range append(tc.want, strings.TrimPrefix(srv.URL, "http://")) {
				if !strings.Contains(err, want) {
					t.Errorf("%q lacks %q", err, want)
				}
			}
			if strings.Contains(err, tc.hidden) {
				t.Errorf("%q shows %q", err, tc.hidden)
			}
		})
	}
}

func TestListingFailureNamesAnUnreachableAddress(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	err := listEdge(t, srv.URL)
	if !strings.Contains(err, "couldn't reach "+strings.TrimPrefix(srv.URL, "http://")) || strings.Contains(err, `Get "`) {
		t.Fatalf("unreachable provider: %q", err)
	}
}

func listEdge(t *testing.T, baseURL string) string {
	t.Helper()
	env, _ := testEnv(t, config.Document{Version: config.SchemaVersion})
	syncer := modelSyncer{creds: env.creds, pool: env.pool, client: http.DefaultClient}
	_, err := syncer.RemoteModels(context.Background(), "edge", config.Provider{Wire: config.WireOpenAIChat, BaseURL: baseURL})
	if err == nil {
		t.Fatal("the listing worked")
	}
	return err.Error()
}
