package customchat

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/provider"
	"github.com/deLiseLINO/prism/internal/providers/openaierr"
)

var errTerminalDone = errors.New("customchat: terminal emitted")

type sseFrame struct {
	data string
}

func fieldValue(line, field string) (string, bool) {
	if !strings.HasPrefix(line, field) {
		return "", false
	}
	rest := line[len(field):]
	if rest == "" {
		return "", true
	}
	if !strings.HasPrefix(rest, ":") {
		return "", false
	}
	if strings.HasPrefix(rest, ": ") {
		return rest[2:], true
	}
	return rest[1:], true
}

func readFrames(r io.Reader, handle func(sseFrame) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), maxFrameLine)
	var data []string
	dispatch := func() error {
		if len(data) == 0 {
			return nil
		}
		frame := sseFrame{data: strings.Join(data, "\n")}
		data = nil
		return handle(frame)
	}
	for sc.Scan() {
		line := strings.TrimSuffix(sc.Text(), "\r")
		if strings.HasPrefix(line, ":") {
			continue
		}
		if value, ok := fieldValue(line, "data"); ok {
			data = append(data, value)
			continue
		}
		if line == "" {
			if err := dispatch(); err != nil {
				return err
			}
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return dispatch()
}

type openTool struct {
	canonID    canon.ItemID
	callID     string
	upstreamID string
	index      int
	hasIndex   bool
	name       string
	args       strings.Builder
	started    bool
	// echoed is set when an id-less delta repeats the name of a complete call
	// and carries no arguments.
	echoed bool
}

type streamer struct {
	sink   provider.Sink
	custom customTools

	respID  string
	msgID   canon.ItemID
	msgText strings.Builder
	msgOpen bool

	reasonText strings.Builder
	reasonOpen bool

	tools []*openTool
	usage canon.Usage

	status          canon.Status
	finished        bool
	finishReason    string
	terminalEmitted bool

	retryFault bool
	emitted    bool
}

func (r *Runner) runStream(body io.Reader, sink provider.Sink, custom customTools, retryFault bool) error {
	st := &streamer{sink: sink, custom: custom, retryFault: retryFault}
	err := readFrames(body, st.handleFrame)
	if errors.Is(err, errModelFault) {
		return err
	}
	if err != nil && !errors.Is(err, errTerminalDone) {
		var runErr provider.RunError
		if errors.As(err, &runErr) {
			return runErr
		}
		return runError(provider.TerminalOmitted, provider.ClassTransport, true, false, 0,
			fmt.Errorf("customchat: reading upstream stream: %w", err))
	}
	if err := st.closeTerminal(); err != nil && !errors.Is(err, errTerminalDone) {
		return err
	}
	if st.terminalEmitted {
		return nil
	}
	return runError(provider.TerminalOmitted, provider.ClassTransport, true, false, 0,
		errors.New("customchat: upstream stream ended before a terminal frame"))
}

func (s *streamer) closeTerminal() error {
	if s.finished && !s.terminalEmitted {
		return s.emitTerminal()
	}
	return nil
}

func (s *streamer) emit(ev canon.Event) error {
	s.emitted = true
	if err := s.sink.Emit(ev); err != nil {
		return runError(provider.UnsafeReplay, provider.ClassTransport, true, false, 0, err)
	}
	return nil
}

func (s *streamer) emitTerminal() error {
	if s.terminalEmitted {
		return nil
	}
	s.terminalEmitted = true
	if err := s.emit(canon.TurnFinished{Status: s.status, Usage: s.usage}); err != nil {
		return err
	}
	return errTerminalDone
}

func (s *streamer) handleFrame(f sseFrame) error {
	if strings.TrimSpace(f.data) == "[DONE]" {
		if !s.finished {
			return s.protocolError("upstream stream closed with [DONE] before a finish reason")
		}
		return s.emitTerminal()
	}
	var payload map[string]any
	decoder := json.NewDecoder(strings.NewReader(f.data))
	decoder.UseNumber()
	if err := decoder.Decode(&payload); err != nil || decoder.Decode(new(any)) != io.EOF {
		return s.protocolError("malformed upstream stream frame")
	}
	if payload["error"] != nil {
		return s.failedTurn([]byte(f.data))
	}
	if s.terminalEmitted {
		return nil
	}
	if id, ok := payload["id"].(string); ok && id != "" {
		s.respID = id
	}
	usage, err := mergeChatUsage(payload["usage"], s.usage)
	if err != nil {
		return s.protocolError("invalid upstream usage: " + err.Error())
	}
	s.usage = usage
	choices, _ := payload["choices"].([]any)
	if len(choices) > 1 {
		return s.protocolError(fmt.Sprintf("upstream chunk carries %d choices; only one is representable", len(choices)))
	}
	if len(choices) == 0 {
		return nil
	}
	choice, ok := choices[0].(map[string]any)
	if !ok {
		return s.protocolError("upstream chunk choice is not an object")
	}
	if raw, present := choice["index"]; present {
		index, ok := raw.(json.Number)
		if !ok || index != "0" {
			return s.protocolError("upstream choice index must be integer zero")
		}
	}
	delta, _ := choice["delta"].(map[string]any)
	if s.finished {
		if deltaCarriesOutput(delta) {
			return s.protocolError("upstream emitted output after finish reason")
		}
		if reason, ok := choice["finish_reason"].(string); ok && reason != "" && reason != s.finishReason {
			return s.protocolError("upstream emitted a second finish reason")
		}
		return nil
	}
	if delta == nil {
		delta = map[string]any{}
	}
	if err := s.handleDelta(delta); err != nil {
		return err
	}
	if reason, ok := choice["finish_reason"].(string); ok && reason != "" {
		if s.finished {
			if reason == s.finishReason {
				return nil
			}
			return s.protocolError("upstream emitted a second finish reason")
		}
		s.finishReason = reason
		status, known := finishStatus(reason)
		if !known {
			if s.retryFault && !s.emitted && modelFault(reason) {
				return errModelFault
			}
			return s.failFinish(reason)
		}
		if normalFinish(reason) == "length" {
			s.tools = nil
		}
		if err := s.finishItems(); err != nil {
			return err
		}
		s.status = status
		s.finished = true
	}
	return nil
}

func (s *streamer) handleDelta(delta map[string]any) error {
	thinking, content, err := contentText(delta["content"])
	if err != nil {
		return s.protocolError(err.Error())
	}
	if text := reasoningText(delta, thinking); text != "" {
		if err := s.ensureReasoningOpen(); err != nil {
			return err
		}
		s.reasonText.WriteString(text)
		if err := s.emit(canon.ReasoningDelta{ItemID: s.reasoningID(), Text: text}); err != nil {
			return err
		}
	}
	if content != "" {
		if err := s.ensureMessageOpen(); err != nil {
			return err
		}
		s.msgText.WriteString(content)
		if err := s.emit(canon.TextDelta{ItemID: s.msgID, Text: content}); err != nil {
			return err
		}
	}
	if raw, present := delta["tool_calls"]; present && raw != nil {
		rawCalls, ok := raw.([]any)
		if !ok {
			return s.protocolError("upstream tool_calls delta is not an array")
		}
		for _, raw := range rawCalls {
			call, ok := raw.(map[string]any)
			if !ok {
				return s.protocolError("upstream tool call delta is not an object")
			}
			if err := s.handleToolCallDelta(call); err != nil {
				return err
			}
		}
	}
	return nil
}

// toolFor picks the open call a tool_calls delta belongs to. Gateways differ:
// the id names the call when present; otherwise the index does; a delta with
// neither continues the most recent call. A delta that reuses an index but
// carries a new id starts another call.
func (s *streamer) toolFor(call map[string]any) *openTool {
	id, _ := call["id"].(string)
	index, hasIndex := streamIndex(call["index"])
	if id != "" {
		for _, open := range s.tools {
			if open.upstreamID == id {
				return open
			}
		}
	}
	open := s.lastTool(index, hasIndex)
	if open == nil {
		return nil
	}
	if id == "" {
		if announcesNewCall(open, call) {
			return nil
		}
		return open
	}
	if hasIndex && (open.upstreamID == "" || open.upstreamID == id) || !hasIndex && !open.started && open.upstreamID == "" {
		return open
	}
	return nil
}

// lastTool returns the most recent call, or the most recent one at an index.
func (s *streamer) lastTool(index int, hasIndex bool) *openTool {
	for i := len(s.tools) - 1; i >= 0; i-- {
		if open := s.tools[i]; !hasIndex || open.hasIndex && open.index == index {
			return open
		}
	}
	return nil
}

// announcesNewCall reports whether an id-less delta starts another call: it
// names a different function, or it brings arguments under the same name while
// the open call already holds a complete argument document. Some upstreams
// repeat the name in every chunk and close with one that has no arguments;
// that chunk alone starts nothing. When arguments do follow it, it was the
// head of another call.
func announcesNewCall(open *openTool, call map[string]any) bool {
	fn, _ := call["function"].(map[string]any)
	name, _ := fn["name"].(string)
	args, _ := fn["arguments"].(string)
	if open.name == "" || name == "" && !open.echoed {
		return false
	}
	if name != "" && name != open.name {
		return true
	}
	if !json.Valid([]byte(open.args.String())) {
		return false
	}
	if strings.TrimSpace(args) == "" {
		open.echoed = true
		return false
	}
	return true
}

// deltaCarriesOutput reports whether a delta holds text, thinking text or tool
// call data. Gateways send frames after the finish reason that keep keys such
// as role or an empty content, and those frames carry nothing to lose.
func deltaCarriesOutput(delta map[string]any) bool {
	thinking, content, err := contentText(delta["content"])
	if err != nil || content != "" || reasoningText(delta, thinking) != "" {
		return true
	}
	switch calls := delta["tool_calls"].(type) {
	case nil:
	case []any:
		return len(calls) > 0
	default:
		return true
	}
	return false
}

// Gateways name the thinking text differently; a chunk may carry several
// aliases of the same text, so only the first non-empty one counts. The
// thinking parts of the content are the last alias.
func reasoningText(delta map[string]any, parts string) string {
	for _, field := range []string{"reasoning_content", "reasoning", "reasoning_text"} {
		if text, ok := delta[field].(string); ok && text != "" {
			return text
		}
	}
	return parts
}

func (s *streamer) handleToolCallDelta(call map[string]any) error {
	// Continuation deltas may repeat already-sent fields as null or an empty
	// type; both mean no update, as a missing key does.
	if typ := call["type"]; typ != nil && typ != "" && typ != "function" {
		return s.protocolError("upstream tool call type is not function")
	}
	if raw := call["index"]; raw != nil {
		if _, ok := streamIndex(raw); !ok {
			return s.protocolError("invalid tool call index")
		}
	}
	fn := map[string]any{}
	if raw := call["function"]; raw != nil {
		var ok bool
		fn, ok = raw.(map[string]any)
		if !ok {
			return s.protocolError("upstream tool call function is not an object")
		}
	}
	for _, fields := range []map[string]any{call, fn} {
		for _, key := range []string{"id", "name", "arguments"} {
			if value, present := fields[key]; present && value != nil {
				if _, ok := value.(string); !ok {
					return s.protocolError("upstream tool call " + key + " is not a string")
				}
			}
		}
	}
	id, _ := call["id"].(string)
	name, _ := call["name"].(string)
	if n, _ := fn["name"].(string); n != "" {
		if name != "" && name != n {
			return s.protocolError("upstream tool call has conflicting names")
		}
		name = n
	}
	open := s.toolFor(call)
	if open == nil {
		index, hasIndex := streamIndex(call["index"])
		if last := s.lastTool(index, hasIndex); id == "" && name == "" && last != nil {
			name = last.name
		}
		open = &openTool{canonID: canon.ItemID(fmt.Sprintf("chat-tool-%d", len(s.tools))), upstreamID: id, callID: id, name: name, index: index, hasIndex: hasIndex}
		s.tools = append(s.tools, open)
	} else if open.started && (id != "" && id != open.callID || name != "" && name != open.name) {
		return s.protocolError("upstream tool changed published identity")
	}
	if !open.started {
		if id != "" {
			open.callID, open.upstreamID = id, id
		}
		if name != "" {
			open.name = name
		}
	}
	args, _ := fn["arguments"].(string)
	open.args.WriteString(args)
	if open.started {
		if args != "" && !s.custom.has(open.name) {
			return s.emit(canon.ToolArgumentsDelta{ItemID: open.canonID, Bytes: []byte(args)})
		}
		return nil
	}
	return s.startTools(false)
}

func (s *streamer) startTools(finishing bool) error {
	for _, open := range s.tools {
		if open.started {
			continue
		}
		if open.name == "" || open.callID == "" && !finishing {
			break
		}
		if open.callID == "" {
			open.callID = mintCallID()
		}
		var item canon.Item = canon.FunctionCall{ID: open.canonID, CallID: canon.CallID(open.callID), Name: canon.ToolName(open.name)}
		if s.custom.has(open.name) {
			item = canon.CustomToolCall{ID: open.canonID, CallID: canon.CallID(open.callID), Name: canon.ToolName(open.name)}
		}
		if err := s.emit(canon.ItemStarted{Item: item}); err != nil {
			return err
		}
		open.started = true
		if open.args.Len() > 0 && !s.custom.has(open.name) {
			if err := s.emit(canon.ToolArgumentsDelta{ItemID: open.canonID, Bytes: []byte(open.args.String())}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *streamer) ensureMessageOpen() error {
	if s.msgOpen {
		return nil
	}
	s.msgOpen = true
	s.msgID = canon.ItemID(s.respID)
	if s.msgID == "" {
		s.msgID = "assistant"
	}
	return s.emit(canon.ItemStarted{Item: canon.Message{ID: s.msgID, Role: canon.RoleAssistant}})
}

func (s *streamer) reasoningID() canon.ItemID {
	if s.respID == "" {
		return "assistant-reasoning"
	}
	return canon.ItemID(s.respID + "-reasoning")
}

func (s *streamer) ensureReasoningOpen() error {
	if s.reasonOpen {
		return nil
	}
	s.reasonOpen = true
	return s.emit(canon.ItemStarted{Item: canon.ReasoningItem{ID: s.reasoningID()}})
}

func (s *streamer) finishItems() error {
	for i, open := range s.tools {
		if open.name == "" {
			return s.protocolError(fmt.Sprintf("upstream tool call %d finished without a function name", i))
		}
		if s.custom.has(open.name) {
			if _, err := unwrapCustomInput(open.args.String()); err != nil {
				return s.protocolError(err.Error())
			}
		} else if open.args.Len() > 0 && !json.Valid([]byte(open.args.String())) {
			return s.protocolError("upstream tool finished with malformed arguments")
		}
	}
	if err := s.startTools(true); err != nil {
		return err
	}
	if s.reasonOpen {
		if err := s.emit(canon.ItemFinished{Item: canon.ReasoningItem{ID: s.reasoningID(), Content: s.reasonText.String()}}); err != nil {
			return err
		}
		s.reasonOpen = false
	}
	if s.msgOpen {
		msg := canon.Message{ID: s.msgID, Role: canon.RoleAssistant}
		if s.msgText.Len() > 0 {
			msg.Content = []canon.Content{canon.TextContent{Text: s.msgText.String()}}
		}
		if err := s.emit(canon.ItemFinished{Item: msg}); err != nil {
			return err
		}
		s.msgOpen = false
	}
	for i, open := range s.tools {
		if open.name == "" {
			return s.protocolError(fmt.Sprintf("upstream tool call %d finished without a function name", i))
		}
		if s.custom.has(open.name) {
			input, _ := unwrapCustomInput(open.args.String())
			if input != "" {
				if err := s.emit(canon.CustomToolInputDelta{ItemID: open.canonID, Text: input}); err != nil {
					return err
				}
			}
			if err := s.emit(canon.ItemFinished{Item: canon.CustomToolCall{ID: open.canonID, CallID: canon.CallID(open.callID), Name: canon.ToolName(open.name), Input: input}}); err != nil {
				return err
			}
			continue
		}
		fc := canon.FunctionCall{
			ID:     open.canonID,
			CallID: canon.CallID(open.callID),
			Name:   canon.ToolName(open.name),
		}
		if open.args.Len() > 0 {
			fc.Arguments = []byte(open.args.String())
		}
		if err := s.emit(canon.ItemFinished{Item: fc}); err != nil {
			return err
		}
	}
	s.tools = nil
	return nil
}

func (s *streamer) failedTurn(raw []byte) error {
	if s.terminalEmitted {
		return s.protocolError("upstream emitted a second terminal event")
	}
	parsed, ok := openaierr.Parse(raw)
	if !ok {
		return s.protocolError("error frame carried no error value")
	}
	copied := parsed
	return s.emitFailed(canon.Failure{Reason: canon.FailUnknown, Message: openaierr.Text(parsed), Provider: &copied})
}

// failFinish ends the turn on a finish reason with no canonical status.
func (s *streamer) failFinish(reason string) error {
	if s.terminalEmitted {
		return s.protocolError("upstream emitted a second terminal event")
	}
	return s.emitFailed(finishFailure(reason))
}

func (s *streamer) emitFailed(failure canon.Failure) error {
	s.terminalEmitted = true
	if err := s.emit(canon.TurnFailed{Failure: failure, Usage: s.usage}); err != nil {
		return err
	}
	cause := failure.Message
	if cause == "" {
		cause = "provider error"
	}
	class := provider.ClassServer
	if failure.Provider != nil {
		class = openaierr.ClassForInband(*failure.Provider, class)
	}
	return provider.RunError{Kind: provider.TerminalEmitted, Class: class, Accepted: true, Cause: errors.New(cause), Reported: failure.Provider}
}

func (s *streamer) protocolError(message string) error {
	if !s.terminalEmitted {
		s.terminalEmitted = true
		failure := canon.Failure{Reason: canon.FailUpstreamTransport, Message: "customchat: " + message}
		if err := s.emit(canon.TurnFailed{Failure: failure, Usage: s.usage}); err != nil {
			return err
		}
	}
	return runError(provider.TerminalEmitted, provider.ClassTransport, true, false, 0, errors.New("customchat: "+message))
}

func streamIndex(value any) (int, bool) {
	number, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	index, err := number.Int64()
	return int(index), err == nil && index >= 0 && index <= 1<<53-1
}

// normalFinish folds the spellings upstreams use for the OpenAI finish
// reasons: upper case from Gemini-backed gateways, a hyphen from gateways
// that write "content-filter".
func normalFinish(reason string) string {
	return strings.ReplaceAll(strings.ToLower(reason), "-", "_")
}

func finishStatus(reason string) (canon.Status, bool) {
	switch normalFinish(reason) {
	case "stop", "tool_calls", "function_call":
		return canon.Completed(), true
	case "length":
		return canon.Incomplete(canon.IncompleteMaxOutputTokens), true
	case "content_filter":
		return canon.Incomplete(canon.IncompleteContentFilter), true
	default:
		return canon.Status{}, false
	}
}

// errModelFault marks a response the upstream model ended with a fault before
// any output was emitted. The same request can succeed when sent again.
var errModelFault = errors.New("customchat: upstream model fault")

// modelFault reports finish reasons that name a fault of the upstream model
// instead of an end of its output. A stop without a stated cause ("other",
// "unknown", "unspecified") counts too: a gateway lost the stop code or the
// model gave up, and the same request usually succeeds when sent again.
func modelFault(reason string) bool {
	switch normalFinish(reason) {
	case "error", "malformed_response", "malformed_function_call", "unexpected_tool_call",
		"other", "unknown", "unspecified", "finish_reason_unspecified":
		return true
	default:
		return false
	}
}

// finishFailure describes a finish reason with no canonical status. The
// upstream answered, so the failure names it. Left unknown, routing would
// label it server_overloaded, and clients retry an overload without end.
// A model fault reads "provider returned error", the wording clients retry
// as a transient upstream failure.
func finishFailure(reason string) canon.Failure {
	message := fmt.Sprintf("upstream finish reason %q is not representable", reason)
	if modelFault(reason) {
		message = fmt.Sprintf("upstream provider returned error finish reason %q", reason)
	}
	return canon.Failure{Reason: canon.FailUpstreamTransport, Message: message}
}

// maxFrameLine bounds one SSE line. A terminal frame can repeat the whole
// output, so the limit sits well above a typical delta.
const maxFrameLine = 64 << 20
