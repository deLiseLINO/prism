package antigravity

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/config"
	"github.com/deLiseLINO/prism/internal/providers/callid"
	"github.com/deLiseLINO/prism/internal/providers/gemini"
	"github.com/deLiseLINO/prism/internal/wirejson"
)

type envelope struct {
	Model       string        `json:"model"`
	UserAgent   string        `json:"userAgent"`
	RequestType string        `json:"requestType"`
	Project     string        `json:"project"`
	RequestID   string        `json:"requestId"`
	Request     geminiRequest `json:"request"`
}

type geminiRequest struct {
	gemini.Request
	SessionID string `json:"sessionId,omitempty"`
}

type ModelSelection struct {
	Mode    config.ModelMode
	Catalog ModelCatalog
}

func BuildEnvelope(req canon.Request, project, requestID, sessionID string, selection ModelSelection) ([]byte, error) {
	claude := isClaudeModel(string(req.Model))
	system, contents, err := gemini.BuildContents(req.Instructions, callid.ForModel(req.Model, req.Input), gemini.ContentsOptions{Wire: "antigravity", Origin: signatureOrigin(req.Model), SignEveryCall: true})
	if err != nil {
		return nil, err
	}
	tools, toolConfig, err := gemini.BuildTools("antigravity", req.Tools, req.ToolChoice, func(t canon.FunctionTool) (gemini.FunctionDeclaration, error) {
		if !claude {
			return gemini.DeclareJSONSchema("antigravity", t)
		}
		if err := validateAlternateSchema(t.Parameters); err != nil {
			return gemini.FunctionDeclaration{}, invalidRequestf("tool %q parameters: %v", t.Name, err)
		}
		return gemini.FunctionDeclaration{Name: string(t.Name), Description: t.Description, Parameters: sanitizeToolParameters(t.Parameters)}, nil
	})
	if err != nil {
		return nil, err
	}
	if req.Sampling.ParallelToolCalls != nil && !*req.Sampling.ParallelToolCalls && len(tools) > 0 {
		if _, none := req.ToolChoice.(canon.ToolNone); !none {
			return nil, invalidRequestf("parallel_tool_calls=false is not representable on this wire")
		}
	}
	present := selection.Catalog.present
	f := familyForLogical(string(req.Model), present)
	ef := resolvedEffort(req, f)
	wire := string(req.Model)
	if selection.Mode != config.ModelModeRaw {
		wire = resolveWireModel(wire, ef, present)
	}
	gc, err := generationConfig(req, f, ef, wire)
	if err != nil {
		return nil, err
	}
	body := geminiRequest{
		Request: gemini.Request{
			Contents:          contents,
			SystemInstruction: system,
			Tools:             tools,
			ToolConfig:        toolConfig,
			GenerationConfig:  gc,
		},
		SessionID: sessionID,
	}
	if claude && req.ToolChoice != nil {
		switch req.ToolChoice.(type) {
		case canon.ToolNone:
			body.Tools = nil
			body.ToolConfig = nil
		case canon.ToolRequired, canon.ToolNamed:
			return nil, invalidRequestf("forced tool choice is not representable on the alternate model family")
		default:
			body.ToolConfig = &gemini.ToolConfig{FunctionCallingConfig: gemini.FunctionCallingConfig{Mode: "VALIDATED"}}
		}
	}
	if claude && len(body.Contents) > 0 && body.Contents[len(body.Contents)-1].Role == "model" {
		body.Contents = append(body.Contents, gemini.Content{Role: "user", Parts: []gemini.Part{{Text: continueNudge}}})
	}
	env := envelope{
		Model:       wire,
		UserAgent:   EnvelopeUserAgent,
		RequestType: RequestType,
		Project:     project,
		RequestID:   requestID,
		Request:     body,
	}
	return wirejson.Marshal(env)
}

// signatureOrigin names who issues and verifies the thought signatures of
// model. The upstream serves several model families, and none of them takes
// another's signature.
func signatureOrigin(model canon.ModelID) string {
	return "antigravity/" + string(model)
}

func isClaudeModel(model string) bool {
	return strings.Contains(strings.ToLower(model), "claude")
}

func generationConfig(req canon.Request, f *family, ef effort, wire string) (*gemini.GenerationConfig, error) {
	gc := &gemini.GenerationConfig{
		Temperature:   req.Sampling.Temperature,
		TopP:          req.Sampling.TopP,
		StopSequences: req.Sampling.Stop,
	}
	if req.MaxOutputTokens > 0 {
		gc.MaxOutputTokens = req.MaxOutputTokens
	}
	if budget, ok := budgetThinking(f, ef); ok {
		maxTokens, wireBudget := accommodateBudget(req.MaxOutputTokens, budget, wireOutputTokenCap(wire))
		gc.MaxOutputTokens = maxTokens
		gc.ThinkingConfig = json.RawMessage(`{"includeThoughts":true,"thinkingBudget":` + strconv.Itoa(wireBudget) + `}`)
	} else {
		gc.ThinkingConfig = thinkingConfig(f, ef)
	}
	if format := req.Text.Format; format != nil {
		switch format.Type {
		case "text":
			if !isClaudeModel(wire) {
				gc.ResponseMIMEType = "text/plain"
			}
		case "json_object", "json_schema":
			if isClaudeModel(wire) || strings.HasPrefix(strings.ToLower(wire), "gpt-oss-") {
				return nil, invalidRequestf("text format %q is not representable on the alternate model family", format.Type)
			}
			gc.ResponseMIMEType = "application/json"
			if format.Type == "json_schema" {
				var schema map[string]json.RawMessage
				if json.Unmarshal(format.Schema, &schema) != nil || schema == nil {
					return nil, invalidRequestf("output format requires a JSON schema object")
				}
				gc.ResponseJSONSchema = format.Schema
			}
		default:
			return nil, invalidRequestf("unsupported text format %q", format.Type)
		}
	}
	if gc.Empty() {
		return nil, nil
	}
	return gc, nil
}

// budgetThinking reports the thinking budget for a budget-family effort: the
// one thinking mode whose tokens share the maxOutputTokens slot with output.
func budgetThinking(f *family, ef effort) (int, bool) {
	if f == nil || f.thinking != "budget" || ef == "" || ef == effortOff {
		return 0, false
	}
	return googleThinkingBudget(ef, f), true
}

// minOutputTokens is the output floor the budget clamp keeps when a wire
// ceiling leaves no room for the full budget.
const minOutputTokens = 1024

// accommodateBudget resolves the maxOutputTokens and thinkingBudget pair
// that keeps a budget request valid on the upstream. The backend maps
// thinkingBudget onto anthropic thinking.budget_tokens and maxOutputTokens
// onto max_tokens, then rejects any request whose budget eats the whole
// token slot. The caller's cap is desired output, so the budget rides on top
// of it, bounded by the wire's ceiling; with no caller cap the flat unknown
// ceiling stands in, which is the fixed cap the real IDE pins. A ceiling too
// small for the budget shrinks the budget instead of the output floor.
func accommodateBudget(callerCap, budget, ceiling int) (maxTokens, wireBudget int) {
	maxTokens = outputCapWhenUnknown
	if callerCap > 0 {
		maxTokens = callerCap + budget
	}
	maxTokens = min(maxTokens, ceiling)
	if maxTokens <= budget {
		return maxTokens, max(0, maxTokens-minOutputTokens)
	}
	return maxTokens, budget
}

// thinkingConfig emits the family-aware thinkingConfig for a request, or nil
// when no config is called for (the request is non-family, carries no effort,
// or carries no reasoning and no suppression surface). Omitting thinkingConfig
// on family models would re-apply the per-id baked server default, so off is
// emitted explicitly whenever the family can suppress. An unset effort on a
// non-requiresEffort family stays unset too: resolvedEffort only clamps
// requiresEffort families, whose endpoints reject omitted thinking outright.
func thinkingConfig(f *family, ef effort) json.RawMessage {
	if f == nil || ef == "" {
		return nil
	}
	if ef == effortOff {
		if !f.suppressWhenOff {
			return nil
		}
		if f.thinking == "google-level" {
			return json.RawMessage(`{"includeThoughts":false,"thinkingLevel":"MINIMAL"}`)
		}
		return json.RawMessage(`{"includeThoughts":false,"thinkingBudget":0}`)
	}
	if f.thinking == "google-level" {
		return json.RawMessage(`{"includeThoughts":true,"thinkingLevel":"` + googleThinkingLevel(ef, f) + `"}`)
	}
	return nil
}

// resolvedEffort maps the request effort onto the antigravity effort domain.
// An unset effort on a requiresEffort family clamps to the family's lowest
// supported effort — those endpoints reject omitted thinking outright, and
// the clamp keeps the wire request valid without inventing a default the
// caller never chose. prism carries no effort surface for non-family models,
// so this never rewrites a bare id's request.
func resolvedEffort(req canon.Request, f *family) effort {
	switch req.Reasoning.Effort {
	case canon.EffortMinimal:
		return effortMinimal
	case canon.EffortLow:
		return effortLow
	case canon.EffortMedium:
		return effortMedium
	case canon.EffortHigh:
		return effortHigh
	case canon.EffortXHigh:
		return effortXHigh
	case canon.EffortMax:
		return effortMax
	case canon.EffortOff:
		return effortOff
	}
	if f != nil && f.requiresEffort && len(f.efforts) > 0 {
		return f.efforts[0]
	}
	return ""
}

// googleThinkingLevel maps an effort to Google's thinkingLevel enum. A
// collapsed family that routes minimal onto the same wire id as low must emit
// LOW — the -low SKUs reject MINIMAL.
func googleThinkingLevel(ef effort, f *family) string {
	if ef == effortMinimal && f.routing[effortMinimal] == f.routing[effortLow] {
		return "LOW"
	}
	switch ef {
	case effortMinimal:
		return "MINIMAL"
	case effortLow:
		return "LOW"
	case effortMedium:
		return "MEDIUM"
	default:
		return "HIGH"
	}
}

// googleThinkingBudget resolves the budget-ladder token count for an effort,
// with the family's own effortBudgets overriding the generic ladder.
func googleThinkingBudget(ef effort, f *family) int {
	if budget, ok := f.effortBudgets[ef]; ok {
		return budget
	}
	switch ef {
	case effortMinimal:
		return 1024
	case effortLow:
		return 4096
	case effortMedium:
		return 8192
	case effortHigh:
		return 16384
	case effortXHigh:
		return 24575
	default:
		return 32768
	}
}

func invalidRequestf(format string, args ...any) error {
	return fmt.Errorf("antigravity: "+format, args...)
}
