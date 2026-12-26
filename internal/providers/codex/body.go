package codex

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/compaction"
	"github.com/deLiseLINO/prism/internal/wirejson"
)

type wireBody struct {
	Model             canon.ModelID   `json:"model"`
	Instructions      string          `json:"instructions,omitempty"`
	Input             []wireItem      `json:"input"`
	Tools             []wireTool      `json:"tools,omitempty"`
	ToolChoice        json.RawMessage `json:"tool_choice,omitempty"`
	ParallelToolCalls *bool           `json:"parallel_tool_calls,omitempty"`
	Reasoning         *wireReasoning  `json:"reasoning,omitempty"`
	Text              *wireText       `json:"text,omitempty"`
	Temperature       *float64        `json:"temperature,omitempty"`
	TopP              *float64        `json:"top_p,omitempty"`
	Stream            bool            `json:"stream"`
	Store             bool            `json:"store"`
	Include           []string        `json:"include,omitempty"`
	ServiceTier       *string         `json:"service_tier,omitempty"`
}

type wireReasoning struct {
	Effort  string  `json:"effort,omitempty"`
	Summary *string `json:"summary,omitempty"`
}

type wireText struct {
	Format    *wireTextFormat `json:"format,omitempty"`
	Verbosity string          `json:"verbosity,omitempty"`
}

type wireTextFormat struct {
	Type        string          `json:"type"`
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	Schema      json.RawMessage `json:"schema,omitempty"`
	Strict      *bool           `json:"strict,omitempty"`
}

type wireItem struct {
	Type             string         `json:"type"`
	ID               string         `json:"id,omitempty"`
	Role             string         `json:"role,omitempty"`
	Phase            string         `json:"phase,omitempty"`
	Content          []wireContent  `json:"content,omitempty"`
	Summary          *[]wireContent `json:"summary,omitempty"`
	CallID           string         `json:"call_id,omitempty"`
	Name             string         `json:"name,omitempty"`
	Arguments        string         `json:"arguments,omitempty"`
	Input            string         `json:"input,omitempty"`
	Output           any            `json:"output,omitempty"`
	EncryptedContent *string        `json:"encrypted_content,omitempty"`
}

type wireContent struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL string `json:"image_url,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

type wireTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Strict      *bool           `json:"strict,omitempty"`
	Format      *wireToolFormat `json:"format,omitempty"`
	MaxResults  *int            `json:"max_results,omitempty"`
}

type wireToolFormat struct {
	Type       string `json:"type"`
	Syntax     string `json:"syntax,omitempty"`
	Definition string `json:"definition,omitempty"`
}

type BuildResult struct {
	Body     []byte
	Warnings []string
}

func BuildRequestBody(req canon.Request) (BuildResult, error) {
	var warnings []string
	if req.MaxOutputTokens > 0 {
		warnings = append(warnings, "drop:max_output_tokens")
	}
	if req.Sampling.Stop != nil {
		warnings = append(warnings, "drop:stop")
	}
	if req.Sampling.PresencePenalty != nil {
		warnings = append(warnings, "drop:presence_penalty")
	}
	if req.Sampling.FrequencyPenalty != nil {
		warnings = append(warnings, "drop:frequency_penalty")
	}
	input, err := inputFrom(req.Input)
	if err != nil {
		return BuildResult{}, fmt.Errorf("codex body: %w", err)
	}
	reasoning := reasoningFrom(req.Reasoning, &warnings)
	body := wireBody{
		Model: req.Model,
		Input: input.items,
		// The upstream requires streaming; the client's non-streaming choice is
		// honored by the egress layer, which buffers the decoded stream.
		Stream:    true,
		Store:     false,
		Reasoning: reasoning,
	}
	if reasoning != nil {
		body.Include = []string{"reasoning.encrypted_content"}
	}
	var systemParts []string
	for _, c := range req.Instructions {
		if t, ok := c.(canon.TextContent); ok {
			systemParts = append(systemParts, t.Text)
		}
	}
	if len(input.systemTexts) > 0 {
		warnings = append(warnings, "merge_system_into_instructions")
		systemParts = append(systemParts, input.systemTexts...)
	}
	body.Instructions = strings.Join(systemParts, "\n\n")
	if len(req.Tools) > 0 {
		tools, err := toolsFrom(req.Tools)
		if err != nil {
			return BuildResult{}, fmt.Errorf("codex body: %w", err)
		}
		body.Tools = tools
	}
	if tc, ok := toolChoiceFrom(req.ToolChoice); ok {
		if named, ok := req.ToolChoice.(canon.ToolNamed); ok {
			kind := ""
			for _, tool := range body.Tools {
				if tool.Name == string(named.Name) {
					kind = tool.Type
					break
				}
			}
			if kind == "" {
				return BuildResult{}, fmt.Errorf("codex: named tool %q has no declaration", named.Name)
			}
			tc, _ = wirejson.Marshal(struct {
				Type string `json:"type"`
				Name string `json:"name"`
			}{kind, string(named.Name)})
		}
		body.ToolChoice = tc
	}
	if allowed, ok := req.ToolChoice.(canon.ToolAllowed); ok {
		entries := make([]map[string]string, 0, len(allowed.Tools))
		for _, name := range allowed.Tools {
			kind := ""
			for _, tool := range body.Tools {
				if tool.Name == string(name) {
					kind = tool.Type
					break
				}
			}
			if kind == "" {
				return BuildResult{}, fmt.Errorf("codex: allowed tool %q has no declaration", name)
			}
			entries = append(entries, map[string]string{"type": kind, "name": string(name)})
		}
		mode := "auto"
		if allowed.Mode == canon.AllowedRequired {
			mode = "required"
		}
		body.ToolChoice, _ = wirejson.Marshal(struct {
			Type  string              `json:"type"`
			Mode  string              `json:"mode"`
			Tools []map[string]string `json:"tools"`
		}{"allowed_tools", mode, entries})
	}
	body.ParallelToolCalls = req.Sampling.ParallelToolCalls
	if req.Sampling.Temperature != nil {
		body.Temperature = req.Sampling.Temperature
	}
	if req.Sampling.TopP != nil {
		body.TopP = req.Sampling.TopP
	}
	if req.Text.Format != nil || req.Text.Verbosity != 0 {
		body.Text = textFrom(req.Text)
	}
	switch req.Sampling.ServiceTier {
	case canon.TierFlex:
		s := "flex"
		body.ServiceTier = &s
	case canon.TierPriority:
		s := "priority"
		body.ServiceTier = &s
	}
	raw, err := wirejson.Marshal(body)
	if err != nil {
		return BuildResult{}, fmt.Errorf("codex body: %w", err)
	}
	return BuildResult{Body: raw, Warnings: warnings}, nil
}

func reasoningFrom(cfg canon.ReasoningConfig, warnings *[]string) *wireReasoning {
	out := wireReasoning{Effort: effortWire(cfg.Effort)}
	switch cfg.Summary {
	case canon.SummaryAuto:
		s := "auto"
		out.Summary = &s
	case canon.SummaryConcise:
		s := "concise"
		out.Summary = &s
	case canon.SummaryDetailed:
		s := "detailed"
		out.Summary = &s
	}
	if out.Effort == "" && out.Summary == nil {
		return nil
	}
	return &out
}

func textFrom(out canon.TextOutput) *wireText {
	w := &wireText{}
	if out.Format != nil {
		f := &wireTextFormat{Type: out.Format.Type, Name: out.Format.Name, Description: out.Format.Description}
		if len(out.Format.Schema) > 0 {
			f.Schema = json.RawMessage(out.Format.Schema)
		}
		if out.Format.Strict != nil {
			f.Strict = out.Format.Strict
		}
		w.Format = f
	}
	switch out.Verbosity {
	case canon.VerbosityLow:
		w.Verbosity = "low"
	case canon.VerbosityMedium:
		w.Verbosity = "medium"
	case canon.VerbosityHigh:
		w.Verbosity = "high"
	}
	return w
}

type inputItems struct {
	items       []wireItem
	systemTexts []string
}

func inputFrom(items []canon.Item) (inputItems, error) {
	out := inputItems{items: make([]wireItem, 0, len(items))}
	for _, item := range items {
		switch m := item.(type) {
		case canon.Message:
			parts := make([]wireContent, 0, len(m.Content))
			for _, c := range m.Content {
				switch p := c.(type) {
				case canon.TextContent:
					if m.Role == canon.RoleAssistant && p.Text == "" {
						continue
					}
					parts = append(parts, wireContent{Type: textWireType(m.Role), Text: p.Text})
				case canon.ImageContent:
					url := "data:" + p.MIMEType + ";base64," + base64.StdEncoding.EncodeToString(p.Data)
					parts = append(parts, wireContent{Type: "input_image", ImageURL: url, Detail: p.Detail})
				}
			}
			switch m.Role {
			case canon.RoleSystem, canon.RoleDeveloper:
				for _, c := range m.Content {
					if t, ok := c.(canon.TextContent); ok {
						out.systemTexts = append(out.systemTexts, t.Text)
					}
				}
				continue
			}
			if len(parts) == 0 && m.Role == canon.RoleAssistant {
				continue
			}
			out.items = append(out.items, wireItem{Type: "message", ID: string(m.ID), Role: roleWire(m.Role), Phase: string(m.Phase), Content: parts})
		case canon.ReasoningItem:
			// With store=false the upstream resolves a replayed reasoning item
			// only through its encrypted payload; an id alone names nothing.
			if m.State.Store != reasoningStoreNative || m.State.Key == "" {
				continue
			}
			out.items = append(out.items, reasoningItemFrom(m))
		case canon.FunctionCall:
			out.items = append(out.items, wireItem{
				Type: "function_call", ID: string(m.ID), CallID: string(m.CallID),
				Name: string(m.Name), Arguments: string(m.Arguments),
			})
		case canon.FunctionOutput:
			out.items = append(out.items, wireItem{Type: "function_call_output", ID: string(m.ID), CallID: string(m.CallID), Output: functionCallOutputWire(m.Output)})
		case canon.CustomToolCall:
			out.items = append(out.items, wireItem{Type: "custom_tool_call", ID: string(m.ID), CallID: string(m.CallID), Name: string(m.Name), Input: m.Input})
		case canon.CustomToolOutput:
			var output any = m.Output
			if m.Content != nil {
				output = functionCallOutputWire(m.Content)
				if text, ok := output.(string); ok {
					output = []wireContent{}
					if len(m.Content) > 0 {
						output = []wireContent{{Type: "input_text", Text: text}}
					}
				}
			}
			out.items = append(out.items, wireItem{Type: "custom_tool_call_output", ID: string(m.ID), CallID: string(m.CallID), Output: output})
		case canon.LocalShellCall:
			out.items = append(out.items, wireItem{Type: "local_shell_call", ID: string(m.ID), CallID: string(m.CallID), Input: m.Command})
		case canon.LocalShellOutput:
			out.items = append(out.items, wireItem{Type: "local_shell_output", ID: string(m.ID), CallID: string(m.CallID), Output: shellOutputWire(m)})
		case canon.CompactionMarker:
			if compaction.IsRequest(m) {
				out.items = append(out.items, wireItem{Type: "compaction_trigger"})
				continue
			}
			if m.State.Store != canon.StoreWire || m.State.Key == "" {
				return inputItems{}, errors.New("codex: compaction replay requires opaque wire state")
			}
			key := m.State.Key
			kind := m.Type
			if kind == "" {
				kind = "compaction"
			}
			switch kind {
			case "compaction", "compaction_summary", "context_compaction":
			default:
				return inputItems{}, fmt.Errorf("codex: unsupported compaction replay type %q", kind)
			}
			out.items = append(out.items, wireItem{Type: kind, ID: string(m.ID), EncryptedContent: &key})
		default:
			return inputItems{}, fmt.Errorf("unsupported canonical item %T", item)
		}
	}
	return out, nil
}

func reasoningItemFrom(m canon.ReasoningItem) wireItem {
	// The plain-text channel is output of open-weight models; the backend takes
	// replayed reasoning as summary plus the encrypted payload only.
	w := wireItem{Type: "reasoning", ID: string(m.ID)}
	summary := make([]wireContent, 0, len(m.Summary))
	for _, s := range m.Summary {
		summary = append(summary, wireContent{Type: "summary_text", Text: s.Text})
	}
	w.Summary = &summary
	key := m.State.Key
	w.EncryptedContent = &key
	return w
}

func shellOutputWire(m canon.LocalShellOutput) string {
	return m.Output
}

func functionCallOutputWire(content []canon.Content) any {
	if len(content) == 1 {
		if t, ok := content[0].(canon.TextContent); ok {
			return t.Text
		}
	}
	if len(content) == 0 {
		return ""
	}
	parts := make([]wireContent, 0, len(content))
	for _, c := range content {
		switch p := c.(type) {
		case canon.TextContent:
			parts = append(parts, wireContent{Type: "input_text", Text: p.Text})
		case canon.ImageContent:
			url := "data:" + p.MIMEType + ";base64," + base64.StdEncoding.EncodeToString(p.Data)
			parts = append(parts, wireContent{Type: "input_image", ImageURL: url})
		}
	}
	return parts
}

func textWireType(r canon.Role) string {
	if r == canon.RoleAssistant {
		return "output_text"
	}
	return "input_text"
}

func roleWire(r canon.Role) string {
	switch r {
	case canon.RoleAssistant:
		return "assistant"
	case canon.RoleSystem:
		return "system"
	case canon.RoleDeveloper:
		return "developer"
	default:
		return "user"
	}
}

func effortWire(e canon.ReasoningEffort) string {
	switch e {
	case canon.EffortMinimal:
		return "minimal"
	case canon.EffortLow:
		return "low"
	case canon.EffortMedium:
		return "medium"
	case canon.EffortHigh:
		return "high"
	case canon.EffortXHigh:
		return "xhigh"
	case canon.EffortMax:
		return "max"
	case canon.EffortOff:
		return "none"
	default:
		return ""
	}
}

func toolsFrom(tools []canon.Tool) ([]wireTool, error) {
	var out []wireTool
	for _, t := range tools {
		switch tt := t.(type) {
		case canon.FunctionTool:
			w := wireTool{Type: "function", Name: string(tt.Name), Description: tt.Description}
			if len(tt.Parameters) > 0 {
				w.Parameters = json.RawMessage(tt.Parameters)
			}
			if tt.Strict != nil {
				strict := *tt.Strict
				w.Strict = &strict
			}
			out = append(out, w)
		case canon.CustomToolDef:
			w := wireTool{Type: "custom", Name: string(tt.Name), Description: tt.Description}
			switch {
			case tt.Grammar != nil:
				w.Format = &wireToolFormat{Type: "grammar", Syntax: tt.Grammar.Syntax, Definition: tt.Grammar.Definition}
			case tt.Format == canon.FormatJSON:
				w.Format = &wireToolFormat{Type: "json"}
			default:
				w.Format = &wireToolFormat{Type: "text"}
			}
			out = append(out, w)
		case canon.LocalShellToolDef:
			out = append(out, wireTool{Type: "local_shell"})
		case canon.ToolSearchToolDef:
			continue
		default:
			return nil, fmt.Errorf("unsupported canonical tool %T", t)
		}
	}
	return out, nil
}

func toolChoiceFrom(tc canon.ToolChoice) (json.RawMessage, bool) {
	switch t := tc.(type) {
	case canon.ToolNone:
		return json.RawMessage(`"none"`), true
	case canon.ToolAuto:
		return json.RawMessage(`"auto"`), true
	case canon.ToolRequired:
		return json.RawMessage(`"required"`), true
	case canon.ToolNamed:
		raw, _ := wirejson.Marshal(struct {
			Type string `json:"type"`
			Name string `json:"name"`
		}{Type: "function", Name: string(t.Name)})
		return raw, true
	default:
		return nil, false
	}
}
