package daemon

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/deLiseLINO/prism/internal/account"
	"github.com/deLiseLINO/prism/internal/config"
	"github.com/deLiseLINO/prism/internal/integrations"
	"github.com/deLiseLINO/prism/internal/quota"
)

func boolPtr(v bool) *bool { return &v }

func TestCatalogExcludesDisabledProvidersAndModels(t *testing.T) {
	mgr, err := config.Open(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatalf("open config: %v", err)
	}
	doc := config.Document{
		Version: config.SchemaVersion,
		Providers: map[string]config.Provider{
			"p1": {Wire: config.WireCodex, Models: []string{"m1", "m2"}, DisabledModels: []string{"m2"}},
			"p2": {Wire: config.WireCodex, Models: []string{"m3"}, Enabled: boolPtr(false)},
			"p3": {Wire: config.WireCodex, Models: []string{"m4"}},
		},
	}
	if _, err := mgr.Update(doc, 0); err != nil {
		t.Fatalf("update config: %v", err)
	}
	models, err := catalog{cfg: mgr}.Models(context.Background())
	if err != nil {
		t.Fatalf("catalog models: %v", err)
	}
	got := map[string]bool{}
	for _, m := range models {
		got[string(m.ID)] = true
	}
	want := map[string]bool{"p1/m1": true, "p3/m4": true}
	for id := range want {
		if !got[id] {
			t.Errorf("enabled model %q missing from catalog", id)
		}
	}
	for id := range got {
		if !want[id] {
			t.Errorf("disabled target %q listed in catalog", id)
		}
	}
}

func TestChatModelSourcesExcludeImageGenerationModels(t *testing.T) {
	mgr, err := config.Open(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatalf("open config: %v", err)
	}
	doc := config.Document{
		Version: config.SchemaVersion,
		Providers: map[string]config.Provider{
			"gw": {
				Wire:           config.WireOpenAIChat,
				BaseURL:        "http://gw.example/v1",
				Models:         []string{"chat-a", "img-model-a", "img-model-b", "img-model-off"},
				DisabledModels: []string{"img-model-off"},
				Discovered: map[string]config.DiscoveredFacts{
					"img-model-a":   {Kind: config.ModelKindImage},
					"img-model-b":   {Kind: config.ModelKindImage},
					"img-model-off": {Kind: config.ModelKindImage},
				},
			},
		},
	}
	if _, err := mgr.Update(doc, 0); err != nil {
		t.Fatalf("update config: %v", err)
	}
	models, err := catalog{cfg: mgr}.Models(context.Background())
	if err != nil {
		t.Fatalf("catalog models: %v", err)
	}
	if len(models) != 1 || models[0].ID != "gw/chat-a" {
		t.Fatalf("catalog = %+v, want only gw/chat-a", models)
	}
	integrated := integrationModels(mgr)()
	if len(integrated) != 1 || integrated[0].ID != "gw/chat-a" {
		t.Fatalf("integration models = %+v, want only gw/chat-a", integrated)
	}
	images := integrationImageModels(mgr)()
	want := []integrations.Model{{ID: "gw/img-model-a", Name: "gw/img-model-a"}, {ID: "gw/img-model-b", Name: "gw/img-model-b"}}
	if !reflect.DeepEqual(images, want) {
		t.Fatalf("image integration models = %+v, want %+v", images, want)
	}
}

func TestOnlyOmpAndOpencodeIntegrationsPublishImageModels(t *testing.T) {
	home := t.TempDir()
	chat := func() []integrations.Model { return []integrations.Model{{ID: "gw/chat-a", Name: "gw/chat-a"}} }
	images := func() []integrations.Model { return []integrations.Model{{ID: "gw/img-model-a", Name: "gw/img-model-a"}} }
	registry, _, err := newIntegrationRegistry(4101, integrations.Env{}, home, chat, images, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range integrations.IDs {
		if result := registry.Apply(id); !result.OK {
			t.Fatalf("apply %s: %+v", id, result)
		}
	}
	written := map[string]bool{}
	err = filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(body), "gw/chat-a") {
			written[path] = strings.Contains(string(body), "img-model-a")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ompModels := filepath.Join(home, ".omp", "agent", "models.yml")
	if !written[ompModels] {
		t.Fatalf("omp models.yml lacks the image model; written files: %v", written)
	}
	opencodeConfig := filepath.Join(home, ".config", "opencode", "opencode.json")
	if !written[opencodeConfig] {
		t.Fatalf("opencode.json lacks the image model; written files: %v", written)
	}
	ompDir := filepath.Join(home, ".omp") + string(filepath.Separator)
	opencodeDir := filepath.Dir(opencodeConfig) + string(filepath.Separator)
	for path, hasImage := range written {
		if !strings.HasPrefix(path, ompDir) && !strings.HasPrefix(path, opencodeDir) && hasImage {
			t.Fatalf("%s carries an image generation model", path)
		}
	}
	if len(written) < len(integrations.IDs) {
		t.Fatalf("not every client config carries the chat model: %v", written)
	}
}

func TestQuotaTableMirrorsPoolAndSkipsWarningOnlySnapshots(t *testing.T) {
	pool := account.New()
	pool.Register(account.Account{ID: "codex:a", Provider: "codex", State: account.Active, CredGen: 1, Version: 1})
	table := newQuotaTable(pool, nil, nil)

	limit := int64(10000)
	snap := quota.Snapshot{Used: 4200, Limit: &limit, WindowEnd: time.Unix(1_800_000_000, 0), Source: quota.SourceHeader}
	table.record("codex:a", snap, nil)
	snap.Used = 9999
	limit = 1

	got, err := table.Quota(context.Background(), "codex:a")
	if err != nil {
		t.Fatalf("quota: %v", err)
	}
	if got.Used != 4200 || got.Limit == nil || *got.Limit != 10000 {
		t.Fatalf("recorded quota not deep-copied into the pool: %+v", got)
	}
	if got.WindowEnd.Unix() != 1_800_000_000 || got.Source != quota.SourceHeader {
		t.Fatalf("quota fields not mirrored: %+v", got)
	}

	table.record("codex:a", quota.Snapshot{Source: quota.SourceHeader}, []string{"unparseable header"})
	got, err = table.Quota(context.Background(), "codex:a")
	if err != nil {
		t.Fatalf("quota after warning-only record: %v", err)
	}
	if got.Used != 4200 || got.Limit == nil || *got.Limit != 10000 {
		t.Fatalf("warning-only snapshot clobbered stored quota: %+v", got)
	}
}

func TestQuotaTableUnknownAccountIsNotFound(t *testing.T) {
	pool := account.New()
	pool.Register(account.Account{ID: "codex:a", Provider: "codex", State: account.Active, CredGen: 1, Version: 1})
	table := newQuotaTable(pool, nil, nil)

	if _, err := table.Quota(context.Background(), "ghost"); !errors.Is(err, account.ErrNotFound) {
		t.Fatalf("ghost quota: got %v, want ErrNotFound", err)
	}

	table.record("codex:a", quota.Snapshot{Used: 5, Limit: func() *int64 { v := int64(10); return &v }(), Source: quota.SourceHeader}, nil)
	if err := pool.DeleteAccount(context.Background(), "codex:a"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := table.Quota(context.Background(), "codex:a"); !errors.Is(err, account.ErrNotFound) {
		t.Fatalf("quota after delete: got %v, want ErrNotFound", err)
	}
}

type fakeRefresher struct {
	cred account.Credential
}

func (f fakeRefresher) Credential(context.Context, account.Lease) (account.Credential, error) {
	return f.cred, nil
}

func TestQuotaTableProbesAntigravityAccountLive(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1internal:retrieveUserQuotaSummary":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"groups":[{"displayName":"Gemini Models","buckets":[
				{"bucketId":"gemini-5h","displayName":"5-hour interactive","window":"PT5H","remainingFraction":0.25,"resetTime":"2026-09-10T00:00:00Z"},
				{"bucketId":"gemini-weekly","displayName":"Weekly","window":"P7D","remainingFraction":0.8,"resetTime":"2026-09-15T00:00:00Z"}]}]}`))
		case "/v1internal:fetchAvailableModels":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":{"gemini-3.7-flash":{"quotaInfo":{"remainingPercentage":25}}}}`))
		default:
			t.Errorf("path = %s", r.URL.Path)
		}
	}))
	server.Start()
	t.Cleanup(server.Close)

	mgr, err := config.Open(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatalf("open config: %v", err)
	}
	if _, err := mgr.Update(config.Document{
		Version:   config.SchemaVersion,
		Providers: map[string]config.Provider{"ag": {Wire: config.WireAntigravity, BaseURL: server.URL, Models: []string{"gemini-3.7-flash"}}},
	}, 0); err != nil {
		t.Fatalf("update config: %v", err)
	}
	pool := account.New()
	pool.Register(account.Account{ID: "ag:default", Provider: "ag", State: account.Active, CredGen: 1, Version: 1})
	table := newQuotaTable(pool, mgr, server.Client())
	table.refresher = fakeRefresher{cred: account.Credential{Access: "tok", ProjectID: "proj-1"}}

	snap, err := table.Quota(context.Background(), "ag:default")
	if err != nil {
		t.Fatalf("quota: %v", err)
	}
	if snap.Used != 7500 || snap.Limit == nil || *snap.Limit != 10000 || snap.Source != quota.SourceEndpoint {
		t.Fatalf("probed quota = %+v, want 7500/10000 endpoint basis points", snap)
	}
	if len(snap.Windows) != 2 {
		t.Fatalf("windows = %d, want 2 (5h + weekly)", len(snap.Windows))
	}
	if snap.Windows[0].Label != "Gemini 5 hour" || snap.Windows[0].Used != 7500 {
		t.Fatalf("first window = %+v, want Gemini 5 hour 7500", snap.Windows[0])
	}
	if snap.Windows[1].Label != "Gemini Weekly" || snap.Windows[1].Used != 2000 {
		t.Fatalf("second window = %+v, want Gemini Weekly 2000", snap.Windows[1])
	}
	stored := pool.Snapshot().Accounts[0].Quota
	if stored.Used != 7500 || stored.Source != quota.SourceEndpoint {
		t.Fatalf("probe did not record into the pool: %+v", stored)
	}

	// The second read inside the TTL window must not re-probe: the server
	// answers with a different number and the stored snapshot must win.
	snapAgain, err := table.Quota(context.Background(), "ag:default")
	if err != nil {
		t.Fatalf("second quota: %v", err)
	}
	if snapAgain.Used != 7500 {
		t.Fatalf("second read = %+v, want the TTL-cached snapshot", snapAgain)
	}
}

func TestQuotaTableProbeFailureKeepsStoredSnapshot(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(server.Close)

	mgr, err := config.Open(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatalf("open config: %v", err)
	}
	if _, err := mgr.Update(config.Document{
		Version:   config.SchemaVersion,
		Providers: map[string]config.Provider{"ag": {Wire: config.WireAntigravity, BaseURL: server.URL, Models: []string{"m"}}},
	}, 0); err != nil {
		t.Fatalf("update config: %v", err)
	}
	pool := account.New()
	pool.Register(account.Account{ID: "ag:default", Provider: "ag", State: account.Active, CredGen: 1, Version: 1})
	limit := int64(10000)
	if err := pool.UpdateQuota("ag:default", quota.Snapshot{Used: 1234, Limit: &limit, Source: quota.SourceHeader}); err != nil {
		t.Fatalf("seed stored quota: %v", err)
	}
	table := newQuotaTable(pool, mgr, server.Client())
	table.refresher = fakeRefresher{cred: account.Credential{Access: "tok", ProjectID: "p"}}

	snap, err := table.Quota(context.Background(), "ag:default")
	if err != nil {
		t.Fatalf("quota: %v", err)
	}
	if snap.Used != 1234 || snap.Source != quota.SourceHeader {
		t.Fatalf("failed probe must keep the stored snapshot: %+v", snap)
	}
	if _, err := table.RefreshQuota(context.Background(), "ag:default"); err == nil {
		t.Fatal("forced refresh hid the provider failure")
	}
	stored := pool.Snapshot().Accounts[0].Quota
	if stored.Used != 1234 || stored.Source != quota.SourceHeader {
		t.Fatalf("failed refresh replaced stored quota: %+v", stored)
	}
}

func TestQuotaRefreshBypassesTTL(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remaining := "0.75"
		if requests.Add(1) > 1 {
			remaining = "0.25"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"5h","displayName":"5 hour","window":"PT5H","remainingFraction":` + remaining + `,"resetTime":"2026-09-10T00:00:00Z"}]}]}`))
	}))
	t.Cleanup(server.Close)
	mgr, err := config.Open(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Update(config.Document{
		Version:   config.SchemaVersion,
		Providers: map[string]config.Provider{"ag": {Wire: config.WireAntigravity, BaseURL: server.URL, Models: []string{"m"}}},
	}, 0); err != nil {
		t.Fatal(err)
	}
	pool := account.New()
	pool.Register(account.Account{ID: "ag:default", Provider: "ag", State: account.Active, CredGen: 1, Version: 1})
	table := newQuotaTable(pool, mgr, server.Client())
	table.refresher = fakeRefresher{cred: account.Credential{Access: "tok", ProjectID: "proj"}}
	for range 2 {
		snap, err := table.Quota(context.Background(), "ag:default")
		if err != nil || snap.Used != 2500 {
			t.Fatalf("cached read = %+v, err=%v", snap, err)
		}
	}
	snap, err := table.RefreshQuota(context.Background(), "ag:default")
	if err != nil || snap.Used != 7500 || requests.Load() != 2 {
		t.Fatalf("forced read = %+v, err=%v, requests=%d", snap, err, requests.Load())
	}
	stored, err := table.Quota(context.Background(), "ag:default")
	if err != nil || stored.Used != 7500 || requests.Load() != 2 {
		t.Fatalf("refreshed cache = %+v, err=%v, requests=%d", stored, err, requests.Load())
	}
	if _, err := table.RefreshQuota(context.Background(), "ghost"); !errors.Is(err, account.ErrNotFound) {
		t.Fatalf("missing account refresh: %v", err)
	}
}

func TestIntegrationModelsResolveContextWindows(t *testing.T) {
	dir := t.TempDir()
	m, err := config.Open(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Update(config.Document{
		Version:       config.SchemaVersion,
		ContextWindow: 400000,
		Providers: map[string]config.Provider{
			"codex": {
				Wire:   config.WireCodex,
				Models: []string{"gpt-5.2", "gpt-5.2-codex"},
				ModelSettings: map[string]config.ModelSettings{
					"gpt-5.2": {ContextWindow: 200000, ImageInput: boolPtr(true)},
				},
			},
			"ag": {Wire: config.WireAntigravity, Models: []string{"gemini-3-pro"}},
		},
	}, 0); err != nil {
		t.Fatal(err)
	}
	got := integrationModels(m)()
	want := map[string]int{
		"codex/gpt-5.2":       200000,
		"codex/gpt-5.2-codex": 400000,
		"ag/gemini-3-pro":     400000,
	}
	if len(got) != len(want) {
		t.Fatalf("models = %d, want %d", len(got), len(want))
	}
	imageWant := map[string]bool{"codex/gpt-5.2": true}
	for _, m := range got {
		if want[m.ID] != m.ContextWindow {
			t.Fatalf("%s contextWindow = %d, want %d", m.ID, m.ContextWindow, want[m.ID])
		}
		if m.ImageInput != imageWant[m.ID] {
			t.Fatalf("%s imageInput = %v", m.ID, m.ImageInput)
		}
	}
}

func TestIntegrationModelsAdvertiseImagesWhileSidecarActive(t *testing.T) {
	dir := t.TempDir()
	m, err := config.Open(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	on := true
	off := false
	doc := config.Document{
		Version: config.SchemaVersion,
		Providers: map[string]config.Provider{
			"router": {
				Wire:    config.WireOpenAIChat,
				BaseURL: "http://up.example/v1",
				Models:  []string{"text", "listed"},
				Discovered: map[string]config.DiscoveredFacts{
					"listed": {Image: &on},
					"text":   {Image: &off},
				},
			},
		},
		VisionSidecar: config.VisionSidecarSettings{Enabled: true, Target: "router/listed"},
	}
	if _, err := m.Update(doc, 0); err != nil {
		t.Fatal(err)
	}
	images := func() map[string]bool {
		got := map[string]bool{}
		for _, model := range integrationModels(m)() {
			got[model.ID] = model.ImageInput
		}
		return got
	}
	if got := images(); !got["router/text"] || !got["router/listed"] {
		t.Fatalf("sidecar active: images = %v, want every model image-capable", got)
	}
	doc.VisionSidecar.Enabled = false
	if _, err := m.Update(doc, m.Get().Generation); err != nil {
		t.Fatal(err)
	}
	if got := images(); got["router/text"] || !got["router/listed"] {
		t.Fatalf("sidecar off: images = %v, want only the listed model", got)
	}
}

func TestIntegrationModelsMarkMessagesWire(t *testing.T) {
	dir := t.TempDir()
	m, err := config.Open(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Update(config.Document{
		Version: config.SchemaVersion,
		Providers: map[string]config.Provider{
			"router": {
				Wire:    config.WireOpenAIChat,
				BaseURL: "http://up.example/v1",
				Models:  []string{"chat", "claude"},
				ModelSettings: map[string]config.ModelSettings{
					"claude": {Wire: config.WireAnthropicMessages},
				},
			},
			"gw": {
				Wire:    config.WireAnthropicMessages,
				BaseURL: "http://gw.example",
				Models:  []string{"sonnet"},
			},
		},
	}, 0); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	noVerbosity := map[string]bool{}
	for _, model := range integrationModels(m)() {
		got[model.ID] = model.API
		noVerbosity[model.ID] = model.NoVerbosity
	}
	want := map[string]string{"router/chat": "", "router/claude": "anthropic-messages", "gw/sonnet": "anthropic-messages"}
	for id, api := range want {
		if got[id] != api {
			t.Fatalf("%s api = %q, want %q", id, got[id], api)
		}
		if noVerbosity[id] != (api != "") {
			t.Fatalf("%s noVerbosity = %v", id, noVerbosity[id])
		}
	}
}

func TestQuotaRefreshWithoutQuotaEndpointKeepsStoredSnapshot(t *testing.T) {
	mgr, err := config.Open(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Update(config.Document{
		Version:   config.SchemaVersion,
		Providers: map[string]config.Provider{"plain": {Wire: config.WireOpenAIChat, BaseURL: "http://127.0.0.1:1", Models: []string{"m"}}},
	}, 0); err != nil {
		t.Fatal(err)
	}
	pool := account.New()
	pool.Register(account.Account{ID: "plain:default", Provider: "plain", State: account.Active, CredGen: 1, Version: 1})
	limit := int64(10000)
	if err := pool.UpdateQuota("plain:default", quota.Snapshot{Used: 77, Limit: &limit, Source: quota.SourceHeader}); err != nil {
		t.Fatal(err)
	}
	table := newQuotaTable(pool, mgr, http.DefaultClient)
	table.refresher = fakeRefresher{cred: account.Credential{Access: "tok"}}

	snap, err := table.RefreshQuota(context.Background(), "plain:default")
	if err != nil || snap.Used != 77 {
		t.Fatalf("refresh = %+v, err=%v, want stored snapshot and no error", snap, err)
	}
}

func TestCatalogAndIntegrationModelsPublishAlias(t *testing.T) {
	m, err := config.Open(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Update(config.Document{
		Version: config.SchemaVersion,
		Providers: map[string]config.Provider{
			"gw": {
				Wire:    config.WireOpenAIChat,
				BaseURL: "http://up/v1",
				Models:  []string{"google/gemini-4-neon-free", "google/img-free"},
				Discovered: map[string]config.DiscoveredFacts{
					"google/img-free": {Kind: config.ModelKindImage},
				},
				ModelSettings: map[string]config.ModelSettings{
					"google/gemini-4-neon-free": {Alias: "gemini-4-neon", ContextWindow: 100000, MaxOutput: 5000, Cost: &config.ModelCost{Input: 1, Output: 4}},
					"google/img-free":           {Alias: "img"},
				},
			},
		},
	}, 0); err != nil {
		t.Fatal(err)
	}
	got := integrationModels(m)()
	if len(got) != 1 || got[0].ID != "gw/gemini-4-neon" || got[0].Name != "gw/gemini-4-neon" {
		t.Fatalf("integration models = %+v", got)
	}
	if got[0].ContextWindow != 100000 || got[0].MaxOutputTokens != 5000 || got[0].Cost == nil || got[0].Cost.Input != 1 || got[0].Cost.Output != 4 {
		t.Fatalf("aliased model facts = %+v", got[0])
	}
	images := integrationImageModels(m)()
	if len(images) != 1 || images[0].ID != "gw/img" {
		t.Fatalf("image models = %+v", images)
	}
	listed, _ := catalog{m}.Models(context.Background())
	if len(listed) != 1 || listed[0].ID != "gw/gemini-4-neon" {
		t.Fatalf("catalog = %+v", listed)
	}
}
