package integrations

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type OmpProviderSpec struct {
	BaseURL string
	API     string
	APIKey  string
	Models  []Model
	// ImageModels are image generation models, written on the images api
	// after the chat models; only their ID and Name are used.
	ImageModels []Model
	// Direct is set when BaseURL is the upstream itself, not the daemon.
	Direct bool
}

type YamlLeafPatch struct {
	Kind    string
	Next    string
	Changed bool
	Reason  string
}

type sourceLine struct {
	text    string
	indent  int
	blank   bool
	comment bool
}

// PatchContext addresses one `providers.<id>` leaf in a plain block-map YAML
// document; -1 means "absent" for providersIndex, childIndent, leafStart, and
// leafEnd.
type patchContext struct {
	lines          []sourceLine
	providersIndex int
	containerEnd   int
	childIndent    int
	leafStart      int
	leafEnd        int
}

// UpsertProviderLeaf is the omp wrapper over the shared provider-leaf patcher.
func UpsertProviderLeaf(text string, providerID string, spec OmpProviderSpec) YamlLeafPatch {
	return UpsertProviderLeafBody(text, providerID, "models.yml", func(indent int) string {
		return RenderProviderLeaf(providerID, spec, indent)
	})
}

func RemoveProviderLeaf(text string, providerID string) YamlLeafPatch {
	return RemoveProviderLeafBody(text, providerID, "models.yml")
}

// UpsertProviderLeafBody is a fail-closed, source-preserving patch of one
// `providers.<id>` leaf: every other byte stays exactly as written. Any
// structure the line walker cannot address unambiguously — flow-style values
// on the patched path, tab indentation, duplicate keys — is a refusal, never a
// re-render of the document. The prism leaf itself is prism-owned: a content
// difference rewrites the leaf in place (new model set, format change) rather
// than refusing, matching the reference injector's rewrite-in-place semantics.
func UpsertProviderLeafBody(text, providerID, fileLabel string, renderBody func(indent int) string) YamlLeafPatch {
	scan, refused := scanProviderLeaf(text, providerID, fileLabel, true)
	if refused != "" {
		return YamlLeafPatch{Kind: "refused", Reason: refused}
	}
	if scan.leafStart == -1 {
		return insertLeaf(scan, providerID, fileLabel, renderBody)
	}
	canonical := renderBody(scan.childIndent)
	existing := leafText(scan.lines, scan.leafStart, scan.leafEnd)
	if existing == canonical {
		return YamlLeafPatch{Kind: "written", Next: joinLines(scan.lines), Changed: false}
	}
	replacement := sourceLines(canonical)
	next := append(append(append([]sourceLine{}, scan.lines[:scan.leafStart]...), replacement...), scan.lines[scan.leafEnd:]...)
	return YamlLeafPatch{Kind: "written", Next: joinLines(next), Changed: true}
}

func RemoveProviderLeafBody(text, providerID, fileLabel string) YamlLeafPatch {
	scan, refused := scanProviderLeaf(text, providerID, fileLabel, false)
	if refused != "" {
		return YamlLeafPatch{Kind: "refused", Reason: refused}
	}
	if scan.leafStart == -1 {
		return YamlLeafPatch{Kind: "written", Next: joinLines(scan.lines), Changed: false}
	}
	kept := append(append([]sourceLine{}, scan.lines[:scan.leafStart]...), scan.lines[scan.leafEnd:]...)
	if scan.providersIndex != -1 && containerEmpty(kept, scan.providersIndex, scan.childIndent) {
		kept = append(kept[:scan.providersIndex], kept[scan.providersIndex+1:]...)
	}
	return YamlLeafPatch{Kind: "written", Next: joinLines(kept), Changed: true}
}

const (
	LeafPresent = "present"
	LeafAbsent  = "absent"
	LeafRefused = "refused"
)

// ProviderLeafRead is a read-only view of one `providers.<id>` leaf: presence plus the baseUrl it declares.
type ProviderLeafRead struct {
	Kind    string
	BaseURL *string
	Reason  string
}

func ReadProviderLeaf(text string, providerID string) ProviderLeafRead {
	return ReadProviderLeafBody(text, providerID, "models.yml", "baseUrl")
}

func ReadProviderLeafBody(text, providerID, fileLabel, endpointKey string) ProviderLeafRead {
	scan, refused := scanProviderLeaf(text, providerID, fileLabel, false)
	if refused != "" {
		return ProviderLeafRead{Kind: LeafRefused, Reason: refused}
	}
	if scan.leafStart == -1 {
		return ProviderLeafRead{Kind: LeafAbsent}
	}
	leaf := leafText(scan.lines, scan.leafStart, scan.leafEnd)
	m := yamlEndpointRe(endpointKey).FindStringSubmatch(leaf)
	if m == nil {
		return ProviderLeafRead{Kind: LeafPresent, BaseURL: nil}
	}
	return ProviderLeafRead{Kind: LeafPresent, BaseURL: &m[1]}
}

// adoptWrittenLeaves puts the written bytes of every provider Prism added
// back into current, so a change inside one of them is not a user edit.
func adoptWrittenLeaves(original, written, current string) string {
	names, _ := yamlProviderNames(written, "models.yml")
	kept, _ := yamlProviderNames(original, "models.yml")
	for _, name := range names {
		if name != sharedProvider && slices.Contains(kept, name) {
			continue
		}
		if adopted, ok := adoptWrittenLeaf(written, current, name); ok {
			current = adopted
		}
	}
	return current
}

func adoptWrittenLeaf(written, current, providerID string) (string, bool) {
	w, refused := scanProviderLeaf(written, providerID, "models.yml", false)
	if refused != "" || w.leafStart == -1 {
		return "", false
	}
	c, refused := scanProviderLeaf(current, providerID, "models.yml", false)
	if refused != "" || c.leafStart == -1 {
		return "", false
	}
	lines := append(append(append([]sourceLine{}, c.lines[:c.leafStart]...), w.lines[w.leafStart:w.leafEnd]...), c.lines[c.leafEnd:]...)
	return joinLines(lines), true
}

// yamlProviderNames lists the keys of the providers block.
func yamlProviderNames(text, fileLabel string) ([]string, string) {
	scan, refused := scanProviderLeaf(text, sharedProvider, fileLabel, true)
	if refused != "" || scan.childIndent == -1 {
		return nil, refused
	}
	var out []string
	for _, line := range scan.lines[scan.providersIndex+1 : scan.containerEnd] {
		if line.blank || line.comment || line.indent != scan.childIndent {
			continue
		}
		if key, _, ok := strings.Cut(line.text[line.indent:], ":"); ok {
			out = append(out, strings.Trim(strings.TrimSpace(key), `"'`))
		}
	}
	return out, ""
}

var yamlPlainRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_./:@+-]*$`)

// yamlScalar renders a value that may need quoting as a YAML scalar.
func yamlScalar(value string) string {
	switch strings.ToLower(value) {
	case "true", "false", "null", "yes", "no", "on", "off", "y", "n":
		return jsonString(value)
	}
	if !yamlPlainRe.MatchString(value) || strings.HasSuffix(value, ":") {
		return jsonString(value)
	}
	return value
}

var yamlEndpointPatterns = map[string]*regexp.Regexp{}

func yamlEndpointRe(key string) *regexp.Regexp {
	if re, ok := yamlEndpointPatterns[key]; ok {
		return re
	}
	re := regexp.MustCompile(`(?m)^[ \t]*` + regexp.QuoteMeta(key) + `:[ \t]*(\S.*?)[ \t]*$`)
	yamlEndpointPatterns[key] = re
	return re
}

func RenderProviderLeaf(providerID string, spec OmpProviderSpec, indent int) string {
	pad := strings.Repeat(" ", indent)
	body := pad + pad
	item := body + pad
	fields := item + pad
	lines := []string{
		pad + providerID + ":",
		body + "baseUrl: " + spec.BaseURL,
		body + "api: " + spec.API,
		body + "apiKey: " + yamlScalar(spec.APIKey),
	}
	if spec.API == apiMessages || slices.ContainsFunc(spec.Models, func(m Model) bool { return m.API != "" }) {
		// An anthropic-messages api makes omp default to Claude-Code
		// OAuth request shaping (injected system blocks, prefixed tool names);
		// an explicit auth mode turns that default off.
		lines = append(lines, body+"auth: apiKey")
	}
	if spec.Direct && slices.ContainsFunc(spec.Models, func(m Model) bool { return m.API == apiMessages }) {
		// A messages upstream may reject the schemas omp marks strict. The
		// daemon drops that mark, so a direct provider goes without it too.
		lines = append(lines, body+"disableStrictTools: true")
	}
	if len(spec.Models) == 0 && len(spec.ImageModels) == 0 {
		lines = append(lines, body+"models: []")
	} else {
		lines = append(lines, body+"models:")
		for _, model := range spec.Models {
			lines = append(lines, item+"- id: "+model.ID)
			lines = append(lines, fields+"name: "+model.Name)
			if model.API != "" && model.API != spec.API {
				lines = append(lines, fields+"api: "+model.API)
			}
			// omp validates model entries strictly and requires input modalities.
			lines = append(lines, fields+"input:")
			lines = append(lines, fields+pad+"- text")
			if model.ImageInput {
				lines = append(lines, fields+pad+"- image")
			}
			if model.AudioInput {
				lines = append(lines, fields+pad+"- audio")
			}
			if model.VideoInput {
				lines = append(lines, fields+pad+"- video")
				if model.API == apiResponses {
					// omp offers video_read only where the model is known to
					// take it, and it knows that of OpenAI's own endpoint alone.
					lines = append(lines, fields+"compat:", fields+pad+"supportsVideoRead: true")
				}
			}
			if model.ContextWindow > 0 {
				lines = append(lines,
					fields+"contextWindow: "+fmt.Sprintf("%d", model.ContextWindow),
					fields+"maxTokens: "+fmt.Sprintf("%d", maxTokensFor(model)),
				)
			}
			if c := model.Cost; c != nil {
				// omp's model schema requires all four rates once cost is set.
				lines = append(lines,
					fields+"cost:",
					fields+pad+"input: "+formatRate(c.Input),
					fields+pad+"output: "+formatRate(c.Output),
					fields+pad+"cacheRead: "+formatRate(c.CacheRead),
					fields+pad+"cacheWrite: "+formatRate(c.CacheWrite),
				)
				if lc := c.LongContext; lc != nil {
					tier := fields + pad + pad
					lines = append(lines,
						fields+pad+"longContext:",
						tier+"inputThreshold: "+strconv.Itoa(lc.InputThreshold),
						tier+"input: "+formatRate(lc.Input),
						tier+"output: "+formatRate(lc.Output),
						tier+"cacheRead: "+formatRate(lc.CacheRead),
						tier+"cacheWrite: "+formatRate(lc.CacheWrite),
					)
				}
			}
			efforts := effortsFor(model, ompThinkingEfforts)
			if rung := defaultEffort(efforts, model.DefaultReasoningEffort); rung != "" {
				mode := "effort"
				switch {
				case model.API == apiMessages && model.ThinkingBudget:
					mode = "budget"
				case model.API == apiMessages:
					// Send the named level to Prism before any upstream budget conversion.
					mode = "anthropic-adaptive"
				case model.API == apiGoogle:
					mode = "google-level"
				}
				lines = append(lines,
					fields+"reasoning: true",
					fields+"thinking:",
					fields+pad+"mode: "+mode,
					fields+pad+"efforts:",
				)
				for _, effort := range efforts {
					lines = append(lines, fields+pad+pad+"- "+effort)
				}
				lines = append(lines, fields+pad+"defaultLevel: "+rung)
			}
		}
		for _, model := range spec.ImageModels {
			// The images api marks an image generation model, served by the
			// daemon's images route; it takes no chat fields.
			lines = append(lines,
				item+"- id: "+model.ID,
				fields+"name: "+model.Name,
				fields+"api: "+ompImageApi,
				fields+"input:",
				fields+pad+"- text",
				fields+pad+"- image",
			)
		}
	}
	return strings.Join(lines, "\n")
}

func formatRate(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func scanProviderLeaf(text string, providerID string, fileLabel string, normalizeEmptyFlow bool) (patchContext, string) {
	lines := sourceLines(text)
	for _, line := range lines {
		if strings.HasPrefix(line.text, "\t") {
			return patchContext{}, fileLabel + " is indented with tabs. Replace them with spaces, then try again."
		}
	}
	providersIndex, refused, normalize := findTopLevelKey(lines, "providers")
	if refused != "" {
		return patchContext{}, fileLabel + " " + refused
	}
	if normalize != "" && normalizeEmptyFlow {
		lines, providersIndex = normalizeEmptyFlowContainer(lines, providersIndex)
	}
	if providersIndex == -1 {
		return patchContext{lines: lines, providersIndex: -1, containerEnd: len(lines), childIndent: -1, leafStart: -1, leafEnd: -1}, ""
	}
	containerEnd := blockEnd(lines, providersIndex)
	childIndent := immediateIndent(lines, providersIndex+1, containerEnd)
	leafStart, leafEnd := -1, -1
	if childIndent != -1 {
		start, end, flow, duplicate := findLeaf(lines, providersIndex, containerEnd, childIndent, providerID)
		if flow {
			return patchContext{}, fileLabel + " has the `" + providerID + "` provider written on one line. Put each of its settings on its own indented line, then try again."
		}
		if duplicate {
			return patchContext{}, fileLabel + " lists the `" + providerID + "` provider more than once. Keep one, then try again."
		}
		leafStart, leafEnd = start, end
	}
	return patchContext{lines: lines, providersIndex: providersIndex, containerEnd: containerEnd, childIndent: childIndent, leafStart: leafStart, leafEnd: leafEnd}, ""
}

func sourceLines(text string) []sourceLine {
	parts := strings.Split(text, "\n")
	lines := make([]sourceLine, len(parts))
	for i, line := range parts {
		trimmed := strings.TrimSpace(line)
		lines[i] = sourceLine{
			text:    line,
			indent:  leadingSpaces(line),
			blank:   trimmed == "",
			comment: strings.HasPrefix(strings.TrimLeft(line, " \t\n\r\v\f"), "#"),
		}
	}
	return lines
}

func leadingSpaces(line string) int {
	n := 0
	for n < len(line) && line[n] == ' ' {
		n++
	}
	return n
}

func joinLines(lines []sourceLine) string {
	texts := make([]string, len(lines))
	for i, line := range lines {
		texts[i] = line.text
	}
	return strings.Join(texts, "\n")
}

// findTopLevelKey returns the index of the single top-level `key:` block-map
// line, or -1; a refused string names duplicates and flow-style values and
// reads on from the file name.
// `providers: {}` is an empty flow mapping: no user bytes to preserve, so it is
// reported as a recoverable rewrite to `key:` on its own line instead of a
// refusal, letting the caller unblock the patch by normalizing that one line.
func findTopLevelKey(lines []sourceLine, key string) (int, string, string) {
	pattern := topLevelKeyRe(key)
	index := -1
	for position, line := range lines {
		if line.indent != 0 || line.blank || line.comment || !pattern.MatchString(line.text) {
			continue
		}
		if index != -1 {
			return -1, "has more than one `" + key + "` section. Keep one, then try again.", ""
		}
		inline := strings.TrimSpace(line.text[len(key)+1:])
		if inline != "" && !strings.HasPrefix(inline, "#") {
			if inline == "{}" {
				return position, "", "{}"
			}
			return -1, "has `" + key + "` written on one line. Put `" + key + ":` on its own line with each provider indented below it, then try again.", ""
		}
		index = position
	}
	return index, "", ""
}

func topLevelKeyRe(key string) *regexp.Regexp {
	return regexp.MustCompile("^" + key + ":(?:\\s.*)?$")
}

// normalizeEmptyFlowContainer rewrites a bare `providers: {}` line into
// `providers:` (a block-map header with no children). It is the only byte
// change allowed on a refusal path, and only on the apply path: `{}` carries
// zero user data, so widening the line costs nothing, while any non-empty
// flow mapping stays a refusal, and rollback/read never touch it.
func normalizeEmptyFlowContainer(lines []sourceLine, providersIndex int) ([]sourceLine, int) {
	if providersIndex == -1 {
		return lines, providersIndex
	}
	normalized := make([]sourceLine, len(lines))
	copy(normalized, lines)
	normalized[providersIndex] = sourceLine{
		text:    "providers:",
		indent:  0,
		blank:   false,
		comment: false,
	}
	return normalized, providersIndex
}

// blockEnd returns the first line at or after `start` that a sibling or parent of the block would own.
func blockEnd(lines []sourceLine, start int) int {
	indent := lines[start].indent
	for k := start + 1; k < len(lines); k++ {
		line := lines[k]
		if !line.blank && !line.comment && line.indent <= indent {
			return k
		}
	}
	return len(lines)
}

func immediateIndent(lines []sourceLine, start int, end int) int {
	for k := start; k < end; k++ {
		line := lines[k]
		if !line.blank && !line.comment {
			return line.indent
		}
	}
	return -1
}

func createProvidersBlock(lines []sourceLine, renderBody func(indent int) string) YamlLeafPatch {
	block := append([]string{"providers:"}, strings.Split(renderBody(2), "\n")...)
	allBlank := true
	for _, line := range lines {
		if !line.blank {
			allBlank = false
			break
		}
	}
	if allBlank {
		return YamlLeafPatch{Kind: "written", Next: strings.Join(block, "\n") + "\n", Changed: true}
	}
	textLines := make([]string, len(lines))
	for i, line := range lines {
		textLines[i] = line.text
	}
	at := appendIndex(textLines)
	textLines = append(textLines[:at], append(append([]string{}, block...), textLines[at:]...)...)
	return YamlLeafPatch{Kind: "written", Next: strings.Join(textLines, "\n"), Changed: true}
}

// findLeaf locates the single `providerID:` leaf at childIndent inside the
// providers container, reporting flow-style and duplicate leaves as refusals.
func findLeaf(lines []sourceLine, providersIndex int, containerEnd int, childIndent int, providerID string) (start, end int, flow, duplicate bool) {
	pattern := topLevelKeyRe(providerID)
	found := -1
	for k := providersIndex + 1; k < containerEnd; k++ {
		line := lines[k]
		if line.blank || line.comment || line.indent != childIndent {
			continue
		}
		keyText := line.text[line.indent:]
		if !pattern.MatchString(keyText) {
			continue
		}
		if found != -1 {
			return -1, -1, false, true
		}
		found = k
		inline := strings.TrimSpace(keyText[len(providerID)+1:])
		if inline != "" && !strings.HasPrefix(inline, "#") {
			return -1, -1, true, false
		}
	}
	if found == -1 {
		return -1, -1, false, false
	}
	end = blockEnd(lines, found)
	if end > containerEnd {
		end = containerEnd
	}
	for end > found+1 && (lines[end-1].blank || lines[end-1].comment) {
		end--
	}
	return found, end, false, false
}

func leafText(lines []sourceLine, start int, end int) string {
	return joinLines(lines[start:end])
}

func insertLeaf(context patchContext, providerID, fileLabel string, renderBody func(indent int) string) YamlLeafPatch {
	if context.providersIndex == -1 {
		return createProvidersBlock(context.lines, renderBody)
	}
	childIndent := context.childIndent
	if childIndent == -1 {
		childIndent = context.lines[context.providersIndex].indent + 2
	}
	rendered := strings.Split(renderBody(childIndent), "\n")
	textLines := make([]string, len(context.lines))
	for i, line := range context.lines {
		textLines[i] = line.text
	}
	insertAt := containerAppendIndex(context.lines, context.providersIndex, context.containerEnd)
	textLines = append(textLines[:insertAt], append(append([]string{}, rendered...), textLines[insertAt:]...)...)
	return YamlLeafPatch{Kind: "written", Next: strings.Join(textLines, "\n"), Changed: true}
}
func containerAppendIndex(lines []sourceLine, providersIndex int, containerEnd int) int {
	index := containerEnd
	for index > providersIndex+1 && (lines[index-1].blank || lines[index-1].comment) {
		index--
	}
	return index
}

func appendIndex(textLines []string) int {
	index := len(textLines)
	for index > 0 && strings.TrimSpace(textLines[index-1]) == "" {
		index--
	}
	return index
}

func containerEmpty(lines []sourceLine, providersIndex int, childIndent int) bool {
	for k := providersIndex + 1; k < len(lines); k++ {
		line := lines[k]
		if line.blank || line.comment {
			continue
		}
		if line.indent < childIndent {
			break
		}
		return false
	}
	return true
}

func editedRefusal(providerID string) string {
	return "prism: " + providerID + " leaf in models.yml was edited outside prism; apply left it untouched, rollback removes our leaf only"
}
