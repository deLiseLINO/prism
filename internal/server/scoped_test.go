package server

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestScopedRoutesPrefixTheModel(t *testing.T) {
	form := func(model string) (string, string) {
		var body bytes.Buffer
		w := multipart.NewWriter(&body)
		_ = w.WriteField("prompt", "p")
		_ = w.WriteField("model", model)
		_ = w.Close()
		return body.String(), w.FormDataContentType()
	}
	multipartBody, multipartType := form("img")
	for name, tc := range map[string]struct{ method, path, body, contentType, want string }{
		"model first":      {"POST", "/providers/gw/v1/chat/completions", `{"model":"big","x":{"model":"in"}}`, "", `/v1/chat/completions {"model":"gw/big","x":{"model":"in"}}`},
		"model last":       {"POST", "/providers/gw/v1/messages", `{"x":{"model":"in"}, "model" : "a/b"}`, "", `/v1/messages {"x":{"model":"in"}, "model" : "gw/a/b"}`},
		"nested route":     {"POST", "/providers/gw/v1/messages/count_tokens", `{"model":"m"}`, "", `/v1/messages/count_tokens {"model":"gw/m"}`},
		"no model":         {"POST", "/providers/gw/v1/responses", `{"input":"hi"}`, "", `/v1/responses {"input":"hi"}`},
		"model not string": {"POST", "/providers/gw/v1/responses", `{"model":1}`, "", `/v1/responses {"model":1}`},
		"broken body":      {"POST", "/providers/gw/v1/responses", `{"model"`, "", `/v1/responses {"model"`},
		"form":             {"POST", "/providers/gw/v1/images/edits", multipartBody, multipartType, "/v1/images/edits form gw/img"},
		"model list":       {"GET", "/providers/gw/v1/models", "", "", "404"},
		"unknown route":    {"POST", "/providers/gw/v1/nope", `{}`, "", "404"},
	} {
		t.Run(name, func(t *testing.T) {
			got := "404"
			mux := http.NewServeMux()
			mux.Handle(scopedPattern, scoped(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				if r.MultipartForm != nil {
					got = r.URL.Path + " form " + r.MultipartForm.Value["model"][0]
					return
				}
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				if r.ContentLength != int64(len(raw)) {
					t.Errorf("content length %d for %d bytes", r.ContentLength, len(raw))
				}
				got = r.URL.Path + " " + string(raw)
			})))
			r := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
			if tc.contentType != "" {
				r.Header.Set("Content-Type", tc.contentType)
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if got != tc.want {
				t.Fatalf("status %d, got %s, want %s", w.Code, got, tc.want)
			}
		})
	}
}
