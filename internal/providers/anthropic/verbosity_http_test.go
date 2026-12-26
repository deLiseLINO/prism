package anthropic

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/provider"
)

// Clients send verbosity by default, so a wire without the field must serve
// the request as if it was not set.
func TestVerbosityLeavesTheRequestUnchanged(t *testing.T) {
	r := New(Options{})
	plain, err := r.render(baseRequest(), &provider.Target{}, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, verbosity := range []canon.TextVerbosity{canon.VerbosityLow, canon.VerbosityMedium, canon.VerbosityHigh} {
		req := baseRequest()
		req.Text.Verbosity = verbosity
		hinted, err := r.render(req, &provider.Target{}, true)
		if err != nil {
			t.Fatal(err)
		}
		if string(hinted.body) != string(plain.body) {
			t.Fatalf("body = %s, want %s", hinted.body, plain.body)
		}
	}
}

func TestNativeThinkingSamplingRejectsBeforeDispatch(t *testing.T) {
	calls := 0
	up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
	defer up.Close()
	req := baseRequest()
	req.Reasoning.Effort = canon.EffortHigh
	err := New(Options{HTTP: up.Client()}).Run(t.Context(), provider.RunRequest{Request: req, Target: provider.Target{BaseURL: up.URL}}, &collectingSink{})
	var re *provider.RunError
	if !errors.As(err, &re) || re.Class != provider.ClassInvalidRequest || calls != 0 {
		t.Fatalf("error=%v calls=%d", err, calls)
	}
}

func TestNativeBetweenToolsRejectsUnrepresentableEffortHTTP(t *testing.T) {
	calls := 0
	up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
	defer up.Close()
	req := baseRequest()
	req.Reasoning = canon.ReasoningConfig{BetweenTools: true, Effort: canon.EffortMinimal}
	err := New(Options{HTTP: up.Client()}).Run(t.Context(), provider.RunRequest{Request: req, Target: provider.Target{BaseURL: up.URL}}, &collectingSink{})
	var re *provider.RunError
	if !errors.As(err, &re) || re.Class != provider.ClassInvalidRequest || calls != 0 {
		t.Fatalf("error=%v calls=%d", err, calls)
	}
}
