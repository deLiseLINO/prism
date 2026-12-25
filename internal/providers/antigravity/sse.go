package antigravity

import (
	"io"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/providers/freeform"
	"github.com/deLiseLINO/prism/internal/providers/gemini"
)

// DecodeStream emits the canonical events of one response. custom names the
// custom tools the request declared.
func DecodeStream(r io.Reader, emit func(canon.Event) error, custom freeform.Names) error {
	return gemini.DecodeStream(r, emit, gemini.DecodeOptions{Wire: "antigravity", Enveloped: true, SignatureStore: signatureStore, Custom: custom})
}
