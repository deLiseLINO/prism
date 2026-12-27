package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/deLiseLINO/prism/internal/config"
	"github.com/deLiseLINO/prism/internal/providers/anthropic"
	"github.com/deLiseLINO/prism/internal/providers/gemini"
	"github.com/deLiseLINO/prism/internal/providers/openaierr"
)

func modelsRequest(ctx context.Context, p config.Provider, apiKey string) (*http.Request, error) {
	u, err := url.Parse(strings.TrimSpace(p.BaseURL))
	if err != nil {
		return nil, err
	}
	if p.Wire == config.WireGoogle {
		u.Path = gemini.APIBase(u.Path) + "/models"
		u.RawQuery = "pageSize=1000"
	} else {
		u.Path = openaierr.APIBase(u.Path) + "/models"
	}
	u.RawPath = ""
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	switch p.Wire {
	case config.WireOpenAIChat, config.WireOpenAIResponses:
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
	case config.WireGoogle:
		if apiKey != "" {
			req.Header.Set("x-goog-api-key", apiKey)
		}
	case config.WireAnthropicMessages:
		req.Header.Set("x-api-key", apiKey)
		req.Header.Set("anthropic-version", anthropic.DefaultAPIVersion)
	default:
		return nil, fmt.Errorf("wire %q does not support custom model listing", p.Wire)
	}
	return req, nil
}

func parseOpenAIModelList(body []byte) ([]listedModel, error) {
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || len(envelope.Data) == 0 || envelope.Data[0] != '[' {
		return nil, fmt.Errorf("malformed models response")
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(envelope.Data, &rows); err != nil {
		return nil, fmt.Errorf("malformed models response")
	}
	out := make([]listedModel, 0, len(rows))
	for _, raw := range rows {
		row, ok := parseOpenAIModel(raw)
		if !ok {
			continue
		}
		out = append(out, row)
	}
	return out, nil
}

func parseOpenAIModel(raw json.RawMessage) (listedModel, bool) {
	var row struct {
		ID                  string          `json:"id"`
		MaxModelLen         json.RawMessage `json:"max_model_len"`
		ContextLength       json.RawMessage `json:"context_length"`
		MaxOutputTokens     json.RawMessage `json:"max_output_tokens"`
		MaxCompletionTokens json.RawMessage `json:"max_completion_tokens"`
		TopProvider         json.RawMessage `json:"top_provider"`
		Input               json.RawMessage `json:"input"`
		InputModalities     json.RawMessage `json:"input_modalities"`
		OutputModalities    json.RawMessage `json:"output_modalities"`
		SupportsVideoRead   json.RawMessage `json:"supports_video_read"`
		Architecture        json.RawMessage `json:"architecture"`
	}
	if err := json.Unmarshal(raw, &row); err != nil || row.ID == "" {
		return listedModel{}, false
	}
	archInput, archOutput := architectureModalities(row.Architecture)
	return listedModel{
		ID:            row.ID,
		ContextWindow: openAIWindow(row.MaxModelLen, row.ContextLength),
		MaxOutput:     openAIMaxOutput(row.MaxOutputTokens, row.MaxCompletionTokens, row.TopProvider),
		Image:         openAIInput("image", row.Input, row.InputModalities, archInput),
		Audio:         openAIInput("audio", row.Input, row.InputModalities, archInput),
		Video:         openAIInput("video", row.Input, row.InputModalities, archInput),
		VideoRead:     string(row.SupportsVideoRead) == "true",
		Kind:          openAIKind(row.OutputModalities, archOutput),
	}, true
}

// openAIMaxOutput ignores a bare max_tokens because some gateways mirror the
// context length there.
func openAIMaxOutput(maxOutputTokens, maxCompletionTokens, topProvider json.RawMessage) *int {
	if n := positiveNumber(maxOutputTokens); n != nil {
		return n
	}
	if n := positiveNumber(maxCompletionTokens); n != nil {
		return n
	}
	if len(topProvider) == 0 || string(topProvider) == "null" {
		return nil
	}
	var top struct {
		MaxCompletionTokens json.RawMessage `json:"max_completion_tokens"`
	}
	if err := json.Unmarshal(topProvider, &top); err != nil {
		return nil
	}
	return positiveNumber(top.MaxCompletionTokens)
}

func architectureModalities(raw json.RawMessage) (input, output json.RawMessage) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var arch struct {
		InputModalities  json.RawMessage `json:"input_modalities"`
		OutputModalities json.RawMessage `json:"output_modalities"`
	}
	if err := json.Unmarshal(raw, &arch); err != nil {
		return json.RawMessage(`"bad"`), nil
	}
	return arch.InputModalities, arch.OutputModalities
}

// openAIKind marks a row whose declared output is images without text as an
// image generation model; rows without an output declaration stay chat.
func openAIKind(fields ...json.RawMessage) config.ModelKind {
	for _, raw := range fields {
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		var modalities []string
		if err := json.Unmarshal(raw, &modalities); err != nil {
			continue
		}
		if slices.Contains(modalities, "image") && !slices.Contains(modalities, "text") {
			return config.ModelKindImage
		}
		return ""
	}
	return ""
}

func openAIWindow(maxModelLen, contextLength json.RawMessage) *int {
	if n := positiveNumber(maxModelLen); n != nil {
		return n
	}
	return positiveNumber(contextLength)
}

func positiveNumber(raw json.RawMessage) *int {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var n float64
	if err := json.Unmarshal(raw, &n); err != nil || n <= 0 || n != float64(int(n)) {
		return nil
	}
	v := int(n)
	return &v
}

// openAIInput reports whether a row names kind among its inputs, nil when the
// row declares no inputs at all.
func openAIInput(kind string, fields ...json.RawMessage) *bool {
	saw := false
	on := false
	for _, raw := range fields {
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		var modalities []string
		if err := json.Unmarshal(raw, &modalities); err != nil {
			continue
		}
		saw = true
		on = on || slices.Contains(modalities, kind)
	}
	if !saw {
		return nil
	}
	return &on
}

func parseGeminiModelList(body []byte) ([]listedModel, error) {
	models, err := gemini.ParseModelList(body)
	if err != nil {
		return nil, err
	}
	out := make([]listedModel, 0, len(models))
	for _, m := range models {
		row := listedModel{ID: m.ID}
		if m.InputTokenLimit > 0 {
			row.ContextWindow = &m.InputTokenLimit
		}
		if m.OutputLimit > 0 {
			row.MaxOutput = &m.OutputLimit
		}
		out = append(out, row)
	}
	return out, nil
}
