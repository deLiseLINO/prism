package integrations

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const piPrismApiKey = "prism-loopback"
const piPrismApi = "openai-completions"

// RenderPiLeaf renders the `providers.prism` member of pi's models.json:
// baseUrl/api/apiKey plus the model list with the input modalities pi's
// validator requires, the thinking-level map its effort picker reads, and
// token budgets clamped to a known context window.
func RenderPiLeaf(port int, models []Model, leafIndent int) string {
	return renderPiProvider(sharedProvider, OmpProviderSpec{BaseURL: ProviderBaseUrl(port), API: piPrismApi, APIKey: piPrismApiKey, Models: chatModels(models)}, leafIndent)
}

func renderPiProvider(name string, spec OmpProviderSpec, leafIndent int) string {
	models := spec.Models
	pad := strings.Repeat(" ", leafIndent)
	inner := strings.Repeat(" ", leafIndent+2)
	item := strings.Repeat(" ", leafIndent+4)
	field := strings.Repeat(" ", leafIndent+6)
	lines := []string{
		pad + jsonString(name) + `: {`,
		inner + `"baseUrl": ` + jsonString(spec.BaseURL) + `,`,
		inner + `"api": ` + jsonString(spec.API) + `,`,
		inner + `"apiKey": ` + jsonString(piLiteral(spec.APIKey)) + `,`,
	}
	if len(models) == 0 {
		lines = append(lines, inner+`"models": []`)
	} else {
		lines = append(lines, inner+`"models": [`)
		for i, model := range models {
			comma := ","
			if i == len(models)-1 {
				comma = ""
			}
			lines = append(lines,
				item+`{`,
				field+`"id": `+jsonString(model.ID)+`,`,
				field+`"name": `+jsonString(model.Name)+`,`,
			)
			if model.API != "" && model.API != spec.API {
				lines = append(lines, field+`"api": `+jsonString(model.API)+`,`)
			}
			if model.API == apiMessages {
				// pi appends /v1/messages to the base url itself.
				lines = append(lines, field+`"baseUrl": `+jsonString(strings.TrimSuffix(spec.BaseURL, "/v1"))+`,`)
				if !model.ThinkingBudget {
					lines = append(lines, field+`"compat": { "forceAdaptiveThinking": true },`)
				}
			}
			lines = append(lines, field+`"input": [`)
			inputs := []string{field + `  "text"`}
			if model.ImageInput {
				inputs = append(inputs, field+`  "image"`)
			}
			for _, entry := range inputs {
				lines = append(lines, entry+`,`)
			}
			lines[len(lines)-1] = strings.TrimSuffix(lines[len(lines)-1], ",")
			lines = append(lines, field+`]`)
			efforts := effortsFor(model, chatEffortVocabulary)
			if len(efforts) > 0 {
				lines[len(lines)-1] += ","
				lines = append(lines,
					field+`"reasoning": true,`,
					field+`"thinkingLevelMap": {`,
				)
				for _, level := range piThinkingLevels {
					value := "null"
					if containsString(efforts, level) {
						value = jsonString(level)
					}
					sep := ","
					if level == piThinkingLevels[len(piThinkingLevels)-1] {
						sep = ""
					}
					lines = append(lines, field+`  "`+level+`": `+value+sep)
				}
				lines = append(lines, field+`}`)
			}
			if model.ContextWindow > 0 {
				lines[len(lines)-1] += ","
				lines = append(lines,
					field+`"contextWindow": `+strconv.Itoa(model.ContextWindow)+`,`,
					field+`"maxTokens": `+strconv.Itoa(maxTokensFor(model)),
				)
			}
			lines = append(lines, item+`}`+comma)
		}
		lines = append(lines, inner+`]`)
	}
	lines = append(lines, pad+`}`)
	return strings.Join(lines, "\n")
}

// chatModels drops the per-model api: pi calls every model of the daemon
// over chat completions.
func chatModels(models []Model) []Model {
	out := slices.Clone(models)
	for i := range out {
		out[i].API = ""
	}
	return out
}

// piLiteral escapes a value pi would otherwise expand: $NAME reads the
// environment and a leading ! runs a command.
func piLiteral(value string) string {
	value = strings.ReplaceAll(value, "$", "$$")
	if strings.HasPrefix(value, "!") {
		value = "$" + value
	}
	return value
}

func (p *PiIntegration) providerConfig(path, scope string) providerConfig {
	const label = "models.json"
	return providerConfig{
		io: p.io, path: path, scope: scope,
		providers: func(text string) ([]string, string) { return jsonProviderNames(text, label, "providers") },
		upsert: func(text, name string, provider LayoutProvider) ConfigTransform {
			return fromJSONPatch(UpsertJSONBlockLeaf(text, "providers", name, label, func(indent int) string {
				spec := provider.spec(p.port)
				if provider.Upstream == nil {
					spec.Models = chatModels(spec.Models)
				}
				return renderPiProvider(name, spec, indent)
			}))
		},
		remove: func(text, name string) ConfigTransform {
			return fromJSONPatch(RemoveJSONBlockLeaf(text, "providers", name, label))
		},
		endpoint: func(text, name string) *string {
			return ReadJSONBlockLeaf(text, "providers", name, label, "baseUrl").Endpoint
		},
		refs: func() ([]refFile, error) {
			return []refFile{{path: filepath.Join(filepath.Dir(path), "settings.json"), convert: convertPiRefs}}, nil
		},
	}
}

func piTransform(port int, models []Model) func(current string) ConfigTransform {
	return func(current string) ConfigTransform {
		result := UpsertJSONBlockLeaf(current, "providers", "prism", "models.json", func(leafIndent int) string {
			return RenderPiLeaf(port, models, leafIndent)
		})
		if result.Kind == "written" {
			return nextTransform(result.Next, result.Changed)
		}
		return refusedTransform(result.Reason)
	}
}

func piRollbackTransform() func(current string) ConfigTransform {
	return func(current string) ConfigTransform {
		result := RemoveJSONBlockLeaf(current, "providers", "prism", "models.json")
		if result.Kind == "written" {
			return nextTransform(result.Next, result.Changed)
		}
		return refusedTransform(result.Reason)
	}
}

func piManagedRead(content string) ManagedRead {
	return jsonLeafToManagedRead(ReadJSONBlockLeaf(content, "providers", "prism", "models.json", "baseUrl"))
}

type PiOptions struct {
	Port         int
	Models       []Model
	ModelsSource func() []Model
	AgentDir     string
	// LayoutSource tells how the config presents the providers; nil keeps
	// the shared one.
	LayoutSource      func() Layout
	ConfigPath        string
	Env               Env
	Home              string
	IO                FileIO
	CrashBeforeRename bool
}

type PiIntegration struct {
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

func (p *PiIntegration) paths() (agentDir string, configPath string, err error) {
	agentDir = p.home
	if p.configPath != "" {
		return agentDir, p.configPath, nil
	}
	configPath, err = PiConfigPath(p.env, p.home)
	if err != nil {
		return "", "", err
	}
	agentDir, err = PiAgentDir(p.env, p.home)
	if err != nil {
		return "", "", err
	}
	return agentDir, configPath, nil
}

func NewPi(options PiOptions) *PiIntegration {
	return &PiIntegration{id: Pi, port: options.Port, models: options.Models, modelsSrc: options.ModelsSource, layout: options.LayoutSource, io: withLocalIO(options.IO), configPath: options.ConfigPath, env: options.Env, home: options.Home}
}

func (p *PiIntegration) ID() ID { return p.id }

func (p *PiIntegration) Apply() ApplyResult { return p.applyWith(false) }

func (p *PiIntegration) ApplyForced() ApplyResult { return p.applyWith(true) }

func (p *PiIntegration) applyWith(force bool) ApplyResult {
	_, configPath, err := p.paths()
	if err != nil {
		return ToApplyResult(p.id, recoveryRefusal("pi apply", err))
	}
	models, refusal := resolveModels(p.models, p.modelsSrc, p.id)
	if refusal != nil {
		return ToApplyResult(p.id, *refusal)
	}
	unlock := lockMutation(configPath)
	defer unlock()
	layout := layoutFrom(p.layout)
	outcome := p.providerConfig(configPath, "pi apply").apply(layout, piTransform(p.port, layout.sharedModels(models)), force, false)
	return ToApplyResult(p.id, outcome)
}

func (p *PiIntegration) Status() Status {
	agentDir, configPath, err := p.paths()
	if err != nil {
		return Status{ID: p.id, Installed: false, Managed: false, TargetPath: nil, Endpoint: nil, Drift: false, Detail: failureReason("pi status", err)}
	}
	var detectDirs []string
	if _, hasOverride := p.env.lookup("PI_CODING_AGENT_DIR"); hasOverride {
		detectDirs = []string{agentDir}
	} else {
		detectDirs = []string{filepath.Join(p.home, ".pi")}
	}
	return ObservedIntegrationStatus(p.io, p.id, configPath, detectDirs, func(path string) ManagedRead {
		content, ok, err := p.io.ReadText(path)
		if err != nil {
			return ManagedRead{Kind: ManagedUnsupported, Reason: failureReason("status read", err)}
		}
		if !ok {
			return ManagedRead{Kind: ManagedAbsent}
		}
		if read, ok := p.providerConfig(path, "pi status").managed(content); ok {
			return read
		}
		return piManagedRead(content)
	}, ProviderBaseUrl(p.port))
}

func (p *PiIntegration) Rollback() ApplyResult { return p.rollbackWith(false) }

func (p *PiIntegration) RollbackForced() ApplyResult { return p.rollbackWith(true) }

func (p *PiIntegration) rollbackWith(force bool) ApplyResult {
	_, configPath, err := p.paths()
	if err != nil {
		return ToRollbackResult(p.id, recoveryRefusal("pi rollback", err))
	}
	unlock := lockMutation(configPath)
	defer unlock()
	outcome := p.providerConfig(configPath, "pi rollback").rollback(piRollbackTransform(), force)
	return ToRollbackResult(p.id, outcome)
}

func RecoverPiConfig(io FileIO, configPath string) bool {
	return recoverConfigStage(io, configPath)
}
