package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/deLiseLINO/prism/internal/integrations"
)

// scoped serves /providers/<id>/v1/...: the /v1 routes for clients that know
// one provider and send its model names without the provider prefix.
func scoped(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("provider")
		path := "/v1/" + r.PathValue("route")
		if routeMethods[path] != http.MethodPost {
			notFound(w, r)
			return
		}
		if r.Method == http.MethodPost {
			if err := scopeModel(r, id+"/"); err != nil {
				status, code := http.StatusBadRequest, "invalid_request"
				var tooLarge *http.MaxBytesError
				if errors.As(err, &tooLarge) {
					status, code = http.StatusRequestEntityTooLarge, "request_too_large"
				}
				writeJSON(w, status, errorEnvelope{Error: errorObject{Code: code, Message: err.Error()}})
				return
			}
		}
		target := r.Clone(r.Context())
		target.URL.Path, target.URL.RawPath = path, ""
		next.ServeHTTP(w, target)
	})
}

// scopeModel puts prefix before the model name in the body of r. A body
// without a model string stays as it is for the route to reject.
func scopeModel(r *http.Request, prefix string) error {
	if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType == "multipart/form-data" {
		if err := r.ParseMultipartForm(maxImageFormMemory); err != nil {
			return err
		}
		if model := r.MultipartForm.Value["model"]; len(model) > 0 {
			model[0] = prefix + model[0]
		}
		return nil
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	parts := []io.Reader{bytes.NewReader(raw)}
	if at := modelOffset(raw); at >= 0 {
		parts = []io.Reader{bytes.NewReader(raw[:at]), strings.NewReader(prefix), bytes.NewReader(raw[at:])}
		r.ContentLength = int64(len(raw) + len(prefix))
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(parts...), r.Body}
	return nil
}

// modelOffset is the position of the first character of the top-level model
// string in a JSON object, or -1.
func modelOffset(raw []byte) int {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return -1
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return -1
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return -1
		}
		if key == "model" {
			if value[0] != '"' {
				return -1
			}
			return int(decoder.InputOffset()) - len(value) + 1
		}
	}
	return -1
}

const scopedPattern = integrations.ScopedPathPrefix + "{provider}/v1/{route...}"
