package customchat

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/provider"
)

func runBody(t *testing.T, streaming bool, body string) ([]canon.Event, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contentType := "application/json"
		if streaming {
			contentType = "text/event-stream"
		}
		w.Header().Set("Content-Type", contentType)
		fmt.Fprint(w, body)
	}))
	defer srv.Close()
	c := &collector{}
	err := New(staticKey, Options{}).Run(context.Background(), provider.RunRequest{Request: testRequest(streaming), Target: testTarget(srv.URL)}, c)
	return c.events, err
}

// A gateway that does not know a count writes null. The answer is complete and
// paid for, so the turn succeeds and the known counts survive.
func TestNullUsageCountsKeepTheFinishedTurn(t *testing.T) {
	const usage = `{"prompt_tokens":5,"completion_tokens":2,"total_tokens":null,"prompt_tokens_details":{"cached_tokens":null},"completion_tokens_details":{"reasoning_tokens":null}}`
	for streaming, body := range map[bool]string{
		true:  frames(`{"choices":[{"delta":{"content":"hi"},"finish_reason":"stop"}]}`, `{"choices":[],"usage":`+usage+`}`),
		false: `{"choices":[{"message":{"content":"hi"},"finish_reason":"stop"}],"usage":` + usage + `}`,
	} {
		t.Run(fmt.Sprintf("stream=%t", streaming), func(t *testing.T) {
			events, err := runBody(t, streaming, body)
			if err != nil {
				t.Fatal(err)
			}
			fin, ok := events[len(events)-1].(canon.TurnFinished)
			if want := (canon.Usage{InputTokens: 5, OutputTokens: 2, TotalTokens: 7}); !ok || fin.Usage != want {
				t.Fatalf("terminal = %+v, want usage %+v", events[len(events)-1], want)
			}
		})
	}
}
