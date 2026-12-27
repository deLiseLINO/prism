// Package webui serves the browser version of the desktop app.
package webui

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// bundle holds the page that apps/desktop/build-webui.mjs writes before the
// binary is compiled. A plain `go build` or `go install` finds it empty.
//
//go:embed all:bundle
var bundle embed.FS

type Handler struct {
	files fs.FS
}

func New(files fs.FS) *Handler {
	return &Handler{files: files}
}

// Embedded serves the page compiled into the binary.
func Embedded() *Handler {
	files, _ := fs.Sub(bundle, "bundle")
	return New(files)
}

const indexPage = "index.html"

var contentTypes = map[string]string{
	".html": "text/html; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".png":  "image/png",
	".svg":  "image/svg+xml",
	".ico":  "image/x-icon",
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", http.MethodGet+", "+http.MethodHead)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	rel := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if rel == "" || rel == "." {
		rel = indexPage
	}
	if strings.Contains(rel, "..") {
		http.Error(w, "prism webui: invalid path", http.StatusBadRequest)
		return
	}
	if !h.serve(w, r, rel) && !h.serve(w, r, indexPage) {
		http.Error(w, "This prism binary was built without the web page. Release archives, Homebrew and the desktop app include it.", http.StatusNotFound)
	}
}

func (h *Handler) serve(w http.ResponseWriter, r *http.Request, name string) bool {
	info, err := fs.Stat(h.files, name)
	if err != nil || info.IsDir() {
		return false
	}
	if ctype := contentTypes[path.Ext(name)]; ctype != "" {
		w.Header().Set("Content-Type", ctype)
	}
	http.ServeFileFS(w, r, h.files, name)
	return true
}
