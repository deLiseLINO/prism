package integrations

const hermesPrismApiKey = "prism-loopback"

// RenderHermesLeaf renders the `providers.prism` member of hermes' config.yaml:
// an OpenAI chat-completions provider with a supplied model list, matching the
// block shape hermes itself documents for custom providers.
func RenderHermesLeaf(port int, models []Model, indent int) string {
	return renderHermesProvider(sharedProvider, OmpProviderSpec{BaseURL: ProviderBaseUrl(port), API: apiChat, APIKey: hermesPrismApiKey, Models: models}, indent)
}

var hermesAPIModes = map[string]string{
	apiChat:      "chat_completions",
	apiResponses: "codex_responses",
	apiMessages:  "anthropic_messages",
}

func renderHermesProvider(name string, spec OmpProviderSpec, indent int) string {
	models := spec.Models
	pad := repeatSpaces(indent)
	body := repeatSpaces(indent + 2)
	item := repeatSpaces(indent + 4)
	lines := []string{
		pad + name + ":",
		body + "api: " + spec.BaseURL,
		body + "api_key: " + yamlScalar(spec.APIKey),
		body + "api_mode: " + hermesAPIModes[spec.API],
		body + "discover_models: false",
	}
	if len(models) == 0 {
		lines = append(lines, body+"models: []")
	} else {
		lines = append(lines, body+"models:")
		for _, model := range models {
			lines = append(lines, item+"- "+model.ID)
		}
	}
	return joinStrings(lines)
}

// hermesUpstream keeps the direct address of a provider hermes can call:
// hermes speaks one API per provider and has no Gemini one.
func hermesUpstream(p LayoutProvider) LayoutProvider {
	if p.Upstream == nil {
		return p
	}
	direct := hermesAPIModes[p.Upstream.API] != ""
	for _, m := range p.Models {
		direct = direct && m.API == p.Upstream.API
	}
	if direct {
		return p
	}
	return p.throughDaemon()
}

func (h *HermesIntegration) providerConfig(path, scope string) providerConfig {
	const label = "config.yaml"
	return providerConfig{
		io: h.io, path: path, scope: scope,
		prepare:   hermesUpstream,
		providers: func(text string) ([]string, string) { return yamlProviderNames(text, label) },
		upsert: func(text, name string, p LayoutProvider) ConfigTransform {
			return fromYamlPatch(UpsertProviderLeafBody(text, name, label, func(indent int) string {
				return renderHermesProvider(name, p.spec(h.port), indent)
			}))
		},
		remove: func(text, name string) ConfigTransform {
			return fromYamlPatch(RemoveProviderLeafBody(text, name, label))
		},
		endpoint: func(text, name string) *string {
			return ReadProviderLeafBody(text, name, label, "api").BaseURL
		},
		refs: func() ([]refFile, error) {
			return []refFile{{path: path, convert: convertHermesRefs}}, nil
		},
	}
}

func hermesTransform(port int, models []Model) func(current string) ConfigTransform {
	return func(current string) ConfigTransform {
		result := UpsertProviderLeafBody(current, "prism", "config.yaml", func(indent int) string {
			return RenderHermesLeaf(port, models, indent)
		})
		if result.Kind == "written" {
			return nextTransform(result.Next, result.Changed)
		}
		return refusedTransform(result.Reason)
	}
}

func hermesRollbackTransform() func(current string) ConfigTransform {
	return func(current string) ConfigTransform {
		result := RemoveProviderLeafBody(current, "prism", "config.yaml")
		if result.Kind == "written" {
			return nextTransform(result.Next, result.Changed)
		}
		return refusedTransform(result.Reason)
	}
}

func hermesManagedRead(content string) ManagedRead {
	read := ReadProviderLeafBody(content, "prism", "config.yaml", "api")
	switch read.Kind {
	case LeafAbsent:
		return ManagedRead{Kind: ManagedAbsent}
	case LeafRefused:
		return ManagedRead{Kind: ManagedUnsupported, Reason: read.Reason}
	}
	return ManagedRead{Kind: ManagedPresent, Endpoint: read.BaseURL}
}

type HermesOptions struct {
	Port         int
	Models       []Model
	ModelsSource func() []Model
	// LayoutSource tells how the config presents the providers; nil keeps
	// the shared one.
	LayoutSource      func() Layout
	ConfigPath        string
	Env               Env
	Home              string
	IO                FileIO
	CrashBeforeRename bool
}

type HermesIntegration struct {
	id         ID
	port       int
	models     []Model
	modelsSrc  func() []Model
	layout     func() Layout
	io         FileIO
	configPath string
	env        Env
	home       string
}

func (h *HermesIntegration) paths() string {
	if h.configPath != "" {
		return h.configPath
	}
	return HermesConfigPath(h.env, h.home)
}

func NewHermes(options HermesOptions) *HermesIntegration {
	return &HermesIntegration{id: Hermes, port: options.Port, models: options.Models, modelsSrc: options.ModelsSource, layout: options.LayoutSource, io: withLocalIO(options.IO), configPath: options.ConfigPath, env: options.Env, home: options.Home}
}
func (h *HermesIntegration) ID() ID { return h.id }

func (h *HermesIntegration) Apply() ApplyResult { return h.applyWith(false) }

func (h *HermesIntegration) ApplyForced() ApplyResult { return h.applyWith(true) }

func (h *HermesIntegration) applyWith(force bool) ApplyResult {
	models, refusal := resolveModels(h.models, h.modelsSrc, h.id)
	if refusal != nil {
		return ToApplyResult(h.id, *refusal)
	}
	configPath := h.paths()
	unlock := lockMutation(configPath)
	defer unlock()
	layout := layoutFrom(h.layout)
	outcome := h.providerConfig(configPath, "hermes apply").apply(layout, hermesTransform(h.port, layout.sharedModels(models)), force, false)
	return ToApplyResult(h.id, outcome)
}

func (h *HermesIntegration) Status() Status {
	return ObservedIntegrationStatus(h.io, h.id, h.paths(), []string{HermesHome(h.env, h.home)}, func(path string) ManagedRead {
		content, ok, err := h.io.ReadText(path)
		if err != nil {
			return ManagedRead{Kind: ManagedUnsupported, Reason: failureReason("status read", err)}
		}
		if !ok {
			return ManagedRead{Kind: ManagedAbsent}
		}
		if read, ok := h.providerConfig(path, "hermes status").managed(content); ok {
			return read
		}
		return hermesManagedRead(content)
	}, ProviderBaseUrl(h.port))
}

func (h *HermesIntegration) Rollback() ApplyResult { return h.rollbackWith(false) }

func (h *HermesIntegration) RollbackForced() ApplyResult { return h.rollbackWith(true) }

func (h *HermesIntegration) rollbackWith(force bool) ApplyResult {
	configPath := h.paths()
	unlock := lockMutation(configPath)
	defer unlock()
	outcome := h.providerConfig(configPath, "hermes rollback").rollback(hermesRollbackTransform(), force)
	return ToRollbackResult(h.id, outcome)
}

func RecoverHermesConfig(io FileIO, configPath string) bool {
	return recoverConfigStage(io, configPath)
}
