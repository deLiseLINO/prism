package gemini

import (
	"strings"
	"unicode"
)

// SignatureSentinel is the placeholder signature Google accepts on a function
// call whose real thought signature is unknown.
const SignatureSentinel = "skip_thought_signature_validator"

var signatureForeignPrefixes = []string{
	"fc", "ctc", "tsc", "call", "msg", "rs", "resp", "reasoning",
	"item", "ws", "toolu", "tool", "func", "function",
}

// LikelyRealSignature reports whether sig looks like a Google thought signature
// rather than an empty value, the sentinel or an id from another wire.
func LikelyRealSignature(sig string) bool {
	if len(sig) < 16 {
		return false
	}
	if sig == SignatureSentinel {
		return false
	}
	lower := strings.ToLower(sig)
	for _, prefix := range signatureForeignPrefixes {
		if strings.HasPrefix(lower, prefix) {
			rest := lower[len(prefix):]
			if rest[0] == '-' || rest[0] == '_' {
				return false
			}
		}
	}
	for _, r := range sig {
		if r == '+' || r == '/' || r == '_' || r == '=' || r == '-' {
			continue
		}
		if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			continue
		}
		return false
	}
	return true
}
