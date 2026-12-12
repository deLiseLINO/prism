package messages

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/execution"
	"github.com/deLiseLINO/prism/internal/reasonenv"
)

const aliasPrefix = "claude-"

var forwardableHeaders = map[string]bool{
	"x-session-id": true,
	"originator":   true,
	"user-agent":   true,
}

type Ingress struct{}

func (Ingress) Parse(_ context.Context, hr *http.Request) (canon.Request, execution.Facts, error) {
	facts, err := factsFromRequest(hr)
	if err != nil {
		return canon.Request{}, execution.Facts{}, err
	}
	raw, err := io.ReadAll(hr.Body)
	if err != nil {
		return canon.Request{}, execution.Facts{}, &ParseError{Reason: ReasonInvalidJSON, Field: "body", Err: err}
	}
	req, err := decodeRequest(raw)
	if err != nil {
		return canon.Request{}, execution.Facts{}, err
	}
	return req, facts, nil
}

func factsFromRequest(hr *http.Request) (execution.Facts, error) {
	filtered := http.Header{}
	for name, vals := range hr.Header {
		if forwardableHeaders[strings.ToLower(name)] {
			filtered[name] = vals
		}
	}
	forward, err := execution.NewForwardSet(filtered)
	if err != nil {
		return execution.Facts{}, err
	}
	facts := execution.Facts{Client: execution.ClientAnthropic, Forward: forward}
	if v, ok := forward.Get(execution.ForwardSessionID); ok {
		facts.Session = execution.SessionKey(v)
	}
	return facts, nil
}

func ParseModelAlias(model string) (provider, name string, err error) {
	rest, ok := strings.CutPrefix(model, aliasPrefix)
	if !ok {
		return "", "", &ParseError{Reason: ReasonInvalidField, Field: "model", Err: fmt.Errorf("model %q is not a %s alias", model, aliasPrefix)}
	}
	provider, name, ok = strings.Cut(rest, "--")
	if !ok || provider == "" || name == "" {
		return "", "", &ParseError{Reason: ReasonInvalidField, Field: "model", Err: fmt.Errorf("model %q must be %s<provider>--<model>", model, aliasPrefix)}
	}
	return provider, name, nil
}

type ParseReason uint8

const (
	ReasonInvalidJSON ParseReason = iota + 1
	ReasonMissingField
	ReasonInvalidField
)

func (r ParseReason) String() string {
	switch r {
	case ReasonInvalidJSON:
		return "invalid_json"
	case ReasonMissingField:
		return "missing_field"
	case ReasonInvalidField:
		return "invalid_field"
	default:
		return fmt.Sprintf("ParseReason(%d)", uint8(r))
	}
}

type ParseError struct {
	Reason ParseReason
	Field  string
	Err    error
}

func (e *ParseError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("messages ingress: %s %s: %v", e.Reason, e.Field, e.Err)
	}
	return fmt.Sprintf("messages ingress: %s %s", e.Reason, e.Field)
}

func (e *ParseError) Unwrap() error { return e.Err }

func (e *ParseError) HTTPStatus() int { return http.StatusBadRequest }

type wireRequest struct {
	Model         string            `json:"model"`
	System        json.RawMessage   `json:"system"`
	Messages      []json.RawMessage `json:"messages"`
	MaxTokens     *int              `json:"max_tokens"`
	Stream        bool              `json:"stream"`
	Temperature   *float64          `json:"temperature"`
	TopP          *float64          `json:"top_p"`
	StopSequences []string          `json:"stop_sequences"`
	Tools         []json.RawMessage `json:"tools"`
	ToolChoice    json.RawMessage   `json:"tool_choice"`
	Thinking      json.RawMessage   `json:"thinking"`
	OutputConfig  json.RawMessage   `json:"output_config"`
	CacheControl  json.RawMessage   `json:"cache_control"`
}

func decodeRequest(raw []byte) (canon.Request, error) {
	var wire wireRequest
	if err := json.Unmarshal(raw, &wire); err != nil {
		return canon.Request{}, &ParseError{Reason: ReasonInvalidJSON, Field: "body", Err: err}
	}
	if wire.Model == "" {
		return canon.Request{}, &ParseError{Reason: ReasonMissingField, Field: "model"}
	}
	if wire.MaxTokens == nil {
		return canon.Request{}, &ParseError{Reason: ReasonMissingField, Field: "max_tokens"}
	}
	if *wire.MaxTokens <= 0 {
		return canon.Request{}, &ParseError{Reason: ReasonInvalidField, Field: "max_tokens"}
	}
	if len(wire.Messages) == 0 {
		return canon.Request{}, &ParseError{Reason: ReasonMissingField, Field: "messages"}
	}
	cache, err := cacheHint(wire.CacheControl, "cache_control")
	if err != nil {
		return canon.Request{}, err
	}
	req := canon.Request{
		Model:           canon.ModelID(wire.Model),
		Stream:          wire.Stream,
		MaxOutputTokens: *wire.MaxTokens,
		Cache:           cache,
	}
	req.Sampling.Temperature = wire.Temperature
	req.Sampling.TopP = wire.TopP
	req.Sampling.Stop = wire.StopSequences
	instructions, err := systemContents(wire.System, "system.cache_control")
	if err != nil {
		return canon.Request{}, err
	}
	req.Instructions = instructions
	for _, rawMsg := range wire.Messages {
		var msg struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(rawMsg, &msg); err != nil {
			return canon.Request{}, &ParseError{Reason: ReasonInvalidJSON, Field: "messages", Err: err}
		}
		switch msg.Role {
		case "user":
			items, err := userItems(msg.Content)
			if err != nil {
				return canon.Request{}, err
			}
			req.Input = append(req.Input, items...)
		case "assistant":
			items, err := assistantItems(msg.Content)
			if err != nil {
				return canon.Request{}, err
			}
			req.Input = append(req.Input, items...)
		case "system":
			contents, err := systemContents(msg.Content, "messages.content.cache_control")
			if err != nil {
				return canon.Request{}, err
			}
			req.Instructions = append(req.Instructions, contents...)
		default:
			return canon.Request{}, &ParseError{Reason: ReasonInvalidField, Field: "messages.role", Err: fmt.Errorf("unsupported role %q", msg.Role)}
		}
	}
	tools, err := decodeTools(wire.Tools)
	if err != nil {
		return canon.Request{}, err
	}
	req.Tools = tools
	if err := decodeToolChoice(wire.ToolChoice, &req); err != nil {
		return canon.Request{}, err
	}
	reasoning, err := decodeThinking(wire.Thinking)
	if err != nil {
		return canon.Request{}, err
	}
	req.Reasoning = reasoning
	if err := applyOutputConfig(wire.OutputConfig, &req); err != nil {
		return canon.Request{}, err
	}
	return req, nil
}

// applyOutputConfig reads the adaptive-thinking effort and the structured
// output schema, both of which clients send under output_config.
func applyOutputConfig(raw json.RawMessage, req *canon.Request) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var oc struct {
		Effort string `json:"effort"`
		Format *struct {
			Type   string          `json:"type"`
			Schema json.RawMessage `json:"schema"`
		} `json:"format"`
	}
	if err := json.Unmarshal(raw, &oc); err != nil {
		return &ParseError{Reason: ReasonInvalidJSON, Field: "output_config", Err: err}
	}
	if req.Reasoning.Effort != canon.EffortOff {
		if effort, ok := effortFromName(oc.Effort); ok {
			req.Reasoning.Effort = effort
			if req.Reasoning.Summary == 0 {
				req.Reasoning.Summary = canon.SummaryAuto
			}
		}
	}
	if oc.Format != nil {
		var schema map[string]json.RawMessage
		if oc.Format.Type != "json_schema" || json.Unmarshal(oc.Format.Schema, &schema) != nil || schema == nil {
			return &ParseError{Reason: ReasonInvalidField, Field: "output_config.format"}
		}
		req.Text.Format = &canon.TextFormat{Type: "json_schema", Name: "response", Schema: oc.Format.Schema}
	}
	return nil
}

func effortFromName(name string) (canon.ReasoningEffort, bool) {
	switch name {
	case "minimal":
		return canon.EffortMinimal, true
	case "low":
		return canon.EffortLow, true
	case "medium":
		return canon.EffortMedium, true
	case "high":
		return canon.EffortHigh, true
	case "xhigh":
		return canon.EffortXHigh, true
	case "max":
		return canon.EffortMax, true
	}
	return 0, false
}

func cacheHint(raw json.RawMessage, field string) (canon.CacheHint, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return canon.CacheNone, nil
	}
	var control struct {
		Type string          `json:"type"`
		TTL  json.RawMessage `json:"ttl"`
	}
	if err := json.Unmarshal(raw, &control); err != nil {
		return canon.CacheNone, &ParseError{Reason: ReasonInvalidField, Field: field, Err: err}
	}
	if control.Type != "ephemeral" {
		return canon.CacheNone, &ParseError{Reason: ReasonInvalidField, Field: field + ".type", Err: fmt.Errorf("unsupported cache type %q", control.Type)}
	}
	if len(control.TTL) == 0 {
		return canon.CacheDefault, nil
	}
	var ttl string
	if err := json.Unmarshal(control.TTL, &ttl); err != nil {
		return canon.CacheNone, &ParseError{Reason: ReasonInvalidField, Field: field + ".ttl", Err: err}
	}
	switch ttl {
	case "5m":
		return canon.Cache5m, nil
	case "1h":
		return canon.Cache1h, nil
	default:
		return canon.CacheNone, &ParseError{Reason: ReasonInvalidField, Field: field + ".ttl", Err: fmt.Errorf("unsupported cache TTL %q", ttl)}
	}
}

func systemContents(raw json.RawMessage, field string) ([]canon.Content, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if s == "" {
			return nil, nil
		}
		return []canon.Content{canon.TextContent{Text: s}}, nil
	}
	var blocks []struct {
		Type         string          `json:"type"`
		Text         string          `json:"text"`
		CacheControl json.RawMessage `json:"cache_control"`
	}
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, nil
	}
	var contents []canon.Content
	for _, b := range blocks {
		cache, err := cacheHint(b.CacheControl, field)
		if err != nil {
			return nil, err
		}
		if b.Type == "text" && b.Text != "" {
			contents = append(contents, canon.TextContent{Text: b.Text, Cache: cache})
		}
	}
	return contents, nil
}

type contentBlock struct {
	Type         string          `json:"type"`
	Text         string          `json:"text"`
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Input        json.RawMessage `json:"input"`
	ToolUseID    string          `json:"tool_use_id"`
	IsError      bool            `json:"is_error"`
	Content      json.RawMessage `json:"content"`
	MediaType    string          `json:"media_type"`
	Data         string          `json:"data"`
	Source       json.RawMessage `json:"source"`
	Thinking     string          `json:"thinking"`
	Signature    string          `json:"signature"`
	URL          string          `json:"url"`
	CacheControl json.RawMessage `json:"cache_control"`
}

func userItems(raw json.RawMessage) ([]canon.Item, error) {
	var items []canon.Item
	var pending []canon.Content
	flush := func() {
		if len(pending) > 0 {
			items = append(items, canon.Message{Role: canon.RoleUser, Content: pending})
			pending = nil
		}
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if s != "" {
			items = append(items, canon.Message{Role: canon.RoleUser, Content: []canon.Content{canon.TextContent{Text: s}}})
		}
		return items, nil
	}
	var blocks []contentBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, &ParseError{Reason: ReasonInvalidField, Field: "messages.content", Err: fmt.Errorf("content is neither string nor block array")}
	}
	for _, b := range blocks {
		cache, err := cacheHint(b.CacheControl, "messages.content.cache_control")
		if err != nil {
			return nil, err
		}
		switch b.Type {
		case "text":
			pending = append(pending, canon.TextContent{Text: b.Text, Cache: cache})
		case "image":
			img, err := imageContent(b.Source, b.MediaType, b.Data)
			if err != nil {
				return nil, &ParseError{Reason: ReasonInvalidField, Field: "messages.content.image", Err: err}
			}
			img.Cache = cache
			pending = append(pending, img)
		case "document":
			return nil, &ParseError{Reason: ReasonInvalidField, Field: "messages.content.document", Err: fmt.Errorf("document payloads are unsupported")}
		case "tool_result":
			flush()
			if b.ToolUseID == "" {
				return nil, &ParseError{Reason: ReasonMissingField, Field: "messages.content.tool_result.tool_use_id"}
			}
			output, err := toolResultContent(b)
			if err != nil {
				return nil, err
			}
			items = append(items, canon.FunctionOutput{CallID: canon.CallID(b.ToolUseID), Output: output, Cache: cache})
		case "web_search_tool_result":
			var results []string
			if len(b.Content) > 0 {
				var parts []contentBlock
				if err := json.Unmarshal(b.Content, &parts); err == nil {
					for _, p := range parts {
						if p.Type == "web_search_result" {
							results = append(results, p.URL)
						}
					}
				}
			}
			pending = append(pending, canon.TextContent{Text: "[web search results: " + strings.Join(results, " ") + "]", Cache: cache})
		default:
			continue
		}
	}
	flush()
	return items, nil
}

func toolResultContent(b contentBlock) ([]canon.Content, error) {
	if len(b.Content) == 0 {
		if b.IsError {
			return []canon.Content{canon.TextContent{Text: "[tool error]"}}, nil
		}
		return nil, nil
	}
	if string(b.Content) == "null" {
		return nil, &ParseError{Reason: ReasonInvalidField, Field: "messages.content.tool_result.content"}
	}
	var text string
	if err := json.Unmarshal(b.Content, &text); err == nil {
		if b.IsError {
			text = "[tool error] " + text
		}
		return []canon.Content{canon.TextContent{Text: text}}, nil
	}
	var parts []struct {
		Type         string          `json:"type"`
		Text         *string         `json:"text"`
		Source       json.RawMessage `json:"source"`
		MediaType    string          `json:"media_type"`
		Data         string          `json:"data"`
		CacheControl json.RawMessage `json:"cache_control"`
	}
	if err := json.Unmarshal(b.Content, &parts); err != nil {
		return nil, &ParseError{Reason: ReasonInvalidField, Field: "messages.content.tool_result.content", Err: err}
	}
	var output []canon.Content
	if b.IsError {
		output = append(output, canon.TextContent{Text: "[tool error]"})
	}
	for _, part := range parts {
		cache, err := cacheHint(part.CacheControl, "messages.content.tool_result.content.cache_control")
		if err != nil {
			return nil, err
		}
		switch part.Type {
		case "text":
			if part.Text == nil {
				return nil, &ParseError{Reason: ReasonInvalidField, Field: "messages.content.tool_result.content.text"}
			}
			output = append(output, canon.TextContent{Text: *part.Text, Cache: cache})
		case "image":
			image, err := imageContent(part.Source, part.MediaType, part.Data)
			if err != nil {
				return nil, &ParseError{Reason: ReasonInvalidField, Field: "messages.content.tool_result.content.image", Err: err}
			}
			image.Cache = cache
			output = append(output, image)
		default:
			return nil, &ParseError{Reason: ReasonInvalidField, Field: "messages.content.tool_result.content.type", Err: fmt.Errorf("unsupported block type %q", part.Type)}
		}
	}
	return output, nil
}

func imageContent(source json.RawMessage, mediaType, data string) (canon.ImageContent, error) {
	if len(source) > 0 {
		var src struct {
			Type      string `json:"type"`
			MediaType string `json:"media_type"`
			Data      string `json:"data"`
		}
		if err := json.Unmarshal(source, &src); err != nil {
			return canon.ImageContent{}, err
		}
		if src.Type != "base64" {
			return canon.ImageContent{}, fmt.Errorf("unsupported image source %q", src.Type)
		}
		mediaType, data = src.MediaType, src.Data
	}
	if mediaType == "" {
		mediaType = "image/png"
	}
	switch mediaType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		return canon.ImageContent{}, fmt.Errorf("unsupported image media type %q", mediaType)
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(data)
	if err != nil || len(raw) == 0 {
		return canon.ImageContent{}, fmt.Errorf("invalid or empty image data")
	}
	return canon.ImageContent{MIMEType: mediaType, Data: raw}, nil
}

func assistantItems(raw json.RawMessage) ([]canon.Item, error) {
	var items []canon.Item
	var pendingText []canon.Content
	flush := func() {
		if len(pendingText) > 0 {
			items = append(items, canon.Message{Role: canon.RoleAssistant, Content: pendingText})
			pendingText = nil
		}
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if s != "" {
			items = append(items, canon.Message{Role: canon.RoleAssistant, Content: []canon.Content{canon.TextContent{Text: s}}})
		}
		return items, nil
	}
	var blocks []contentBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, &ParseError{Reason: ReasonInvalidField, Field: "messages.content", Err: fmt.Errorf("content is neither string nor block array")}
	}
	for _, b := range blocks {
		cache, err := cacheHint(b.CacheControl, "messages.content.cache_control")
		if err != nil {
			return nil, err
		}
		switch b.Type {
		case "text":
			pendingText = append(pendingText, canon.TextContent{Text: b.Text, Cache: cache})
		case "thinking":
			if b.Thinking == "" && b.Signature == "" {
				continue
			}
			if strings.HasPrefix(b.Signature, reasonenv.Prefix) {
				if _, ok := reasonenv.Decode(b.Signature); !ok {
					return nil, &ParseError{Reason: ReasonInvalidField, Field: "messages.content", Err: fmt.Errorf("malformed prism thinking signature")}
				}
			}
			flush()
			items = append(items, canon.ReasoningItem{ID: canon.ItemID(b.ID), Content: b.Thinking, Signature: b.Signature})
		case "redacted_thinking":
			flush()
			items = append(items, canon.ReasoningItem{ID: canon.ItemID(b.ID), Signature: reasonenv.EncodeRedacted([]string{b.Data})})
		case "server_tool_use":
			flush()
			query := ""
			if len(b.Input) > 0 {
				var input map[string]any
				if err := json.Unmarshal(b.Input, &input); err == nil {
					if q, ok := input["query"].(string); ok {
						query = q
					}
				}
			}
			pendingText = append(pendingText, canon.TextContent{Text: "[server tool " + b.Name + ": " + query + "]", Cache: cache})
		case "tool_use":
			flush()
			if b.ID == "" || b.Name == "" {
				continue
			}
			arguments := b.Input
			if len(arguments) == 0 {
				arguments = json.RawMessage(`{}`)
			}
			items = append(items, canon.FunctionCall{
				CallID:    canon.CallID(b.ID),
				Name:      canon.ToolName(b.Name),
				Arguments: arguments,
				Cache:     cache,
			})
		default:
			continue
		}
	}
	flush()
	return items, nil
}

func decodeTools(raw []json.RawMessage) ([]canon.Tool, error) {
	var tools []canon.Tool
	for _, rawTool := range raw {
		var t struct {
			Type         string          `json:"type"`
			Name         string          `json:"name"`
			Description  string          `json:"description"`
			InputSchema  json.RawMessage `json:"input_schema"`
			CacheControl json.RawMessage `json:"cache_control"`
		}
		if err := json.Unmarshal(rawTool, &t); err != nil {
			return nil, &ParseError{Reason: ReasonInvalidJSON, Field: "tools", Err: err}
		}
		cache, err := cacheHint(t.CacheControl, "tools.cache_control")
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(t.Type, "web_search") {
			continue
		}
		if t.Name == "" || len(t.InputSchema) == 0 {
			continue
		}
		strict := false
		tools = append(tools, canon.FunctionTool{
			Name:        canon.ToolName(t.Name),
			Description: t.Description,
			Parameters:  t.InputSchema,
			Strict:      &strict,
			Cache:       cache,
		})
	}
	return tools, nil
}

func decodeToolChoice(raw json.RawMessage, req *canon.Request) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var choice struct {
		Type                   string `json:"type"`
		Name                   string `json:"name"`
		DisableParallelToolUse bool   `json:"disable_parallel_tool_use"`
	}
	if err := json.Unmarshal(raw, &choice); err != nil {
		return &ParseError{Reason: ReasonInvalidJSON, Field: "tool_choice", Err: err}
	}
	if choice.DisableParallelToolUse {
		v := false
		req.Sampling.ParallelToolCalls = &v
	}
	switch choice.Type {
	case "auto":
		req.ToolChoice = canon.ToolAuto{}
	case "none":
		req.ToolChoice = canon.ToolNone{}
	case "any":
		req.ToolChoice = canon.ToolRequired{}
	case "tool":
		if choice.Name == "" {
			return &ParseError{Reason: ReasonMissingField, Field: "tool_choice.name"}
		}
		req.ToolChoice = canon.ToolNamed{Name: canon.ToolName(choice.Name)}
	default:
		return &ParseError{Reason: ReasonInvalidField, Field: "tool_choice.type", Err: fmt.Errorf("unsupported tool_choice type %q", choice.Type)}
	}
	return nil
}

func decodeThinking(raw json.RawMessage) (canon.ReasoningConfig, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return canon.ReasoningConfig{}, nil
	}
	var t struct {
		Type         string `json:"type"`
		BudgetTokens *int   `json:"budget_tokens"`
		Display      string `json:"display"`
	}
	if err := json.Unmarshal(raw, &t); err != nil {
		return canon.ReasoningConfig{}, &ParseError{Reason: ReasonInvalidJSON, Field: "thinking", Err: err}
	}
	summary := canon.SummaryAuto
	if t.Display == "omitted" {
		summary = canon.SummaryNone
	}
	switch t.Type {
	case "disabled":
		return canon.ReasoningConfig{Effort: canon.EffortOff}, nil
	case "between_tools":
		if t.BudgetTokens != nil {
			return canon.ReasoningConfig{}, &ParseError{Reason: ReasonInvalidField, Field: "thinking.budget_tokens", Err: errors.New("between_tools does not accept a thinking budget")}
		}
		return canon.ReasoningConfig{BetweenTools: true}, nil
	case "enabled":
		if t.BudgetTokens == nil {
			return canon.ReasoningConfig{Summary: summary}, nil
		}
		return canon.ReasoningConfig{Effort: effortForBudget(*t.BudgetTokens), Summary: summary}, nil
	case "adaptive":
		return canon.ReasoningConfig{Summary: summary}, nil
	default:
		return canon.ReasoningConfig{}, &ParseError{Reason: ReasonInvalidField, Field: "thinking.type", Err: fmt.Errorf("unsupported thinking type %q", t.Type)}
	}
}

func effortForBudget(budget int) canon.ReasoningEffort {
	switch {
	case budget <= 4096:
		return canon.EffortLow
	case budget <= 16384:
		return canon.EffortMedium
	default:
		return canon.EffortHigh
	}
}
