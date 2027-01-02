package integrations

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// refFile is a client file that selects models by provider name.
type refFile struct {
	path    string
	convert func(text string, names *refNames) (string, error)
}

func rewriteRefFile(io FileIO, f refFile, names *refNames) (bool, error) {
	text, present, err := io.ReadText(f.path)
	if err != nil || !present {
		return false, err
	}
	next, err := f.convert(text, names)
	if err != nil || next == text {
		return false, err
	}
	return true, AtomicWrite(io, f.path, next)
}

// refNames translates a model selection between the names two provider
// records give the same model.
type refNames struct {
	from    map[string]layoutEntry
	to      map[string]string
	entries map[string]layoutEntry
	renames map[string]string
	// fromShared and toShared tell that the shared provider stands next to
	// the separate ones before and after the change.
	fromShared, toShared bool
	// allModels is the shared pattern the split patterns stand for.
	allModels string
}

func newRefNames(state, next layoutState, renames map[string]string) *refNames {
	n := &refNames{from: state.Providers, to: map[string]string{}, entries: next.Providers, renames: renames, fromShared: state.Shared, toShared: next.Shared, allModels: state.AllModels}
	for name, e := range next.Providers {
		n.to[e.ID] = name
	}
	return n
}

// currentID is the id a provider of the old record has now.
func (n *refNames) currentID(e layoutEntry) string {
	if current, renamed := n.renames[e.ID]; renamed {
		return current
	}
	return e.ID
}

// model translates the model a client requests from provider. A selection
// that names neither the shared provider nor one of ours stays as it is.
func (n *refNames) model(provider, model string) (string, string) {
	id := ""
	if e, ours := n.from[provider]; ours {
		id = n.currentID(e)
		for name, requested := range e.Models {
			if rest, ok := cutModel(model, requested); ok {
				model = name + rest
				break
			}
		}
	} else if provider == sharedProvider {
		var ok bool
		if id, model, ok = strings.Cut(model, "/"); !ok {
			return provider, id
		}
	} else {
		return provider, model
	}
	name, split := n.to[id]
	if !split {
		return sharedProvider, id + "/" + model
	}
	for shared, requested := range n.entries[name].Models {
		if rest, ok := cutModel(model, shared); ok {
			return name, requested + rest
		}
	}
	return name, model
}

// cutModel reports whether ref names model, alone or with a :effort or
// #variant suffix, and returns that suffix.
func cutModel(ref, model string) (string, bool) {
	rest, ok := strings.CutPrefix(ref, model)
	if !ok || rest != "" && rest[0] != ':' && rest[0] != '#' {
		return "", false
	}
	return rest, true
}

func (n *refNames) selector(ref string) string {
	provider, model, ok := strings.Cut(ref, "/")
	if !ok {
		return ref
	}
	provider, model = n.model(provider, model)
	return provider + "/" + model
}

func sharedPattern(provider, rest string) bool {
	return provider == sharedProvider && (rest == "*" || rest == "**" || rest == "*/*" || rest == "*/**")
}

// patterns translates a list of model patterns. A pattern for every shared
// model becomes one pattern per split provider, and back.
func (n *refNames) patterns(list []string) []string {
	if n.fromShared && n.toShared {
		return n.patternsBesideShared(list)
	}
	out := make([]string, 0, len(list))
	all := false
	for _, ref := range list {
		provider, rest, _ := strings.Cut(ref, "/")
		_, ours := n.from[provider]
		if ours && rest == "**" && n.allModels != "" || sharedPattern(provider, rest) {
			if provider == sharedProvider {
				n.allModels = ref
			}
			if all {
				continue
			}
			all = true
			if len(n.to) == 0 || n.toShared {
				out = append(out, n.allModels)
			}
			out = append(out, n.splitPatterns(nil)...)
			continue
		}
		out = append(out, n.selector(ref))
	}
	return out
}

// patternsBesideShared keeps the patterns the user has, adds one for each
// provider that left the shared one and drops those of the ones that returned.
func (n *refNames) patternsBesideShared(list []string) []string {
	before := map[string]bool{}
	for _, e := range n.from {
		before[n.currentID(e)] = true
	}
	all := slices.ContainsFunc(list, func(ref string) bool {
		provider, rest, _ := strings.Cut(ref, "/")
		return sharedPattern(provider, rest)
	})
	out := make([]string, 0, len(list))
	for _, ref := range list {
		provider, rest, _ := strings.Cut(ref, "/")
		if sharedPattern(provider, rest) {
			n.allModels = ref
			out = append(append(out, ref), n.splitPatterns(before)...)
			continue
		}
		if e, ours := n.from[provider]; ours && rest == "**" && all {
			if _, split := n.to[n.currentID(e)]; !split {
				continue
			}
		}
		out = append(out, n.selector(ref))
	}
	return out
}

// splitPatterns lists a pattern for each split provider whose id is not in
// except.
func (n *refNames) splitPatterns(except map[string]bool) []string {
	names := make([]string, 0, len(n.to))
	for id, name := range n.to {
		if !except[id] {
			names = append(names, name+"/**")
		}
	}
	slices.Sort(names)
	return names
}

var (
	yamlKeyRe      = regexp.MustCompile(`^([ \t]*(?:- +)*)(.+?):(?:[ \t]|$)`)
	yamlModelKeyRe = regexp.MustCompile(`(?i)model|fallback`)
	yamlRefRe      = regexp.MustCompile(`(^[ \t]*|[:\-\[,{][ \t]+|["'\[,{])([A-Za-z0-9_-]+)/([^\s"',\]}#]+)`)
)

// convertYAMLRefs rewrites provider/model scalars under keys that select
// models. Everything else, comments included, keeps its bytes.
func convertYAMLRefs(text string, names *refNames) (string, error) {
	type scope struct {
		indent int
		models bool
	}
	var scopes []scope
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || trimmed[0] == '#' {
			continue
		}
		indent := leadingSpaces(line)
		item := strings.HasPrefix(trimmed, "- ")
		// A list may sit at the indent of the key that owns it.
		for len(scopes) > 0 && (scopes[len(scopes)-1].indent > indent || scopes[len(scopes)-1].indent == indent && !item) {
			scopes = scopes[:len(scopes)-1]
		}
		models := len(scopes) > 0 && scopes[len(scopes)-1].models
		if m := yamlKeyRe.FindStringSubmatch(line); m != nil {
			models = models || yamlModelKeyRe.MatchString(m[2])
			scopes = append(scopes, scope{indent: len(m[1]), models: models})
		}
		if !models {
			continue
		}
		lines[i] = yamlRefRe.ReplaceAllStringFunc(line, func(match string) string {
			m := yamlRefRe.FindStringSubmatch(match)
			provider, model := names.model(m[2], m[3])
			return m[1] + provider + "/" + model
		})
	}
	return strings.Join(lines, "\n"), nil
}

// convertFrontmatterRefs applies convertYAMLRefs to the frontmatter of a
// Markdown file.
func convertFrontmatterRefs(text string, names *refNames) (string, error) {
	if !strings.HasPrefix(text, "---\n") && !strings.HasPrefix(text, "---\r\n") {
		return text, nil
	}
	end := strings.Index(text[3:], "\n---")
	if end < 0 {
		return text, nil
	}
	head, err := convertYAMLRefs(text[:3+end], names)
	return head + text[3+end:], err
}

// markdownRefFiles lists the Markdown files under dir as reference files.
func markdownRefFiles(io FileIO, dir string) ([]refFile, error) {
	lister, ok := io.(markdownLister)
	if !ok {
		return nil, nil
	}
	paths, err := lister.MarkdownFiles(dir)
	out := make([]refFile, len(paths))
	for i, path := range paths {
		out[i] = refFile{path: path, convert: convertFrontmatterRefs}
	}
	return out, err
}

type jsonEdit struct {
	start, end int
	value      string
}

func applyJSONEdits(text string, edits []jsonEdit) string {
	slices.SortFunc(edits, func(a, b jsonEdit) int { return b.start - a.start })
	for _, e := range edits {
		text = text[:e.start] + e.value + text[e.end:]
	}
	return text
}

func jsonStringAt(text string, n *jsonNode) (string, bool) {
	var s string
	if n == nil || text[n.start] != '"' || json.Unmarshal([]byte(text[n.start:n.end]), &s) != nil {
		return "", false
	}
	return s, true
}

// pairEdits translates a selection stored as two members of one object.
func pairEdits(text string, n *jsonNode, providerKey, modelKey string, names *refNames) []jsonEdit {
	pm, _ := jsonFind(n, providerKey)
	mm, _ := jsonFind(n, modelKey)
	provider, ok := jsonStringAt(text, pm.value)
	if !ok {
		return nil
	}
	model, ok := jsonStringAt(text, mm.value)
	if !ok {
		return nil
	}
	nextProvider, nextModel := names.model(provider, model)
	if nextProvider == provider && nextModel == model {
		return nil
	}
	return []jsonEdit{
		{pm.value.start, pm.value.end, jsonString(nextProvider)},
		{mm.value.start, mm.value.end, jsonString(nextModel)},
	}
}

// convertOpencodeRefs rewrites every model selection of opencode.json outside
// the provider declarations.
func convertOpencodeRefs(text string, names *refNames) (string, error) {
	root, err := parseJSONObject(text)
	if err != nil || root == nil {
		return text, err
	}
	var edits []jsonEdit
	var walk func(n *jsonNode)
	walk = func(n *jsonNode) {
		edits = append(edits, pairEdits(text, n, "providerID", "model", names)...)
		for _, m := range n.members {
			if n == root && (m.key == "provider" || m.key == "providers") {
				continue
			}
			if ref, ok := jsonStringAt(text, m.value); ok {
				if m.key != "model" && m.key != "small_model" {
					continue
				}
				if next := names.selector(ref); next != ref {
					edits = append(edits, jsonEdit{m.value.start, m.value.end, jsonString(next)})
				}
				continue
			}
			walk(m.value)
		}
	}
	walk(root)
	return applyJSONEdits(text, edits), nil
}

// convertPiRefs rewrites the default model and the model patterns of pi's
// settings.json.
func convertPiRefs(text string, names *refNames) (string, error) {
	root, err := parseJSONObject(text)
	if err != nil || root == nil {
		return text, err
	}
	edits := pairEdits(text, root, "defaultProvider", "defaultModel", names)
	if m, ok := jsonFind(root, "enabledModels"); ok && text[m.value.start] == '[' {
		list := make([]string, 0, len(m.value.members))
		for _, item := range m.value.members {
			ref, ok := jsonStringAt(text, item.value)
			if !ok {
				return applyJSONEdits(text, edits), nil
			}
			list = append(list, ref)
		}
		if next := names.patterns(list); !slices.Equal(next, list) {
			quoted := make([]string, len(next))
			for i, ref := range next {
				quoted[i] = jsonString(ref)
			}
			edits = append(edits, jsonEdit{m.value.start, m.value.end, "[" + strings.Join(quoted, ", ") + "]"})
		}
	}
	return applyJSONEdits(text, edits), nil
}

var yamlPairRe = regexp.MustCompile(`^([ \t]*(?:- +)?)(provider|default|model):([ \t]+)(["']?)([^\s"'#]+)(["']?)(.*)$`)

// convertHermesRefs rewrites each mapping of hermes' config.yaml that selects
// a provider beside a model.
func convertHermesRefs(text string, names *refNames) (string, error) {
	lines := strings.Split(text, "\n")
	set := func(i int, value string) {
		m := yamlPairRe.FindStringSubmatch(lines[i])
		lines[i] = m[1] + m[2] + ":" + m[3] + m[4] + value + m[6] + m[7]
	}
	for i, line := range lines {
		m := yamlPairRe.FindStringSubmatch(line)
		if m == nil || m[2] != "provider" {
			continue
		}
		indent := len(m[1])
		at := -1
		check := func(k int) (inside bool) {
			trimmed := strings.TrimSpace(lines[k])
			if trimmed == "" || trimmed[0] == '#' {
				return true
			}
			if leadingSpaces(lines[k]) < indent && !strings.HasPrefix(trimmed, "- ") {
				return false
			}
			if s := yamlPairRe.FindStringSubmatch(lines[k]); s != nil && s[2] != "provider" && len(s[1]) == indent {
				at = k
			}
			return true
		}
		for k := i + 1; k < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[k]), "- ") && check(k); k++ {
		}
		for k := i; k > 0 && !strings.HasPrefix(strings.TrimSpace(lines[k]), "- ") && check(k-1); k-- {
		}
		if at < 0 {
			continue
		}
		prefix := ""
		provider := m[5]
		if rest, ok := strings.CutPrefix(provider, "custom:"); ok {
			prefix, provider = "custom:", rest
		}
		model := yamlPairRe.FindStringSubmatch(lines[at])[5]
		nextProvider, nextModel := names.model(provider, model)
		if nextProvider == provider && nextModel == model {
			continue
		}
		set(i, prefix+nextProvider)
		set(at, nextModel)
	}
	return strings.Join(lines, "\n"), nil
}
