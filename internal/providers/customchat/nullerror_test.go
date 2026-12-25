package customchat

import (
	"testing"

	"github.com/deLiseLINO/prism/internal/canon"
)

// Gateways that serialize every field put "error": null into healthy chunks.
func TestStreamNullErrorIsNotAFailure(t *testing.T) {
	events, err := runBody(t, true, frames(
		`{"error":null,"choices":[{"delta":{"content":"hi"}}]}`,
		`{"error":null,"choices":[{"delta":{},"finish_reason":"stop"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := events[len(events)-1].(canon.TurnFinished); !ok {
		t.Fatalf("terminal = %+v", events[len(events)-1])
	}
}
