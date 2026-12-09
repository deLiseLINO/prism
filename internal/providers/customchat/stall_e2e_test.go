package customchat

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/deLiseLINO/prism/internal/provider"
)

// A silent-thinking upstream that only sends SSE comments and empty deltas
// must not trip the idle stall watchdog.
func TestIdleWatchdogSurvivesKeepaliveOnlyUpstream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n")
		fl.Flush()
		for i := 0; i < 10; i++ {
			time.Sleep(100 * time.Millisecond)
			if i%2 == 0 {
				fmt.Fprint(w, ": heartbeat\n\n")
			} else {
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{}}]}\n\n")
			}
			fl.Flush()
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"b\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	target := testTarget(srv.URL)
	target.Wait = provider.WaitPolicy{FirstProgress: time.Second, Idle: 300 * time.Millisecond}
	r := New(staticKey, Options{})
	err := provider.Waiting(r).Run(context.Background(), provider.RunRequest{Target: target, Request: testRequest(true)}, &collector{})
	if errors.Is(err, provider.ErrUpstreamStall) {
		t.Fatalf("watchdog cut a live stream: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
}
