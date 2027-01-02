package integrations

import (
	"path/filepath"
	"slices"
)

const ompPrismApiKey = "prism-loopback"
const ompPrismApi = "openai-completions"
const ompImageApi = "openai-images"

type OmpOptions struct {
	Port         int
	Models       []Model
	ModelsSource func() []Model
	// ImageModelsSource lists the image generation models written beside the
	// chat models; nil writes none.
	ImageModelsSource func() []Model
	// LayoutSource tells how the config presents the providers; nil keeps
	// the shared one.
	LayoutSource      func() Layout
	AgentDir          string
	ModelsPath        string
	Env               Env
	Home              string
	IO                FileIO
	CrashBeforeRename bool
}

type OmpIntegration struct {
	id        ID
	port      int
	models    []Model
	modelsSrc func() []Model
	imagesSrc func() []Model
	io        FileIO
	options   OmpOptions
}

func NewOmp(options OmpOptions) *OmpIntegration {
	return &OmpIntegration{id: Omp, port: options.Port, models: options.Models, modelsSrc: options.ModelsSource, imagesSrc: options.ImageModelsSource, io: withLocalIO(options.IO), options: options}
}

func (o *OmpIntegration) ID() ID { return o.id }

func (o *OmpIntegration) paths() (agentDir string, modelsPath string, err error) {
	agentDir = o.options.AgentDir
	if agentDir == "" {
		agentDir, err = OmpAgentDir(o.options.Env, o.options.Home)
		if err != nil {
			return "", "", err
		}
	}
	modelsPath = o.options.ModelsPath
	if modelsPath == "" {
		canonical := filepath.Join(agentDir, "models.yml")
		_, present, readErr := o.io.ReadText(canonical)
		if readErr != nil {
			return "", "", readErr
		}
		modelsPath = canonical
		if !present {
			fallback := filepath.Join(agentDir, "models.yaml")
			_, exists, readErr := o.io.ReadText(fallback)
			if readErr != nil {
				return "", "", readErr
			}
			if exists {
				modelsPath = fallback
			}
		}
	}
	return agentDir, modelsPath, nil
}

func NewOmpSpec(port int, models []Model) OmpProviderSpec {
	return OmpProviderSpec{BaseURL: ProviderBaseUrl(port), API: ompPrismApi, APIKey: ompPrismApiKey, Models: models}
}

func toTransform(result YamlLeafPatch) ConfigTransform {
	if result.Kind == "written" {
		return nextTransform(result.Next, result.Changed)
	}
	return refusedTransform(result.Reason)
}

func ompManagedRead(content string) ManagedRead {
	leaf := ReadProviderLeaf(content, "prism")
	switch leaf.Kind {
	case LeafAbsent:
		return ManagedRead{Kind: ManagedAbsent}
	case LeafRefused:
		return ManagedRead{Kind: ManagedUnsupported, Reason: leaf.Reason}
	}
	return ManagedRead{Kind: ManagedPresent, Endpoint: leaf.BaseURL}
}

func WriteOmpConfig(io FileIO, options OmpOptions) WriteOutcome {
	return writeOmpConfig(io, options, false)
}

func writeOmpConfig(io FileIO, options OmpOptions, force bool) WriteOutcome {
	models, refusal := resolveModels(options.Models, options.ModelsSource, Omp)
	if refusal != nil {
		return *refusal
	}
	unlock := lockMutation(options.ModelsPath)
	defer unlock()
	layout := layoutFrom(options.LayoutSource)
	spec := NewOmpSpec(options.Port, layout.sharedModels(models))
	if options.ImageModelsSource != nil {
		spec.ImageModels = layout.sharedModels(options.ImageModelsSource())
	}
	shared := func(current string) ConfigTransform {
		return toTransform(UpsertProviderLeaf(current, "prism", spec))
	}
	config := ompProviderConfig(io, options.ModelsPath, "omp apply", options.Port)
	return config.apply(layout, shared, force, options.CrashBeforeRename)
}

// ompProviderConfig describes models.yml and the files beside it where omp
// selects models: config.yml and the agent definitions.
func ompProviderConfig(io FileIO, modelsPath, scope string, port int) providerConfig {
	label := filepath.Base(modelsPath)
	dir := filepath.Dir(modelsPath)
	return providerConfig{
		io: io, path: modelsPath, scope: scope,
		providers: func(text string) ([]string, string) { return yamlProviderNames(text, label) },
		upsert: func(text, name string, p LayoutProvider) ConfigTransform {
			return fromYamlPatch(UpsertProviderLeaf(text, name, ompSplitSpec(p, port)))
		},
		remove: func(text, name string) ConfigTransform { return fromYamlPatch(RemoveProviderLeaf(text, name)) },
		endpoint: func(text, name string) *string {
			return ReadProviderLeaf(text, name).BaseURL
		},
		refs: func() ([]refFile, error) {
			files, err := markdownRefFiles(io, filepath.Join(dir, "agents"))
			for _, name := range []string{"config.yml", "config.yaml"} {
				files = append(files, refFile{path: filepath.Join(dir, name), convert: convertYAMLRefs})
			}
			return files, err
		},
	}
}

// ompSplitSpec puts the provider in each model's name: omp's model picker
// lists names only, so the same model of two providers would look alike.
func ompSplitSpec(p LayoutProvider, port int) OmpProviderSpec {
	spec := p.spec(port)
	spec.Models = slices.Clone(spec.Models)
	for i := range spec.Models {
		spec.Models[i].Name = p.ID + "/" + spec.Models[i].Name
	}
	spec.ImageModels = slices.Clone(spec.ImageModels)
	for i := range spec.ImageModels {
		spec.ImageModels[i].Name = p.ID + "/" + spec.ImageModels[i].Name
	}
	return spec
}

func StripOmpConfig(io FileIO, modelsPath string) WriteOutcome {
	return stripOmpConfig(io, modelsPath, false)
}

func stripOmpConfig(io FileIO, modelsPath string, force bool) WriteOutcome {
	unlock := lockMutation(modelsPath)
	defer unlock()
	shared := func(current string) ConfigTransform {
		return toTransform(RemoveProviderLeaf(current, "prism"))
	}
	return ompProviderConfig(io, modelsPath, "omp rollback", 0).rollback(shared, force)
}

func RecoverOmpConfig(io FileIO, modelsPath string) bool {
	return recoverConfigStage(io, modelsPath)
}

func (o *OmpIntegration) Apply() ApplyResult { return o.applyWith(false) }

func (o *OmpIntegration) ApplyForced() ApplyResult { return o.applyWith(true) }

func (o *OmpIntegration) applyWith(force bool) ApplyResult {
	_, modelsPath, err := o.paths()
	if err != nil {
		return ToApplyResult(o.id, recoveryRefusal("omp apply", err))
	}
	return ToApplyResult(o.id, writeOmpConfig(o.io, OmpOptions{ModelsPath: modelsPath, Port: o.port, Models: o.models, ModelsSource: o.modelsSrc, ImageModelsSource: o.imagesSrc, LayoutSource: o.options.LayoutSource}, force))
}

func (o *OmpIntegration) Status() Status {
	agentDir, modelsPath, err := o.paths()
	if err != nil {
		return Status{ID: o.id, Installed: false, Managed: false, TargetPath: nil, Endpoint: nil, Drift: false, Detail: failureReason("omp status", err), Blocked: true}
	}
	return ObservedIntegrationStatus(o.io, o.id, modelsPath, []string{agentDir}, func(path string) ManagedRead {
		content, ok, err := o.io.ReadText(path)
		if err != nil {
			return ManagedRead{Kind: ManagedUnsupported, Reason: failureReason("status read", err)}
		}
		if !ok {
			return ManagedRead{Kind: ManagedAbsent}
		}
		if read, ok := ompProviderConfig(o.io, path, "omp status", o.port).managed(content); ok {
			return read
		}
		return ompManagedRead(content)
	}, ProviderBaseUrl(o.port))
}

func (o *OmpIntegration) Rollback() ApplyResult { return o.rollbackWith(false) }

func (o *OmpIntegration) RollbackForced() ApplyResult { return o.rollbackWith(true) }

func (o *OmpIntegration) rollbackWith(force bool) ApplyResult {
	_, modelsPath, err := o.paths()
	if err != nil {
		return ToRollbackResult(o.id, recoveryRefusal("omp rollback", err))
	}
	return ToRollbackResult(o.id, stripOmpConfig(o.io, modelsPath, force))
}
