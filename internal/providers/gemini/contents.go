package gemini

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/providers/freeform"
	"github.com/deLiseLINO/prism/internal/reasonenv"
)

const (
	emptyPlaceholder           = "(empty)"
	emptyToolOutputPlaceholder = "(empty tool output)"
	missingToolResultText      = "[missing tool_result for this tool_use in history]"
	orphanToolResultPrefix     = "[tool_result without adjacent tool_use: "
	rootSchemaFallback         = `{"type":"object","properties":{}}`
)

// ContentsOptions tune how the conversation becomes contents.
type ContentsOptions struct {
	// Wire prefixes error messages.
	Wire string
	// Origin names the provider and model the request goes to. Only thought
	// signatures issued under it are replayed: any other origin's signature
	// fails the upstream's check and with it the whole request.
	Origin string
	// Signature returns the thought signature Origin gave a call the client
	// sent back without one, or "".
	Signature func(origin string, id canon.CallID) string
	// SignEveryCall puts the turn's signature, or the sentinel, on every
	// call of a model turn. Without it only the first call carries one, the
	// way Google returns them, and the others keep their own.
	SignEveryCall bool
	// KeepLateInstructions leaves system and developer messages that follow
	// the start of the conversation in place as user text instead of moving
	// them into the system instruction, so the prompt prefix stays stable.
	KeepLateInstructions bool
}

type contentsBuilder struct {
	opts       ContentsOptions
	contents   []Content
	pendingSig string
}

type wireCall struct {
	name string
	id   string
}

// BuildContents turns the request's instructions and input into the system
// instruction and the contents.
func BuildContents(instructions []canon.Content, items []canon.Item, opts ContentsOptions) (*Content, []Content, error) {
	b := &contentsBuilder{opts: opts}
	system := append([]canon.Content(nil), instructions...)
	input := make([]canon.Item, 0, len(items))
	for _, item := range items {
		switch v := item.(type) {
		case canon.Message:
			if (v.Role == canon.RoleSystem || v.Role == canon.RoleDeveloper) && (!opts.KeepLateInstructions || len(input) == 0) {
				system = append(system, v.Content...)
				continue
			}
		case canon.CustomToolCall:
			args, err := freeform.Arguments(v.Input)
			if err != nil {
				return nil, nil, b.invalid("encode custom tool call %q: %w", v.CallID, err)
			}
			item = canon.FunctionCall{ID: v.ID, CallID: v.CallID, Name: v.Name, Arguments: args, State: v.State}
		case canon.CustomToolOutput:
			output := v.Content
			if output == nil {
				output = []canon.Content{canon.TextContent{Text: v.Output}}
			}
			item = canon.FunctionOutput{ID: v.ID, CallID: v.CallID, Output: output}
		}
		input = append(input, item)
	}
	instruction, err := b.systemInstruction(system)
	if err != nil {
		return nil, nil, err
	}
	if err := b.buildContents(input); err != nil {
		return nil, nil, err
	}
	sanitizeSignatures(b.contents)
	return instruction, b.contents, nil
}

func (b *contentsBuilder) invalid(format string, args ...any) error {
	return fmt.Errorf(b.opts.Wire+": "+format, args...)
}

func (b *contentsBuilder) systemInstruction(instructions []canon.Content) (*Content, error) {
	var texts []string
	for _, c := range instructions {
		switch v := c.(type) {
		case canon.TextContent:
			if v.Text != "" {
				texts = append(texts, v.Text)
			}
		default:
			return nil, b.invalid("system instruction content %T is not representable on the %s wire", c, b.opts.Wire)
		}
	}
	if len(texts) == 0 {
		return nil, nil
	}
	return &Content{Parts: []Part{{Text: strings.Join(texts, "\n\n")}}}, nil
}

func (b *contentsBuilder) buildContents(items []canon.Item) error {
	for i := 0; i < len(items); {
		switch item := items[i].(type) {
		case canon.Message:
			c, err := b.messageContent(item)
			if err != nil {
				return err
			}
			if c != nil {
				b.contents = append(b.contents, *c)
			}
			i++
		case canon.ReasoningItem:
			b.reasoning(item)
			i++
		case canon.FunctionCall:
			n, err := b.functionCalls(items[i:])
			if err != nil {
				return err
			}
			i += n
		case canon.FunctionOutput:
			b.orphanOutput(item)
			i++
		default:
			return b.invalid("canon item %T is not representable on the %s wire", item, b.opts.Wire)
		}
	}
	for i := range b.contents {
		if b.contents[i].Role == "user" && len(b.contents[i].Parts) == 0 {
			b.contents[i].Parts = []Part{{Text: emptyPlaceholder}}
		}
	}
	return nil
}

func (b *contentsBuilder) messageContent(msg canon.Message) (*Content, error) {
	role := "user"
	switch msg.Role {
	case canon.RoleAssistant:
		role = "model"
	case canon.RoleUser, canon.RoleSystem, canon.RoleDeveloper:
	default:
		return nil, b.invalid("canon message role %d is not representable on the %s wire", msg.Role, b.opts.Wire)
	}
	var parts []Part
	for _, c := range msg.Content {
		switch v := c.(type) {
		case canon.TextContent:
			if v.Text != "" {
				parts = append(parts, Part{Text: v.Text})
			}
		case canon.ImageContent:
			parts = append(parts, Part{InlineData: &InlineData{
				MimeType: v.MIMEType,
				Data:     base64.StdEncoding.EncodeToString(v.Data),
			}})
		case canon.AudioContent:
			parts = append(parts, Part{InlineData: &InlineData{MimeType: v.MIMEType, Data: v.Data}})
		case canon.VideoContent:
			parts = append(parts, Part{InlineData: &InlineData{MimeType: v.MIMEType, Data: v.Data}})
		default:
			return nil, b.invalid("message content %T is not representable on the %s wire", c, b.opts.Wire)
		}
	}
	if len(parts) == 0 {
		if role == "user" {
			return &Content{Role: role, Parts: []Part{{Text: emptyPlaceholder}}}, nil
		}
		return nil, nil
	}
	return &Content{Role: role, Parts: parts}, nil
}

func (b *contentsBuilder) reasoning(item canon.ReasoningItem) {
	// A thought the upstream cannot verify is stripped from the wire anyway;
	// replaying it would only leave an empty model turn behind.
	signature := reasonenv.OwnSignature(item.Signature, b.opts.Origin)
	if item.Content == "" || !LikelyRealSignature(signature) {
		return
	}
	parts := []Part{{Text: item.Content, Thought: true, ThoughtSignature: signature}}
	b.pendingSig = signature
	// Thinking joins the model turn that is still open at the tail. Behind a
	// user or tool-result turn it starts its own model turn, so an earlier
	// turn never gains thoughts that belong to a later one.
	if n := len(b.contents); n > 0 && b.contents[n-1].Role == "model" {
		b.contents[n-1].Parts = append(b.contents[n-1].Parts, parts...)
		return
	}
	b.contents = append(b.contents, Content{Role: "model", Parts: parts})
}

func (b *contentsBuilder) callSignature(call canon.FunctionCall) string {
	if call.State.Store == b.opts.Origin && LikelyRealSignature(call.State.Key) {
		return call.State.Key
	}
	if b.opts.Signature != nil {
		if sig := b.opts.Signature(b.opts.Origin, call.CallID); LikelyRealSignature(sig) {
			return sig
		}
	}
	return ""
}

// functionCalls encodes a model turn that starts with a call, together with
// the results of its calls, and returns the number of items it took. Text and
// thoughts may stand between the calls, and user messages before the results;
// the wire wants the results of the whole turn right behind it.
func (b *contentsBuilder) functionCalls(items []canon.Item) (int, error) {
	run, turn := 0, 0
	var wireCalls []wireCall
	for ; run < len(items) && isModelItem(items[run]); run++ {
		if call, ok := items[run].(canon.FunctionCall); ok {
			wireCalls = append(wireCalls, wireCall{name: string(call.Name), id: string(call.CallID)})
			turn = run + 1
		}
	}
	answers := items[run : run+answersEnd(items[run:], wireCalls)]
	if len(answers) > 0 {
		turn = run
	}
	if err := b.modelTurn(items[:turn]); err != nil {
		return 0, err
	}

	var responseParts []Part
	var messages []canon.Message
	matched := make(map[string]bool, len(wireCalls))
	for _, item := range answers {
		if msg, ok := item.(canon.Message); ok {
			messages = append(messages, msg)
			continue
		}
		out := item.(canon.FunctionOutput)
		wire := popCall(wireCalls, matched, string(out.CallID))
		result, err := b.outputResultText(out)
		if err != nil {
			return 0, err
		}
		if wire == nil {
			responseParts = append(responseParts, Part{Text: orphanToolResultPrefix + string(out.CallID) + "]\n" + result})
			continue
		}
		response := &FunctionResponse{Name: wire.name, ID: wire.id}
		response.Response.Result = result
		responseParts = append(responseParts, Part{FunctionResponse: response})
		for _, c := range out.Output {
			switch v := c.(type) {
			case canon.ImageContent:
				responseParts = append(responseParts, Part{InlineData: &InlineData{
					MimeType: v.MIMEType,
					Data:     base64.StdEncoding.EncodeToString(v.Data),
				}})
			case canon.AudioContent:
				responseParts = append(responseParts, Part{InlineData: &InlineData{MimeType: v.MIMEType, Data: v.Data}})
			case canon.VideoContent:
				responseParts = append(responseParts, Part{InlineData: &InlineData{MimeType: v.MIMEType, Data: v.Data}})
			}
		}
	}
	for _, wire := range wireCalls {
		if matched[wire.id] {
			continue
		}
		response := &FunctionResponse{Name: wire.name, ID: wire.id}
		response.Response.Result = missingToolResultText
		responseParts = append(responseParts, Part{FunctionResponse: response})
	}
	b.contents = append(b.contents, Content{Role: "user", Parts: responseParts})
	for _, msg := range messages {
		c, err := b.messageContent(msg)
		if err != nil {
			return 0, err
		}
		b.contents = append(b.contents, *c)
	}
	return turn + len(answers), nil
}

// modelTurn encodes calls and the text and thoughts between them as one model
// content. The first item is a call.
func (b *contentsBuilder) modelTurn(items []canon.Item) error {
	at := len(b.contents)
	b.contents = append(b.contents, Content{Role: "model"})
	sig := b.pendingSig
	b.pendingSig = ""
	first, signed := true, false
	for _, item := range items {
		switch item := item.(type) {
		case canon.Message:
			c, err := b.messageContent(item)
			if err != nil {
				return err
			}
			if c != nil {
				b.contents[at].Parts = append(b.contents[at].Parts, c.Parts...)
			}
		case canon.ReasoningItem:
			b.reasoning(item)
			if b.pendingSig != "" {
				sig, first = b.pendingSig, true
				b.pendingSig = ""
			}
		case canon.FunctionCall:
			if item.Name == "" {
				return b.invalid("tool call name is empty")
			}
			callSig := b.callSignature(item)
			if callSig == "" && (b.opts.SignEveryCall || first) {
				callSig = sig
			}
			if callSig == "" && b.opts.SignEveryCall {
				callSig = SignatureSentinel
			}
			first = false
			signed = signed || callSig != ""
			b.contents[at].Parts = append(b.contents[at].Parts, Part{
				FunctionCall: &FunctionCall{
					Name: string(item.Name),
					Args: json.RawMessage(item.Arguments),
					ID:   string(item.CallID),
				},
				ThoughtSignature: callSig,
			})
		}
	}
	// Google checks the first function call of each model turn.
	if !signed {
		b.contents[at].Parts[0].ThoughtSignature = SignatureSentinel
	}
	return nil
}

func isModelItem(item canon.Item) bool {
	switch item := item.(type) {
	case canon.FunctionCall, canon.ReasoningItem:
		return true
	case canon.Message:
		return item.Role == canon.RoleAssistant
	}
	return false
}

// answersEnd returns the length of the prefix of items that ends with the last
// result of calls before the next model turn.
func answersEnd(items []canon.Item, calls []wireCall) int {
	end := 0
	for i, item := range items {
		if isModelItem(item) {
			break
		}
		switch item := item.(type) {
		case canon.FunctionOutput:
			if slices.ContainsFunc(calls, func(call wireCall) bool { return call.id == string(item.CallID) }) {
				end = i + 1
			}
		case canon.Message:
		default:
			return end
		}
	}
	return end
}

func popCall(calls []wireCall, matched map[string]bool, callID string) *wireCall {
	if callID == "" {
		return nil
	}
	for i := range calls {
		if calls[i].id == callID && !matched[callID] {
			matched[callID] = true
			return &calls[i]
		}
	}
	return nil
}

func (b *contentsBuilder) orphanOutput(out canon.FunctionOutput) {
	result, _ := b.outputResultText(out)
	b.contents = append(b.contents, Content{Role: "user", Parts: []Part{{
		Text: orphanToolResultPrefix + string(out.CallID) + "]\n" + result,
	}}})
}

func (b *contentsBuilder) outputResultText(out canon.FunctionOutput) (string, error) {
	var texts []string
	for _, c := range out.Output {
		switch v := c.(type) {
		case canon.TextContent:
			if v.Text != "" {
				texts = append(texts, v.Text)
			}
		case canon.ImageContent, canon.AudioContent, canon.VideoContent:
		default:
			return "", b.invalid("tool output content %T is not representable on the %s wire", c, b.opts.Wire)
		}
	}
	if len(texts) == 0 {
		return emptyToolOutputPlaceholder, nil
	}
	return strings.Join(texts, "\n"), nil
}

// sanitizeSignatures drops signatures from user turns and thoughts the
// upstream cannot verify from model turns.
func sanitizeSignatures(contents []Content) {
	for i := range contents {
		isModel := contents[i].Role == "model"
		kept := contents[i].Parts[:0]
		for _, part := range contents[i].Parts {
			if !isModel {
				part.ThoughtSignature = ""
				kept = append(kept, part)
				continue
			}
			if part.Thought && !LikelyRealSignature(part.ThoughtSignature) {
				continue
			}
			kept = append(kept, part)
		}
		contents[i].Parts = kept
	}
}

// DeclareJSONSchema declares a function tool with its parameters as a JSON
// schema, the form Gemini models take as is.
func DeclareJSONSchema(wire string, tool canon.FunctionTool) (FunctionDeclaration, error) {
	decl := FunctionDeclaration{Name: string(tool.Name), Description: tool.Description}
	parameters := tool.Parameters
	if len(parameters) == 0 {
		parameters = []byte(rootSchemaFallback)
	}
	var schema map[string]json.RawMessage
	if json.Unmarshal(parameters, &schema) != nil || schema == nil {
		return decl, fmt.Errorf("%s: tool %q parameters must be a JSON schema object", wire, tool.Name)
	}
	decl.ParametersJSONSchema = parameters
	return decl, nil
}

// BuildTools turns tool definitions and the tool choice into declarations and
// a tool config. declare builds one function declaration; a custom tool is
// declared as a function that takes its raw input as one string.
func BuildTools(wire string, tools []canon.Tool, choice canon.ToolChoice, declare func(canon.FunctionTool) (FunctionDeclaration, error)) ([]Tool, *ToolConfig, error) {
	if len(tools) == 0 {
		switch choice.(type) {
		case canon.ToolRequired, canon.ToolNamed:
			return nil, nil, fmt.Errorf("%s: forced tool choice requires declared tools", wire)
		}
		return nil, nil, nil
	}
	var decls []FunctionDeclaration
	for _, t := range tools {
		var fn canon.FunctionTool
		switch v := t.(type) {
		case canon.FunctionTool:
			fn = v
		case canon.CustomToolDef:
			schema, err := freeform.Schema(v.Name)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: encode custom tool %q schema: %w", wire, v.Name, err)
			}
			fn = canon.FunctionTool{Name: v.Name, Description: freeform.Description(v), Parameters: schema}
		default:
			return nil, nil, fmt.Errorf("%s: tool definition %T is not representable on the %s wire", wire, t, wire)
		}
		decl, err := declare(fn)
		if err != nil {
			return nil, nil, err
		}
		decls = append(decls, decl)
	}
	var config *ToolConfig
	switch c := choice.(type) {
	case nil, canon.ToolAuto:
	case canon.ToolNone:
		config = &ToolConfig{FunctionCallingConfig: FunctionCallingConfig{Mode: "NONE"}}
	case canon.ToolRequired:
		config = &ToolConfig{FunctionCallingConfig: FunctionCallingConfig{Mode: "ANY"}}
	case canon.ToolNamed:
		found := false
		for _, decl := range decls {
			if decl.Name == string(c.Name) {
				found = true
				break
			}
		}
		if !found {
			return nil, nil, fmt.Errorf("%s: named tool choice %q has no matching declaration", wire, c.Name)
		}
		config = &ToolConfig{FunctionCallingConfig: FunctionCallingConfig{
			Mode:                 "ANY",
			AllowedFunctionNames: []string{string(c.Name)},
		}}
	default:
		return nil, nil, fmt.Errorf("%s: tool choice %T is not representable on the %s wire", wire, choice, wire)
	}
	return []Tool{{FunctionDeclarations: decls}}, config, nil
}
