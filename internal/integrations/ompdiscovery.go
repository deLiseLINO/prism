package integrations

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// OmpDiscoverySpec is a provider whose model list omp reads from the provider
// itself, so models added there later appear without another config write.
type OmpDiscoverySpec struct {
	BaseURL string
	APIKey  string
	// ModelAPIs maps a model id pattern to "messages" or "responses"; other
	// models use Chat Completions.
	ModelAPIs map[string]string
}

var discoveryAPIs = map[string]string{"messages": apiMessages, "responses": apiResponses}

func renderOmpDiscovery(id string, spec OmpDiscoverySpec, indent int) string {
	pad := strings.Repeat(" ", indent)
	body := pad + pad
	item := body + pad
	lines := []string{
		pad + id + ":",
		body + "baseUrl: " + jsonString(spec.BaseURL),
		body + "apiKey: " + yamlScalar(spec.APIKey),
		body + "api: " + apiChat,
		body + "auth: apiKey",
		body + "disableStrictTools: true",
		body + "discovery:",
		item + "type: openai-models-list",
	}
	if len(spec.ModelAPIs) > 0 {
		lines = append(lines, body+"modelOverrides:")
		for _, pattern := range slices.Sorted(maps.Keys(spec.ModelAPIs)) {
			lines = append(lines, item+jsonString(pattern)+":", item+pad+"api: "+discoveryAPIs[spec.ModelAPIs[pattern]])
		}
	}
	return strings.Join(lines, "\n")
}

// WriteOmpDiscovery adds or replaces the one provider id in omp's models file.
// It leaves every other provider alone and refuses an id Prism wrote.
func WriteOmpDiscovery(io FileIO, modelsPath, id string, spec OmpDiscoverySpec) (WriteOutcome, error) {
	for pattern, api := range spec.ModelAPIs {
		if discoveryAPIs[api] == "" {
			return WriteOutcome{}, fmt.Errorf("unknown request API %q for %q", api, pattern)
		}
	}
	return editOmpProvider(io, modelsPath, id, func(text string) YamlLeafPatch {
		return UpsertProviderLeafBody(text, id, "models.yml", func(indent int) string {
			return renderOmpDiscovery(id, spec, indent)
		})
	})
}

// RemoveOmpDiscovery removes the provider id from omp's models file.
func RemoveOmpDiscovery(io FileIO, modelsPath, id string) (WriteOutcome, error) {
	return editOmpProvider(io, modelsPath, id, func(text string) YamlLeafPatch {
		return RemoveProviderLeaf(text, id)
	})
}

func editOmpProvider(io FileIO, modelsPath, id string, patch func(string) YamlLeafPatch) (WriteOutcome, error) {
	state, err := loadLayoutState(io, modelsPath)
	if err != nil {
		return WriteOutcome{}, err
	}
	if _, owned := state.Providers[id]; owned || id == sharedProvider {
		return WriteOutcome{Kind: OutcomeRefused, Reason: "Prism manages the provider " + id + " in omp. Remove it in Prism first."}, nil
	}
	return ApplyConfigTransform(io, modelsPath, func(text string) ConfigTransform { return toTransform(patch(text)) }, false)
}

// FindOmpProvider returns the id of the provider in omp's models file that
// points at baseURL, or "" when there is none.
func FindOmpProvider(io FileIO, modelsPath, baseURL string) (string, error) {
	text, _, err := io.ReadText(modelsPath)
	if err != nil {
		return "", err
	}
	text = ApplyEol(text, EolLF)
	names, reason := yamlProviderNames(text, "models.yml")
	if reason != "" {
		return "", fmt.Errorf("%s", reason)
	}
	for _, name := range names {
		if u := ReadProviderLeaf(text, name).BaseURL; u != nil && strings.Trim(*u, `"'`) == baseURL {
			return name, nil
		}
	}
	return "", nil
}
