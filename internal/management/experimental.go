package management

import (
	"errors"
	"net/http"
	"regexp"

	"github.com/deLiseLINO/prism/internal/config"
)

// ExperimentalResponse lists the flags someone has switched. A flag that was
// never switched is absent, so the app can apply its own default to it.
type ExperimentalResponse struct {
	Flags map[string]bool `json:"flags"`
}

type ExperimentalFlagWrite struct {
	Enabled bool `json:"enabled"`
}

var experimentalFlagName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,63}$`)

func (s *Server) experimentalGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, ExperimentalResponse{Flags: switchedFlags(s.cfg.Get().Config.Experimental)})
}

// experimentalFlagPut sets one flag. It writes over the current generation
// instead of a caller's one: the write touches only this flag, so a config
// change made in between cannot be lost.
func (s *Server) experimentalFlagPut(w http.ResponseWriter, r *http.Request) {
	flag := r.PathValue("flag")
	if !experimentalFlagName.MatchString(flag) {
		writeError(w, http.StatusBadRequest, "invalid_value", "experimental flag name must be letters and digits")
		return
	}
	body, ok := decodeJSON[ExperimentalFlagWrite](w, r)
	if !ok {
		return
	}
	for attempt := 1; ; attempt++ {
		snap := s.cfg.Get()
		doc := snap.Config
		if doc.Experimental == nil {
			doc.Experimental = map[string]bool{}
		}
		doc.Experimental[flag] = body.Enabled
		updated, err := s.cfg.Update(doc, snap.Generation)
		if errors.Is(err, config.ErrStaleGeneration) && attempt < 3 {
			continue
		}
		if err != nil {
			writeConfigError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, ExperimentalResponse{Flags: switchedFlags(updated.Config.Experimental)})
		return
	}
}

// switchedFlags keeps the JSON field an object when nothing is stored.
func switchedFlags(stored map[string]bool) map[string]bool {
	if stored == nil {
		return map[string]bool{}
	}
	return stored
}
