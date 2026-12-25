package integrations

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const antigravityConfigLabel = "config.json"

// antigravityEfforts are the rungs the client groups into one model's effort
// menu, by the "(Name)" suffix of the display name and the "-name" suffix of
// the model id.
var antigravityEfforts = []struct{ effort, label string }{
	{"low", "Low"}, {"medium", "Medium"}, {"high", "High"}, {"xhigh", "XHigh"}, {"max", "Max"},
}

// antigravityContextWindow stands in for an unknown window: the client sends
// nothing for a model without one.
const antigravityContextWindow = 200000

type antigravityGateway struct {
	Enabled      bool   `json:"enabled"`
	URL          string `json:"url"`
	APIKey       string `json:"apiKey"`
	WireProtocol string `json:"wireProtocol"`
}

type antigravityModels struct {
	DefaultModelID string             `json:"defaultModelId"`
	List           []antigravityModel `json:"list"`
}

type antigravityModel struct {
	ModelID          string `json:"modelId"`
	DisplayName      string `json:"displayName"`
	MaxTokens        int    `json:"maxTokens"`
	MaxOutputTokens  int    `json:"maxOutputTokens"`
	SupportsImages   bool   `json:"supportsImages,omitempty"`
	SupportsThinking bool   `json:"supportsThinking,omitempty"`
}

func antigravityURL(port int) string { return fmt.Sprintf("http://127.0.0.1:%d", port) }

// antigravityModelList lists each model once per effort: the client has no
// effort setting for a gateway model, it switches between such entries.
func antigravityModelList(models []Model) antigravityModels {
	models = slices.Clone(models)
	slices.SortFunc(models, func(a, b Model) int { return strings.Compare(a.ID, b.ID) })
	out := antigravityModels{List: []antigravityModel{}}
	for _, m := range models {
		if m.ContextWindow <= 0 {
			m.ContextWindow = antigravityContextWindow
		}
		entry := antigravityModel{
			ModelID:         m.ID,
			DisplayName:     m.Name,
			MaxTokens:       m.ContextWindow,
			MaxOutputTokens: maxTokensFor(m),
			SupportsImages:  m.ImageInput,
		}
		ladder := effortsFor(m, chatEffortVocabulary)
		preferred := defaultEffort(ladder, m.DefaultReasoningEffort)
		listed := false
		for _, rung := range antigravityEfforts {
			if !containsString(ladder, rung.effort) {
				continue
			}
			variant := entry
			variant.ModelID += "@effort-" + rung.effort
			variant.DisplayName += " (" + rung.label + ")"
			variant.SupportsThinking = true
			out.List = append(out.List, variant)
			listed = true
			if out.DefaultModelID == "" && rung.effort == preferred {
				out.DefaultModelID = variant.ModelID
			}
		}
		if !listed {
			out.List = append(out.List, entry)
		}
		if out.DefaultModelID == "" {
			out.DefaultModelID = out.List[0].ModelID
		}
	}
	return out
}

// antigravityOwned reports whether the gateway object is one Prism wrote.
func antigravityOwned(text string, gateway *jsonNode) bool {
	key, ok := jsonFind(gateway, "apiKey")
	return ok && text[key.value.start:key.value.end] == jsonString(prismApiKey)
}

func antigravityTransform(port int, models []Model, force bool) func(current string) ConfigTransform {
	return func(current string) ConfigTransform {
		root, gateway, reason := jsonContainer(current, "gateway", antigravityConfigLabel)
		if reason != "" {
			return refusedTransform(reason)
		}
		_, list, reason := jsonContainer(current, "models", antigravityConfigLabel)
		if reason != "" {
			return refusedTransform(reason)
		}
		if (gateway != nil || list != nil) && !antigravityOwned(current, gateway) && !force {
			return forceableTransform("prism: " + antigravityConfigLabel + " patch refused: user-owned gateway settings")
		}
		next := current
		if root == nil {
			next = "{\n}\n"
		}
		for _, member := range []struct {
			key   string
			value any
		}{
			{"gateway", antigravityGateway{Enabled: true, URL: antigravityURL(port), APIKey: prismApiKey, WireProtocol: "genai"}},
			{"models", antigravityModelList(models)},
		} {
			body, err := json.MarshalIndent(member.value, "  ", "  ")
			if err != nil {
				return refusedTransform("prism: " + err.Error())
			}
			node, err := parseJSONObject(next)
			if err != nil {
				return refusedTransform("prism: " + antigravityConfigLabel + " patch refused: " + err.Error())
			}
			next = jsonUpsert(next, node, member.key, string(body))
		}
		return nextTransform(next, next != current)
	}
}

func antigravityRollbackTransform(current string) ConfigTransform {
	_, gateway, reason := jsonContainer(current, "gateway", antigravityConfigLabel)
	if reason != "" {
		return refusedTransform(reason)
	}
	if !antigravityOwned(current, gateway) {
		return nextTransform(current, false)
	}
	next := current
	for _, key := range []string{"gateway", "models"} {
		root, err := parseJSONObject(next)
		if err != nil {
			return refusedTransform("prism: " + antigravityConfigLabel + " patch refused: " + err.Error())
		}
		next = jsonRemoveMember(next, root, key)
	}
	return nextTransform(next, true)
}

func antigravityManagedRead(content string) ManagedRead {
	_, gateway, reason := jsonContainer(content, "gateway", antigravityConfigLabel)
	if reason != "" {
		return ManagedRead{Kind: ManagedUnsupported, Reason: reason}
	}
	if !antigravityOwned(content, gateway) {
		return ManagedRead{Kind: ManagedAbsent}
	}
	return ManagedRead{Kind: ManagedPresent, Endpoint: jsonEndpoint(content, gateway, "url")}
}

type AntigravityOptions struct {
	Port         int
	Models       []Model
	ModelsSource func() []Model
	ConfigPath   string
	Home         string
	IO           FileIO
}

// AntigravityIntegration points the client's gateway at Prism. The client
// reads the file once, when it starts.
type AntigravityIntegration struct {
	port       int
	models     []Model
	modelsSrc  func() []Model
	io         FileIO
	configPath string
	detectDirs []string
}

func NewAntigravity(options AntigravityOptions) *AntigravityIntegration {
	a := &AntigravityIntegration{port: options.Port, models: options.Models, modelsSrc: options.ModelsSource, io: withLocalIO(options.IO), configPath: options.ConfigPath}
	if a.configPath == "" {
		a.configPath = AntigravityConfigPath(options.Home)
		a.detectDirs = AntigravityDataDirs(options.Home)
	}
	return a
}

func (a *AntigravityIntegration) ID() ID { return Antigravity }

func (a *AntigravityIntegration) Apply() ApplyResult { return a.applyWith(false) }

func (a *AntigravityIntegration) ApplyForced() ApplyResult { return a.applyWith(true) }

func (a *AntigravityIntegration) applyWith(force bool) ApplyResult {
	models, refusal := resolveModels(a.models, a.modelsSrc, Antigravity)
	if refusal != "" {
		return ApplyResult{ID: Antigravity, Reason: refusal}
	}
	unlock := lockMutation(a.configPath)
	defer unlock()
	transform := antigravityTransform(a.port, models, force)
	if force {
		if err := inspectJournal(a.io, a.configPath, nil); err != nil {
			refusal := recoveryRefusal("antigravity apply", err)
			if refusal.Conflict != ConflictJournal {
				return ToApplyResult(Antigravity, refusal)
			}
			outcome, err := recoverRestorationUnlocked(a.io, a.configPath, nil, nil, transform, nil, false)
			return ToApplyResult(Antigravity, withRecoveryBackups(outcome, outcome, "antigravity apply", err))
		}
	}
	outcome, err := applyRestorationUnlocked(a.io, a.configPath, transform, nil, false, nil)
	if err != nil {
		return ToApplyResult(Antigravity, recoveryRefusal("antigravity apply", err))
	}
	return ToApplyResult(Antigravity, outcome)
}

func (a *AntigravityIntegration) Status() Status {
	return ObservedIntegrationStatus(a.io, Antigravity, a.configPath, a.detectDirs, func(path string) ManagedRead {
		content, ok, err := a.io.ReadText(path)
		if err != nil {
			return ManagedRead{Kind: ManagedUnsupported, Reason: failureReason("status read", err)}
		}
		if !ok {
			return ManagedRead{Kind: ManagedAbsent}
		}
		return antigravityManagedRead(content)
	}, antigravityURL(a.port))
}

func (a *AntigravityIntegration) Rollback() ApplyResult { return a.rollbackWith(false) }

func (a *AntigravityIntegration) RollbackForced() ApplyResult { return a.rollbackWith(true) }

func (a *AntigravityIntegration) rollbackWith(force bool) ApplyResult {
	unlock := lockMutation(a.configPath)
	defer unlock()
	if force {
		if err := inspectJournal(a.io, a.configPath, nil); err != nil {
			refusal := recoveryRefusal("antigravity rollback", err)
			if refusal.Conflict != ConflictJournal {
				return ToRollbackResult(Antigravity, refusal)
			}
			outcome, err := recoverRestorationUnlocked(a.io, a.configPath, nil, nil, antigravityRollbackTransform, nil, true)
			return ToRollbackResult(Antigravity, withRecoveryBackups(outcome, outcome, "antigravity rollback", err))
		}
	}
	outcome, err := rollbackRestorationUnlocked(a.io, a.configPath, antigravityRollbackTransform)
	if err != nil {
		return ToRollbackResult(Antigravity, recoveryRefusal("antigravity rollback", err))
	}
	return ToRollbackResult(Antigravity, outcome)
}
