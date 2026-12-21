package gemini

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/providers/usagewire"
)

// usageCounts are the counts of the latest usageMetadata; each frame carries
// the totals so far, and a count a frame leaves out keeps its last value.
type usageCounts struct {
	prompt, candidates, cached, thoughts, toolUse, total int64
	promptSet                                            bool
}

func (c usageCounts) merge(raw json.RawMessage) (usageCounts, error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return c, nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return c, errors.New("usageMetadata must be an object")
	}
	next := c
	for _, field := range []struct {
		name   string
		target *int64
	}{
		{"promptTokenCount", &next.prompt}, {"candidatesTokenCount", &next.candidates},
		{"cachedContentTokenCount", &next.cached}, {"thoughtsTokenCount", &next.thoughts},
		{"toolUsePromptTokenCount", &next.toolUse}, {"totalTokenCount", &next.total},
	} {
		value, supplied := fields[field.name]
		if !supplied {
			continue
		}
		count, err := usagewire.Exact(string(bytes.TrimSpace(value)))
		if err != nil {
			return c, fmt.Errorf("%s: %w", field.name, err)
		}
		*field.target = count
		if field.name == "promptTokenCount" {
			next.promptSet = true
		}
	}
	if _, err := next.usage(); err != nil {
		return c, err
	}
	return next, nil
}

// usage maps the counts onto canonical usage. Input counts the whole prompt,
// cached tokens and tool-use prompt tokens included; output counts the
// answer and the thoughts, which Google reports apart.
func (c usageCounts) usage() (canon.Usage, error) {
	prompt := c.prompt
	if !c.promptSet && c.total > 0 {
		prompt = max(0, c.total-c.candidates-c.thoughts-c.toolUse)
	}
	if prompt > math.MaxInt64-c.toolUse || c.candidates > math.MaxInt64-c.thoughts {
		return canon.Usage{}, errors.New("token sum exceeds int64")
	}
	u := canon.Usage{
		InputTokens:       prompt + c.toolUse,
		CachedInputTokens: min(c.cached, prompt),
		OutputTokens:      c.candidates + c.thoughts,
		ReasoningTokens:   c.thoughts,
	}
	if u.InputTokens > math.MaxInt64-u.OutputTokens {
		return canon.Usage{}, errors.New("token sum exceeds int64")
	}
	u.TotalTokens = u.InputTokens + u.OutputTokens
	return u, nil
}
