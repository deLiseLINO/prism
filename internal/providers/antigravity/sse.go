package antigravity

import (
	"io"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/providers/freeform"
	"github.com/deLiseLINO/prism/internal/providers/gemini"
)

// DecodeStream emits the canonical events of one response of model.
func DecodeStream(r io.Reader, model canon.ModelID, emit func(canon.Event) error, custom freeform.Names) error {
	return gemini.DecodeStream(r, emit, gemini.DecodeOptions{Wire: "antigravity", Enveloped: true, Origin: signatureOrigin(model), Custom: custom})
}
