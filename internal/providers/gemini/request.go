package gemini

import (
	"encoding/json"
	"fmt"

	"github.com/deLiseLINO/prism/internal/canon"
)

const (
	wireName       = "gemini"
	signatureStore = "gemini"
	continueNudge  = "Continue."
)

// safetyOff turns off every filter category a caller may set. With Google's
// defaults long coding turns end with finishReason SAFETY.
var safetyOff = []SafetySetting{
	{"HARM_CATEGORY_HARASSMENT", "OFF"},
	{"HARM_CATEGORY_HATE_SPEECH", "OFF"},
	{"HARM_CATEGORY_SEXUALLY_EXPLICIT", "OFF"},
	{"HARM_CATEGORY_DANGEROUS_CONTENT", "OFF"},
	{"HARM_CATEGORY_CIVIC_INTEGRITY", "OFF"},
}

// BuildRequest translates a canonical request into a GenerateContentRequest.
// signature returns the remembered thought signature of a call the client
// sent back without one. streamArgs asks the model to stream call arguments.
func BuildRequest(req canon.Request, signature func(canon.CallID) string, streamArgs bool) (Request, error) {
	if req.Text.Verbosity != 0 && req.Text.Verbosity != canon.VerbosityDefault {
		return Request{}, fmt.Errorf("gemini: text verbosity is not representable on this wire")
	}
	system, contents, err := BuildContents(req.Instructions, req.Input, ContentsOptions{
		Wire:                 wireName,
		SignatureStore:       signatureStore,
		Signature:            signature,
		KeepLateInstructions: true,
	})
	if err != nil {
		return Request{}, err
	}
	if len(contents) == 0 {
		return Request{}, fmt.Errorf("gemini: request has no conversation input")
	}
	contents = mergeTurns(contents)
	// Google refuses contents that end with a model turn.
	if contents[len(contents)-1].Role == "model" {
		contents = append(contents, Content{Role: "user", Parts: []Part{{Text: continueNudge}}})
	}
	tools, toolConfig, err := BuildTools(wireName, req.Tools, req.ToolChoice, func(t canon.FunctionTool) (FunctionDeclaration, error) {
		return DeclareJSONSchema(wireName, t)
	})
	if err != nil {
		return Request{}, err
	}
	if req.Sampling.ParallelToolCalls != nil && !*req.Sampling.ParallelToolCalls && len(tools) > 0 {
		if _, none := req.ToolChoice.(canon.ToolNone); !none {
			return Request{}, fmt.Errorf("gemini: parallel_tool_calls=false is not representable on this wire")
		}
	}
	if streamArgs && len(tools) > 0 && (toolConfig == nil || toolConfig.FunctionCallingConfig.Mode != "NONE") {
		if toolConfig == nil {
			toolConfig = &ToolConfig{}
		}
		toolConfig.FunctionCallingConfig.StreamFunctionCallArguments = true
	}
	gc, err := generationConfig(req)
	if err != nil {
		return Request{}, err
	}
	return Request{
		Contents:          contents,
		SystemInstruction: system,
		Tools:             tools,
		ToolConfig:        toolConfig,
		GenerationConfig:  gc,
		SafetySettings:    safetyOff,
	}, nil
}

// mergeTurns joins neighbouring contents of one role, so thoughts, text and
// calls of one model turn travel together. Text never joins a turn of
// function responses: Google takes such a turn for one that ends the request
// on the model's side.
func mergeTurns(contents []Content) []Content {
	out := contents[:1]
	for _, c := range contents[1:] {
		last := &out[len(out)-1]
		if c.Role == last.Role && responses(c.Parts) == responses(last.Parts) {
			last.Parts = append(last.Parts, c.Parts...)
			continue
		}
		out = append(out, c)
	}
	return out
}

func responses(parts []Part) bool {
	return len(parts) > 0 && parts[0].FunctionResponse != nil
}

func generationConfig(req canon.Request) (*GenerationConfig, error) {
	gc := &GenerationConfig{
		MaxOutputTokens:  req.MaxOutputTokens,
		Temperature:      req.Sampling.Temperature,
		TopP:             req.Sampling.TopP,
		StopSequences:    req.Sampling.Stop,
		PresencePenalty:  req.Sampling.PresencePenalty,
		FrequencyPenalty: req.Sampling.FrequencyPenalty,
		ThinkingConfig:   thinkingConfig(req.Reasoning.Effort),
	}
	if format := req.Text.Format; format != nil {
		switch format.Type {
		case "text":
			gc.ResponseMIMEType = "text/plain"
		case "json_object", "json_schema":
			gc.ResponseMIMEType = "application/json"
			if format.Type == "json_schema" {
				var schema map[string]json.RawMessage
				if json.Unmarshal(format.Schema, &schema) != nil || schema == nil {
					return nil, fmt.Errorf("gemini: output format requires a JSON schema object")
				}
				gc.ResponseJSONSchema = format.Schema
			}
		default:
			return nil, fmt.Errorf("gemini: unsupported text format %q", format.Type)
		}
	}
	return gc, nil
}

// thinkingConfig passes the client's effort through as the thinking level
// under its own name. Without an effort the model keeps its default level;
// off hides the thoughts.
func thinkingConfig(effort canon.ReasoningEffort) json.RawMessage {
	level := ""
	switch effort {
	case canon.EffortOff:
		return json.RawMessage(`{"includeThoughts":false}`)
	case canon.EffortMinimal:
		level = "MINIMAL"
	case canon.EffortLow:
		level = "LOW"
	case canon.EffortMedium:
		level = "MEDIUM"
	case canon.EffortHigh:
		level = "HIGH"
	case canon.EffortXHigh:
		level = "XHIGH"
	case canon.EffortMax:
		level = "MAX"
	default:
		return json.RawMessage(`{"includeThoughts":true}`)
	}
	return json.RawMessage(`{"includeThoughts":true,"thinkingLevel":"` + level + `"}`)
}
