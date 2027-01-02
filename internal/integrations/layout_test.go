package integrations

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type layoutClient struct {
	module Module
	dir    string
	config string
	// files are the user's files before Prism touches them.
	files map[string]string
}

func layoutClients(t *testing.T, layout *Layout) map[ID]*layoutClient {
	t.Helper()
	models := func() []Model {
		return []Model{{ID: "edge/fast", Name: "edge/fast"}, {ID: "gw/big", Name: "gw/big", ContextWindow: 100000}, {ID: "openai/own", Name: "openai/own"}}
	}
	src := func() Layout { return *layout }
	clients := map[ID]*layoutClient{
		Omp: {config: "models.yml", files: map[string]string{
			"models.yml":  "providers:\n  mine:\n    baseUrl: http://mine/v1\n    api: openai-completions\n    apiKey: k\n    models:\n      - id: a\n",
			"config.yml":  "modelRoles:\n  default: prism/gw/big:high # main\n  smol: \"prism/edge/fast\"\n  other: prism/absent/x\n  own: mine/a\ntask:\n  agentModelOverrides:\n    scout: prism/openai/own\nretry:\n  fallbackChains:\n    prism/gw/big:\n      - prism/edge/fast\n      - web/kagi\nskills:\n  - prism/gw/notes\n",
			"agents/a.md": "---\nname: a\nmodel: prism/edge/fast, prism/gw/big:low\n---\nCall model: prism/edge/fast by hand.\n",
		}},
		Opencode: {config: "opencode.json", files: map[string]string{
			"opencode.json": "{\n  // mine\n  \"model\": \"prism/gw/big\",\n  \"small_model\": \"prism/edge/fast#high\",\n  \"agent\": {\n    \"plan\": { \"model\": \"prism/openai/own\" }\n  },\n  \"provider\": {\n    \"mine\": { \"name\": \"mine\" }\n  }\n}\n",
			"agent/r.md":    "---\nmodel: prism/gw/big\n---\nbody\n",
		}},
		Pi: {config: "models.json", files: map[string]string{
			"models.json":   "{\n  \"providers\": {\n    \"mine\": { \"baseUrl\": \"http://mine\" }\n  }\n}\n",
			"settings.json": "{\n  \"defaultProvider\": \"prism\",\n  \"defaultModel\": \"gw/big\",\n  \"enabledModels\": [\"mine/*\", \"prism/*/*\"]\n}\n",
		}},
		Hermes: {config: "config.yaml", files: map[string]string{
			"config.yaml": "model:\n  default: gw/big\n  provider: prism\nfallback_providers:\n  - provider: prism\n    model: edge/fast\n  - model: a\n    provider: mine\nproviders:\n  mine:\n    api: http://mine/v1\n",
		}},
	}
	for id, c := range clients {
		c.dir = t.TempDir()
		for name, text := range c.files {
			c.write(t, name, text)
		}
		path := filepath.Join(c.dir, c.config)
		switch id {
		case Omp:
			c.module = NewOmp(OmpOptions{Port: 10200, ModelsSource: models, LayoutSource: src, AgentDir: c.dir})
		case Opencode:
			c.module = NewOpencode(OpencodeOptions{Port: 10200, ModelsSource: models, LayoutSource: src, ConfigPath: path})
		case Pi:
			c.module = NewPi(PiOptions{Port: 10200, ModelsSource: models, LayoutSource: src, ConfigPath: path})
		case Hermes:
			c.module = NewHermes(HermesOptions{Port: 10200, ModelsSource: models, LayoutSource: src, ConfigPath: path})
		}
	}
	return clients
}

func (c *layoutClient) write(t *testing.T, name, text string) {
	t.Helper()
	path := filepath.Join(c.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (c *layoutClient) read(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(c.dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func (c *layoutClient) snapshot(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for name := range c.files {
		out[name] = c.read(t, name)
	}
	return out
}

func (c *layoutClient) mustApply(t *testing.T) {
	t.Helper()
	if result := c.module.Apply(); !result.OK {
		t.Fatalf("apply: %s", result.Reason)
	}
	if status := c.module.Status(); !status.Managed || status.Blocked || status.Conflict != "" || status.Drift {
		t.Fatalf("status after apply: %+v", status)
	}
}

func splitLayout() Layout {
	return Layout{Split: true, Providers: []LayoutProvider{
		{ID: "edge", Models: []Model{{ID: "fast", Name: "fast"}}},
		{ID: "gw", Models: []Model{{ID: "big", Name: "big", ContextWindow: 100000}}},
		{ID: "openai", Models: []Model{{ID: "own", Name: "own"}}},
	}}
}

func directLayout() Layout {
	layout := splitLayout()
	for i := range layout.Providers {
		p := &layout.Providers[i]
		p.Upstream = &Upstream{BaseURL: "https://" + p.ID + ".example/v1", APIKey: "sk-" + p.ID, API: apiChat}
		for k := range p.Models {
			p.Models[k].API = apiChat
		}
	}
	layout.Providers[1].Models[0].ID = "vendor/big-1"
	return layout
}

// besideLayout moves only gw out of the shared provider.
func besideLayout() Layout {
	layout := directLayout()
	layout.Shared = true
	layout.Providers = layout.Providers[1:2]
	return layout
}

func canonical(text string) string {
	if root, err := parseJSONObject(text); err == nil && root != nil {
		return jsonComparable(text, root)
	}
	return text
}

// sameLines compares files whose provider blocks may stand in another order.
func sameLines(a, b string) bool {
	return slices.Equal(slices.Sorted(strings.Lines(a)), slices.Sorted(strings.Lines(b)))
}

// Every switch between the layouts must land on the same files, whatever
// layout came before, and the shared layout must return the user's own names.
func TestLayoutSwitchesBothWays(t *testing.T) {
	layout := Layout{}
	for id, c := range layoutClients(t, &layout) {
		t.Run(string(id), func(t *testing.T) {
			layouts := []Layout{{}, splitLayout(), directLayout(), besideLayout()}
			want := make([]map[string]string, len(layouts))
			reordered := false
			for _, i := range []int{0, 1, 0, 2, 0, 1, 2, 1, 1, 0, 2, 2, 0, 3, 0, 3, 3, 1, 3, 2, 3, 0} {
				layout = layouts[i]
				c.mustApply(t)
				// A provider that left the shared one alone keeps its place, and
				// the ones that follow it out are written after it.
				reordered = i != 0 && (reordered || i == 3)
				got := c.snapshot(t)
				if want[i] == nil {
					want[i] = got
					continue
				}
				for name := range got {
					// Merging a user edit into JSON may place a block differently.
					if canonical(got[name]) != canonical(want[i][name]) && !(reordered && sameLines(got[name], want[i][name])) {
						t.Fatalf("layout %d wrote a different %s:\n%s\nwant:\n%s", i, name, got[name], want[i][name])
					}
				}
			}
			for name, text := range want[1] {
				if strings.Contains(text, "providers/gw/v1") && strings.Contains(text, "\"prism\"") {
					t.Fatalf("%s keeps the shared provider beside the separate ones:\n%s", name, text)
				}
			}
			layout = layouts[2]
			c.mustApply(t)
			if result := c.module.Rollback(); !result.OK {
				t.Fatalf("rollback: %s", result.Reason)
			}
			for name, text := range c.files {
				if got := c.read(t, name); canonical(got) != canonical(text) {
					t.Fatalf("rollback left a different %s:\n%s\nwant:\n%s", name, got, text)
				}
			}
			if entries, _ := filepath.Glob(filepath.Join(c.dir, ".*prism-providers.json")); len(entries) != 0 {
				t.Fatalf("rollback left %v", entries)
			}
		})
	}
}

func TestLayoutTranslatesModelSelections(t *testing.T) {
	layout := splitLayout()
	clients := layoutClients(t, &layout)
	for _, c := range clients {
		c.mustApply(t)
	}
	want := map[ID]map[string][]string{
		Omp: {
			"config.yml":  {"default: gw/big:high # main", "smol: \"edge/fast\"", "other: prism/absent/x", "own: mine/a", "scout: prism-openai/own", "    gw/big:\n      - edge/fast\n      - web/kagi", "skills:\n  - prism/gw/notes"},
			"agents/a.md": {"model: edge/fast, gw/big:low", "Call model: prism/edge/fast by hand."},
		},
		Opencode: {
			"opencode.json": {`"model": "gw/big"`, `"small_model": "edge/fast#high"`, `"plan": { "model": "prism-openai/own" }`, "// mine"},
			"agent/r.md":    {"model: gw/big"},
		},
		Pi:     {"settings.json": {`"defaultProvider": "gw"`, `"defaultModel": "big"`, `["mine/*", "edge/**", "gw/**", "prism-openai/**"]`}},
		Hermes: {"config.yaml": {"default: big\n  provider: gw", "- provider: edge\n    model: fast", "- model: a\n    provider: mine"}},
	}
	check := func(want map[ID]map[string][]string) {
		t.Helper()
		for id, files := range want {
			for name, parts := range files {
				text := clients[id].read(t, name)
				for _, part := range parts {
					if !strings.Contains(text, part) {
						t.Errorf("%s %s lacks %q:\n%s", id, name, part, text)
					}
				}
			}
		}
	}
	check(want)
	layout = directLayout()
	for _, c := range clients {
		c.mustApply(t)
	}
	check(map[ID]map[string][]string{
		Omp:      {"config.yml": {"default: gw/vendor/big-1:high # main"}, "models.yml": {"baseUrl: https://gw.example/v1", "apiKey: sk-gw"}},
		Opencode: {"opencode.json": {`"model": "gw/vendor/big-1"`, `"baseURL": "https://gw.example/v1"`}},
		Pi:       {"settings.json": {`"defaultModel": "vendor/big-1"`}, "models.json": {`"baseUrl": "https://gw.example/v1"`}},
		Hermes:   {"config.yaml": {"default: vendor/big-1\n  provider: gw", "api: https://gw.example/v1"}},
	})
}

// A single direct provider leaves the shared one, which keeps the rest.
func TestLayoutMovesOneProviderOut(t *testing.T) {
	layout := besideLayout()
	clients := layoutClients(t, &layout)
	want := map[ID]map[string][]string{
		Omp:      {"config.yml": {"default: gw/vendor/big-1:high # main", "smol: \"prism/edge/fast\""}, "models.yml": {"  prism:\n", "id: edge/fast", "  gw:\n", "baseUrl: https://gw.example/v1"}},
		Opencode: {"opencode.json": {`"model": "gw/vendor/big-1"`, `"small_model": "prism/edge/fast#high"`, `"baseURL": "https://gw.example/v1"`, `"edge/fast"`}},
		Pi:       {"settings.json": {`"defaultProvider": "gw"`, `["mine/*", "prism/*/*", "gw/**"]`}, "models.json": {`"prism"`, `"edge/fast"`}},
		Hermes:   {"config.yaml": {"default: vendor/big-1\n  provider: gw", "- provider: prism\n    model: edge/fast"}},
	}
	for id, c := range clients {
		c.mustApply(t)
		for name, parts := range want[id] {
			text := c.read(t, name)
			for _, part := range parts {
				if !strings.Contains(text, part) {
					t.Errorf("%s %s lacks %q:\n%s", id, name, part, text)
				}
			}
		}
		// omp shows the direct provider's own model under that name.
		if text := strings.ReplaceAll(c.read(t, c.config), "name: gw/big", ""); strings.Contains(text, "gw/big") {
			t.Errorf("%s still lists the direct provider's model under the shared one:\n%s", id, text)
		}
	}
	// A pattern the user removed stays removed.
	pi := clients[Pi]
	pi.write(t, "settings.json", strings.Replace(pi.read(t, "settings.json"), `, "gw/**"`, "", 1))
	pi.mustApply(t)
	if text := pi.read(t, "settings.json"); strings.Contains(text, "gw/**") {
		t.Errorf("the next pass brought the pattern back:\n%s", text)
	}
}

// The user's edits made while the providers are separate survive the way back,
// and a model picked under a separate name returns to its shared one.
func TestLayoutKeepsEditsMadeBetweenSwitches(t *testing.T) {
	layout := splitLayout()
	clients := layoutClients(t, &layout)
	edits := map[ID]struct{ file, from, to, want string }{
		Omp:      {"config.yml", "default: gw/big:high", "default: edge/fast:low", "default: prism/edge/fast:low"},
		Opencode: {"opencode.json", `"model": "gw/big"`, `"model": "edge/fast"`, `"model": "prism/edge/fast"`},
		Pi:       {"settings.json", `"defaultProvider": "gw"`, `"defaultProvider": "edge"`, `"defaultProvider": "prism"`},
		Hermes:   {"config.yaml", "default: big\n  provider: gw", "default: fast\n  provider: edge", "default: edge/fast\n  provider: prism"},
	}
	for id, c := range clients {
		c.mustApply(t)
		e := edits[id]
		text := c.read(t, e.file)
		if !strings.Contains(text, e.from) {
			t.Fatalf("%s %s lacks %q:\n%s", id, e.file, e.from, text)
		}
		c.write(t, e.file, strings.Replace(text, e.from, e.to, 1))
		config := c.read(t, c.config)
		c.write(t, c.config, strings.Replace(config, "http://mine", "http://moved", 1))
	}
	layout = Layout{}
	for id, c := range clients {
		c.mustApply(t)
		if text := c.read(t, edits[id].file); !strings.Contains(text, edits[id].want) {
			t.Errorf("%s %s lacks %q:\n%s", id, edits[id].file, edits[id].want, text)
		}
		if text := c.read(t, c.config); id != Opencode && !strings.Contains(text, "http://moved") {
			t.Errorf("%s lost the user's provider edit:\n%s", id, text)
		}
	}
}

func TestLayoutLeavesTheUsersProviderAlone(t *testing.T) {
	layout := splitLayout()
	c := layoutClients(t, &layout)[Omp]
	c.write(t, "models.yml", "providers:\n  gw:\n    baseUrl: http://own/v1\n")
	c.mustApply(t)
	text := c.read(t, "models.yml")
	if !strings.Contains(text, "  gw:\n    baseUrl: http://own/v1\n") || !strings.Contains(text, "  prism-gw:\n") {
		t.Fatalf("models.yml:\n%s", text)
	}
	if config := c.read(t, "config.yml"); !strings.Contains(config, "default: prism-gw/big:high") {
		t.Fatalf("config.yml:\n%s", config)
	}
}

func TestLayoutFollowsProviderChanges(t *testing.T) {
	layout := splitLayout()
	for id, c := range layoutClients(t, &layout) {
		layout = splitLayout()
		c.mustApply(t)
		layout.Providers[1].ID = "hub"
		layout.Renames = map[string]string{"gw": "hub"}
		c.mustApply(t)
		var all strings.Builder
		for _, text := range c.snapshot(t) {
			all.WriteString(text)
		}
		if strings.Contains(all.String(), "providers/gw/v1") || !strings.Contains(all.String(), "providers/hub/v1") {
			t.Errorf("%s keeps the old provider:\n%s", id, all.String())
		}
		if id == Omp && !strings.Contains(all.String(), "default: hub/big:high") {
			t.Errorf("the default model did not follow the rename:\n%s", all.String())
		}
		// A provider switched off gives its selections back to the shared name.
		layout.Providers = layout.Providers[:1]
		layout.Renames = nil
		c.mustApply(t)
		if id == Omp && !strings.Contains(c.read(t, "config.yml"), "default: prism/hub/big:high") {
			t.Errorf("config.yml:\n%s", c.read(t, "config.yml"))
		}
	}
}

// A pass that stopped after the config and before the selections is finished
// by the next one.
func TestLayoutResumesAfterCrash(t *testing.T) {
	layout := Layout{}
	c := layoutClients(t, &layout)[Omp]
	c.mustApply(t)
	shared := c.snapshot(t)
	layout = splitLayout()
	c.mustApply(t)
	split := c.snapshot(t)
	c.write(t, "config.yml", shared["config.yml"])
	c.mustApply(t)
	if got := c.read(t, "config.yml"); got != split["config.yml"] {
		t.Fatalf("config.yml:\n%s", got)
	}
}

func TestUnsplitClientsKeepTheirSelections(t *testing.T) {
	layout := Layout{}
	for id, c := range layoutClients(t, &layout) {
		c.mustApply(t)
		for name, text := range c.files {
			if name != c.config && c.read(t, name) != text {
				t.Errorf("%s changed %s without a layout flag", id, name)
			}
		}
	}
}

func TestDirectOmpMessagesProviderSkipsStrictTools(t *testing.T) {
	layout := directLayout()
	p := &layout.Providers[0]
	p.Upstream.API = apiMessages
	p.Models[0].API = apiMessages
	c := layoutClients(t, &layout)[Omp]
	c.mustApply(t)
	leaf := func(name string) string {
		scan, _ := scanProviderLeaf(c.read(t, "models.yml"), name, "models.yml", false)
		return leafText(scan.lines, scan.leafStart, scan.leafEnd)
	}
	if !strings.Contains(leaf("edge"), "disableStrictTools: true") || strings.Contains(leaf("gw"), "disableStrictTools") {
		t.Fatalf("models.yml:\n%s", c.read(t, "models.yml"))
	}
}
