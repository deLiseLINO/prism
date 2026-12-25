package customresponses

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/provider"
)

func TestNullUsageCountsKeepTheFinishedTurn(t *testing.T) {
	const response = `{"status":"completed","output":[],"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":null,"input_tokens_details":{"cached_tokens":null},"output_tokens_details":{"reasoning_tokens":null}}}`
	for _, streaming := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", streaming), func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if streaming {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":%s}\n\n", response)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, response)
			}))
			defer upstream.Close()
			sink := &collector{}
			err := New(nil, Options{}).Run(context.Background(), provider.RunRequest{Target: provider.Target{Provider: "edge", Wire: provider.WireResponses, BaseURL: upstream.URL}, Request: canon.Request{Model: "m", Stream: streaming}}, sink)
			if err != nil {
				t.Fatal(err)
			}
			fin, ok := sink.events[len(sink.events)-1].(canon.TurnFinished)
			if want := (canon.Usage{InputTokens: 5, OutputTokens: 2, TotalTokens: 7}); !ok || fin.Usage != want {
				t.Fatalf("terminal = %+v, want usage %+v", sink.events[len(sink.events)-1], want)
			}
		})
	}
}
