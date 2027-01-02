package integrations

import (
	"encoding/json"
	"path/filepath"
	"strconv"
)

const opencodeProviderNPM = "@ai-sdk/openai-compatible"

const opencodeProviderPackage = "@opencode/ai/providers/openai-compatible"

// opencodeImagesPackage is the per-model runtime that gives an
// openai-compatible provider an image API; without it opencode lists the
// model but refuses to call it.
const opencodeImagesPackage = "@opencode/ai/providers/openai-compatible/images"

func renderOpencodeModernLeaf(port int, models []Model, images []Model, indent int) string {
	spec := OmpProviderSpec{BaseURL: ProviderBaseUrl(port), API: apiChat, APIKey: prismApiKey, Models: models, ImageModels: images}
	return renderOpencodeModernProvider(sharedProvider, "Prism", spec, indent)
}

// opencodePackages names the runtime of each request API in the current
// config generation, opencodeNPM in the previous one.
var opencodePackages = map[string]string{
	apiChat:      opencodeProviderPackage,
	apiResponses: "@opencode/ai/providers/openai-compatible-responses",
	apiMessages:  "@opencode/ai/providers/anthropic-compatible",
	apiGoogle:    "@opencode/ai/providers/google",
}

var opencodeNPM = map[string]string{
	apiChat:      opencodeProviderNPM,
	apiResponses: "@ai-sdk/openai",
	apiMessages:  "@ai-sdk/anthropic",
	apiGoogle:    "@ai-sdk/google",
}

// opencodeAPI is the request API a model is called over: its own when the
// client calls the upstream, chat completions through the daemon.
func opencodeAPI(spec OmpProviderSpec, m Model) string {
	if spec.Direct && m.API != "" {
		return m.API
	}
	return spec.API
}

func renderOpencodeModernProvider(id, name string, spec OmpProviderSpec, indent int) string {
	models, images := spec.Models, spec.ImageModels
	entries := make(map[string]any, len(models)+len(images))
	for _, m := range models {
		input := []string{"text"}
		if m.ImageInput {
			input = append(input, "image")
		}
		entry := map[string]any{"name": m.Name, "capabilities": map[string][]string{"input": input, "output": {"text"}}}
		if m.ContextWindow > 0 {
			entry["limit"] = map[string]int{"context": m.ContextWindow, "output": maxTokensFor(m)}
		}
		api := opencodeAPI(spec, m)
		if api != spec.API {
			entry["package"] = opencodePackages[api]
		}
		entries[m.ID] = entry
		if api != apiChat {
			// The runtime of this API builds the variants from the efforts.
			entry["capabilities"] = map[string]any{"input": input, "output": []string{"text"}, "reasoning": map[string]any{"supported": true, "effort": effortsFor(m, ompThinkingEfforts)}}
			continue
		}
		efforts := effortsFor(m, chatEffortVocabulary)
		variants := make([]any, 0, len(efforts))
		for _, effort := range efforts {
			variants = append(variants, map[string]any{"id": effort, "body": map[string]string{"reasoning_effort": effort}})
		}
		entry["variants"] = variants
		if effort := defaultEffort(efforts, m.DefaultReasoningEffort); effort != "" {
			entry["settings"] = map[string]string{"reasoningEffort": effort}
		}
	}
	for _, m := range images {
		entries[m.ID] = map[string]any{"name": m.Name, "type": "image", "package": opencodeImagesPackage}
	}
	provider := map[string]any{"name": name, "package": opencodePackages[spec.API], "settings": map[string]string{"baseURL": spec.BaseURL, "apiKey": spec.APIKey}, "models": entries}
	pad := repeatSpaces(indent)
	body, _ := json.MarshalIndent(provider, pad, "  ")
	return pad + jsonString(id) + `: ` + string(body)
}

// RenderOpencodeModels renders the v1 `models` map: one entry per prism model,
// keyed by the model id, with a reasoning-effort variant map when the model
// declares one.
func RenderOpencodeModels(models []Model, inner string, item string, field string) []string {
	return renderOpencodeModels(OmpProviderSpec{API: apiChat, Models: models}, inner, item, field)
}

func renderOpencodeModels(spec OmpProviderSpec, inner string, item string, field string) []string {
	models := spec.Models
	if len(models) == 0 {
		return []string{inner + `"models": {}`}
	}
	lines := []string{inner + `"models": {`}
	for i, model := range models {
		comma := ","
		if i == len(models)-1 {
			comma = ""
		}
		api := opencodeAPI(spec, model)
		efforts := effortsFor(model, chatEffortVocabulary)
		hasReasoning := len(efforts) > 0
		nameLine := field + `"name": ` + jsonString(model.Name) + ","
		lines = append(lines,
			item+jsonString(model.ID)+`: {`,
			nameLine,
		)
		if api != spec.API {
			lines = append(lines, field+`"provider": { "npm": `+jsonString(opencodeNPM[api])+` },`)
		}
		inputs := []string{"text"}
		if model.ImageInput {
			inputs = append(inputs, "image")
		}
		modalities, _ := json.Marshal(map[string][]string{"input": inputs, "output": {"text"}})
		modalityLine := field + `"modalities": ` + string(modalities)
		if model.ContextWindow > 0 || hasReasoning {
			modalityLine += ","
		}
		lines = append(lines, field+`"attachment": `+strconv.FormatBool(model.ImageInput)+`,`, modalityLine)
		if model.ContextWindow > 0 {
			// opencode's schema takes the limit pair together or not at all;
			// an unknown window keeps the client's own defaults.
			limitClose := field + `}`
			if hasReasoning {
				limitClose += ","
			}
			lines = append(lines,
				field+`"limit": {`,
				field+`  "context": `+strconv.Itoa(model.ContextWindow)+`,`,
				field+`  "output": `+strconv.Itoa(maxTokensFor(model)),
				limitClose,
			)
		}
		if hasReasoning && api != apiChat {
			// v1 derives the variants of the other runtimes itself.
			lines = append(lines, field+`"reasoning": true`)
		} else if hasReasoning {
			// v1 surfaces the effort picker as per-model variants; each value
			// names an AI SDK model option the openai-compatible package
			// lowers to a reasoning_effort wire field.
			if effort := defaultEffort(efforts, model.DefaultReasoningEffort); effort != "" {
				lines = append(lines, field+`"options": {"reasoningEffort": `+jsonString(effort)+`},`)
			}
			lines = append(lines, renderOpencodeReasoningV1(efforts, field)...)
		}
		lines = append(lines, item+`}`+comma)
	}
	lines = append(lines, inner+`}`)
	return lines
}

// renderOpencodeReasoningV1 emits the capability flag and the variant map the
// openai-compatible npm path reads.
func renderOpencodeReasoningV1(efforts []string, field string) []string {
	lines := []string{
		field + `"reasoning": true,`,
		field + `"variants": {`,
	}
	for i, effort := range efforts {
		comma := ","
		if i == len(efforts)-1 {
			comma = ""
		}
		lines = append(lines,
			field+`  `+jsonString(effort)+`: {`,
			field+`    "reasoningEffort": `+jsonString(effort),
			field+`  }`+comma,
		)
	}
	return append(lines, field+`}`)
}

// RenderOpencodeLeaf renders the `provider.prism` member (singular key) of
// opencode v1's opencode.json: an openai-compatible npm provider block.
func RenderOpencodeLeaf(port int, models []Model, leafIndent int) string {
	return renderOpencodeProvider(sharedProvider, "Prism", OmpProviderSpec{BaseURL: ProviderBaseUrl(port), API: apiChat, APIKey: prismApiKey, Models: models}, leafIndent)
}

func renderOpencodeProvider(id, name string, spec OmpProviderSpec, leafIndent int) string {
	pad := repeatSpaces(leafIndent)
	inner := repeatSpaces(leafIndent + 2)
	item := repeatSpaces(leafIndent + 4)
	field := repeatSpaces(leafIndent + 6)
	lines := []string{
		pad + jsonString(id) + `: {`,
		inner + `"name": ` + jsonString(name) + `,`,
		inner + `"npm": ` + jsonString(opencodeNPM[spec.API]) + `,`,
		inner + `"options": {`,
		item + `"baseURL": ` + jsonString(spec.BaseURL) + `,`,
		item + `"apiKey": ` + jsonString(spec.APIKey),
		inner + `},`,
	}
	lines = append(lines, renderOpencodeModels(spec, inner, item, field)...)
	lines = append(lines, pad+`}`)
	return joinStrings(lines)
}

func (o *OpencodeIntegration) providerConfig(path, scope string) providerConfig {
	const label = "opencode.json"
	each := func(text string, step func(text, container string) JSONPatch) ConfigTransform {
		next := text
		for _, container := range []string{"provider", "providers"} {
			patch := step(next, container)
			if patch.Kind != "written" {
				return refusedTransform(patch.Reason)
			}
			next = patch.Next
		}
		return nextTransform(next, next != text)
	}
	return providerConfig{
		io: o.io, path: path, scope: scope,
		providers: func(text string) ([]string, string) {
			return jsonProviderNames(text, label, "provider", "providers")
		},
		upsert: func(text, name string, p LayoutProvider) ConfigTransform {
			spec := p.spec(o.port)
			return each(text, func(text, container string) JSONPatch {
				return UpsertJSONBlockLeaf(text, container, name, label, func(indent int) string {
					if container == "provider" {
						return renderOpencodeProvider(name, name, spec, indent)
					}
					return renderOpencodeModernProvider(name, name, spec, indent)
				})
			})
		},
		remove: func(text, name string) ConfigTransform {
			return each(text, func(text, container string) JSONPatch {
				return RemoveJSONBlockLeaf(text, container, name, label)
			})
		},
		endpoint: func(text, name string) *string {
			return ReadJSONBlockLeaf(text, "providers", name, label, "baseURL").Endpoint
		},
		refs: func() ([]refFile, error) {
			files := []refFile{{path: path, convert: convertOpencodeRefs}}
			for _, dir := range []string{"agent", "agents", "command", "commands"} {
				found, err := markdownRefFiles(o.io, filepath.Join(filepath.Dir(path), dir))
				if err != nil {
					return nil, err
				}
				files = append(files, found...)
			}
			return files, nil
		},
	}
}

// opencodeTransform writes image generation models only into the modern
// `providers` block: the v1 `provider` block has no image model type.
func opencodeTransform(port int, models []Model, images []Model) func(current string) ConfigTransform {
	return func(current string) ConfigTransform {
		legacy := UpsertJSONBlockLeaf(current, "provider", "prism", "opencode.json", func(indent int) string { return RenderOpencodeLeaf(port, models, indent) })
		if legacy.Kind != "written" {
			return refusedTransform(legacy.Reason)
		}
		modern := UpsertJSONBlockLeaf(legacy.Next, "providers", "prism", "opencode.json", func(indent int) string { return renderOpencodeModernLeaf(port, models, images, indent) })
		if modern.Kind != "written" {
			return refusedTransform(modern.Reason)
		}
		return nextTransform(modern.Next, legacy.Changed || modern.Changed)
	}
}

func opencodeRollbackTransform() func(current string) ConfigTransform {
	return func(current string) ConfigTransform {
		legacy := RemoveJSONBlockLeaf(current, "provider", "prism", "opencode.json")
		if legacy.Kind != "written" {
			return refusedTransform(legacy.Reason)
		}
		modern := RemoveJSONBlockLeaf(legacy.Next, "providers", "prism", "opencode.json")
		if modern.Kind != "written" {
			return refusedTransform(modern.Reason)
		}
		return nextTransform(modern.Next, legacy.Changed || modern.Changed)
	}
}

func opencodeManagedRead(content string) ManagedRead {
	legacy := ReadJSONBlockLeaf(content, "provider", "prism", "opencode.json", "baseURL")
	modern := ReadJSONBlockLeaf(content, "providers", "prism", "opencode.json", "baseURL")
	if legacy.Kind == jsonLeafRefused {
		return jsonLeafToManagedRead(legacy)
	}
	if modern.Kind == jsonLeafRefused {
		return jsonLeafToManagedRead(modern)
	}
	if legacy.Kind == jsonLeafAbsent {
		return jsonLeafToManagedRead(modern)
	}
	if modern.Kind == jsonLeafAbsent {
		return jsonLeafToManagedRead(legacy)
	}
	if legacy.Endpoint == nil || modern.Endpoint == nil || *legacy.Endpoint != *modern.Endpoint {
		return ManagedRead{Kind: ManagedDamaged, Reason: "The opencode config has a `prism` entry under both `provider` and `providers`, and they use different addresses. Delete both entries, then try again."}
	}
	return jsonLeafToManagedRead(legacy)
}

type OpencodeOptions struct {
	Port         int
	Models       []Model
	ModelsSource func() []Model
	// ImageModelsSource lists the image generation models written beside the
	// chat models; nil writes none.
	ImageModelsSource func() []Model
	// LayoutSource tells how the config presents the providers; nil keeps
	// the shared one.
	LayoutSource      func() Layout
	ConfigPath        string
	Env               Env
	Home              string
	IO                FileIO
	CrashBeforeRename bool
}

type OpencodeIntegration struct {
	id         ID
	port       int
	models     []Model
	modelsSrc  func() []Model
	imagesSrc  func() []Model
	layout     func() Layout
	io         FileIO
	configPath string
	env        Env
	home       string
}

func (o *OpencodeIntegration) paths() string {
	if o.configPath != "" {
		return o.configPath
	}
	path := OpencodeConfigPath(o.env, o.home)
	jsonc := path + "c"
	if _, present, err := o.io.ReadText(jsonc); present || err != nil {
		return jsonc
	}
	return path
}

func NewOpencode(options OpencodeOptions) *OpencodeIntegration {
	return &OpencodeIntegration{id: Opencode, port: options.Port, models: options.Models, modelsSrc: options.ModelsSource, imagesSrc: options.ImageModelsSource, layout: options.LayoutSource, io: withLocalIO(options.IO), configPath: options.ConfigPath, env: options.Env, home: options.Home}
}

func (o *OpencodeIntegration) ID() ID { return o.id }

func (o *OpencodeIntegration) Apply() ApplyResult { return o.applyWith(false) }

func (o *OpencodeIntegration) ApplyForced() ApplyResult { return o.applyWith(true) }

func (o *OpencodeIntegration) applyWith(force bool) ApplyResult {
	models, refusal := resolveModels(o.models, o.modelsSrc, o.id)
	if refusal != nil {
		return ToApplyResult(o.id, *refusal)
	}
	configPath := o.paths()
	unlock := lockMutation(configPath)
	defer unlock()
	var images []Model
	if o.imagesSrc != nil {
		images = o.imagesSrc()
	}
	layout := layoutFrom(o.layout)
	outcome := o.providerConfig(configPath, "opencode apply").apply(layout, opencodeTransform(o.port, layout.sharedModels(models), layout.sharedModels(images)), force, false)
	return ToApplyResult(o.id, outcome)
}

func (o *OpencodeIntegration) Status() Status {
	return ObservedIntegrationStatus(o.io, o.id, o.paths(), []string{OpencodeConfigDir(o.env, o.home)}, func(path string) ManagedRead {
		content, ok, err := o.io.ReadText(path)
		if err != nil {
			return ManagedRead{Kind: ManagedUnsupported, Reason: failureReason("status read", err)}
		}
		if !ok {
			return ManagedRead{Kind: ManagedAbsent}
		}
		if read, ok := o.providerConfig(path, "opencode status").managed(content); ok {
			return read
		}
		return opencodeManagedRead(content)
	}, ProviderBaseUrl(o.port))
}

func (o *OpencodeIntegration) Rollback() ApplyResult { return o.rollbackWith(false) }

func (o *OpencodeIntegration) RollbackForced() ApplyResult { return o.rollbackWith(true) }

func (o *OpencodeIntegration) rollbackWith(force bool) ApplyResult {
	configPath := o.paths()
	unlock := lockMutation(configPath)
	defer unlock()
	outcome := o.providerConfig(configPath, "opencode rollback").rollback(opencodeRollbackTransform(), force)
	return ToRollbackResult(o.id, outcome)
}

func RecoverOpencodeConfig(io FileIO, configPath string) bool {
	return recoverConfigStage(io, configPath)
}
