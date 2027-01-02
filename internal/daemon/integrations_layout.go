package daemon

import (
	"log"
	"maps"
	"slices"

	"github.com/deLiseLINO/prism/internal/config"
	"github.com/deLiseLINO/prism/internal/integrations"
	"github.com/deLiseLINO/prism/internal/providers/anthropic"
	"github.com/deLiseLINO/prism/internal/providers/gemini"
	"github.com/deLiseLINO/prism/internal/providers/openaierr"
)

// integrationLayout tells the client integrations how to present the
// providers, following the experimental flags and each provider's own direct
// setting. key reads the API key of a custom provider.
func integrationLayout(m *config.Manager, key func(id, ref string) (string, error)) func() integrations.Layout {
	return func() integrations.Layout {
		d := m.Get().Config
		split := d.Experimental[config.FlagSplitProviders] || d.Experimental[config.FlagDirectProviders]
		if !split && !d.AnyDirectProvider() {
			return integrations.Layout{}
		}
		out := integrations.Layout{Split: true, Renames: map[string]string{}}
		for _, r := range d.ProviderRenames {
			for from, to := range out.Renames {
				if to == r.From {
					out.Renames[from] = r.To
				}
			}
			out.Renames[r.From] = r.To
		}
		// Providers that stay under the shared one.
		var rest []integrations.LayoutProvider
		for _, id := range slices.Sorted(maps.Keys(d.Providers)) {
			if !d.Providers[id].IsEnabled() {
				continue
			}
			delete(out.Renames, id)
			var up *integrations.Upstream
			if d.DirectProvider(id) {
				up = directUpstream(d, id, key)
			}
			entry := layoutProvider(d, id, up)
			switch {
			case len(entry.Models)+len(entry.Images) == 0:
			case split || up != nil:
				out.Providers = append(out.Providers, entry)
			default:
				rest = append(rest, entry)
			}
		}
		if split {
			return out
		}
		if len(out.Providers) == 0 {
			return integrations.Layout{}
		}
		// The shared provider needs a chat model, so providers with image
		// models alone get their own entries.
		out.Shared = slices.ContainsFunc(rest, func(p integrations.LayoutProvider) bool { return len(p.Models) > 0 })
		if !out.Shared {
			out.Providers = append(out.Providers, rest...)
		}
		return out
	}
}

func layoutProvider(d config.Document, id string, up *integrations.Upstream) integrations.LayoutProvider {
	p := d.Providers[id]
	out := integrations.LayoutProvider{ID: id, Upstream: up}
	sidecar := up == nil && d.VisionSidecarActive()
	for _, model := range p.Models {
		if slices.Contains(p.DisabledModels, model) {
			continue
		}
		entry := integrations.Model{ID: p.ExposedName(model), Name: p.ExposedName(model)}
		if up != nil {
			entry.ID = model
		}
		if d.ImageModel(id, model) {
			out.Images = append(out.Images, entry)
			continue
		}
		efforts := d.ResolveReasoningEfforts(id, model)
		entry.ContextWindow = d.ResolveContextWindow(id, model)
		entry.MaxOutputTokens = d.ResolveMaxOutput(id, model)
		entry.ImageInput = sidecar || d.ResolveImageInput(id, model)
		entry.AudioInput = d.ResolveAudioInput(id, model)
		entry.VideoInput = d.ResolveVideoInput(id, model)
		entry.ReasoningEfforts = efforts
		entry.DefaultReasoningEffort = config.DefaultReasoningEffort(efforts)
		entry.Cost = integrationCost(d.ResolveCost(id, model))
		wire := d.ResolveWire(id, model)
		switch {
		case up != nil:
			entry.API, _ = upstreamAPI(wire, p.BaseURL)
			named, budget := d.MessagesThinking(model)
			entry.ThinkingBudget = wire == config.WireAnthropicMessages && !named && budget != nil
		case wire == config.WireAnthropicMessages:
			entry.API = "anthropic-messages"
		case wire == config.WireOpenAIResponses:
			entry.API = daemonResponsesAPI(entry)
		}
		out.Models = append(out.Models, entry)
	}
	return out
}

// directUpstream is the address a client can call instead of the daemon. It
// is nil for a provider that needs the daemon: a login provider, whose
// tokens the daemon renews, and one whose models live under several roots.
func directUpstream(d config.Document, id string, key func(id, ref string) (string, error)) *integrations.Upstream {
	p := d.Providers[id]
	if !p.Wire.Custom() || p.BaseURL == "" {
		return nil
	}
	api, base := upstreamAPI(p.Wire, p.BaseURL)
	for _, model := range p.Models {
		if slices.Contains(p.DisabledModels, model) {
			continue
		}
		if _, other := upstreamAPI(d.ResolveWire(id, model), p.BaseURL); other != base {
			return nil
		}
	}
	secret := ""
	if p.APIKeyRef != "" {
		var err error
		if secret, err = key(id, p.APIKeyRef); err != nil {
			log.Printf("prism: provider %s stays behind the daemon: read API key: %v", id, err)
			return nil
		}
	}
	if secret == "" {
		// Clients reject a provider without a key; an open upstream ignores it.
		secret = "none"
	}
	return &integrations.Upstream{BaseURL: base, APIKey: secret, API: api}
}

func upstreamAPI(wire config.Wire, base string) (api, root string) {
	switch wire {
	case config.WireAnthropicMessages:
		return "anthropic-messages", anthropic.APIBase(base)
	case config.WireGoogle:
		return "google-generative-ai", gemini.APIBase(base)
	case config.WireOpenAIResponses:
		return "openai-responses", openaierr.APIBase(base)
	}
	return "openai-completions", openaierr.APIBase(base)
}
