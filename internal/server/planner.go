package server

import (
	"slices"
	"strings"
	"time"

	"github.com/deLiseLINO/prism/internal/account"
	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/config"
	ingressmessages "github.com/deLiseLINO/prism/internal/ingress/messages"
	"github.com/deLiseLINO/prism/internal/provider"
	"github.com/deLiseLINO/prism/internal/routing"
)

type ConfigPlanner struct {
	get func() config.Document
}

func NewConfigPlanner(m *config.Manager) *ConfigPlanner {
	return &ConfigPlanner{get: func() config.Document { return m.Get().Config }}
}

func (p *ConfigPlanner) Plan(model canon.ModelID) (routing.Plan, bool) {
	d := p.get()
	key := string(model)
	if v, ok := d.Routes[key]; ok {
		return p.planFor(d, v)
	}
	if v, ok := d.Aliases[key]; ok {
		return p.planFor(d, v)
	}
	if c, ok := d.Combos[key]; ok {
		return comboPlan(d, c), true
	}
	if providerID, modelName, err := parseAliasKey(d, key); err == nil {
		if t, err := targetFor(d, providerID, modelName); err == nil {
			return routing.Plan{Targets: []provider.Target{t}}, true
		}
		return routing.Plan{}, false
	}
	providerID, modelName, ok := strings.Cut(key, "/")
	if !ok {
		return routing.Plan{}, false
	}
	t, err := targetFor(d, providerID, d.Providers[providerID].ResolveModelName(modelName))
	if err != nil {
		return routing.Plan{}, false
	}
	return routing.Plan{Targets: []provider.Target{t}}, true
}

// parseAliasKey splits a claude-<provider>--<model> alias into the provider
// and its stored model id. Provider and model ids may themselves contain
// "--", so the first separator is not always the right one: a split naming a
// configured model wins, and otherwise the first split is used. The name may
// be a model's alias; the id returned is the stored one.
func parseAliasKey(d config.Document, key string) (providerID, modelName string, err error) {
	providerID, modelName, err = ingressmessages.ParseModelAlias(key)
	if err != nil {
		return "", "", err
	}
	rest := strings.TrimPrefix(key, config.ClaudeAliasPrefix)
	for from := 0; ; {
		i := strings.Index(rest[from:], config.ClaudeSeparator)
		if i < 0 {
			break
		}
		cut := from + i
		from = cut + 1
		candidate, name := rest[:cut], rest[cut+len(config.ClaudeSeparator):]
		if candidate == "" || name == "" {
			continue
		}
		if p, ok := d.Providers[candidate]; ok {
			if model := p.ResolveModelName(name); slices.Contains(p.Models, model) {
				return candidate, model, nil
			}
		}
	}
	return providerID, d.Providers[providerID].ResolveModelName(modelName), nil
}

func (p *ConfigPlanner) planFor(d config.Document, v string) (routing.Plan, bool) {
	if c, ok := d.Combos[v]; ok {
		return comboPlan(d, c), true
	}
	providerID, modelName, ok := strings.Cut(v, "/")
	if !ok {
		return routing.Plan{}, false
	}
	t, err := targetFor(d, providerID, d.Providers[providerID].ResolveModelName(modelName))
	if err != nil {
		return routing.Plan{}, false
	}
	return routing.Plan{Targets: []provider.Target{t}}, true
}

func comboPlan(d config.Document, c config.Combo) routing.Plan {
	targets := make([]provider.Target, 0, len(c.Targets))
	for _, t := range c.Targets {
		model := d.Providers[t.Provider].ResolveModelName(t.Model)
		if targetDisabled(d, t.Provider, model) {
			continue
		}
		pt, err := targetFor(d, t.Provider, model)
		if err != nil {
			return routing.Plan{}
		}
		targets = append(targets, pt)
	}
	return routing.Plan{Targets: targets}
}

func targetFor(d config.Document, providerID, model string) (provider.Target, error) {
	if d.ImageModel(providerID, model) {
		return provider.Target{}, config.ErrInvalidTarget
	}
	return enabledTarget(d, providerID, model)
}

// imageTargetFor resolves a model the images route may serve: an enabled
// image generation model of an OpenAI-compatible provider.
func imageTargetFor(d config.Document, providerID, model string) (provider.Target, error) {
	model = d.Providers[providerID].ResolveModelName(model)
	if !d.ImageModel(providerID, model) {
		return provider.Target{}, config.ErrInvalidTarget
	}
	return enabledTarget(d, providerID, model)
}

func enabledTarget(d config.Document, providerID, model string) (provider.Target, error) {
	p, ok := d.Providers[providerID]
	if !ok {
		return provider.Target{}, config.ErrInvalidTarget
	}
	if !p.IsEnabled() || slices.Contains(p.DisabledModels, model) {
		return provider.Target{}, config.ErrInvalidTarget
	}
	target := provider.Target{
		Provider:         account.ProviderID(providerID),
		Wire:             wireFor(d.ResolveWire(providerID, model)),
		BaseURL:          p.BaseURL,
		FallbackBaseURLs: p.FallbackBaseURLs,
		SpreadEndpoints:  p.Spread(),
		APIKeyRef:        p.APIKeyRef,
		Model:            canon.ModelID(model),
		ImageInput:       d.ResolveImageInput(providerID, model),
		AudioInput:       d.ResolveAudioInput(providerID, model),
		VideoInput:       d.ResolveVideoInput(providerID, model),
		MaxOutputTokens:  d.ResolveMaxOutput(providerID, model),
		Policy:           selectionPolicy(p.Pool),
		Wait:             waitPolicy(p.Wait),
		AutoPromptCache:  d.ResolveAutoPromptCache(providerID),
	}
	if target.Wire == provider.WireMessages {
		target.NamedEffort, target.ThinkingBudget = d.MessagesThinking(model)
	}
	return target, nil
}

func waitPolicy(w *config.WaitSettings) provider.WaitPolicy {
	if w == nil {
		return provider.WaitPolicy{}
	}
	return provider.WaitPolicy{FirstProgress: waitBudget(w.FirstProgressMs), Idle: waitBudget(w.IdleMs)}
}

func waitBudget(ms *int64) time.Duration {
	switch {
	case ms == nil:
		return 0
	case *ms == 0:
		return provider.WaitOff
	default:
		return time.Duration(*ms) * time.Millisecond
	}
}

func selectionPolicy(ps *config.PoolSettings) account.SelectionPolicy {
	if ps == nil {
		return account.SelectionPolicy{}
	}
	return account.SelectionPolicy{PinnedAccount: account.AccountID(ps.PinnedAccount)}
}

func targetDisabled(d config.Document, providerID, model string) bool {
	p, ok := d.Providers[providerID]
	if !ok {
		return false
	}
	return !p.IsEnabled() || slices.Contains(p.DisabledModels, p.ResolveModelName(model))
}

func wireFor(w config.Wire) provider.Wire {
	switch w {
	case config.WireCodex:
		return provider.WireCodex
	case config.WireAntigravity:
		return provider.WireAntigravity
	case config.WireAnthropicMessages:
		return provider.WireMessages
	case config.WireOpenAIChat, config.WireCline:
		return provider.WireChat
	case config.WireGoogle:
		return provider.WireGoogle
	default:
		return provider.WireResponses
	}
}
