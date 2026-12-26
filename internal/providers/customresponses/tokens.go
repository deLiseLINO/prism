package customresponses

import (
	"math"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/providers/usagewire"
)

// decodeResponseUsage applies the usage of a response over the previous one.
// Gateways write null for a count they do not know; it means the same as a
// missing key.
func decodeResponseUsage(response map[string]any, previous canon.Usage) (canon.Usage, error) {
	raw, supplied := response["usage"]
	if !supplied || raw == nil {
		return previous, nil
	}
	fields, ok := raw.(map[string]any)
	if !ok {
		return previous, malformedWire("usage must be an object")
	}
	next := previous
	for _, field := range []struct {
		name   string
		target *int64
	}{{"input_tokens", &next.InputTokens}, {"output_tokens", &next.OutputTokens}, {"total_tokens", &next.TotalTokens}} {
		if value := fields[field.name]; value != nil {
			count, err := usagewire.Number(value)
			if err != nil {
				return previous, malformedWire("invalid usage." + field.name)
			}
			*field.target = count
		}
	}
	for _, detail := range []struct {
		name, token string
		target      *int64
	}{{"input_tokens_details", "cached_tokens", &next.CachedInputTokens}, {"output_tokens_details", "reasoning_tokens", &next.ReasoningTokens}} {
		if raw := fields[detail.name]; raw != nil {
			values, ok := raw.(map[string]any)
			if !ok {
				return previous, malformedWire("usage detail must be an object")
			}
			if value := values[detail.token]; value != nil {
				count, err := usagewire.Number(value)
				if err != nil {
					return previous, malformedWire("invalid usage." + detail.name + "." + detail.token)
				}
				*detail.target = count
			}
		}
	}
	if next.InputTokens > math.MaxInt64-next.OutputTokens {
		return previous, malformedWire("usage token sum exceeds int64")
	}
	next.TotalTokens = next.InputTokens + next.OutputTokens
	return next, nil
}
