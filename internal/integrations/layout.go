package integrations

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// The request APIs a client config names. The daemon serves the first one for
// every model; the others describe an upstream the client calls itself.
const (
	apiChat      = "openai-completions"
	apiResponses = "openai-responses"
	apiMessages  = "anthropic-messages"
	apiGoogle    = "google-generative-ai"
)

const sharedProvider = "prism"

// Layout says how a client config presents the daemon's providers. The zero
// value is one shared provider, prism, that carries every model.
type Layout struct {
	// Split writes one client provider per entry of Providers instead of the
	// shared one.
	Split bool
	// Shared keeps the shared provider next to the split ones. It carries the
	// models of every provider that Providers leaves out.
	Shared    bool
	Providers []LayoutProvider
	// Renames maps the former id of a renamed provider to its current one.
	Renames map[string]string
}

// sharedModels drops the models that providers of their own carry from the
// ones the shared provider lists.
func (l Layout) sharedModels(models []Model) []Model {
	if !l.Shared {
		return models
	}
	return slices.DeleteFunc(slices.Clone(models), func(m Model) bool {
		id, _, _ := strings.Cut(m.Name, "/")
		return slices.ContainsFunc(l.Providers, func(p LayoutProvider) bool { return p.ID == id })
	})
}

// LayoutProvider is one provider of a split layout. The model ids carry no
// provider prefix. A model whose ID differs from its Name is requested from
// the upstream as ID and known to the shared layout as Name.
type LayoutProvider struct {
	ID     string
	Models []Model
	Images []Model
	// Upstream is set when the client calls the provider itself; nil sends
	// the requests through the daemon.
	Upstream *Upstream
}

// Upstream is what a client needs to call a provider without the daemon.
type Upstream struct {
	BaseURL string
	APIKey  string
	API     string
}

func (p LayoutProvider) baseURL(port int) string {
	if p.Upstream != nil {
		return p.Upstream.BaseURL
	}
	return "http://127.0.0.1:" + strconv.Itoa(port) + ScopedPathPrefix + p.ID + "/v1"
}

func layoutFrom(src func() Layout) Layout {
	if src == nil {
		return Layout{}
	}
	return src()
}

// ScopedPathPrefix starts the daemon routes that serve a single provider:
// /providers/<id>/v1/... takes model names without the provider prefix.
const ScopedPathPrefix = "/providers/"

func (p LayoutProvider) spec(port int) OmpProviderSpec {
	spec := OmpProviderSpec{BaseURL: p.baseURL(port), API: apiChat, APIKey: prismApiKey, Models: p.Models, ImageModels: p.Images}
	if p.Upstream != nil {
		spec.API = p.Upstream.API
		spec.APIKey = p.Upstream.APIKey
		spec.Direct = true
	}
	return spec
}

// throughDaemon is p served by the daemon, under the names it routes.
func (p LayoutProvider) throughDaemon() LayoutProvider {
	p.Upstream = nil
	p.Models = slices.Clone(p.Models)
	for i := range p.Models {
		m := &p.Models[i]
		m.ID = m.Name
		m.ThinkingBudget = false
		if m.API != apiMessages && !(m.API == apiResponses && m.VideoInput) {
			m.API = ""
		}
	}
	p.Images = slices.Clone(p.Images)
	for i := range p.Images {
		p.Images[i].ID = p.Images[i].Name
	}
	return p
}

// renamedModels maps the shared name of each model the client requests under
// another id to that id.
func (p LayoutProvider) renamedModels() map[string]string {
	var out map[string]string
	for _, models := range [][]Model{p.Models, p.Images} {
		for _, m := range models {
			if m.Name == m.ID {
				continue
			}
			if out == nil {
				out = map[string]string{}
			}
			out[m.Name] = m.ID
		}
	}
	return out
}

//go:embed reserved_providers.txt
var reservedProvidersText string

// reservedProviders holds the provider ids the clients ship. A provider
// written under one of them would merge with the client's own.
var reservedProviders = func() map[string]bool {
	out := map[string]bool{}
	for _, id := range strings.Fields(reservedProvidersText) {
		out[id] = true
	}
	return out
}()

// layoutState records the client providers a split layout wrote, by client
// name. It proves which providers are ours to replace or remove, and maps a
// model selection back to the shared layout.
type layoutState struct {
	Version   int                    `json:"version"`
	Providers map[string]layoutEntry `json:"providers"`
	// Shared tells that the shared provider stayed next to Providers.
	Shared bool `json:"shared,omitempty"`
	// AllModels is the pattern that selected every shared model before the
	// split replaced it with one pattern per provider.
	AllModels string `json:"allModels,omitempty"`
}

type layoutEntry struct {
	ID     string            `json:"id"`
	Models map[string]string `json:"models,omitempty"`
}

func layoutStatePath(path string) string {
	return filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".prism-providers.json")
}

func loadLayoutState(io FileIO, path string) (layoutState, error) {
	file := layoutStatePath(path)
	raw, present, err := io.ReadText(file)
	if err != nil || !present {
		return layoutState{}, err
	}
	var state layoutState
	if err := json.Unmarshal([]byte(raw), &state); err != nil || state.Version != 1 {
		return layoutState{}, fmt.Errorf("provider record at %s is not readable", file)
	}
	return state, nil
}

func saveLayoutState(io FileIO, path string, state layoutState) error {
	file := layoutStatePath(path)
	if len(state.Providers) == 0 {
		return io.RemoveDurable(file)
	}
	state.Version = 1
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	text := string(raw) + "\n"
	if current, present, err := io.ReadText(file); err == nil && present && current == text {
		return nil
	}
	return AtomicWrite(io, file, text)
}

// planLayout names every provider of layout in a config whose providers are
// taken. A provider keeps its id unless the user or the client already has a
// provider under it.
func planLayout(state layoutState, layout Layout, taken []string) layoutState {
	next := layoutState{Providers: map[string]layoutEntry{}, AllModels: state.AllModels}
	if !layout.Split {
		return next
	}
	next.Shared = layout.Shared
	foreign := map[string]bool{}
	for _, name := range taken {
		if _, ours := state.Providers[name]; !ours {
			foreign[name] = true
		}
	}
	for _, p := range layout.Providers {
		name := p.ID
		for n := 1; ; n++ {
			if _, used := next.Providers[name]; !used && !foreign[name] && !reservedProviders[name] {
				break
			}
			name = sharedProvider + "-" + p.ID
			if n > 1 {
				name += "-" + strconv.Itoa(n)
			}
		}
		next.Providers[name] = layoutEntry{ID: p.ID, Models: p.renamedModels()}
	}
	return next
}

// providerConfig is a client config that keeps its providers under named
// entries, and the files where the client selects models by provider name.
type providerConfig struct {
	io    FileIO
	path  string
	scope string
	// providers lists the provider names the config declares.
	providers func(text string) ([]string, string)
	// prepare adapts a provider to what the client can call; nil keeps it.
	prepare func(LayoutProvider) LayoutProvider
	upsert  func(text, name string, p LayoutProvider) ConfigTransform
	remove  func(text, name string) ConfigTransform
	// endpoint reads the address one provider of the config points at.
	endpoint func(text, name string) *string
	refs     func() ([]refFile, error)
}

func (c providerConfig) refuse(err error) WriteOutcome {
	return WriteOutcome{Kind: OutcomeRefused, Reason: failureReason(c.scope, err)}
}

// write runs a journaled config write. force takes over a conflicting journal.
func (c providerConfig) write(transform func(string) ConfigTransform, force, crash bool) WriteOutcome {
	if force {
		if err := inspectJournal(c.io, c.path, nil); err != nil {
			refusal := recoveryRefusal(c.scope, err)
			if refusal.Conflict != ConflictJournal {
				return refusal
			}
			outcome, err := recoverRestorationUnlocked(c.io, c.path, nil, nil, transform, nil, false)
			return withRecoveryBackups(outcome, outcome, c.scope, err)
		}
	}
	outcome, err := applyRestorationUnlocked(c.io, c.path, transform, nil, crash, nil)
	if err != nil {
		return recoveryRefusal(c.scope, err)
	}
	return outcome
}

// restore runs a journaled rollback. force drops a conflicting journal and
// removes only what transform removes.
func (c providerConfig) restore(transform func(string) ConfigTransform, force bool) WriteOutcome {
	if force {
		if err := inspectJournal(c.io, c.path, nil); err != nil {
			refusal := recoveryRefusal(c.scope, err)
			if refusal.Conflict != ConflictJournal {
				return refusal
			}
			outcome, err := recoverRestorationUnlocked(c.io, c.path, nil, nil, transform, nil, true)
			return withRecoveryBackups(outcome, outcome, c.scope, err)
		}
	}
	outcome, err := rollbackRestorationUnlocked(c.io, c.path, transform)
	if err != nil {
		return recoveryRefusal(c.scope, err)
	}
	return outcome
}

// apply writes layout to the config; shared is the transform of the shared
// layout. The caller holds the mutation lock of the config.
func (c providerConfig) apply(layout Layout, shared func(string) ConfigTransform, force, crash bool) WriteOutcome {
	state, err := loadLayoutState(c.io, c.path)
	if err != nil {
		return c.refuse(err)
	}
	if !layout.Split && len(state.Providers) == 0 {
		return c.write(shared, force, crash)
	}
	if layout.Split && len(layout.Providers) == 0 {
		return c.refuse(fmt.Errorf("no enabled provider has models"))
	}
	if c.prepare != nil {
		prepared := make([]LayoutProvider, len(layout.Providers))
		for i, p := range layout.Providers {
			prepared[i] = c.prepare(p)
		}
		layout.Providers = prepared
	}
	text, _, err := c.io.ReadText(c.path)
	if err != nil {
		return c.refuse(err)
	}
	taken, reason := c.providers(ApplyEol(text, EolLF))
	if reason != "" {
		return WriteOutcome{Kind: OutcomeRefused, Reason: reason}
	}
	next := planLayout(state, layout, taken)
	transform := func(current string) ConfigTransform {
		return c.transform(current, state, next, layout, shared)
	}
	return c.move(state, next, layout.Renames, func() WriteOutcome { return c.write(transform, force, crash) })
}

// rollback removes the client providers and returns model selections to the
// shared names. The caller holds the mutation lock of the config.
func (c providerConfig) rollback(shared func(string) ConfigTransform, force bool) WriteOutcome {
	state, err := loadLayoutState(c.io, c.path)
	if err != nil {
		return c.refuse(err)
	}
	if len(state.Providers) == 0 {
		return c.restore(shared, force)
	}
	transform := func(current string) ConfigTransform {
		return c.transform(current, state, layoutState{}, Layout{}, shared)
	}
	return c.move(state, layoutState{}, nil, func() WriteOutcome { return c.restore(transform, force) })
}

// move runs write between two provider records and points the client's model
// selections at the new names. The record on disk covers both sides while the
// files change, so a pass that stopped halfway is completed by the next one.
func (c providerConfig) move(state, next layoutState, renames map[string]string, write func() WriteOutcome) WriteOutcome {
	both := layoutState{Providers: maps.Clone(state.Providers), Shared: state.Shared, AllModels: state.AllModels}
	if both.Providers == nil {
		both.Providers = map[string]layoutEntry{}
	}
	maps.Copy(both.Providers, next.Providers)
	if err := saveLayoutState(c.io, c.path, both); err != nil {
		return c.refuse(err)
	}
	outcome := write()
	if !outcomeOK(outcome) {
		if err := saveLayoutState(c.io, c.path, state); err != nil {
			outcome.Reason += "; " + err.Error()
		}
		return outcome
	}
	names := newRefNames(state, next, renames)
	files, err := c.refs()
	if err != nil {
		return c.refuse(err)
	}
	for _, f := range files {
		changed, err := rewriteRefFile(c.io, f, names)
		if err != nil {
			return c.refuse(fmt.Errorf("model selection in %s: %w", f.path, err))
		}
		if changed && outcome.Kind == OutcomeUnchanged {
			outcome.Kind = OutcomeWritten
		}
	}
	next.AllModels = names.allModels
	if err := saveLayoutState(c.io, c.path, next); err != nil {
		return c.refuse(err)
	}
	return outcome
}

func (c providerConfig) transform(current string, state, next layoutState, layout Layout, shared func(string) ConfigTransform) ConfigTransform {
	text := current
	step := func(t ConfigTransform) bool {
		if t.Refused != "" {
			return false
		}
		text = t.Next
		return true
	}
	// The new providers go in before the old ones leave, so the block that
	// holds them keeps its place in the file.
	if layout.Split {
		byID := make(map[string]LayoutProvider, len(layout.Providers))
		for _, p := range layout.Providers {
			byID[p.ID] = p
		}
		for _, name := range slices.Sorted(maps.Keys(next.Providers)) {
			if t := c.upsert(text, name, byID[next.Providers[name].ID]); !step(t) {
				return t
			}
		}
		if !layout.Shared {
			if t := c.remove(text, sharedProvider); !step(t) {
				return t
			}
		}
	}
	if !layout.Split || layout.Shared {
		if t := shared(text); !step(t) {
			return t
		}
	}
	for _, name := range slices.Sorted(maps.Keys(state.Providers)) {
		if _, stays := next.Providers[name]; stays {
			continue
		}
		if t := c.remove(text, name); !step(t) {
			return t
		}
	}
	return nextTransform(text, text != current)
}

// managed reads the split providers of a config. ok is false when the config
// has none and the shared provider decides the status.
func (c providerConfig) managed(text string) (read ManagedRead, ok bool) {
	state, err := loadLayoutState(c.io, c.path)
	if err != nil {
		return ManagedRead{Kind: ManagedUnsupported, Reason: failureReason("status read", err)}, true
	}
	if len(state.Providers) == 0 {
		return ManagedRead{}, false
	}
	present, reason := c.providers(ApplyEol(text, EolLF))
	if reason != "" {
		return ManagedRead{Kind: ManagedUnsupported, Reason: reason}, true
	}
	read.Kind = ManagedAbsent
	for _, name := range slices.Sorted(maps.Keys(state.Providers)) {
		if !slices.Contains(present, name) {
			continue
		}
		read.Kind = ManagedPresent
		endpoint := c.endpoint(text, name)
		if endpoint == nil {
			continue
		}
		scoped := ScopedPathPrefix + state.Providers[name].ID + "/v1"
		if root, through := strings.CutSuffix(*endpoint, scoped); through {
			shared := root + "/v1"
			read.Endpoint = &shared
			break
		}
	}
	if state.Shared && read.Endpoint == nil && slices.Contains(present, sharedProvider) {
		read.Kind = ManagedPresent
		read.Endpoint = c.endpoint(text, sharedProvider)
	}
	return read, read.Kind == ManagedPresent
}

func fromYamlPatch(p YamlLeafPatch) ConfigTransform {
	if p.Kind == "written" {
		return nextTransform(p.Next, p.Changed)
	}
	return refusedTransform(p.Reason)
}

func fromJSONPatch(p JSONPatch) ConfigTransform {
	if p.Kind == "written" {
		return nextTransform(p.Next, p.Changed)
	}
	return refusedTransform(p.Reason)
}
