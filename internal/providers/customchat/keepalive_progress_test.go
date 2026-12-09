package customchat

import (
	"strings"
	"testing"
)

type countProgress struct{ n int }

func (c *countProgress) Mark() { c.n++ }

func TestRunStreamMarksProgressOnComments(t *testing.T) {
	body := ": keep-alive\n\n" +
		"data: {\"choices\":[{\"delta\":{}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
	p := &countProgress{}
	r := &Runner{}
	if err := r.runStream(strings.NewReader(body), p, &collector{}, customTools{}, false); err != nil {
		t.Fatal(err)
	}
	if p.n < 2 {
		t.Fatalf("progress marked %d times, want at least the comment and the empty delta", p.n)
	}
}
