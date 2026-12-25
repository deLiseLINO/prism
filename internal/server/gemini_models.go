package server

import (
	"net/http"
	"slices"
	"sort"

	"github.com/deLiseLINO/prism/internal/config"
)

type geminiModelsWire struct {
	Models []geminiModelWire `json:"models"`
}

type geminiModelWire struct {
	Name                       string   `json:"name"`
	DisplayName                string   `json:"displayName"`
	InputTokenLimit            int      `json:"inputTokenLimit,omitempty"`
	OutputTokenLimit           int      `json:"outputTokenLimit,omitempty"`
	Thinking                   bool     `json:"thinking,omitempty"`
	SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
}

// handleGeminiModels lists routes, aliases, combos and every enabled
// provider/model pair the way Google's models.list does, on one page.
func (s *Server) handleGeminiModels(w http.ResponseWriter, _ *http.Request) {
	d := s.cfg.Get().Config
	facts := map[string]listedFacts{}
	named := func(key string) {
		if !keyBlocked(d, key) {
			facts[key] = resolveListedFacts(d, key)
		}
	}
	for key := range d.Routes {
		named(key)
	}
	for key := range d.Aliases {
		named(key)
	}
	for key := range d.Combos {
		named(key)
	}
	for id, p := range d.Providers {
		if !p.IsEnabled() {
			continue
		}
		for _, model := range p.Models {
			key := id + "/" + p.ExposedName(model)
			if _, exists := facts[key]; exists || slices.Contains(p.DisabledModels, model) || d.ImageModel(id, model) {
				continue
			}
			facts[key] = resolveTargetFacts(d, id, model)
		}
	}
	out := geminiModelsWire{Models: make([]geminiModelWire, 0, len(facts))}
	for key, f := range facts {
		out.Models = append(out.Models, geminiModelWire{
			Name:                       "models/" + key,
			DisplayName:                key,
			InputTokenLimit:            f.window,
			OutputTokenLimit:           f.maxOutput,
			Thinking:                   config.DefaultReasoningEffort(f.efforts) != "",
			SupportedGenerationMethods: []string{"generateContent", "streamGenerateContent"},
		})
	}
	sort.Slice(out.Models, func(i, j int) bool { return out.Models[i].Name < out.Models[j].Name })
	writeJSON(w, http.StatusOK, out)
}
