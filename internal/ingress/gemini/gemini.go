// Package gemini parses Google generateContent requests into canonical ones.
package gemini

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/execution"
)

// EffortSeparator joins a model id and a reasoning effort in one model name:
// "router/model@effort-high". Clients that cannot send an effort of their own
// pick it by picking the model.
const EffortSeparator = "@effort-"

var efforts = map[string]canon.ReasoningEffort{
	"minimal": canon.EffortMinimal,
	"low":     canon.EffortLow,
	"medium":  canon.EffortMedium,
	"high":    canon.EffortHigh,
	"xhigh":   canon.EffortXHigh,
	"max":     canon.EffortMax,
}

// splitEffort separates the effort a model name carries; it is zero when the
// name carries none.
func splitEffort(name string) (canon.ModelID, canon.ReasoningEffort) {
	if i := strings.LastIndex(name, EffortSeparator); i > 0 {
		if effort, ok := efforts[name[i+len(EffortSeparator):]]; ok {
			return canon.ModelID(name[:i]), effort
		}
	}
	return canon.ModelID(name), 0
}

type ParseError struct {
	Field string
	Err   error
}

func (e *ParseError) Error() string { return fmt.Sprintf("gemini ingress: %s: %v", e.Field, e.Err) }

func (e *ParseError) Unwrap() error { return e.Err }

func invalid(field, format string, args ...any) error {
	return &ParseError{Field: field, Err: fmt.Errorf(format, args...)}
}

type Ingress struct{}

// Parse reads a request to models/{model}:{method}. The model and whether the
// answer streams come from the "call" path value, not from the body.
func (Ingress) Parse(_ context.Context, hr *http.Request) (canon.Request, execution.Facts, error) {
	call := hr.PathValue("call")
	colon := strings.LastIndexByte(call, ':')
	if colon <= 0 {
		return canon.Request{}, execution.Facts{}, invalid("model", "path must be models/{model}:{method}")
	}
	model, effort := splitEffort(call[:colon])
	req := canon.Request{Model: model}
	switch method := call[colon+1:]; method {
	case "streamGenerateContent":
		req.Stream = true
	case "generateContent":
	default:
		return canon.Request{}, execution.Facts{}, invalid("method", "unsupported method %q", method)
	}
	raw, err := io.ReadAll(hr.Body)
	if err != nil {
		return canon.Request{}, execution.Facts{}, &ParseError{Field: "body", Err: err}
	}
	var b body
	if err := json.Unmarshal(raw, &b); err != nil {
		return canon.Request{}, execution.Facts{}, &ParseError{Field: "body", Err: err}
	}
	if len(b.Contents) == 0 {
		return canon.Request{}, execution.Facts{}, invalid("contents", "at least one content is required")
	}
	if b.SystemInstruction != nil {
		for i, p := range b.SystemInstruction.Parts {
			if p.InlineData != nil || p.FileData != nil || p.FunctionCall != nil || p.FunctionResponse != nil {
				return canon.Request{}, execution.Facts{}, invalid(fmt.Sprintf("systemInstruction.parts[%d]", i), "only text is supported")
			}
			if p.Text != "" {
				req.Instructions = append(req.Instructions, canon.TextContent{Text: p.Text})
			}
		}
	}
	if req.Input, err = itemsFrom(b.Contents); err != nil {
		return canon.Request{}, execution.Facts{}, err
	}
	if req.Tools, err = toolsFrom(b.Tools); err != nil {
		return canon.Request{}, execution.Facts{}, err
	}
	if err := applyToolConfig(&req, b.ToolConfig); err != nil {
		return canon.Request{}, execution.Facts{}, err
	}
	if err := applyGenerationConfig(&req, b.GenerationConfig); err != nil {
		return canon.Request{}, execution.Facts{}, err
	}
	if effort != 0 {
		req.Reasoning.Effort = effort
	}
	facts, err := factsFrom(hr, b.Labels)
	if err != nil {
		return canon.Request{}, execution.Facts{}, err
	}
	return req, facts, nil
}

// factsFrom takes the session from the header, or from the conversation label
// the client puts in the body.
func factsFrom(hr *http.Request, labels map[string]string) (execution.Facts, error) {
	h := make(http.Header)
	for _, name := range []string{"X-Session-Id", "Originator", "User-Agent"} {
		if v := hr.Header.Get(name); v != "" {
			h.Set(name, v)
		}
	}
	if h.Get("X-Session-Id") == "" && labels["cascade_id"] != "" {
		h.Set("X-Session-Id", labels["cascade_id"])
	}
	forward, err := execution.NewForwardSet(h)
	if err != nil {
		return execution.Facts{}, &ParseError{Field: "header", Err: err}
	}
	return execution.Facts{Client: execution.ClientAntigravity, Forward: forward}, nil
}

type pendingCall struct {
	id     canon.CallID
	wireID string
	name   string
}

func itemsFrom(contents []content) ([]canon.Item, error) {
	var items []canon.Item
	var pending []pendingCall
	for i, c := range contents {
		field := fmt.Sprintf("contents[%d]", i)
		role := canon.RoleUser
		switch c.Role {
		case "", "user", "function":
		case "model":
			role = canon.RoleAssistant
		default:
			return nil, invalid(field+".role", "unsupported role %q", c.Role)
		}
		// Upstream wires want a turn's calls next to each other and its
		// results next to each other, so text is moved in front of the calls
		// and behind the results.
		var message []canon.Content
		var calls, outputs []canon.Item
		for j, p := range c.Parts {
			field := fmt.Sprintf("%s.parts[%d]", field, j)
			switch {
			case p.Thought:
				// A thought cannot be verified by another upstream.
			case p.FunctionCall != nil:
				call, err := callFrom(field, p, canon.CallID(fmt.Sprintf("call_%d_%d", i, j)))
				if err != nil {
					return nil, err
				}
				calls = append(calls, call)
				pending = append(pending, pendingCall{id: call.CallID, wireID: p.FunctionCall.ID, name: p.FunctionCall.Name})
			case p.FunctionResponse != nil:
				output, err := outputFrom(field, p.FunctionResponse)
				if err != nil {
					return nil, err
				}
				id, ok := takeCall(&pending, p.FunctionResponse)
				if !ok {
					message = append(message, canon.TextContent{Text: "[result of " + p.FunctionResponse.Name + " without its call]"})
					message = append(message, output...)
					continue
				}
				outputs = append(outputs, canon.FunctionOutput{CallID: id, Output: output})
			case p.InlineData != nil:
				part, err := inlineContent(field, p.InlineData)
				if err != nil {
					return nil, err
				}
				message = append(message, part)
			case p.FileData != nil:
				message = append(message, canon.TextContent{Text: "[file " + p.FileData.FileURI + "]"})
			case p.Text != "":
				message = append(message, canon.TextContent{Text: p.Text})
			}
		}
		items = append(items, outputs...)
		if len(message) > 0 {
			items = append(items, canon.Message{Role: role, Content: message})
		}
		items = append(items, calls...)
	}
	if len(items) == 0 {
		return nil, invalid("contents", "no text, image, call or result")
	}
	return items, nil
}

func callFrom(field string, p part, fallback canon.CallID) (canon.FunctionCall, error) {
	if p.FunctionCall.Name == "" {
		return canon.FunctionCall{}, invalid(field+".functionCall.name", "name is required")
	}
	call := canon.FunctionCall{
		CallID:    fallback,
		Name:      canon.ToolName(p.FunctionCall.Name),
		Arguments: p.FunctionCall.Args,
	}
	if len(call.Arguments) == 0 || string(call.Arguments) == "null" {
		call.Arguments = []byte("{}")
	}
	if p.FunctionCall.ID != "" {
		call.CallID = canon.CallID(p.FunctionCall.ID)
	}
	if id, state, ok := OpenCall(p.ThoughtSignature); ok {
		call.CallID, call.State = id, state
	}
	return call, nil
}

// takeCall finds the call a result answers: by id when the client sends one,
// else the earliest unanswered call of that function.
func takeCall(pending *[]pendingCall, r *functionResponse) (canon.CallID, bool) {
	i := slices.IndexFunc(*pending, func(c pendingCall) bool {
		if r.ID != "" && c.wireID != "" {
			return c.wireID == r.ID
		}
		return c.name == r.Name
	})
	if i < 0 {
		return "", false
	}
	id := (*pending)[i].id
	*pending = slices.Delete(*pending, i, i+1)
	return id, true
}

func outputFrom(field string, r *functionResponse) ([]canon.Content, error) {
	var out []canon.Content
	if text := responseText(r.Response); text != "" {
		out = append(out, canon.TextContent{Text: text})
	}
	for i, p := range r.Parts {
		if p.InlineData == nil {
			continue
		}
		c, err := inlineContent(fmt.Sprintf("%s.functionResponse.parts[%d]", field, i), p.InlineData)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// responseText unwraps the single text field Google's convention puts a
// result or an error in; any other object stays JSON.
func responseText(raw json.RawMessage) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) == nil && len(fields) == 1 {
		for _, key := range []string{"output", "result", "error"} {
			var text string
			if json.Unmarshal(fields[key], &text) != nil {
				continue
			}
			if key == "error" {
				return "Error: " + text
			}
			return text
		}
	}
	if string(raw) == "null" {
		return ""
	}
	return string(raw)
}

func inlineContent(field string, d *inlineData) (canon.Content, error) {
	if !strings.HasPrefix(d.MimeType, "image/") {
		return canon.TextContent{Text: "[attachment " + d.MimeType + " is not supported]"}, nil
	}
	data, err := base64.StdEncoding.DecodeString(d.Data)
	if err != nil {
		return nil, &ParseError{Field: field + ".inlineData.data", Err: err}
	}
	return canon.ImageContent{MIMEType: d.MimeType, Data: data}, nil
}

func toolsFrom(tools []map[string]json.RawMessage) ([]canon.Tool, error) {
	var out []canon.Tool
	strict := false
	for i, t := range tools {
		field := fmt.Sprintf("tools[%d]", i)
		for key := range t {
			if key != "functionDeclarations" {
				return nil, invalid(field, "tool %q is not supported", key)
			}
		}
		var decls []functionDeclaration
		if raw := t["functionDeclarations"]; len(raw) > 0 {
			if err := json.Unmarshal(raw, &decls); err != nil {
				return nil, &ParseError{Field: field + ".functionDeclarations", Err: err}
			}
		}
		for j, d := range decls {
			if d.Name == "" {
				return nil, invalid(fmt.Sprintf("%s.functionDeclarations[%d].name", field, j), "name is required")
			}
			schema := []byte(d.ParametersJSONSchema)
			if len(schema) == 0 && len(d.Parameters) > 0 {
				var err error
				if schema, err = jsonSchema(d.Parameters); err != nil {
					return nil, &ParseError{Field: fmt.Sprintf("%s.functionDeclarations[%d].parameters", field, j), Err: err}
				}
			}
			if len(schema) == 0 {
				schema = []byte(`{"type":"object","properties":{}}`)
			}
			out = append(out, canon.FunctionTool{Name: canon.ToolName(d.Name), Description: d.Description, Parameters: schema, Strict: &strict})
		}
	}
	return out, nil
}

// jsonSchema rewrites Google's Schema object as JSON Schema: type names are
// lower case there, limits are numbers rather than strings, and a nullable
// type is a union with null.
func jsonSchema(raw json.RawMessage) ([]byte, error) {
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	normalizeSchema(root)
	return json.Marshal(root)
}

func normalizeSchema(s map[string]any) {
	delete(s, "propertyOrdering")
	for _, key := range []string{"minItems", "maxItems", "minLength", "maxLength", "minProperties", "maxProperties"} {
		if text, ok := s[key].(string); ok {
			if n, err := strconv.ParseInt(text, 10, 64); err == nil {
				s[key] = n
			}
		}
	}
	if name, ok := s["type"].(string); ok {
		if name == "TYPE_UNSPECIFIED" {
			delete(s, "type")
		} else {
			s["type"] = strings.ToLower(name)
		}
	}
	if nullable, ok := s["nullable"].(bool); ok {
		delete(s, "nullable")
		if name, typed := s["type"]; nullable && typed {
			s["type"] = []any{name, "null"}
			if values, ok := s["enum"].([]any); ok {
				s["enum"] = append(values, nil)
			}
		}
	}
	if items, ok := s["items"].(map[string]any); ok {
		normalizeSchema(items)
	}
	if properties, ok := s["properties"].(map[string]any); ok {
		for _, p := range properties {
			if p, ok := p.(map[string]any); ok {
				normalizeSchema(p)
			}
		}
	}
	if options, ok := s["anyOf"].([]any); ok {
		for _, option := range options {
			if option, ok := option.(map[string]any); ok {
				normalizeSchema(option)
			}
		}
	}
}

func applyToolConfig(req *canon.Request, c *toolConfig) error {
	if c == nil || c.FunctionCallingConfig == nil {
		return nil
	}
	cfg := c.FunctionCallingConfig
	switch cfg.Mode {
	case "", "MODE_UNSPECIFIED", "AUTO", "VALIDATED":
		req.ToolChoice = canon.ToolAuto{}
	case "NONE":
		req.ToolChoice = canon.ToolNone{}
		return nil
	case "ANY":
		req.ToolChoice = canon.ToolRequired{}
	default:
		return invalid("toolConfig.functionCallingConfig.mode", "unsupported mode %q", cfg.Mode)
	}
	if len(cfg.AllowedFunctionNames) == 0 {
		return nil
	}
	selected := make([]canon.Tool, 0, len(cfg.AllowedFunctionNames))
	for _, name := range cfg.AllowedFunctionNames {
		i := slices.IndexFunc(req.Tools, func(t canon.Tool) bool { return string(t.(canon.FunctionTool).Name) == name })
		if i < 0 {
			return invalid("toolConfig.functionCallingConfig.allowedFunctionNames", "function %q is not declared", name)
		}
		selected = append(selected, req.Tools[i])
	}
	req.Tools = selected
	return nil
}

func applyGenerationConfig(req *canon.Request, g *generationConfig) error {
	if g == nil {
		return nil
	}
	req.MaxOutputTokens = g.MaxOutputTokens
	req.Sampling = canon.Sampling{
		Temperature:      g.Temperature,
		TopP:             g.TopP,
		Stop:             g.StopSequences,
		PresencePenalty:  g.PresencePenalty,
		FrequencyPenalty: g.FrequencyPenalty,
	}
	if t := g.ThinkingConfig; t != nil {
		// A budget is not an effort: clients send a fixed one whatever the
		// user picked, so only zero, which turns thinking off, is read.
		req.Reasoning.Effort = efforts[strings.ToLower(t.ThinkingLevel)]
		if t.ThinkingBudget != nil && *t.ThinkingBudget == 0 {
			req.Reasoning.Effort = canon.EffortOff
		} else if t.IncludeThoughts {
			req.Reasoning.Summary = canon.SummaryAuto
		}
	}
	switch g.ResponseMIMEType {
	case "", "text/plain":
		return nil
	case "application/json":
	default:
		return invalid("generationConfig.responseMimeType", "unsupported type %q", g.ResponseMIMEType)
	}
	schema := []byte(g.ResponseJSONSchema)
	if len(schema) == 0 && len(g.ResponseSchema) > 0 {
		var err error
		if schema, err = jsonSchema(g.ResponseSchema); err != nil {
			return &ParseError{Field: "generationConfig.responseSchema", Err: err}
		}
	}
	if len(schema) == 0 {
		req.Text.Format = &canon.TextFormat{Type: "json_object"}
		return nil
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(schema, &object) != nil || object == nil {
		return &ParseError{Field: "generationConfig.responseJsonSchema", Err: errors.New("schema must be an object")}
	}
	req.Text.Format = &canon.TextFormat{Type: "json_schema", Name: "response", Schema: schema}
	return nil
}

type body struct {
	Contents          []content                    `json:"contents"`
	SystemInstruction *content                     `json:"systemInstruction"`
	Tools             []map[string]json.RawMessage `json:"tools"`
	ToolConfig        *toolConfig                  `json:"toolConfig"`
	GenerationConfig  *generationConfig            `json:"generationConfig"`
	Labels            map[string]string            `json:"labels"`
}

type content struct {
	Role  string `json:"role"`
	Parts []part `json:"parts"`
}

type part struct {
	Text             string            `json:"text"`
	Thought          bool              `json:"thought"`
	ThoughtSignature string            `json:"thoughtSignature"`
	InlineData       *inlineData       `json:"inlineData"`
	FileData         *fileData         `json:"fileData"`
	FunctionCall     *functionCall     `json:"functionCall"`
	FunctionResponse *functionResponse `json:"functionResponse"`
}

type inlineData struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type fileData struct {
	FileURI string `json:"fileUri"`
}

type functionCall struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type functionResponse struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Response json.RawMessage `json:"response"`
	Parts    []struct {
		InlineData *inlineData `json:"inlineData"`
	} `json:"parts"`
}

type functionDeclaration struct {
	Name                 string          `json:"name"`
	Description          string          `json:"description"`
	Parameters           json.RawMessage `json:"parameters"`
	ParametersJSONSchema json.RawMessage `json:"parametersJsonSchema"`
}

type toolConfig struct {
	FunctionCallingConfig *struct {
		Mode                 string   `json:"mode"`
		AllowedFunctionNames []string `json:"allowedFunctionNames"`
	} `json:"functionCallingConfig"`
}

type generationConfig struct {
	MaxOutputTokens    int             `json:"maxOutputTokens"`
	Temperature        *float64        `json:"temperature"`
	TopP               *float64        `json:"topP"`
	StopSequences      []string        `json:"stopSequences"`
	PresencePenalty    *float64        `json:"presencePenalty"`
	FrequencyPenalty   *float64        `json:"frequencyPenalty"`
	ResponseMIMEType   string          `json:"responseMimeType"`
	ResponseSchema     json.RawMessage `json:"responseSchema"`
	ResponseJSONSchema json.RawMessage `json:"responseJsonSchema"`
	ThinkingConfig     *struct {
		IncludeThoughts bool   `json:"includeThoughts"`
		ThinkingBudget  *int   `json:"thinkingBudget"`
		ThinkingLevel   string `json:"thinkingLevel"`
	} `json:"thinkingConfig"`
}
