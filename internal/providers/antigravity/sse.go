package antigravity

import (
	"io"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/providers/gemini"
)

func DecodeStream(r io.Reader, emit func(canon.Event) error) error {
	return gemini.DecodeStream(r, emit, gemini.DecodeOptions{Wire: "antigravity", Enveloped: true, SignatureStore: signatureStore})
}
