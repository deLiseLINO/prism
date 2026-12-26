package customchat

import (
	"testing"

	"github.com/deLiseLINO/prism/internal/canon"
)

func answerOf(events []canon.Event) (thinking, text string) {
	for _, event := range events {
		finished, ok := event.(canon.ItemFinished)
		if !ok {
			continue
		}
		switch item := finished.Item.(type) {
		case canon.ReasoningItem:
			thinking += item.Content
		case canon.Message:
			for _, content := range item.Content {
				text += content.(canon.TextContent).Text
			}
		}
	}
	return thinking, text
}

// Reasoning models send the content as a list of thinking and text parts. In a
// stream one chunk can close the thinking and open the answer, and the rest of
// the answer follows as plain strings.
func TestContentPartsReachTheClient(t *testing.T) {
	for name, tc := range map[string]struct {
		streaming bool
		body      string
	}{
		"stream": {true, frames(
			`{"choices":[{"delta":{"content":[{"type":"thinking","thinking":[{"type":"text","text":"let me "}]}]}}]}`,
			`{"choices":[{"delta":{"content":[{"type":"thinking","thinking":[{"type":"text","text":"count"}],"closed":true},{"type":"text","text":"3"}]}}]}`,
			`{"choices":[{"delta":{"content":"91"},"finish_reason":"stop"}]}`)},
		"whole": {false, `{"choices":[{"message":{"content":[{"type":"thinking","thinking":[{"type":"text","text":"let me count"}]},{"type":"text","text":"391"}]},"finish_reason":"stop"}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			events, err := runBody(t, tc.streaming, tc.body)
			if err != nil {
				t.Fatal(err)
			}
			if thinking, text := answerOf(events); thinking != "let me count" || text != "391" {
				t.Fatalf("thinking=%q text=%q", thinking, text)
			}
		})
	}
}

// A part the client cannot be shown must not turn into a successful answer
// with a hole in it.
func TestUnknownContentPartFailsTheTurn(t *testing.T) {
	for streaming, body := range map[bool]string{
		true:  frames(`{"choices":[{"delta":{"content":[{"type":"hologram"}]},"finish_reason":"stop"}]}`),
		false: `{"choices":[{"message":{"content":[{"type":"hologram"}]},"finish_reason":"stop"}]}`,
	} {
		if _, err := runBody(t, streaming, body); err == nil {
			t.Errorf("stream=%t: unknown part accepted", streaming)
		}
	}
}
