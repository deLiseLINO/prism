package integrations

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// configProblem is a refusal the user fixes by editing the file. Its text is
// complete, so failureReason shows it without the failed step in front.
type configProblem string

func (p configProblem) Error() string { return string(p) }

const errGatewayCacheUnreadable = configProblem("gateway-models.json can't be read. Delete the file, then try again.")

func repeatedKeyProblem(file, key string) string {
	return fmt.Sprintf("%s sets %s more than once. Keep one, then try again.", file, key)
}

func unsupportedKeyProblem(file, key string) string {
	return fmt.Sprintf("%s sets %s in a form Prism can't edit. Write it on one line as %s = \"value\", then try again.", file, key, key)
}

// inspectConfig checks the structures that the integration's patcher can edit.
// It does not interpret unrelated client settings.
func inspectConfig(path string, text string) error {
	text = ApplyEol(text, EolLF)
	base := filepath.Base(path)
	switch {
	case strings.HasSuffix(base, ".toml") || base == "config":
		for _, fence := range []Fence{CodexFence, GrokFence} {
			if FindFencedRegion(text, fence).Kind == FencedOrphaned {
				return configProblem(DamagedFence)
			}
		}
		lines := strings.Split(text, "\n")
		root := lines[:codexRootEnd(lines)]
		for _, key := range []struct {
			name  string
			key   *regexp.Regexp
			value *regexp.Regexp
		}{
			{"model_provider", codexRootProviderKeyRe, codexRootProviderValueRe},
			{"openai_base_url", codexRootBaseUrlKeyRe, codexRootBaseUrlValueRe},
			{"model_catalog_json", codexRootCatalogKeyRe, codexRootCatalogValueRe},
		} {
			count := 0
			for _, line := range root {
				if !key.key.MatchString(line) {
					continue
				}
				count++
				if !key.value.MatchString(line) {
					return configProblem(unsupportedKeyProblem(base, key.name))
				}
			}
			if count > 1 {
				return configProblem(repeatedKeyProblem(base, key.name))
			}
		}
	case strings.HasSuffix(base, ".yaml") || strings.HasSuffix(base, ".yml"):
		if _, reason := scanProviderLeaf(text, "prism", base, false); reason != "" {
			return configProblem(reason)
		}
	case base == "settings.json":
		_, env, reason := jsonContainer(text, "env", base)
		if reason != "" {
			return configProblem(reason)
		}
		for _, key := range claudeEnvKeyNames() {
			if m, ok := jsonFind(env, key); ok {
				var value string
				raw := text[m.value.start:m.value.end]
				if !strings.HasPrefix(raw, `"`) || json.Unmarshal([]byte(raw), &value) != nil {
					return configProblem(jsonStringProblem(base, "env."+key))
				}
			}
		}
	case base == "models.json" || base == "opencode.json" || base == "opencode.jsonc":
		containers := []string{"providers"}
		if base != "models.json" {
			containers = append(containers, "provider")
		}
		for _, container := range containers {
			read := ReadJSONBlockLeaf(text, container, "prism", base, "baseUrl")
			if read.Kind == jsonLeafRefused {
				return configProblem(read.Reason)
			}
		}
	case base == "gateway-models.json" || base == "prism-catalog.json":
		root, err := parseJSONObject(text)
		if err != nil || root == nil || !json.Valid([]byte(text)) {
			return configProblem(base + " can't be read. Delete the file, then try again.")
		}
	}
	return nil
}
