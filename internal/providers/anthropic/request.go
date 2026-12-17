package anthropic

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/provider"
	"github.com/deLiseLINO/prism/internal/reasonenv"
	"github.com/deLiseLINO/prism/internal/wirejson"
)

type wireCacheControl struct {
	Type string `json:"type"`
	TTL  string `json:"ttl,omitempty"`
}

var wireCacheControls = [...]*wireCacheControl{
	canon.CacheDefault: {Type: "ephemeral"},
	canon.Cache5m:      {Type: "ephemeral", TTL: "5m"},
	canon.Cache1h:      {Type: "ephemeral", TTL: "1h"},
}

func wireCache(hint canon.CacheHint) *wireCacheControl {
	return wireCacheControls[hint]
}

type wireTextBlock struct {
	Type         string            `json:"type"`
	Text         string            `json:"text"`
	CacheControl *wireCacheControl `json:"cache_control,omitempty"`
}

type wireImageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type wireBlock struct {
	Type         string            `json:"type"`
	Text         string            `json:"text,omitempty"`
	Source       *wireImageSource  `json:"source,omitempty"`
	Thinking     *string           `json:"thinking,omitempty"`
	Data         string            `json:"data,omitempty"`
	Signature    string            `json:"signature,omitempty"`
	ID           string            `json:"id,omitempty"`
	Name         string            `json:"name,omitempty"`
	Input        json.RawMessage   `json:"input,omitempty"`
	ToolUseID    string            `json:"tool_use_id,omitempty"`
	Content      []wireBlock       `json:"content,omitempty"`
	CacheControl *wireCacheControl `json:"cache_control,omitempty"`
}

type wireMessage struct {
	Role    string      `json:"role"`
	Content []wireBlock `json:"content"`
}

type wireTool struct {
	Name         string            `json:"name"`
	Description  string            `json:"description,omitempty"`
	InputSchema  json.RawMessage   `json:"input_schema"`
	CacheControl *wireCacheControl `json:"cache_control,omitempty"`
}

type wireToolChoice struct {
	Type                   string `json:"type"`
	Name                   string `json:"name,omitempty"`
	DisableParallelToolUse *bool  `json:"disable_parallel_tool_use,omitempty"`
}

type wireThinking struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens,omitempty"`
	Display      string `json:"display,omitempty"`
}

type wireOutputFormat struct {
	Type   string          `json:"type"`
	Schema json.RawMessage `json:"schema"`
}

type wireOutputConfig struct {
	Format *wireOutputFormat `json:"format,omitempty"`
	Effort string            `json:"effort,omitempty"`
}

type wireRequest struct {
	Model         string            `json:"model"`
	Messages      []wireMessage     `json:"messages"`
	System        []wireTextBlock   `json:"system,omitempty"`
	Tools         []wireTool        `json:"tools,omitempty"`
	ToolChoice    *wireToolChoice   `json:"tool_choice,omitempty"`
	MaxTokens     int               `json:"max_tokens,omitempty"`
	Temperature   *float64          `json:"temperature,omitempty"`
	TopP          *float64          `json:"top_p,omitempty"`
	StopSequences []string          `json:"stop_sequences,omitempty"`
	Stream        bool              `json:"stream,omitempty"`
	Thinking      *wireThinking     `json:"thinking,omitempty"`
	OutputConfig  *wireOutputConfig `json:"output_config,omitempty"`
	CacheControl  *wireCacheControl `json:"cache_control,omitempty"`
}

type budgetRow map[canon.ReasoningEffort]int

var referenceBudgets = budgetRow{
	canon.EffortMinimal: 1024,
	canon.EffortLow:     4096,
	canon.EffortMedium:  8192,
	canon.EffortHigh:    16384,
	canon.EffortXHigh:   24576,
	canon.EffortMax:     28672,
}

var budgetTable = map[string]budgetRow{
	"sonnet": referenceBudgets,
	"opus":   referenceBudgets,
	"haiku":  referenceBudgets,
	"fable":  referenceBudgets,
}

// familyPattern reads claude-<family>-<major>[-.<minor>]. The minor has at most
// two digits and must end the version, so a date pin such as
// claude-opus-4-20250514 reads as 4.0.
var familyPattern = regexp.MustCompile(`(?:^|/)claude-([a-z]+)-(\d+)(?:[.-](\d{1,2}))?(?:$|[^\d])`)

type modelVersion struct {
	family       string
	major, minor int
	ok           bool
}

func parseModelVersion(model canon.ModelID) modelVersion {
	m := familyPattern.FindStringSubmatch(strings.ToLower(string(model)))
	if m == nil {
		return modelVersion{}
	}
	v := modelVersion{family: m[1], ok: true}
	v.major, _ = strconv.Atoi(m[2])
	if m[3] != "" {
		v.minor, _ = strconv.Atoi(m[3])
	}
	return v
}

func (v modelVersion) atLeast(major, minor int) bool {
	return v.ok && (v.major > major || (v.major == major && v.minor >= minor))
}

// usesAdaptiveThinking reports the Claude generations that take
// thinking.type "adaptive": every family from 4.6, Haiku from 5.5. Fable and
// newer Opus/Sonnet reject a budget; 4.6 models accept both.
func usesAdaptiveThinking(model canon.ModelID) bool {
	v := parseModelVersion(model)
	if v.family == "haiku" {
		return v.atLeast(5, 5)
	}
	return v.atLeast(4, 6)
}

// supportsThinkingDisplay reports adaptive models from 4.7 on. They omit
// thinking text unless the request asks for a summary; 4.6 rejects the field.
func supportsThinkingDisplay(model canon.ModelID) bool {
	return usesAdaptiveThinking(model) && parseModelVersion(model).atLeast(4, 7)
}

func adaptiveEffortName(effort canon.ReasoningEffort) string {
	switch effort {
	case canon.EffortMinimal, canon.EffortLow:
		return "low"
	case canon.EffortMedium:
		return "medium"
	case canon.EffortHigh:
		return "high"
	case canon.EffortXHigh:
		return "xhigh"
	default:
		return "max"
	}
}

func budgetFor(model canon.ModelID, effort canon.ReasoningEffort) (int, bool) {
	row, ok := budgetTable[modelFamily(model)]
	if !ok {
		row = referenceBudgets
	}
	budget, ok := row[effort]
	return budget, ok
}

func modelFamily(model canon.ModelID) string {
	return parseModelVersion(model).family
}

func (r *Runner) render(request canon.Request, target *provider.Target, streaming bool) (*outbound, error) {
	wr, err := r.buildWireRequest(request, target, streaming)
	if err != nil {
		return nil, err
	}
	body, err := wirejson.Marshal(wr)
	if err != nil {
		return nil, fmt.Errorf("anthropic: encode request: %w", err)
	}
	return &outbound{body: body}, nil
}

func (r *Runner) buildWireRequest(request canon.Request, target *provider.Target, streaming bool) (*wireRequest, error) {
	outputLimit := target.MaxOutputTokens
	if request.Text.Verbosity != 0 && request.Text.Verbosity != canon.VerbosityDefault {
		return nil, errors.New("anthropic: text verbosity is not representable on this wire")
	}
	messages, folded, err := r.messagesFromItems(request.Input)
	if err != nil {
		return nil, err
	}
	system, err := systemBlocks(slices.Concat(request.Instructions, folded))
	if err != nil {
		return nil, err
	}
	if allowed, ok := request.ToolChoice.(canon.ToolAllowed); ok && len(allowed.Tools) > 0 {
		filtered := make([]canon.Tool, 0, len(allowed.Tools))
		for _, name := range allowed.Tools {
			found := false
			for _, tool := range request.Tools {
				switch def := tool.(type) {
				case canon.FunctionTool:
					if def.Name == name {
						filtered = append(filtered, tool)
						found = true
					}
				case canon.CustomToolDef:
					if def.Name == name {
						filtered = append(filtered, tool)
						found = true
					}
				}
			}
			if !found {
				return nil, fmt.Errorf("anthropic: allowed tool %q has no declaration", name)
			}
		}
		request.Tools = filtered
	}
	tools, skipped, err := toolsFrom(request.Tools)
	if err != nil {
		return nil, err
	}
	if len(skipped) > 0 {
		r.log.Warn("anthropic: skipped tools the upstream cannot accept", "count", len(skipped), "tools", skipped)
	}
	choice, err := toolChoiceFrom(request.ToolChoice)
	if err != nil {
		return nil, err
	}
	if request.Sampling.ParallelToolCalls != nil && !*request.Sampling.ParallelToolCalls && len(tools) > 0 {
		if choice == nil {
			choice = &wireToolChoice{Type: "auto"}
		}
		if choice.Type != "none" {
			disable := true
			choice.DisableParallelToolUse = &disable
		}
	}
	outputConfig, err := outputConfigFrom(request.Text.Format)
	if err != nil {
		return nil, err
	}
	if outputLimit <= 0 {
		outputLimit = unknownModelMaxTokens
	}
	maxTokens := request.MaxOutputTokens
	if maxTokens <= 0 {
		maxTokens = outputLimit
	}
	wr := &wireRequest{
		Model:         string(request.Model),
		Messages:      messages,
		System:        system,
		Tools:         tools,
		ToolChoice:    choice,
		MaxTokens:     maxTokens,
		Temperature:   request.Sampling.Temperature,
		TopP:          request.Sampling.TopP,
		StopSequences: request.Sampling.Stop,
		Stream:        streaming,
		OutputConfig:  outputConfig,
		CacheControl:  wireCache(request.Cache),
	}
	if request.Reasoning.BetweenTools {
		wr.Thinking = &wireThinking{Type: "between_tools"}
		if request.Reasoning.Effort != 0 {
			var effort string
			switch request.Reasoning.Effort {
			case canon.EffortLow:
				effort = "low"
			case canon.EffortMedium:
				effort = "medium"
			case canon.EffortHigh:
				effort = "high"
			case canon.EffortXHigh:
				effort = "xhigh"
			case canon.EffortMax:
				effort = "max"
			default:
				return nil, fmt.Errorf("anthropic: effort %d is not representable with between_tools", request.Reasoning.Effort)
			}
			if wr.OutputConfig == nil {
				wr.OutputConfig = &wireOutputConfig{}
			}
			wr.OutputConfig.Effort = effort
		}
		return wr, nil
	}
	adaptive := target.NamedEffort || (target.ThinkingBudget == nil && usesAdaptiveThinking(request.Model))
	thinkingOn := request.Reasoning.Effort != 0 && request.Reasoning.Effort != canon.EffortOff
	if !thinkingOn && request.Reasoning.Effort == 0 && request.Reasoning.Summary != 0 && adaptive {
		thinkingOn = true
	}
	if thinkingOn && !forcesToolUse(choice) {
		if request.Sampling.Temperature != nil || request.Sampling.TopP != nil {
			return nil, errors.New("anthropic: sampling controls are not representable with extended thinking")
		}
		display := ""
		if request.Reasoning.Summary != canon.SummaryNone && supportsThinkingDisplay(request.Model) {
			display = "summarized"
		}
		if adaptive {
			wr.Thinking = &wireThinking{Type: "adaptive", Display: display}
			if request.Reasoning.Effort != 0 {
				if wr.OutputConfig == nil {
					wr.OutputConfig = &wireOutputConfig{}
				}
				wr.OutputConfig.Effort = adaptiveEffortName(request.Reasoning.Effort)
			}
			wr.Temperature = nil
			wr.TopP = nil
			return wr, nil
		}
		budget, ok := budgetFor(request.Model, request.Reasoning.Effort)
		if !ok {
			return nil, fmt.Errorf("anthropic: no thinking budget for model %q effort %d", request.Model, request.Reasoning.Effort)
		}
		minimum := minThinkingBudget
		if bounds := target.ThinkingBudget; bounds != nil {
			minimum = max(minimum, bounds.Min)
			budget = max(budget, minimum)
			if bounds.Max > 0 {
				budget = min(budget, bounds.Max)
			}
		}
		// Only a value prism raises is capped; the client's own limit stands.
		if floor := min(budget+thinkingHeadroom, outputLimit); maxTokens < floor {
			maxTokens = floor
		}
		budget = min(budget, maxTokens-thinkingHeadroom)
		if budget < minimum {
			return nil, fmt.Errorf("anthropic: thinking budget %d below minimum %d for max_tokens %d", budget, minimum, maxTokens)
		}
		wr.Thinking = &wireThinking{Type: "enabled", BudgetTokens: budget, Display: display}
		wr.MaxTokens = maxTokens
		wr.Temperature = nil
		wr.TopP = nil
	}
	return wr, nil
}

// Upstream rejects extended thinking next to a forced tool choice, so the
// forced call wins over the optional reasoning.
func forcesToolUse(choice *wireToolChoice) bool {
	return choice != nil && (choice.Type == "any" || choice.Type == "tool")
}

func outputConfigFrom(format *canon.TextFormat) (*wireOutputConfig, error) {
	if format == nil {
		return nil, nil
	}
	if format.Type != "json_schema" {
		return nil, fmt.Errorf("anthropic: unsupported text format %q", format.Type)
	}
	if format.Strict != nil && !*format.Strict {
		return nil, errors.New("anthropic: non-strict JSON schema output is not supported")
	}
	var schema map[string]json.RawMessage
	if json.Unmarshal(format.Schema, &schema) != nil || schema == nil {
		return nil, errors.New("anthropic: output format requires a JSON schema object")
	}
	return &wireOutputConfig{Format: &wireOutputFormat{Type: "json_schema", Schema: format.Schema}}, nil
}

func systemBlocks(contents []canon.Content) ([]wireTextBlock, error) {
	var blocks []wireTextBlock
	for _, c := range contents {
		text, ok := c.(canon.TextContent)
		if !ok {
			return nil, fmt.Errorf("anthropic: unsupported system content %T", c)
		}
		if text.Text == "" {
			continue
		}
		blocks = append(blocks, wireTextBlock{Type: "text", Text: text.Text, CacheControl: wireCache(text.Cache)})
	}
	return blocks, nil
}

func roleString(role canon.Role) (string, error) {
	switch role {
	case canon.RoleUser:
		return "user", nil
	case canon.RoleAssistant:
		return "assistant", nil
	default:
		return "", fmt.Errorf("anthropic: unsupported message role %d", role)
	}
}

func contentBlocks(contents []canon.Content) ([]wireBlock, error) {
	var blocks []wireBlock
	for _, c := range contents {
		switch v := c.(type) {
		case canon.TextContent:
			if v.Text == "" {
				continue
			}
			blocks = append(blocks, wireBlock{Type: "text", Text: v.Text, CacheControl: wireCache(v.Cache)})
		case canon.ImageContent:
			blocks = append(blocks, wireBlock{Type: "image", CacheControl: wireCache(v.Cache), Source: &wireImageSource{
				Type:      "base64",
				MediaType: v.MIMEType,
				Data:      base64.StdEncoding.EncodeToString(v.Data),
			}})
		default:
			return nil, fmt.Errorf("anthropic: unsupported content %T", c)
		}
	}
	return blocks, nil
}

func (r *Runner) messagesFromItems(items []canon.Item) ([]wireMessage, []canon.Content, error) {
	var messages []wireMessage
	var system []canon.Content
	appendBlock := func(role string, block wireBlock) {
		if n := len(messages); n > 0 && messages[n-1].Role == role {
			messages[n-1].Content = append(messages[n-1].Content, block)
			return
		}
		messages = append(messages, wireMessage{Role: role, Content: []wireBlock{block}})
	}
	for _, item := range items {
		switch v := item.(type) {
		case canon.Message:
			if v.Role == canon.RoleSystem || v.Role == canon.RoleDeveloper {
				system = append(system, v.Content...)
				continue
			}
			role, err := roleString(v.Role)
			if err != nil {
				return nil, nil, err
			}
			blocks, err := contentBlocks(v.Content)
			if err != nil {
				return nil, nil, err
			}
			if len(blocks) == 0 {
				continue
			}
			for _, b := range blocks {
				appendBlock(role, b)
			}
		case canon.ReasoningItem:
			signature, fromState := r.replaySignature(v)
			for _, block := range thinkingBlocks(signature, fromState, v.Content) {
				appendBlock("assistant", block)
			}
		case canon.FunctionCall:
			args := v.Arguments
			if len(args) == 0 {
				args = []byte("{}")
			}
			if !json.Valid(args) {
				return nil, nil, fmt.Errorf("anthropic: tool call %q has malformed arguments", v.CallID)
			}
			appendBlock("assistant", wireBlock{Type: "tool_use", ID: string(v.CallID), Name: string(v.Name), Input: json.RawMessage(args), CacheControl: wireCache(v.Cache)})
		case canon.FunctionOutput:
			blocks, err := contentBlocks(v.Output)
			if err != nil {
				return nil, nil, err
			}
			appendBlock("user", wireBlock{Type: "tool_result", ToolUseID: string(v.CallID), Content: blocks, CacheControl: wireCache(v.Cache)})
		case canon.CustomToolCall:
			if v.CallID == "" {
				return nil, nil, errors.New("anthropic: custom tool call has no call id")
			}
			input, err := wirejson.Marshal(customToolInput{Input: v.Input})
			if err != nil {
				return nil, nil, fmt.Errorf("anthropic: encode custom tool call %q: %w", v.CallID, err)
			}
			appendBlock("assistant", wireBlock{Type: "tool_use", ID: string(v.CallID), Name: string(v.Name), Input: input})
		case canon.CustomToolOutput:
			if v.CallID == "" {
				return nil, nil, errors.New("anthropic: custom tool output has no call id")
			}
			result := wireBlock{Type: "tool_result", ToolUseID: string(v.CallID)}
			if v.Content != nil {
				blocks, err := contentBlocks(v.Content)
				if err != nil {
					return nil, nil, err
				}
				result.Content = blocks
			} else if v.Output != "" {
				result.Content = []wireBlock{{Type: "text", Text: v.Output}}
			}
			appendBlock("user", result)
		default:
			return nil, nil, fmt.Errorf("anthropic: unsupported input item %T", item)
		}
	}
	return messages, system, nil
}

func (r *Runner) replaySignature(item canon.ReasoningItem) (signature string, fromState bool) {
	if !item.State.IsEmpty() && item.State.Store == stateStoreName {
		if blob, ok := r.state.get(item.State.Key); ok {
			return string(blob), true
		}
	}
	return item.Signature, false
}

const minSignatureLength = 16

var (
	openAIIDPrefix   = regexp.MustCompile(`(?i)^(fc|call|msg|rs|resp|reasoning|item|ws|tool|func|function)[-_]`)
	signatureCharset = regexp.MustCompile(`^[A-Za-z0-9+/_=-]+$`)
)

func looksLikeAnthropicSignature(signature string) bool {
	if len(signature) < minSignatureLength || openAIIDPrefix.MatchString(signature) {
		return false
	}
	return signatureCharset.MatchString(signature)
}

func thinkingBlocks(signature string, fromState bool, content string) []wireBlock {
	if env, isEnv := reasonenv.Decode(signature); isEnv {
		var blocks []wireBlock
		for _, data := range env.Red {
			if data != "" {
				blocks = append(blocks, wireBlock{Type: "redacted_thinking", Data: data})
			}
		}
		return blocks
	}
	if signature == "" || (!fromState && !looksLikeAnthropicSignature(signature)) {
		return nil
	}
	return []wireBlock{{Type: "thinking", Thinking: &content, Signature: signature}}
}

const (
	applyPatchToolName     = "apply_patch"
	applyPatchInputDesc    = "Raw tool input. For apply_patch, begin exactly with `*** Begin Patch` (no trailing `***`), then use its standard patch envelope."
	genericCustomInputDesc = "Raw freeform input for this tool."
)

type customInputProperty struct {
	Type        string `json:"type"`
	Description string `json:"description"`
}

type customInputSchema struct {
	Type       string                         `json:"type"`
	Properties map[string]customInputProperty `json:"properties"`
	Required   []string                       `json:"required"`
}

type customToolInput struct {
	Input string `json:"input"`
}

type customTools map[canon.ToolName]struct{}

func customToolNames(tools []canon.Tool) customTools {
	var names customTools
	for _, t := range tools {
		if def, ok := t.(canon.CustomToolDef); ok {
			if names == nil {
				names = make(customTools)
			}
			names[def.Name] = struct{}{}
		}
	}
	return names
}

func (c customTools) has(name canon.ToolName) bool {
	_, ok := c[name]
	return ok
}

func customToolSchema(name canon.ToolName) (json.RawMessage, error) {
	desc := genericCustomInputDesc
	if name == applyPatchToolName {
		desc = applyPatchInputDesc
	}
	return wirejson.Marshal(customInputSchema{
		Type:       "object",
		Properties: map[string]customInputProperty{"input": {Type: "string", Description: desc}},
		Required:   []string{"input"},
	})
}

func toolsFrom(tools []canon.Tool) ([]wireTool, []string, error) {
	var wire []wireTool
	var skipped []string
	for _, t := range tools {
		switch v := t.(type) {
		case canon.FunctionTool:
			schema, err := objectSchema(v.Parameters)
			if err != nil {
				return nil, nil, fmt.Errorf("anthropic: tool %q has malformed parameters", v.Name)
			}
			if !toolNamePattern.MatchString(string(v.Name)) || hasInvalidPropertyKey(schema) {
				skipped = append(skipped, string(v.Name))
				continue
			}
			wire = append(wire, wireTool{Name: string(v.Name), Description: v.Description, InputSchema: schema, CacheControl: wireCache(v.Cache)})
		case canon.CustomToolDef:
			schema, err := customToolSchema(v.Name)
			if err != nil {
				return nil, nil, fmt.Errorf("anthropic: encode custom tool %q schema: %w", v.Name, err)
			}
			if !toolNamePattern.MatchString(string(v.Name)) {
				skipped = append(skipped, string(v.Name))
				continue
			}
			wire = append(wire, wireTool{Name: string(v.Name), Description: v.Description, InputSchema: schema})
		default:
			return nil, nil, fmt.Errorf("anthropic: unsupported tool %T", t)
		}
	}
	return wire, skipped, nil
}

var (
	toolNamePattern    = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
	propertyKeyPattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}$`)
)

func hasInvalidPropertyKey(schema json.RawMessage) bool {
	var node any
	if err := json.Unmarshal(schema, &node); err != nil {
		return false
	}
	return schemaHasInvalidPropertyKey(node)
}

func schemaHasInvalidPropertyKey(node any) bool {
	switch v := node.(type) {
	case map[string]any:
		for key, child := range v {
			if props, ok := child.(map[string]any); ok && key == "properties" {
				for name, sub := range props {
					if !propertyKeyPattern.MatchString(name) || schemaHasInvalidPropertyKey(sub) {
						return true
					}
				}
				continue
			}
			if schemaHasInvalidPropertyKey(child) {
				return true
			}
		}
	case []any:
		for _, child := range v {
			if schemaHasInvalidPropertyKey(child) {
				return true
			}
		}
	}
	return false
}

var schemaCombinatorKeys = []string{"oneOf", "anyOf", "allOf"}

func objectSchema(params []byte) (json.RawMessage, error) {
	root := map[string]json.RawMessage{}
	if len(strings.TrimSpace(string(params))) > 0 {
		var decoded any
		if err := json.Unmarshal(params, &decoded); err != nil {
			return nil, err
		}
		if _, isObject := decoded.(map[string]any); isObject {
			if err := json.Unmarshal(params, &root); err != nil {
				return nil, err
			}
		}
	}
	properties := rawObject(root["properties"])
	required := stringEntries(root["required"])
	for _, key := range schemaCombinatorKeys {
		var branches []json.RawMessage
		if err := json.Unmarshal(root[key], &branches); err != nil {
			continue
		}
		for _, branch := range branches {
			fields := rawObject(branch)
			for name, prop := range rawObject(fields["properties"]) {
				if _, exists := properties[name]; !exists {
					properties[name] = prop
				}
			}
			if key == "allOf" {
				required = appendUnique(required, stringEntries(fields["required"]))
			}
		}
	}
	for _, key := range schemaCombinatorKeys {
		delete(root, key)
	}
	root["type"] = json.RawMessage(`"object"`)
	encodedProperties, err := wirejson.Marshal(properties)
	if err != nil {
		return nil, err
	}
	root["properties"] = encodedProperties
	delete(root, "required")
	if len(required) > 0 {
		encodedRequired, err := wirejson.Marshal(required)
		if err != nil {
			return nil, err
		}
		root["required"] = encodedRequired
	}
	return wirejson.Marshal(root)
}

func rawObject(raw json.RawMessage) map[string]json.RawMessage {
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return map[string]json.RawMessage{}
	}
	return fields
}

func stringEntries(raw json.RawMessage) []string {
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil
	}
	var out []string
	for _, entry := range entries {
		var s string
		if err := json.Unmarshal(entry, &s); err == nil && string(entry) != "null" {
			out = appendUnique(out, []string{s})
		}
	}
	return out
}

func appendUnique(dst, src []string) []string {
	for _, s := range src {
		if !slices.Contains(dst, s) {
			dst = append(dst, s)
		}
	}
	return dst
}

func toolChoiceFrom(choice canon.ToolChoice) (*wireToolChoice, error) {
	switch v := choice.(type) {
	case nil:
		return nil, nil
	case canon.ToolAuto:
		return &wireToolChoice{Type: "auto"}, nil
	case canon.ToolNone:
		return &wireToolChoice{Type: "none"}, nil
	case canon.ToolRequired:
		return &wireToolChoice{Type: "any"}, nil
	case canon.ToolNamed:
		return &wireToolChoice{Type: "tool", Name: string(v.Name)}, nil
	case canon.ToolAllowed:
		if v.Mode == canon.AllowedRequired {
			return &wireToolChoice{Type: "any"}, nil
		}
		return &wireToolChoice{Type: "auto"}, nil
	default:
		return nil, fmt.Errorf("anthropic: unsupported tool choice %T", choice)
	}
}
