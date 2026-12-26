package gemini

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/provider"
	"github.com/deLiseLINO/prism/internal/providers/freeform"
	"github.com/deLiseLINO/prism/internal/providers/openaierr"
	"github.com/deLiseLINO/prism/internal/reasonenv"
)

const maxSSEFrameBytes = 100 * 1024 * 1024

// DecodeOptions describe how one upstream frames its stream.
type DecodeOptions struct {
	// Wire prefixes error messages.
	Wire string
	// Enveloped frames carry the response under "response".
	Enveloped bool
	// Origin names the provider and model that issue the stream's thought
	// signatures. It marks every signature, as the OpaqueRef store of a
	// call's and in the envelope of a thought's.
	Origin string
	// NewCallID names a call the upstream sent without an id; seq is the
	// item's sequence number in the response. Nil uses "call-<seq>".
	NewCallID func(seq int) canon.CallID
	// Custom names the declared custom tools: calls to them come back as
	// custom tool calls.
	Custom freeform.Names
}

type streamFrame struct {
	Error    json.RawMessage `json:"error"`
	Response *frameBody      `json:"response"`
	frameBody
}

type frameBody struct {
	Candidates     []frameCandidate `json:"candidates"`
	UsageMetadata  json.RawMessage  `json:"usageMetadata"`
	PromptFeedback *struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
}

type frameCandidate struct {
	Content      *frameContent `json:"content"`
	FinishReason string        `json:"finishReason"`
}

type frameContent struct {
	Parts []responsePart `json:"parts"`
	Role  string         `json:"role"`
}

type responsePart struct {
	Text                  string             `json:"text"`
	Thought               bool               `json:"thought"`
	ThoughtSignature      string             `json:"thoughtSignature"`
	ThoughtSignatureSnake string             `json:"thought_signature"`
	FunctionCall          *frameFunctionCall `json:"functionCall"`
	ExtraContent          *frameExtraContent `json:"extra_content"`
}

type frameFunctionCall struct {
	Name        string          `json:"name"`
	Args        json.RawMessage `json:"args"`
	ID          string          `json:"id"`
	PartialArgs []PartialArg    `json:"partialArgs"`
	// WillContinue is set on every part of a streamed call but its last.
	WillContinue *bool `json:"willContinue"`
}

type frameExtraContent struct {
	Google *struct {
		ThoughtSignature string `json:"thought_signature"`
	} `json:"google"`
}

func (p responsePart) signature() string {
	if p.ThoughtSignature != "" {
		return p.ThoughtSignature
	}
	if p.ThoughtSignatureSnake != "" {
		return p.ThoughtSignatureSnake
	}
	if p.ExtraContent != nil && p.ExtraContent.Google != nil {
		return p.ExtraContent.Google.ThoughtSignature
	}
	return ""
}

// openCall is a function call whose arguments are still streaming.
type openCall struct {
	id     canon.ItemID
	callID canon.CallID
	name   canon.ToolName
	state  canon.OpaqueRef
	args   *ArgsWriter
	text   []byte
}

type streamDecoder struct {
	opts             DecodeOptions
	emit             func(canon.Event) error
	messageID        canon.ItemID
	reasoningID      canon.ItemID
	seq              int
	messageOpen      bool
	reasoningOpen    bool
	reasoningText    strings.Builder
	reasoningSig     string
	messageText      strings.Builder
	pendingSig       string
	counts           usageCounts
	usage            canon.Usage
	finishReason     string
	toolCallsStarted int
	call             *openCall
	finished         bool
}

// DecodeStream reads a streamGenerateContent SSE body and emits canonical
// events, ending with exactly one terminal event.
func DecodeStream(r io.Reader, emit func(canon.Event) error, opts DecodeOptions) error {
	d := &streamDecoder{
		opts:        opts,
		emit:        emit,
		messageID:   canon.ItemID("assistant-0"),
		reasoningID: canon.ItemID("assistant-0-reasoning"),
	}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), maxSSEFrameBytes)
	var payload strings.Builder
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if payload.Len() == 0 && strings.HasPrefix(line, "{") {
			// Some gateways stream one bare JSON response per line
			// instead of SSE data lines.
			if err := d.frame([]byte(line)); err != nil || d.finished {
				return err
			}
			continue
		}
		if line == "" {
			if data := strings.TrimSpace(payload.String()); data != "" {
				if err := d.frame([]byte(data)); err != nil {
					return err
				}
				if d.finished {
					return nil
				}
			}
			payload.Reset()
			continue
		}
		if line != "data" && !strings.HasPrefix(line, "data:") {
			continue
		}
		value := ""
		if line != "data" {
			value = strings.TrimPrefix(line[len("data:"):], " ")
		}
		if payload.Len()+len(value)+1 > maxSSEFrameBytes {
			return d.fail(canon.FailUpstreamTransport, "SSE frame exceeds size limit")
		}
		payload.WriteString(value)
		payload.WriteByte('\n')
	}
	if err := scanner.Err(); err != nil {
		return d.fail(canon.FailUpstreamTransport, "stream read failed: "+err.Error())
	}
	return d.finish()
}

func (d *streamDecoder) fail(reason canon.FailureReason, message string) error {
	d.finished = true
	message = d.opts.Wire + ": " + message
	if err := d.emit(canon.TurnFailed{Failure: canon.Failure{Reason: reason, Message: message}, Usage: d.usage}); err != nil {
		return err
	}
	class := provider.ClassServer
	if reason == canon.FailUpstreamTransport {
		class = provider.ClassTransport
	}
	return provider.RunError{Kind: provider.TerminalEmitted, Class: class, Accepted: true, Cause: errors.New(message)}
}

func (d *streamDecoder) failProvider(reason canon.FailureReason, payload []byte) error {
	parsed, ok := openaierr.Parse(payload)
	if !ok {
		return d.fail(reason, "malformed upstream SSE data frame")
	}
	d.finished = true
	copied := parsed
	message := openaierr.Text(parsed)
	if err := d.emit(canon.TurnFailed{Failure: canon.Failure{Reason: reason, Message: message, Provider: &copied}, Usage: d.usage}); err != nil {
		return err
	}
	return provider.RunError{Kind: provider.TerminalEmitted, Class: openaierr.ClassForInband(copied, provider.ClassServer), Accepted: true, Cause: errors.New(message), Reported: &copied}
}

func (d *streamDecoder) frame(payload []byte) error {
	var chunk streamFrame
	if err := json.Unmarshal(payload, &chunk); err != nil {
		return d.fail(canon.FailUpstreamTransport, "malformed upstream SSE data frame")
	}
	if len(chunk.Error) > 0 && !bytes.Equal(chunk.Error, []byte("null")) {
		return d.failProvider(canon.FailOriginRejected, payload)
	}
	root := &chunk.frameBody
	if d.opts.Enveloped {
		root = chunk.Response
	}
	if root == nil {
		return nil
	}
	counts, err := d.counts.merge(root.UsageMetadata)
	if err != nil {
		return d.fail(canon.FailUpstreamTransport, "invalid upstream usage: "+err.Error())
	}
	hasUsage := len(root.UsageMetadata) > 0 && string(root.UsageMetadata) != "null"
	if hasUsage {
		d.counts = counts
		d.usage, _ = counts.usage()
	}
	if root.PromptFeedback != nil && root.PromptFeedback.BlockReason != "" && len(root.Candidates) == 0 {
		d.finishReason = "SAFETY"
		return d.finish()
	}
	if len(root.Candidates) > 0 {
		candidate := root.Candidates[0]
		if candidate.FinishReason != "" {
			d.finishReason = candidate.FinishReason
		}
		if candidate.Content != nil {
			for _, part := range candidate.Content.Parts {
				if err := d.part(part); err != nil {
					return err
				}
				if d.finished {
					return nil
				}
			}
		}
	}
	if d.finishReason != "" && (d.finishReason != "STOP" || hasUsage) {
		return d.finish()
	}
	return nil
}

func (d *streamDecoder) part(part responsePart) error {
	sig := part.signature()
	if part.FunctionCall != nil {
		return d.functionCall(part.FunctionCall, sig)
	}
	if d.call != nil {
		if err := d.closeCall(); err != nil {
			return err
		}
	}
	if part.Text != "" {
		if err := d.textDelta(part.Thought, part.Text); err != nil {
			return err
		}
	}
	if part.Thought && LikelyRealSignature(sig) {
		d.pendingSig, d.reasoningSig = sig, sig
	}
	return nil
}

func (d *streamDecoder) textDelta(thought bool, text string) error {
	if thought {
		if !d.reasoningOpen && d.reasoningText.Len() > 0 {
			d.seq++
			d.reasoningID = canon.ItemID(fmt.Sprintf("reasoning-%d", d.seq))
			d.reasoningText.Reset()
			d.reasoningSig = ""
		}
		if !d.reasoningOpen {
			if d.messageOpen {
				if err := d.closeMessage(); err != nil {
					return err
				}
			}
			d.reasoningOpen = true
			if err := d.emit(canon.ItemStarted{Item: canon.ReasoningItem{ID: d.reasoningID}}); err != nil {
				return err
			}
		}
		d.reasoningText.WriteString(text)
		return d.emit(canon.ReasoningDelta{ItemID: d.reasoningID, Text: text})
	}
	if !d.messageOpen {
		if d.messageText.Len() > 0 {
			d.seq++
			d.messageID = canon.ItemID(fmt.Sprintf("assistant-%d", d.seq))
			d.messageText.Reset()
		}
		if d.reasoningOpen {
			if err := d.closeReasoning(); err != nil {
				return err
			}
		}
		d.messageOpen = true
		if err := d.emit(canon.ItemStarted{Item: canon.Message{ID: d.messageID, Role: canon.RoleAssistant}}); err != nil {
			return err
		}
	}
	d.messageText.WriteString(text)
	return d.emit(canon.TextDelta{ItemID: d.messageID, Text: text})
}

func (d *streamDecoder) closeReasoning() error {
	item := canon.ReasoningItem{ID: d.reasoningID, Content: d.reasoningText.String()}
	if LikelyRealSignature(d.reasoningSig) {
		item.Signature = reasonenv.EncodeSignature(d.opts.Origin, d.reasoningSig, item.Content)
	}
	d.reasoningOpen = false
	return d.emit(canon.ItemFinished{Item: item})
}

func (d *streamDecoder) closeMessage() error {
	d.messageOpen = false
	return d.emit(canon.ItemFinished{Item: canon.Message{
		ID:      d.messageID,
		Role:    canon.RoleAssistant,
		Content: []canon.Content{canon.TextContent{Text: d.messageText.String()}},
	}})
}

// functionCall folds one functionCall part. A whole call (args) is emitted
// at once. A streamed call opens on its first part, appends each part's
// partialArgs and ends on the part without willContinue; a differently named
// or identified call closes the open one first.
func (d *streamDecoder) functionCall(fc *frameFunctionCall, sig string) error {
	streamed := fc.PartialArgs != nil || fc.WillContinue != nil || (d.call != nil && len(fc.Args) == 0)
	if d.call != nil && (!streamed ||
		fc.Name != "" && canon.ToolName(fc.Name) != d.call.name ||
		fc.ID != "" && canon.CallID(fc.ID) != d.call.callID) {
		if err := d.closeCall(); err != nil {
			return err
		}
	}
	if !streamed {
		return d.wholeCall(fc, sig)
	}
	if d.call == nil {
		if err := d.startCall(fc, sig); err != nil {
			return err
		}
	} else if d.call.state.IsEmpty() && LikelyRealSignature(sig) {
		d.call.state = canon.OpaqueRef{Store: d.opts.Origin, Key: sig}
	}
	for _, arg := range fc.PartialArgs {
		text, err := d.call.args.Push(arg)
		if err != nil {
			return d.fail(canon.FailToolArgsMalformed, err.Error())
		}
		if err := d.callDelta(text); err != nil {
			return err
		}
	}
	if fc.WillContinue == nil || !*fc.WillContinue {
		return d.closeCall()
	}
	return nil
}

func (d *streamDecoder) beginCall(name, id, sig string) (canon.ItemID, canon.CallID, canon.OpaqueRef, error) {
	if name == "" {
		return "", "", canon.OpaqueRef{}, d.fail(canon.FailToolArgsMalformed, "functionCall part without a name")
	}
	if d.messageOpen {
		if err := d.closeMessage(); err != nil {
			return "", "", canon.OpaqueRef{}, err
		}
	}
	if d.reasoningOpen {
		if err := d.closeReasoning(); err != nil {
			return "", "", canon.OpaqueRef{}, err
		}
	}
	d.seq++
	itemID := canon.ItemID(fmt.Sprintf("call-%d", d.seq))
	callID := canon.CallID(id)
	if callID == "" {
		if d.opts.NewCallID != nil {
			callID = d.opts.NewCallID(d.seq)
		} else {
			callID = canon.CallID(itemID)
		}
	}
	if sig == "" {
		sig = d.pendingSig
	}
	d.pendingSig = ""
	state := canon.OpaqueRef{}
	if LikelyRealSignature(sig) {
		state = canon.OpaqueRef{Store: d.opts.Origin, Key: sig}
	}
	d.toolCallsStarted++
	return itemID, callID, state, nil
}

func (d *streamDecoder) wholeCall(fc *frameFunctionCall, sig string) error {
	id, callID, state, err := d.beginCall(fc.Name, fc.ID, sig)
	if err != nil {
		return err
	}
	args := fc.Args
	if len(args) == 0 {
		args = []byte("{}")
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(args, &object) != nil || object == nil {
		return d.fail(canon.FailToolArgsMalformed, "functionCall args must be an object")
	}
	call := canon.FunctionCall{ID: id, CallID: callID, Name: canon.ToolName(fc.Name), Arguments: args, State: state}
	if err := d.callStarted(call); err != nil {
		return err
	}
	if !d.opts.Custom.Has(call.Name) {
		if err := d.emit(canon.ToolArgumentsDelta{ItemID: id, Bytes: args}); err != nil {
			return err
		}
	}
	return d.callFinished(call)
}

func (d *streamDecoder) startCall(fc *frameFunctionCall, sig string) error {
	id, callID, state, err := d.beginCall(fc.Name, fc.ID, sig)
	if err != nil {
		return err
	}
	d.call = &openCall{id: id, callID: callID, name: canon.ToolName(fc.Name), state: state, args: NewArgsWriter()}
	if err := d.callStarted(canon.FunctionCall{ID: id, CallID: callID, Name: d.call.name, State: state}); err != nil {
		return err
	}
	return d.callDelta(d.call.args.take())
}

func (d *streamDecoder) callDelta(text []byte) error {
	if len(text) == 0 {
		return nil
	}
	d.call.text = append(d.call.text, text...)
	if d.opts.Custom.Has(d.call.name) {
		// The raw input is known only once its JSON wrapper is complete.
		return nil
	}
	return d.emit(canon.ToolArgumentsDelta{ItemID: d.call.id, Bytes: text})
}

func (d *streamDecoder) closeCall() error {
	call := d.call
	if err := d.callDelta(call.args.Finish()); err != nil {
		return err
	}
	d.call = nil
	var object map[string]json.RawMessage
	if json.Unmarshal(call.text, &object) != nil || object == nil {
		return d.fail(canon.FailToolArgsMalformed, "streamed functionCall args are not a JSON object")
	}
	return d.callFinished(canon.FunctionCall{
		ID: call.id, CallID: call.callID, Name: call.name, Arguments: call.text, State: call.state,
	})
}

func (d *streamDecoder) callStarted(call canon.FunctionCall) error {
	if d.opts.Custom.Has(call.Name) {
		return d.emit(canon.ItemStarted{Item: canon.CustomToolCall{ID: call.ID, CallID: call.CallID, Name: call.Name, State: call.State}})
	}
	return d.emit(canon.ItemStarted{Item: call})
}

func (d *streamDecoder) callFinished(call canon.FunctionCall) error {
	if !d.opts.Custom.Has(call.Name) {
		return d.emit(canon.ItemFinished{Item: call})
	}
	input := freeform.Input(string(call.Arguments), call.Name)
	if input != "" {
		if err := d.emit(canon.CustomToolInputDelta{ItemID: call.ID, Text: input}); err != nil {
			return err
		}
	}
	return d.emit(canon.ItemFinished{Item: canon.CustomToolCall{ID: call.ID, CallID: call.CallID, Name: call.Name, Input: input, State: call.State}})
}

func (d *streamDecoder) finish() error {
	if d.finished {
		return nil
	}
	if d.call != nil && d.finishReason == "STOP" {
		if err := d.closeCall(); err != nil {
			return err
		}
	}
	d.finished = true
	if d.reasoningOpen {
		if err := d.closeReasoning(); err != nil {
			return err
		}
	}
	if d.messageOpen {
		if err := d.closeMessage(); err != nil {
			return err
		}
	}
	if d.finishReason == "" {
		return d.fail(canon.FailUpstreamTransport, "stream ended before terminal finish reason")
	}
	truncated := d.finishReason == "MAX_TOKENS" || d.finishReason == "MALFORMED_FUNCTION_CALL"
	if truncated && (d.toolCallsStarted > 0 || d.finishReason == "MALFORMED_FUNCTION_CALL") {
		return d.fail(canon.FailUpstreamTransport,
			"response truncated upstream before the turn completed ("+d.finishReason+")")
	}
	switch d.finishReason {
	case "MAX_TOKENS":
		return d.emit(canon.TurnFinished{Status: canon.Incomplete(canon.IncompleteMaxOutputTokens), Usage: d.usage})
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY":
		return d.emit(canon.TurnFinished{Status: canon.Incomplete(canon.IncompleteContentFilter), Usage: d.usage})
	case "STOP":
		return d.emit(canon.TurnFinished{Status: canon.Completed(), Usage: d.usage})
	default:
		return d.fail(canon.FailUpstreamTransport, "unsupported finish reason "+d.finishReason)
	}
}
