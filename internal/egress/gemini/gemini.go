// Package gemini writes canonical events as a Google generateContent answer.
package gemini

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/egress"
	ingress "github.com/deLiseLINO/prism/internal/ingress/gemini"
	"github.com/deLiseLINO/prism/internal/provider"
	"github.com/deLiseLINO/prism/internal/routing"
)

type Egress struct {
	w      http.ResponseWriter
	stream bool
	status func(canon.Failure) int

	header   egress.ResponseHeader
	begun    bool
	terminal bool
	commit   provider.CommitState

	seen  map[canon.ItemID]string
	parts []part
}

var _ egress.Egress = (*Egress)(nil)

// New writes to w. status maps a failure to its HTTP status: a stream that
// failed before any output still answers with it.
func New(w http.ResponseWriter, stream bool, status func(canon.Failure) int) *Egress {
	return &Egress{w: w, stream: stream, status: status, seen: make(map[canon.ItemID]string)}
}

func (e *Egress) Begin(h egress.ResponseHeader) error {
	if e.begun {
		return errors.New("egress/gemini: begin called twice")
	}
	e.begun = true
	e.header = h
	e.commit = provider.ResponseStarted
	if e.stream {
		e.w.Header().Set("Content-Type", "text/event-stream")
		e.w.Header().Set("Cache-Control", "no-cache")
	} else {
		e.w.Header().Set("Content-Type", "application/json")
	}
	return nil
}

func (e *Egress) Frame(ev canon.Event) error {
	if !e.begun {
		return errors.New("egress/gemini: frame before begin")
	}
	if e.terminal {
		return errors.New("egress/gemini: frame after terminal")
	}
	switch ev := ev.(type) {
	case canon.TextDelta:
		return e.text(ev.ItemID, ev.Text, false)
	case canon.ReasoningDelta:
		return e.text(ev.ItemID, ev.Text, true)
	case canon.ItemFinished:
		return e.itemFinished(ev.Item)
	case canon.TurnFinished:
		return e.turnFinished(ev)
	case canon.TurnFailed:
		return e.turnFailed(ev.Failure)
	}
	return nil
}

func (e *Egress) Lifecycle() routing.ResponseLifecycle { return e }

func (e *Egress) CommitState() provider.CommitState { return e.commit }

func (e *Egress) Flush() error {
	if !e.terminal {
		return errors.New("egress/gemini: flush before terminal event")
	}
	return nil
}

func (e *Egress) text(id canon.ItemID, text string, thought bool) error {
	if text == "" {
		return nil
	}
	e.seen[id] += text
	return e.part(part{Text: text, Thought: thought})
}

// itemFinished writes what the deltas left out. A call is written whole: the
// client reads one part per call.
func (e *Egress) itemFinished(item canon.Item) error {
	switch it := item.(type) {
	case canon.Message:
		var text strings.Builder
		for _, c := range it.Content {
			if t, ok := c.(canon.TextContent); ok {
				text.WriteString(t.Text)
			}
		}
		return e.rest(it.ID, text.String(), false)
	case canon.ReasoningItem:
		text := it.Content
		if text == "" {
			for _, s := range it.Summary {
				text += s.Text
			}
		}
		return e.rest(it.ID, text, true)
	case canon.FunctionCall:
		args := json.RawMessage(it.Arguments)
		if len(strings.TrimSpace(string(args))) == 0 {
			args = json.RawMessage("{}")
		}
		var object map[string]json.RawMessage
		if err := json.Unmarshal(args, &object); err != nil {
			return fmt.Errorf("egress/gemini: arguments of %s are not a JSON object: %w", it.Name, err)
		}
		id := it.CallID
		if id == "" {
			id = canon.CallID(it.ID)
		}
		return e.part(part{
			FunctionCall:     &functionCall{ID: string(id), Name: string(it.Name), Args: args},
			ThoughtSignature: ingress.SealCall(id, it.State),
		})
	}
	return nil
}

func (e *Egress) rest(id canon.ItemID, final string, thought bool) error {
	seen := e.seen[id]
	if !strings.HasPrefix(final, seen) {
		return errors.New("egress/gemini: final text conflicts with deltas")
	}
	return e.text(id, final[len(seen):], thought)
}

func (e *Egress) part(p part) error {
	e.commit = provider.OutputCommitted
	if e.stream {
		return e.writeChunk(e.response([]part{p}, "", nil))
	}
	if n := len(e.parts); n > 0 && p.FunctionCall == nil && e.parts[n-1].FunctionCall == nil && e.parts[n-1].Thought == p.Thought {
		e.parts[n-1].Text += p.Text
		return nil
	}
	e.parts = append(e.parts, p)
	return nil
}

func (e *Egress) turnFinished(ev canon.TurnFinished) error {
	finish := "STOP"
	if reason, incomplete := ev.Status.Reason(); incomplete {
		switch reason {
		case canon.IncompleteMaxOutputTokens:
			finish = "MAX_TOKENS"
		case canon.IncompleteContentFilter:
			finish = "SAFETY"
		default:
			return e.turnFailed(canon.Failure{Reason: canon.FailUpstreamTransport, Message: "upstream stream ended early"})
		}
	}
	e.terminal = true
	usage := &usageMetadata{
		PromptTokenCount:        ev.Usage.InputTokens,
		CandidatesTokenCount:    max(0, ev.Usage.OutputTokens-ev.Usage.ReasoningTokens),
		ThoughtsTokenCount:      ev.Usage.ReasoningTokens,
		CachedContentTokenCount: ev.Usage.CachedInputTokens,
		TotalTokenCount:         ev.Usage.TotalTokens,
	}
	if e.stream {
		return e.writeChunk(e.response(nil, finish, usage))
	}
	return json.NewEncoder(e.w).Encode(e.response(e.parts, finish, usage))
}

func (e *Egress) turnFailed(f canon.Failure) error {
	e.terminal = true
	body := ErrorBody(e.status(f), f.Message)
	if !e.stream {
		return json.NewEncoder(e.w).Encode(body)
	}
	if e.commit < provider.OutputCommitted {
		e.w.Header().Set("Content-Type", "application/json")
		e.w.WriteHeader(e.status(f))
		return json.NewEncoder(e.w).Encode(body)
	}
	return e.writeChunk(body)
}

func (e *Egress) response(parts []part, finish string, usage *usageMetadata) response {
	if parts == nil {
		parts = []part{}
	}
	return response{
		Candidates:    []candidate{{Content: content{Role: "model", Parts: parts}, FinishReason: finish}},
		UsageMetadata: usage,
		ModelVersion:  string(e.header.Model),
		ResponseID:    e.header.ID,
	}
}

func (e *Egress) writeChunk(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(e.w, "data: %s\n\n", raw); err != nil {
		return err
	}
	if f, ok := e.w.(http.Flusher); ok {
		f.Flush()
	}
	return nil
}

// ErrorEnvelope is Google's error body.
type ErrorEnvelope struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
	} `json:"error"`
}

func ErrorBody(code int, message string) ErrorEnvelope {
	var b ErrorEnvelope
	b.Error.Code = code
	b.Error.Message = message
	b.Error.Status = statusName(code)
	return b
}

func statusName(code int) string {
	switch code {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	case http.StatusGatewayTimeout:
		return "DEADLINE_EXCEEDED"
	default:
		return "INTERNAL"
	}
}

type response struct {
	Candidates    []candidate    `json:"candidates"`
	UsageMetadata *usageMetadata `json:"usageMetadata,omitempty"`
	ModelVersion  string         `json:"modelVersion"`
	ResponseID    string         `json:"responseId"`
}

type candidate struct {
	Content      content `json:"content"`
	FinishReason string  `json:"finishReason,omitempty"`
	Index        int     `json:"index"`
}

type content struct {
	Role  string `json:"role"`
	Parts []part `json:"parts"`
}

type part struct {
	Text             string        `json:"text,omitempty"`
	Thought          bool          `json:"thought,omitempty"`
	FunctionCall     *functionCall `json:"functionCall,omitempty"`
	ThoughtSignature string        `json:"thoughtSignature,omitempty"`
}

type functionCall struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type usageMetadata struct {
	PromptTokenCount        int64 `json:"promptTokenCount"`
	CandidatesTokenCount    int64 `json:"candidatesTokenCount"`
	ThoughtsTokenCount      int64 `json:"thoughtsTokenCount,omitempty"`
	CachedContentTokenCount int64 `json:"cachedContentTokenCount,omitempty"`
	TotalTokenCount         int64 `json:"totalTokenCount"`
}
