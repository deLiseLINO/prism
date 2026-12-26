// Package compaction covers the Responses compaction turn: the client ends its
// input with a compaction request and expects one compaction item back, which
// it replays in place of the older history. Upstreams that know the request
// mint an opaque item of their own; for the rest prism asks the model for a
// summary and carries it in an item only prism reads back.
package compaction

import (
	"encoding/base64"
	"strings"

	"github.com/deLiseLINO/prism/internal/canon"
)

// Prefix marks the encrypted_content of a summary prism wrote itself.
const Prefix = "prismc1:"

const summaryPrefix = "Another language model started to solve this problem and produced a summary of its thinking process. You also have access to the state of the tools that were used by that language model. Use this to build on the work that has already been done and avoid duplicating work. Here is the summary produced by the other language model, use the information in this summary to assist with your own analysis:"

// Requested reports whether input ends with a request to compact it.
func Requested(input []canon.Item) bool {
	return len(input) > 0 && IsRequest(input[len(input)-1])
}

// IsRequest reports whether item asks for a compaction, as opposed to holding
// the state of a finished one.
func IsRequest(item canon.Item) bool {
	marker, ok := item.(canon.CompactionMarker)
	return ok && marker.Kind == canon.CompactionAuto && marker.State.IsEmpty()
}

// Encode wraps a summary into the encrypted_content of a compaction item.
func Encode(summary string) string {
	return Prefix + base64.StdEncoding.EncodeToString([]byte(summary))
}

// Decode returns the summary of an item Encode made.
func Decode(encrypted string) (string, bool) {
	body, ok := strings.CutPrefix(encrypted, Prefix)
	if !ok {
		return "", false
	}
	summary, err := base64.StdEncoding.DecodeString(body)
	return string(summary), err == nil
}

// Replay frames a summary as the user text the next model continues from.
func Replay(summary string) string {
	return summaryPrefix + "\n" + summary
}
