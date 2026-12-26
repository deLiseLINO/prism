// Package callid fits tool call ids of other models to the form Claude takes.
package callid

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"

	"github.com/deLiseLINO/prism/internal/canon"
)

const (
	maxLength  = 64
	hashLength = 16
)

var (
	accepted  = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
	forbidden = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)
)

// ForModel returns items with call ids the model accepts. Claude refuses ids
// such as "Read:0" that a conversation begun on another model carries. Other
// models may depend on the ids they minted, so theirs stay as they are.
func ForModel(model canon.ModelID, items []canon.Item) []canon.Item {
	if !strings.Contains(strings.ToLower(string(model)), "claude") {
		return items
	}
	var out []canon.Item
	for i, item := range items {
		fixed, changed := fix(item)
		if !changed {
			continue
		}
		if out == nil {
			out = append([]canon.Item(nil), items...)
		}
		out[i] = fixed
	}
	if out == nil {
		return items
	}
	return out
}

func fix(item canon.Item) (canon.Item, bool) {
	var changed bool
	switch v := item.(type) {
	case canon.FunctionCall:
		v.CallID, changed = accept(v.CallID)
		return v, changed
	case canon.FunctionOutput:
		v.CallID, changed = accept(v.CallID)
		return v, changed
	case canon.CustomToolCall:
		v.CallID, changed = accept(v.CallID)
		return v, changed
	case canon.CustomToolOutput:
		v.CallID, changed = accept(v.CallID)
		return v, changed
	default:
		return item, false
	}
}

// accept depends on the id alone, so a call and its result stay paired and the
// cached prompt prefix stays the same on every turn. The hash keeps ids apart
// that differ only in the replaced characters or past the length limit.
func accept(id canon.CallID) (canon.CallID, bool) {
	if id == "" || accepted.MatchString(string(id)) {
		return id, false
	}
	sum := sha256.Sum256([]byte(id))
	readable := forbidden.ReplaceAllString(string(id), "_")
	readable = readable[:min(len(readable), maxLength-hashLength-1)]
	return canon.CallID(readable + "_" + hex.EncodeToString(sum[:hashLength/2])), true
}
