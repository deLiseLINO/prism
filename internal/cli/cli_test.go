package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/deLiseLINO/prism/internal/account"
	"github.com/deLiseLINO/prism/internal/agentinstall"
	"github.com/deLiseLINO/prism/internal/auth"
	"github.com/deLiseLINO/prism/internal/config"
	"github.com/deLiseLINO/prism/internal/connectlink"
	"github.com/deLiseLINO/prism/internal/integrations"
	"github.com/deLiseLINO/prism/internal/management"
	"github.com/deLiseLINO/prism/internal/provider"
	"github.com/deLiseLINO/prism/internal/quota"
	"github.com/deLiseLINO/prism/internal/rename"
)

// fakePool adapts a static snapshot to the management pool interface.
type fakePool struct {
	accounts []account.Account
	paused   map[string]bool
	deleted  map[string]bool
}

func (p *fakePool) Acquire(ctx context.Context, req account.AcquireRequest) (account.Lease, error) {
	return account.Lease{}, fmt.Errorf("not used")
}

func (p *fakePool) Record(ctx context.Context, l account.Lease, o account.Outcome) error {
	return nil
}

func (p *fakePool) Pause(ctx context.Context, id account.AccountID, v account.StateVersion) error {
	if p.paused == nil {
		p.paused = map[string]bool{}
	}
	p.paused[string(id)] = true
	return nil
}

func (p *fakePool) Resume(ctx context.Context, id account.AccountID, v account.StateVersion) error {
	if p.paused == nil {
		p.paused = map[string]bool{}
	}
	p.paused[string(id)] = false
	return nil
}

func (p *fakePool) UpdatePriority(ctx context.Context, id account.AccountID, prio int, v account.StateVersion) error {
	return nil
}

func (p *fakePool) Snapshot() account.Snapshot {
	return account.Snapshot{Accounts: append([]account.Account(nil), p.accounts...)}
}

func (p *fakePool) DeleteAccount(ctx context.Context, id account.AccountID) error {
	if p.deleted == nil {
		p.deleted = map[string]bool{}
	}
	p.deleted[string(id)] = true
	return nil
}

type fakeCreds struct {
	store map[string][]byte
}

func (c *fakeCreds) Stage(ctx context.Context, id, currentRef string, secret []byte) (string, error) {
	ref := fmt.Sprintf("%s:revision-%d", id, len(c.store)+1)
	c.store[ref] = append([]byte(nil), secret...)
	return ref, nil
}

func (c *fakeCreds) Committed(ctx context.Context, id string, previous, next config.Provider) error {
	return nil
}

func (c *fakeCreds) Delete(ctx context.Context, id string) error {
	delete(c.store, id)
	return nil
}

func (c *fakeCreds) Configured(ctx context.Context, id, ref string) (bool, error) {
	if ref == "" {
		ref = id
	}
	_, ok := c.store[ref]
	return ok, nil
}

type fakeCatalog struct {
	models []provider.Model
	err    error
}

func (c *fakeCatalog) Models(ctx context.Context) ([]provider.Model, error) {
	return c.models, c.err
}

type fakeQuota struct {
	// known accounts; others return account.ErrNotFound like the real source.
	known map[account.AccountID]bool
}

func (q *fakeQuota) Quota(ctx context.Context, id account.AccountID) (quota.Snapshot, error) {
	if q.known != nil && !q.known[id] {
		return quota.Snapshot{}, account.ErrNotFound
	}
	return quota.Snapshot{Used: 42, Limit: ptrInt64(100), WindowEnd: time.Unix(1_700_000_000, 0).UTC(), Source: quota.SourceEndpoint}, nil
}

func (q *fakeQuota) RefreshQuota(ctx context.Context, id account.AccountID) (quota.Snapshot, error) {
	return q.Quota(ctx, id)
}

func ptrInt64(v int64) *int64 { return &v }

type fakeAuthSvc struct {
	start  auth.AuthStart
	status map[string]auth.AuthStatus
	// onStatus, when set, overrides the status map; poll tests use it to
	// drive deterministic state transitions.
	onStatus func(sid string) auth.AuthStatus
	// sessions started so far, in order
	started []string
}

func (a *fakeAuthSvc) Start(ctx context.Context, p account.ProviderID) (auth.AuthStart, error) {
	sid := fmt.Sprintf("sess-%d", len(a.started)+1)
	a.started = append(a.started, sid)
	a.start.Session = auth.AuthSessionID(sid)
	return a.start, nil
}

func (a *fakeAuthSvc) Complete(ctx context.Context, p account.ProviderID, cb auth.AuthCallback) error {
	return nil
}

func (a *fakeAuthSvc) Status(ctx context.Context, p account.ProviderID, s auth.AuthSessionID) (auth.AuthStatus, error) {
	if s == "" {
		return auth.AuthStatus{State: auth.StatusUnauthorized}, nil
	}
	if a.onStatus != nil {
		return a.onStatus(string(s)), nil
	}
	if st, ok := a.status[string(s)]; ok {
		return st, nil
	}
	return auth.AuthStatus{State: auth.StatusPending}, nil
}

// daemonEnv spins a real management Server behind httptest with a sandbox
// config — full round-trip through the daemon's routes, shared DTOs.
type daemonEnv struct {
	ts         *httptest.Server
	rt         *cliRuntime
	stdout     bytes.Buffer
	stderr     bytes.Buffer
	cfg        *config.Manager
	pool       *fakePool
	auth       *fakeAuthSvc
	registry   *integrations.Registry
	sandboxDir string
}

func newDaemonEnv(t *testing.T, extra func(env *daemonEnv)) *daemonEnv {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.Open(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Seed one provider + one combo + one route so mutation commands have state.
	if _, err := cfg.Update(seedDocument(), 0); err != nil {
		t.Fatal(err)
	}
	pool := &fakePool{accounts: []account.Account{
		{
			ID:       "codex:acc-1",
			Provider: "codex",
			State:    account.Active,
			Priority: 1,
			Version:  3,
			CredGen:  2,
			Quota: quota.Snapshot{
				Used:      120,
				Limit:     ptrInt64(500),
				WindowEnd: time.Unix(1_700_000_000, 0).UTC(),
				Source:    quota.SourceHeader,
			},
			InFlight: 1,
		},
		{
			ID:       "codex:acc-2",
			Provider: "codex",
			State:    account.Paused,
			Priority: 2,
			Version:  5,
		},
	}}
	fake := &fakeAuthSvc{start: auth.AuthStart{URL: "https://idp.example.com/authorize?client_id=x&state=st-1"}}
	quotaSrc := &fakeQuota{known: map[account.AccountID]bool{"codex:acc-1": true, "codex:acc-2": true}}
	registry := integrations.NewRegistry()
	srv := management.New(pool, cfg, &fakeCatalog{models: []provider.Model{
		{ID: "codex/gpt-5.3", Alias: "gpt-5.3-codex", Caps: provider.ModelCaps{Reasoning: true}},
		{ID: "codex/gpt-5.2"},
	}}, quotaSrc, &fakeCreds{store: map[string][]byte{}}, fake, registry, nil, agentsManagerForTest(t))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	env := &daemonEnv{
		ts:         ts,
		cfg:        cfg,
		pool:       pool,
		auth:       fake,
		registry:   registry,
		sandboxDir: dir,
	}
	env.rt = &cliRuntime{
		baseURL: ts.URL,
		env:     map[string]string{},
		stdout:  &env.stdout,
		stderr:  &env.stderr,
		client:  newClient(ts.URL),
	}
	if extra != nil {
		extra(env)
	}
	return env
}

func seedDocument() config.Document {
	return config.Document{
		Version: config.SchemaVersion,
		Daemon:  config.Daemon{Listen: "127.0.0.1:8787"},
		Providers: map[string]config.Provider{
			"codex":       {Wire: config.WireCodex, Models: []string{"gpt-5.3", "gpt-5.2"}, Pool: &config.PoolSettings{}},
			"custom-resp": {Wire: config.WireOpenAIResponses, BaseURL: "http://127.0.0.1:9000/v1", Models: []string{"m-a"}},
		},
		Combos: map[string]config.Combo{
			"combo-1": {
				Targets:  []config.Target{{Provider: "codex", Model: "gpt-5.3"}, {Provider: "codex", Model: "gpt-5.2", Weight: 2}},
				Strategy: config.ComboFailover,
			},
		},
		Routes: map[string]string{"gpt-5.3": "codex/gpt-5.3"},
	}
}

// runCLI parses and executes one command line against the env, returning the
// process exit code, stdout, and stderr.
func (e *daemonEnv) runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	e.stdout.Reset()
	e.stderr.Reset()
	cmd, err := parseCommand(args)
	if err != nil {
		if ue, ok := err.(*usageError); ok {
			fmt.Fprintf(&e.stderr, "prism: %v\n\n%s", ue.msg, ue.help)
		} else {
			fmt.Fprintf(&e.stderr, "prism: %v", err)
		}
		return exitUsage, e.stdout.String(), e.stderr.String()
	}
	ctx := context.Background()
	err = cmd.run(ctx, e.rt)
	if err == nil {
		return exitOK, e.stdout.String(), e.stderr.String()
	}
	if ee, ok := err.(*exitError); ok {
		fmt.Fprintf(&e.stderr, "prism: %s\n", ee.msg)
		return ee.code, e.stdout.String(), e.stderr.String()
	}
	fmt.Fprintf(&e.stderr, "prism: %v\n", err)
	return exitFailure, e.stdout.String(), e.stderr.String()
}

// decodeJSON is a test helper for --json output verification.
func decodeJSON(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("json output not a JSON object: %v\n%s", err, s)
	}
	return m
}

func decodeJSONArray(t *testing.T, s string) []any {
	t.Helper()
	var a []any
	if err := json.Unmarshal([]byte(s), &a); err != nil {
		t.Fatalf("json output not a JSON array: %v\n%s", err, s)
	}
	return a
}

// --- core lifecycle ---

func TestStatusHumanAndJSON(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, out, errOut := env.runCLI(t, "status")
	if code != exitOK {
		t.Fatalf("code=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "status: ok") {
		t.Fatalf("human status missing ok: %q", out)
	}
	code, out, _ = env.runCLI(t, "status", "--json")
	if code != exitOK {
		t.Fatalf("json code=%d", code)
	}
	m := decodeJSON(t, out)
	if m["health"] == nil || m["providers"] == nil || m["accounts"] == nil {
		t.Fatalf("status json missing fields: %v", m)
	}
}

func TestDoctorReportsConfigProblems(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, out, _ := env.runCLI(t, "doctor")
	if code != exitOK {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "daemon: ok") {
		t.Fatalf("doctor output: %q", out)
	}
	code, out, _ = env.runCLI(t, "doctor", "--json")
	if code != exitOK {
		t.Fatalf("json code=%d", code)
	}
	m := decodeJSON(t, out)
	if _, ok := m["problems"]; !ok {
		t.Fatalf("doctor json missing problems: %v", m)
	}
}

func TestUsageTableAndJSON(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, out, _ := env.runCLI(t, "usage")
	if code != exitOK {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "codex:acc-1") {
		t.Fatalf("usage table missing account: %q", out)
	}
	code, out, _ = env.runCLI(t, "usage", "--json")
	if code != exitOK {
		t.Fatalf("json code=%d", code)
	}
	if !strings.Contains(out, "\"accounts\"") {
		t.Fatalf("usage json: %q", out)
	}
}

func TestStatsRenderAndJSON(t *testing.T) {
	fixture := `{
	  "range": "24h",
	  "overview": {
	    "requests": 12, "completed": 10, "failed": 2,
	    "input_tokens": 1000, "output_tokens": 500, "cached_tokens": 300,
	    "reasoning_tokens": 50, "total_tokens": 1800, "measured": 9
	  },
	  "models": [
	    {"model": "gpt-5.3", "provider": "codex",
	     "requests": 12, "completed": 10, "failed": 2,
	     "input_tokens": 1000, "output_tokens": 500, "cached_tokens": 300,
	     "reasoning_tokens": 50, "total_tokens": 1800, "measured": 9}
	  ],
	  "providers": [
	    {"provider": "codex",
	     "requests": 12, "completed": 10, "failed": 2,
	     "input_tokens": 1000, "output_tokens": 500, "cached_tokens": 300,
	     "reasoning_tokens": 50, "total_tokens": 1800, "measured": 9}
	  ]
	}`
	var gotRange string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/stats" {
			http.NotFound(w, r)
			return
		}
		gotRange = r.URL.Query().Get("range")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(ts.Close)
	env := &daemonEnv{stdout: bytes.Buffer{}, stderr: bytes.Buffer{}}
	env.rt = &cliRuntime{
		baseURL: ts.URL,
		env:     map[string]string{},
		stdout:  &env.stdout,
		stderr:  &env.stderr,
		client:  newClient(ts.URL),
	}

	code, out, _ := env.runCLI(t, "stats")
	if code != exitOK {
		t.Fatalf("code=%d stderr=%s", code, env.stderr.String())
	}
	if gotRange != "24h" {
		t.Fatalf("default range = %q, want 24h", gotRange)
	}
	for _, want := range []string{"codex", "gpt-5.3", "measured: 9/12", "1800"} {
		if !strings.Contains(out, want) {
			t.Fatalf("stats output missing %q:\n%s", want, out)
		}
	}

	code, out, _ = env.runCLI(t, "stats", "--range", "7d", "--json")
	if code != exitOK {
		t.Fatalf("json code=%d stderr=%s", code, env.stderr.String())
	}
	m := decodeJSON(t, out)
	if m["range"] != "24h" {
		// The fixture always echoes 24h; the assertion proves --json is
		// the raw server body, not a CLI re-rendering.
		t.Fatalf("json range = %v, want fixture value 24h", m["range"])
	}
	if !strings.Contains(out, "\"total_tokens\": 1800") {
		t.Fatalf("json body missing snake_case totals:\n%s", out)
	}
}

// --- exit codes ---

func TestDaemonUnreachableExitCode(t *testing.T) {
	rt := &cliRuntime{
		baseURL: "http://127.0.0.1:1",
		stdout:  &bytes.Buffer{},
		stderr:  &bytes.Buffer{},
		client:  newClient("http://127.0.0.1:1"),
	}
	env := &daemonEnv{rt: rt, stdout: bytes.Buffer{}, stderr: bytes.Buffer{}}
	env.rt.stdout = &env.stdout
	env.rt.stderr = &env.stderr
	code, _, errOut := env.runCLI(t, "status")
	if code != exitUnreach {
		t.Fatalf("code=%d want %d stderr=%s", code, exitUnreach, errOut)
	}
	if !strings.Contains(errOut, "unreachable") {
		t.Fatalf("stderr: %q", errOut)
	}
}

func TestMalformedServerJSONExitCode(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "this is not json <")
	}))
	t.Cleanup(ts.Close)
	rt := &cliRuntime{
		baseURL: ts.URL,
		stdout:  &bytes.Buffer{},
		stderr:  &bytes.Buffer{},
		client:  newClient(ts.URL),
	}
	env := &daemonEnv{rt: rt, stdout: bytes.Buffer{}, stderr: bytes.Buffer{}}
	env.rt.stdout = &env.stdout
	env.rt.stderr = &env.stderr
	code, _, errOut := env.runCLI(t, "status")
	if code != exitMalformed {
		t.Fatalf("code=%d want %d stderr=%s", code, exitMalformed, errOut)
	}
	if !strings.Contains(errOut, "malformed") {
		t.Fatalf("stderr: %q", errOut)
	}
}

// A daemon reply bigger than the old 1 MiB cap still decodes, and one past
// the cap fails with a size message instead of a truncated-JSON error.
func TestLargeDaemonResponse(t *testing.T) {
	for _, tc := range []struct {
		name string
		size int
		code int
		want string
	}{
		{"over 1 MiB", 2 << 20, exitOK, "generation: 1"},
		{"at cap", maxResponseBytes, exitOK, "generation: 1"},
		{"past cap", maxResponseBytes + 1, exitMalformed, "exceeds 64 MiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := `{"generation":1,"providers":[{"id":"big","wire":"chat","credential":{"state":"set"},"baseUrl":"`
			tail := `"}]}`
			body := head + strings.Repeat("x", tc.size-len(head)-len(tail)) + tail
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, body)
			}))
			t.Cleanup(ts.Close)
			env := &daemonEnv{}
			env.rt = &cliRuntime{baseURL: ts.URL, stdout: &env.stdout, stderr: &env.stderr, client: newClient(ts.URL)}
			code, out, errOut := env.runCLI(t, "providers", "list")
			if code != tc.code || !strings.Contains(out+errOut, tc.want) {
				t.Fatalf("code=%d want %d; stdout tail=%q stderr=%q", code, tc.code, out[max(0, len(out)-80):], errOut)
			}
		})
	}
}

// Plain `providers list` leaves the resolved model facts out of the request
// and the output; --verbose asks the daemon for them and prints them.
func TestProvidersListVerbose(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, out, _ := env.runCLI(t, "providers", "list", "--json")
	if code != exitOK || strings.Contains(out, "resolvedFacts") {
		t.Fatalf("plain list code=%d carries facts: %q", code, out)
	}
	code, out, errOut := env.runCLI(t, "providers", "list", "--verbose")
	if code != exitOK {
		t.Fatalf("verbose code=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "MAX OUTPUT") || !strings.Contains(out, "custom-resp/m-a") {
		t.Fatalf("verbose list lacks facts table: %q", out)
	}
}

func TestStaleGenerationConflictExitCode(t *testing.T) {
	// 409 stale_generation from the daemon must map to exit 3 with a re-run hint.
	env := newDaemonEnv(t, nil)
	c := newClient(env.ts.URL)
	_, err := c.routesPut(context.Background(), "newkey", management.RouteWrite{Value: "codex/gpt-5.3", ExpectedGeneration: 99})
	if err == nil {
		t.Fatal("expected stale generation error")
	}
	ee, ok := err.(*exitError)
	if !ok {
		t.Fatalf("want exitError, got %T %v", err, err)
	}
	if ee.code != exitConflict {
		t.Fatalf("exit code %d, want %d", ee.code, exitConflict)
	}
	if !strings.Contains(ee.msg, "re-run") {
		t.Fatalf("missing re-run hint: %q", ee.msg)
	}
}

func TestNotFoundExitCodeAndMessage(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, _, errOut := env.runCLI(t, "accounts", "quota", "no-such-account")
	if code != exitFailure {
		t.Fatalf("code=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(errOut, "not_found") {
		t.Fatalf("stderr: %q", errOut)
	}
}

func TestBadJSONBodyExitCode(t *testing.T) {
	env := newDaemonEnv(t, nil)
	// daemon 400 malformed_json surfaces code+message; CLI maps to exit 1.
	c := newClient(env.ts.URL)
	err := c.call(context.Background(), http.MethodPost, "/api/v1/accounts/codex:acc-1/pause", "not-json", new(any))
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "malformed_json") {
		t.Fatalf("err: %v", err)
	}
}

// --- parse discipline ---

func TestParseFailsBeforeNetwork(t *testing.T) {
	// Usage errors exit 2 and never touch the daemon.
	env := newDaemonEnv(t, nil)
	for _, args := range [][]string{
		{"bogus-command"},
		{"auth"},
		{"auth", "login", "unknown-provider"},
		{"accounts"},
		{"accounts", "select", "codex", "auto"},
		{"providers", "add", "x"},
		{"combos", "set", "x"},
		{"integrations", "apply", "not-a-client"},
		{"status", "extra-arg"},
		{"routes", "set", "only-key"},
		{"stats", "--range", "bogus"},
	} {
		before := len(env.pool.paused)
		code, _, _ := env.runCLI(t, args...)
		if code != exitUsage {
			t.Errorf("%v: code=%d want 2", args, code)
		}
		if len(env.pool.paused) != before {
			t.Errorf("%v: mutated state during parse failure", args)
		}
	}
}

func TestHelpDeterministic(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, out1, _ := env.runCLI(t, "help")
	if code != exitOK {
		t.Fatalf("code=%d", code)
	}
	code, out2, _ := env.runCLI(t, "help")
	if code != exitOK {
		t.Fatalf("code=%d", code)
	}
	if out1 != out2 {
		t.Fatal("help output not deterministic")
	}
	if !strings.Contains(out1, "Usage: prism") {
		t.Fatalf("help: %q", out1)
	}
}

// --- accounts ---

func TestAccountsListTable(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, out, _ := env.runCLI(t, "accounts", "list")
	if code != exitOK {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "codex:acc-1") || !strings.Contains(out, "paused") {
		t.Fatalf("table: %q", out)
	}
	code, out, _ = env.runCLI(t, "accounts", "list", "--json")
	if code != exitOK {
		t.Fatalf("json code=%d", code)
	}
	m := decodeJSON(t, out)
	accs, ok := m["accounts"].([]any)
	if !ok || len(accs) != 2 {
		t.Fatalf("accounts json: %v", m)
	}
}

func TestAccountsPauseResumePriority(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, out, errOut := env.runCLI(t, "accounts", "pause", "codex:acc-1")
	if code != exitOK {
		t.Fatalf("pause code=%d stderr=%s out=%s", code, errOut, out)
	}
	if !env.pool.paused["codex:acc-1"] {
		t.Fatal("pause did not reach pool")
	}
	code, _, _ = env.runCLI(t, "accounts", "resume", "codex:acc-1")
	if code != exitOK {
		t.Fatalf("resume code=%d", code)
	}
	code, out, _ = env.runCLI(t, "accounts", "priority", "codex:acc-1", "7")
	if code != exitOK {
		t.Fatalf("priority code=%d", code)
	}
	if !strings.Contains(out, "priority") {
		t.Fatalf("priority output: %q", out)
	}
}

func TestAccountsQuotaAndRemove(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, out, _ := env.runCLI(t, "accounts", "quota", "codex:acc-1")
	if code != exitOK {
		t.Fatalf("quota code=%d", code)
	}
	if !strings.Contains(out, "used: 42") {
		t.Fatalf("quota output: %q", out)
	}
	code, out, _ = env.runCLI(t, "accounts", "remove", "codex:acc-2", "--json")
	if code != exitOK {
		t.Fatalf("remove code=%d out=%s", code, out)
	}
	if !env.pool.deleted["codex:acc-2"] {
		t.Fatal("remove did not reach pool")
	}
}

func TestAccountSelectPinsStoredAccount(t *testing.T) {
	env := newDaemonEnv(t, nil)
	if code, _, errOut := env.runCLI(t, "accounts", "select", "codex", "codex:acc-1"); code != exitOK {
		t.Fatalf("select code=%d stderr=%s", code, errOut)
	}
	doc := env.cfg.Get().Config
	p := doc.Providers["codex"]
	if p.Pool == nil || p.Pool.PinnedAccount != "codex:acc-1" {
		t.Fatalf("pin = %+v", p.Pool)
	}
	if len(p.Models) != 2 {
		t.Fatalf("models erased: %+v", p)
	}
}

func TestAccountSelectAutoRefused(t *testing.T) {
	env := newDaemonEnv(t, nil)
	before := env.cfg.Get().Config.Providers["codex"]
	code, _, errOut := env.runCLI(t, "accounts", "select", "codex", "auto")
	if code != exitUsage {
		t.Fatalf("code=%d stderr=%s", code, errOut)
	}
	after := env.cfg.Get().Config.Providers["codex"]
	beforePin, afterPin := "", ""
	if before.Pool != nil {
		beforePin = before.Pool.PinnedAccount
	}
	if after.Pool != nil {
		afterPin = after.Pool.PinnedAccount
	}
	if afterPin != beforePin {
		t.Fatalf("auto mutated pin from %q to %q", beforePin, afterPin)
	}
}

func TestAccountSelectCrossProviderRefused(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, _, errOut := env.runCLI(t, "accounts", "select", "codex", "antigravity:other")
	if code != exitUsage && code != exitFailure {
		t.Fatalf("code=%d stderr=%s", code, errOut)
	}
}

// --- providers ---

func TestProvidersListAndAddEditRoundTrip(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, out, _ := env.runCLI(t, "providers", "list")
	if code != exitOK {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "codex") || !strings.Contains(out, "custom-resp") {
		t.Fatalf("providers table: %q", out)
	}
	// add with credential from file
	credFile := filepath.Join(env.sandboxDir, "cred.txt")
	if err := os.WriteFile(credFile, []byte("  sk-secret-do-not-print  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := env.runCLI(t, "providers", "add", "newchat", "--wire", "chat",
		"--endpoint", "http://127.0.0.1:9000/v1", "--model", "m-x",
		"--credential-file", credFile)
	if code != exitOK {
		t.Fatalf("add code=%d stderr=%s", code, errOut)
	}
	// credential must be stored but never printed
	list, err := env.clientList(t)
	if err != nil {
		t.Fatal(err)
	}
	var stored *management.Provider
	for i := range list.Providers {
		if list.Providers[i].ID == "newchat" {
			stored = &list.Providers[i]
		}
	}
	if stored == nil {
		t.Fatal("newchat not in providers")
	}
	if stored.Credential.State != "set" {
		t.Fatalf("credential state: %+v", stored.Credential)
	}
	// secret never appears in any CLI output produced so far
	if strings.Contains(env.stdout.String(), "sk-secret") {
		t.Fatal("secret leaked to stdout")
	}
	// edit: change endpoint only; models and credential state must persist.
	code, _, errOut = env.runCLI(t, "providers", "edit", "newchat",
		"--endpoint", "http://127.0.0.1:9001/v1")
	if code != exitOK {
		t.Fatalf("edit code=%d stderr=%s", code, errOut)
	}
	list, _ = env.clientList(t)
	for _, pr := range list.Providers {
		if pr.ID == "newchat" {
			if pr.BaseURL != "http://127.0.0.1:9001/v1" {
				t.Fatalf("endpoint not updated: %+v", pr)
			}
			if len(pr.Models) != 1 || pr.Models[0] != "m-x" {
				t.Fatalf("models erased by edit: %+v", pr)
			}
			if pr.Credential.State != "set" {
				t.Fatalf("credential lost by edit: %+v", pr)
			}
		}
	}
}

func (e *daemonEnv) clientList(t *testing.T) (management.ProvidersResponse, error) {
	t.Helper()
	return e.rt.client.providersList(context.Background(), false)
}

func TestProvidersEnableDisableRoundTrip(t *testing.T) {
	env := newDaemonEnv(t, nil)
	if code, _, errOut := env.runCLI(t, "providers", "disable", "codex"); code != exitOK {
		t.Fatalf("disable code=%d stderr=%s", code, errOut)
	}
	list, _ := env.clientList(t)
	for _, pr := range list.Providers {
		if pr.ID == "codex" {
			if pr.Enabled == nil || *pr.Enabled {
				t.Fatalf("enabled not persisted: %+v", pr)
			}
			if len(pr.Models) != 2 {
				t.Fatalf("models erased by disable: %+v", pr)
			}
		}
	}
	if code, _, errOut := env.runCLI(t, "providers", "enable", "codex"); code != exitOK {
		t.Fatalf("enable code=%d stderr=%s", code, errOut)
	}
	list, _ = env.clientList(t)
	for _, pr := range list.Providers {
		if pr.ID == "codex" && (pr.Enabled == nil || !*pr.Enabled) {
			t.Fatalf("enable not persisted: %+v", pr)
		}
	}
}

func TestProvidersRemove(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, out, _ := env.runCLI(t, "providers", "remove", "custom-resp")
	if code != exitOK {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "removed") {
		t.Fatalf("remove output: %q", out)
	}
	list, _ := env.clientList(t)
	for _, pr := range list.Providers {
		if pr.ID == "custom-resp" {
			t.Fatal("provider still present")
		}
	}
}

// docRenamer renames in the config document only, which is all the CLI
// sees of a rename.
type docRenamer struct{ cfg *config.Manager }

func (r docRenamer) Rename(_ context.Context, from, to string, expected uint64, dryRun bool) (rename.Result, error) {
	snap := r.cfg.Get()
	if snap.Config.RenameApplied(from, to) {
		return rename.Result{Generation: snap.Generation, AlreadyApplied: true}, nil
	}
	if c := config.CheckRename(snap.Config, from, to); len(c) > 0 {
		return rename.Result{Generation: snap.Generation}, c
	}
	plan := rename.Plan{From: from, To: to, ConfigRefs: config.CountProviderRefs(snap.Config, from), Warnings: []rename.Warning{{Kind: rename.WarningClientIDs, Detail: "client configs written by hand must switch to the new ids"}}}
	if dryRun {
		return rename.Result{Generation: snap.Generation, Plan: plan}, nil
	}
	next, _, err := config.RenameProvider(snap.Config, from, to, "r1", time.Now())
	if err != nil {
		return rename.Result{}, err
	}
	updated, err := r.cfg.Update(next, expected)
	return rename.Result{Generation: updated.Generation, Plan: plan}, err
}

func (docRenamer) Replay(context.Context, []config.ProviderRename) error { return nil }

func TestProvidersRename(t *testing.T) {
	env := newDaemonEnv(t, nil)
	srv := management.New(env.pool, env.cfg, &fakeCatalog{}, nil, &fakeCreds{store: map[string][]byte{}}, env.auth, env.registry, nil, nil)
	srv.SetRenamer(docRenamer{cfg: env.cfg})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	env.rt.client = newClient(ts.URL)

	code, out, _ := env.runCLI(t, "providers", "rename", "custom-resp", "edge", "--dry-run")
	if code != exitOK || !strings.Contains(out, "dry run, nothing changed") || !strings.Contains(out, "warning:") {
		t.Fatalf("dry run: code=%d out=%q", code, out)
	}
	if _, ok := env.cfg.Get().Config.Providers["custom-resp"]; !ok {
		t.Fatal("dry run renamed the provider")
	}

	code, out, errOut := env.runCLI(t, "providers", "rename", "custom-resp", "codex")
	if code != exitRefused || !strings.Contains(out, "provider_exists") || !strings.Contains(errOut, "blocked") {
		t.Fatalf("conflict: code=%d out=%q err=%q", code, out, errOut)
	}

	code, out, _ = env.runCLI(t, "providers", "rename", "custom-resp", "edge", "--json")
	if code != exitOK {
		t.Fatalf("rename: code=%d out=%q", code, out)
	}
	if m := decodeJSON(t, out); m["from"] != "custom-resp" || m["to"] != "edge" {
		t.Fatalf("rename json: %v", m)
	}
	code, out, _ = env.runCLI(t, "providers", "rename", "custom-resp", "edge")
	if code != exitOK || !strings.Contains(out, "already applied") {
		t.Fatalf("retry: code=%d out=%q", code, out)
	}
	if _, err := parseCommand([]string{"providers", "rename", "only-one"}); err == nil {
		t.Fatal("rename with one id parsed")
	}
}

func TestProviderCredentialFromStdinNotArgv(t *testing.T) {
	newDaemonEnv(t, nil)
	// --stdin and --credential-file are mutually exclusive at parse time;
	// the secret-bearing store path is exercised with a file credential in
	// TestProvidersListAndAddEditRoundTrip.
	_, err := parseCommand([]string{"providers", "add", "x", "--wire", "chat", "--stdin", "--credential-file", "f"})
	if err == nil {
		t.Fatal("expected parse failure for stdin+credential-file")
	}
}

func TestProvidersFallbackURLsRoundTrip(t *testing.T) {
	env := newDaemonEnv(t, nil)
	fallbacks := func() []string {
		t.Helper()
		list, err := env.clientList(t)
		if err != nil {
			t.Fatal(err)
		}
		for _, pr := range list.Providers {
			if pr.ID == "dia" {
				return pr.FallbackBaseURLs
			}
		}
		t.Fatal("dia not in providers")
		return nil
	}
	code, _, errOut := env.runCLI(t, "providers", "add", "dia", "--wire", "chat",
		"--endpoint", "http://100.99.36.90:8085/v1",
		"--fallback-url", "http://10.0.0.2:8085/v1", "--fallback-url=http://10.0.0.3:8085/v1")
	if code != exitOK {
		t.Fatalf("add code=%d stderr=%s", code, errOut)
	}
	if got := fallbacks(); !slices.Equal(got, []string{"http://10.0.0.2:8085/v1", "http://10.0.0.3:8085/v1"}) {
		t.Fatalf("fallbacks after add: %q", got)
	}
	code, _, errOut = env.runCLI(t, "providers", "edit", "dia", "--endpoint", "http://100.99.36.91:8085/v1")
	if code != exitOK || len(fallbacks()) != 2 {
		t.Fatalf("edit without fallback flags changed the list: code=%d stderr=%s list=%q", code, errOut, fallbacks())
	}
	code, _, errOut = env.runCLI(t, "providers", "edit", "dia", "--fallback-url", "http://10.0.0.3:8085/v1")
	if got := fallbacks(); code != exitOK || !slices.Equal(got, []string{"http://10.0.0.3:8085/v1"}) {
		t.Fatalf("replace: code=%d stderr=%s list=%q", code, errOut, got)
	}
	code, _, errOut = env.runCLI(t, "providers", "edit", "dia", "--clear-fallback-urls")
	if got := fallbacks(); code != exitOK || len(got) != 0 {
		t.Fatalf("clear: code=%d stderr=%s list=%q", code, errOut, got)
	}
	code, _, _ = env.runCLI(t, "providers", "edit", "dia", "--fallback-url", "http://100.99.36.91:8085/v1")
	if code == exitOK || len(fallbacks()) != 0 {
		t.Fatalf("fallback equal to the endpoint was stored: code=%d", code)
	}
}

func TestProvidersFallbackFlagConflicts(t *testing.T) {
	for _, args := range [][]string{
		{"providers", "add", "x", "--wire", "chat", "--endpoint", "http://a/v1", "--clear-fallback-urls"},
		{"providers", "edit", "x", "--fallback-url", "http://b/v1", "--clear-fallback-urls"},
	} {
		if _, err := parseCommand(args); err == nil {
			t.Fatalf("parsed %q", args)
		}
	}
}

func TestProvidersSpreadRoundTrip(t *testing.T) {
	env := newDaemonEnv(t, nil)
	mode := func() string {
		t.Helper()
		list, err := env.clientList(t)
		if err != nil {
			t.Fatal(err)
		}
		for _, pr := range list.Providers {
			if pr.ID == "dia" {
				return pr.EndpointMode
			}
		}
		t.Fatal("dia not in providers")
		return ""
	}
	code, _, errOut := env.runCLI(t, "providers", "add", "dia", "--wire", "chat",
		"--endpoint", "http://100.99.36.90:8085/v1", "--fallback-url", "http://10.0.0.2:8085/v1")
	if code != exitOK || mode() != "" {
		t.Fatalf("add: code=%d stderr=%s mode=%q", code, errOut, mode())
	}
	code, _, errOut = env.runCLI(t, "providers", "edit", "dia", "--spread")
	if code != exitOK || mode() != "spread" {
		t.Fatalf("spread: code=%d stderr=%s mode=%q", code, errOut, mode())
	}
	code, out, errOut := env.runCLI(t, "providers", "list")
	if code != exitOK || !strings.Contains(out, "MODE") || !strings.Contains(out, "spread") {
		t.Fatalf("list: code=%d stderr=%s out=%s", code, errOut, out)
	}
	code, out, _ = env.runCLI(t, "providers", "list", "--json")
	if code != exitOK || !strings.Contains(out, `"endpointMode": "spread"`) && !strings.Contains(out, `"endpointMode":"spread"`) {
		t.Fatalf("list --json: code=%d out=%s", code, out)
	}
	code, _, errOut = env.runCLI(t, "providers", "edit", "dia", "--endpoint", "http://100.99.36.91:8085/v1")
	if code != exitOK || mode() != "spread" {
		t.Fatalf("edit without mode flags changed it: code=%d stderr=%s mode=%q", code, errOut, mode())
	}
	code, _, errOut = env.runCLI(t, "providers", "edit", "dia", "--no-spread")
	if code != exitOK || mode() != "" {
		t.Fatalf("no-spread: code=%d stderr=%s mode=%q", code, errOut, mode())
	}
	for _, args := range [][]string{
		{"providers", "edit", "dia", "--spread", "--no-spread"},
		{"providers", "add", "x", "--wire", "chat", "--endpoint", "http://a/v1", "--no-spread"},
	} {
		if _, err := parseCommand(args); err == nil {
			t.Fatalf("parsed %q", args)
		}
	}
}

// --- models ---

func TestModelsListAndToggle(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, out, _ := env.runCLI(t, "models", "list")
	if code != exitOK {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "codex/gpt-5.3") {
		t.Fatalf("models table: %q", out)
	}
	code, out, errOut := env.runCLI(t, "models", "list", "--json")
	if code != exitOK {
		t.Fatalf("json code=%d stderr=%s", code, errOut)
	}
	var models management.ModelsResponse
	if err := json.Unmarshal([]byte(out), &models); err != nil {
		t.Fatalf("models json: %v output=%q", err, out)
	}
	if len(models.Models) != 2 || strings.Contains(out, `"rows"`) {
		t.Fatalf("models json must preserve management fields: %q", out)
	}
	code, out, errOut = env.runCLI(t, "models", "disable", "codex", "gpt-5.2")
	if code != exitOK {
		t.Fatalf("disable code=%d stderr=%s", code, errOut)
	}
	list, _ := env.clientList(t)
	for _, pr := range list.Providers {
		if pr.ID == "codex" {
			if len(pr.DisabledModels) != 1 || pr.DisabledModels[0] != "gpt-5.2" {
				t.Fatalf("disabledModels: %+v", pr)
			}
			if len(pr.Models) != 2 {
				t.Fatalf("models erased by model toggle: %+v", pr)
			}
		}
	}
	code, _, errOut = env.runCLI(t, "models", "enable", "codex", "gpt-5.2")
	if code != exitOK {
		t.Fatalf("enable code=%d stderr=%s", code, errOut)
	}
	list, _ = env.clientList(t)
	for _, pr := range list.Providers {
		if pr.ID == "codex" && len(pr.DisabledModels) != 0 {
			t.Fatalf("disabledModels not cleared: %+v", pr)
		}
	}
	_ = out
}

func TestModelsToggleUnknownModelRefused(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, _, _ := env.runCLI(t, "models", "disable", "codex", "no-such-model")
	if code == exitOK {
		t.Fatal("expected failure for unknown model")
	}
}

// --- combos and routes ---

func TestCombosListSetRemove(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, out, _ := env.runCLI(t, "combos", "list")
	if code != exitOK {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "combo-1") {
		t.Fatalf("combos table: %q", out)
	}
	code, _, errOut := env.runCLI(t, "combos", "set", "combo-2", "--strategy", "round_robin",
		"--target", "codex/gpt-5.3:2", "--target", "codex/gpt-5.2", "--sticky-limit", "3")
	if code != exitOK {
		t.Fatalf("set code=%d stderr=%s", code, errOut)
	}
	doc := env.cfg.Get().Config
	c2 := doc.Combos["combo-2"]
	if c2.Strategy != config.ComboRoundRobin {
		t.Fatalf("combo strategy: %+v", c2)
	}
	if len(c2.Targets) != 2 || c2.Targets[0].Weight != 2 {
		t.Fatalf("combo targets: %+v", c2)
	}
	if c2.StickyLimit != 3 {
		t.Fatalf("stickyLimit: %+v", c2)
	}
	code, _, errOut = env.runCLI(t, "combos", "remove", "combo-2")
	if code != exitOK {
		t.Fatalf("remove code=%d stderr=%s", code, errOut)
	}
	doc = env.cfg.Get().Config
	if _, ok := doc.Combos["combo-2"]; ok {
		t.Fatal("combo-2 still present")
	}
}

func TestRoutesListSetRemove(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, out, _ := env.runCLI(t, "routes", "list")
	if code != exitOK {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "gpt-5.3") {
		t.Fatalf("routes table: %q", out)
	}
	code, _, errOut := env.runCLI(t, "routes", "set", "claude-p--opus", "codex/gpt-5.3")
	if code != exitOK {
		t.Fatalf("set code=%d stderr=%s", code, errOut)
	}
	doc := env.cfg.Get().Config
	if doc.Routes["claude-p--opus"] != "codex/gpt-5.3" {
		t.Fatalf("route not written: %+v", doc.Routes)
	}
	code, _, errOut = env.runCLI(t, "routes", "remove", "claude-p--opus")
	if code != exitOK {
		t.Fatalf("remove code=%d stderr=%s", code, errOut)
	}
	doc = env.cfg.Get().Config
	if _, ok := doc.Routes["claude-p--opus"]; ok {
		t.Fatal("route still present")
	}
}

// --- integrations ---

func TestIntegrationsStatusListAndSingle(t *testing.T) {
	env := newDaemonEnv(t, func(e *daemonEnv) {
		registerSandboxIntegrations(t, e)
	})
	code, out, errOut := env.runCLI(t, "integrations", "status")
	if code != exitOK {
		t.Fatalf("code=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "codex") {
		t.Fatalf("integrations table: %q", out)
	}
	code, out, _ = env.runCLI(t, "integrations", "status", "grok", "--json")
	if code != exitOK {
		t.Fatalf("json code=%d", code)
	}
	m := decodeJSON(t, out)
	if m["id"] != "grok" {
		t.Fatalf("single status json: %v", m)
	}
}

func agentsManagerForTest(t *testing.T) *agentinstall.Manager {
	t.Helper()
	dir := t.TempDir()
	toolDir := filepath.Join(dir, "tools")
	localBin := filepath.Join(dir, ".local", "bin")
	for _, d := range []string{toolDir, localBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range []string{"npm", "node", "bash", "sh", "curl"} {
		if err := os.WriteFile(filepath.Join(toolDir, tool), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, bin := range []string{"codex", "claude", "grok", "omp", "pi", "opencode", "hermes"} {
		if bin == "grok" {
			target := filepath.Join(dir, ".grok", "bin", bin)
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte("#!/bin/sh\necho 1.2.3\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(localBin, bin)); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.WriteFile(filepath.Join(localBin, bin), []byte("#!/bin/sh\necho 1.2.3\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := integrations.Environ([]string{
		"PATH=" + toolDir + string(os.PathListSeparator) + localBin,
		"HOME=" + dir,
	})
	runner := funcRunner(func(ctx context.Context, e integrations.Env, argv []string, stdout, stderr io.Writer) error {
		fmt.Fprintf(stdout, "client 1.2.3 ran %s\n", strings.Join(argv, " "))
		return nil
	})
	fetch := func(ctx context.Context, url string) (string, error) {
		return filepath.Join(dir, "fetched.sh"), nil
	}
	return agentinstall.NewManager(env, runner, os.Stat, time.Now, fetch)
}

type funcRunner func(ctx context.Context, env integrations.Env, argv []string, stdout, stderr io.Writer) error

func (f funcRunner) Run(ctx context.Context, env integrations.Env, argv []string, stdout, stderr io.Writer) error {
	return f(ctx, env, argv, stdout, stderr)
}

func TestAgentsStatusListAndSingle(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, out, errOut := env.runCLI(t, "agents")
	if code != exitOK {
		t.Fatalf("code=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "codex") || !strings.Contains(out, "hermes") {
		t.Fatalf("agents table: %q", out)
	}
	code, out, _ = env.runCLI(t, "agents", "status", "grok", "--json")
	if code != exitOK {
		t.Fatalf("json code=%d", code)
	}
	m := decodeJSON(t, out)
	if m["id"] != "grok" {
		t.Fatalf("single status json: %v", m)
	}
	if m["source"] != "script" {
		t.Fatalf("grok should classify as a script install: %v", m)
	}
	if m["canUpdate"] != true {
		t.Fatalf("grok should be updatable: %v", m)
	}
}

func TestAgentsInstallJobLifecycleThroughCLI(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, _, errOut := env.runCLI(t, "agents", "install", "codex")
	if code != exitOK {
		t.Fatalf("install code=%d stderr=%s", code, errOut)
	}
	for {
		_, out, _ := env.runCLI(t, "agents", "job", "codex", "--json")
		m := decodeJSON(t, out)
		job := m["job"].(map[string]any)
		state := job["state"].(string)
		if state == "succeeded" {
			break
		}
		if state == "failed" || state == "unsupported" || state == "interrupted" {
			t.Fatalf("install ended in %s: %v", state, job)
		}
		time.Sleep(10 * time.Millisecond)
	}
	code, out, _ := env.runCLI(t, "agents", "status", "codex", "--json")
	if code != exitOK {
		t.Fatalf("status code=%d", code)
	}
	m := decodeJSON(t, out)
	if m["installed"] != true {
		t.Fatalf("codex should be installed after job: %v", m)
	}
	if m["source"] != "script" {
		t.Fatalf("unexpected source: %v", m)
	}
}

func TestAgentsUpdateRunsSelfUpdate(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, _, errOut := env.runCLI(t, "agents", "update", "codex")
	if code != exitOK {
		t.Fatalf("update code=%d stderr=%s", code, errOut)
	}
	for {
		_, out, _ := env.runCLI(t, "agents", "job", "codex", "--json")
		m := decodeJSON(t, out)
		job := m["job"].(map[string]any)
		state := job["state"].(string)
		if state == "succeeded" {
			break
		}
		if state == "failed" || state == "unsupported" || state == "interrupted" {
			t.Fatalf("update ended in %s: %v", state, job)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAgentsUpdateUnknownAgentUsage(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, _, errOut := env.runCLI(t, "agents", "update", "frobnicate")
	if code != exitUsage {
		t.Fatalf("unknown agent should be a usage error, got code=%d stderr=%s", code, errOut)
	}
	code, _, errOut = env.runCLI(t, "agents", "frobnicate")
	if code != exitUsage {
		t.Fatalf("unknown subcommand should be a usage error, got code=%d stderr=%s", code, errOut)
	}
}

func TestIntegrationRefusalSurfacesVerbatim(t *testing.T) {
	env := newDaemonEnv(t, func(e *daemonEnv) {
		registerSandboxIntegrations(t, e)
	})
	// rollback of an unmanaged file surfaces the honest refusal verbatim
	// with exit 4.
	code, _, errOut := env.runCLI(t, "integrations", "rollback", "codex")
	if code != exitRefused {
		t.Fatalf("code=%d want %d stderr=%s", code, exitRefused, errOut)
	}
	if !strings.Contains(errOut, "nothing to roll back") {
		t.Fatalf("refusal text: %q", errOut)
	}
}

func TestIntegrationApplyRollbackRoundTripThroughCLI(t *testing.T) {
	env := newDaemonEnv(t, func(e *daemonEnv) {
		registerSandboxIntegrations(t, e)
	})
	code, _, errOut := env.runCLI(t, "integrations", "apply", "codex")
	if code != exitOK {
		t.Fatalf("apply code=%d stderr=%s", code, errOut)
	}
	if code, _, errOut := env.runCLI(t, "integrations", "status", "codex"); code != exitOK {
		t.Fatalf("status code=%d stderr=%s", code, errOut)
	}
	// after apply, the file exists and is managed
	if !strings.Contains(env.stdout.String(), "yes") {
		t.Fatalf("status after apply: %q", env.stdout.String())
	}
	code, _, errOut = env.runCLI(t, "integrations", "rollback", "codex")
	if code != exitOK {
		t.Fatalf("rollback code=%d stderr=%s", code, errOut)
	}
}

func TestIntegrationApplyForceTakeoverThroughCLI(t *testing.T) {
	env := newDaemonEnv(t, func(e *daemonEnv) {
		registerSandboxIntegrations(t, e)
	})
	grokPath := filepath.Join(env.sandboxDir, "grok", "config.toml")
	userTable := "[model.prism-codex-main-gpt-5-2-codex]\nmodel = \"codex-main/gpt-5.2-codex\"\n"
	if err := os.MkdirAll(filepath.Dir(grokPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(grokPath, []byte("# user configuration\ntop_setting = \"keep\"\n\n"+userTable), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := env.runCLI(t, "integrations", "apply", "grok")
	if code != exitRefused {
		t.Fatalf("plain apply code=%d want %d stderr=%s", code, exitRefused, errOut)
	}
	if !strings.Contains(errOut, "--force") || out != "" {
		t.Fatalf("a retryable refusal names --force once, on stderr: stdout=%q stderr=%q", out, errOut)
	}
	code, _, errOut = env.runCLI(t, "integrations", "apply", "grok", "--force")
	if code != exitOK {
		t.Fatalf("forced apply code=%d stderr=%s", code, errOut)
	}
	code, _, errOut = env.runCLI(t, "integrations", "rollback", "grok")
	if code != exitOK {
		t.Fatalf("rollback code=%d stderr=%s", code, errOut)
	}
}

// registerSandboxIntegrations wires real integration modules with paths
// inside the test sandbox; the CLI process itself touches no files.
func TestIntegrationRollbackJournalConflictForceThroughCLI(t *testing.T) {
	env := newDaemonEnv(t, func(e *daemonEnv) {
		registerSandboxIntegrations(t, e)
	})
	modelsPath := filepath.Join(env.sandboxDir, "omp", "models.yml")
	if err := os.MkdirAll(filepath.Dir(modelsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(modelsPath, []byte("theme: dark\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := env.runCLI(t, "integrations", "apply", "omp"); code != exitOK {
		t.Fatalf("apply code=%d stderr=%s", code, errOut)
	}
	journalPath := filepath.Join(filepath.Dir(modelsPath), ".models.yml.prism-journal.json")
	if err := os.WriteFile(journalPath, []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := env.runCLI(t, "integrations", "rollback", "omp")
	if code != exitRefused || !strings.Contains(errOut, "--force") {
		t.Fatalf("plain rollback code=%d stderr=%s", code, errOut)
	}
	if code, _, errOut = env.runCLI(t, "integrations", "rollback", "omp", "--force"); code != exitOK {
		t.Fatalf("forced rollback code=%d stderr=%s", code, errOut)
	}
	if got, err := os.ReadFile(journalPath + ".bak"); err != nil || string(got) != "{broken" {
		t.Fatalf("backup %q %v", got, err)
	}
}

func registerSandboxIntegrations(t *testing.T, e *daemonEnv) {
	t.Helper()
	codexPath := filepath.Join(e.sandboxDir, "codex", "config.toml")
	grokPath := filepath.Join(e.sandboxDir, "grok", "config.toml")
	modelsPath := filepath.Join(e.sandboxDir, "omp", "models.yml")
	if err := e.registry.Register(integrations.NewCodex(integrations.CodexOptions{Port: 8787, ConfigPath: codexPath})); err != nil {
		t.Fatal(err)
	}
	if err := e.registry.Register(integrations.NewGrok(integrations.GrokOptions{Port: 8787, Models: integrations.DefaultPrismModels, ConfigPath: grokPath})); err != nil {
		t.Fatal(err)
	}
	if err := e.registry.Register(integrations.NewOmp(integrations.OmpOptions{Port: 8787, Models: integrations.DefaultPrismModels, ModelsPath: modelsPath})); err != nil {
		t.Fatal(err)
	}
}
func TestAuthLoginNoOpenFlow(t *testing.T) {
	env := newDaemonEnv(t, func(e *daemonEnv) {
		// The fake transitions the session to authorized on first Status
		// call so the poll loop terminates deterministically.
		e.auth.onStatus = func(sid string) auth.AuthStatus {
			return auth.AuthStatus{State: auth.StatusAuthorized}
		}
	})
	code, out, errOut := env.runCLI(t, "auth", "login", "codex", "--no-open")
	if code != exitOK {
		t.Fatalf("code=%d stderr=%s out=%s", code, errOut, out)
	}
	if !strings.Contains(out, "idp.example.com") {
		t.Fatalf("login URL not printed: %q", out)
	}
	if !strings.Contains(out, "authorized") {
		t.Fatalf("terminal state not printed: %q", out)
	}
}

func TestAuthLoginPollCancellable(t *testing.T) {
	env := newDaemonEnv(t, func(e *daemonEnv) {
		e.auth.onStatus = func(sid string) auth.AuthStatus {
			return auth.AuthStatus{State: auth.StatusPending}
		}
	})
	e := env
	e.stdout.Reset()
	e.stderr.Reset()
	cmd, err := parseCommand([]string{"auth", "login", "codex", "--no-open"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	err = cmd.run(ctx, e.rt)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("cancelled poll must error")
	}
	if elapsed > 3*time.Second {
		t.Fatalf("cancel took %v; polling ignored context", elapsed)
	}
}

func TestAuthStatusReport(t *testing.T) {
	env := newDaemonEnv(t, func(e *daemonEnv) {
		e.auth.status = map[string]auth.AuthStatus{"sess-9": {State: auth.StatusAuthorized}}
	})
	code, out, _ := env.runCLI(t, "auth", "status", "sess-9")
	if code != exitOK {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "authorized") {
		t.Fatalf("status output: %q", out)
	}
}

func TestAuthStatusNoSessionReportsProviders(t *testing.T) {
	env := newDaemonEnv(t, nil)
	code, out, _ := env.runCLI(t, "auth", "status")
	if code != exitOK {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "codex") || !strings.Contains(out, "antigravity") {
		t.Fatalf("status output: %q", out)
	}
}

func TestAuthSecretsNeverPrinted(t *testing.T) {
	env := newDaemonEnv(t, func(e *daemonEnv) {
		e.auth.status = map[string]auth.AuthStatus{"sess-1": {State: auth.StatusPending}}
	})
	// The fake auth URL carries a state nonce; the CLI must print the URL
	// (it is the authorization URL, safe) but no code/verifier exists in CLI
	// output because the CLI never receives one.
	code, out, _ := env.runCLI(t, "auth", "status", "sess-1")
	if code != exitOK {
		t.Fatalf("code=%d", code)
	}
	if strings.Contains(out, "code=") && !strings.Contains(out, "state=") {
		t.Fatal("authorization code appeared in output")
	}
}

// --- secret boundary ---

func TestNoSecretInStdoutStderrHelpOrErrors(t *testing.T) {
	env := newDaemonEnv(t, nil)
	secret := "sk-boundary-secret-12345"
	credFile := filepath.Join(env.sandboxDir, "c.txt")
	if err := os.WriteFile(credFile, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env.runCLI(t, "providers", "add", "secprov", "--wire", "chat",
		"--endpoint", "http://127.0.0.1:9000/v1", "--credential-file", credFile)
	env.runCLI(t, "providers", "list")
	env.runCLI(t, "providers", "list", "--json")
	env.runCLI(t, "status")
	env.runCLI(t, "doctor")
	env.runCLI(t, "help")
	all := env.stdout.String() + env.stderr.String()
	if strings.Contains(all, secret) {
		t.Fatal("secret leaked into CLI output")
	}
}

// --- helpers ---

func mustParse(t *testing.T, args ...string) *command {
	t.Helper()
	cmd, err := parseCommand(args)
	if err != nil {
		t.Fatalf("parse %v: %v", args, err)
	}
	return cmd
}

func TestParseCommandShapes(t *testing.T) {
	cmd := mustParse(t, "auth", "login", "codex", "--no-open", "--json")
	if cmd.verb != "auth-login" || !cmd.authNoOpen || !cmd.json || cmd.provider != "codex" {
		t.Fatalf("auth login parse: %+v", cmd)
	}
	cmd = mustParse(t, "accounts", "select", "codex", "codex:acc-1")
	if cmd.verb != "accounts-select" || cmd.id != "codex" || cmd.selectValue != "codex:acc-1" {
		t.Fatalf("select parse: %+v", cmd)
	}
	cmd = mustParse(t, "combos", "set", "c", "--strategy", "failover", "--target", "codex/m:2")
	if cmd.strategy != "failover" || len(cmd.targets) != 1 || cmd.targets[0].Weight != 2 {
		t.Fatalf("combos set parse: %+v", cmd)
	}
	cmd = mustParse(t, "providers", "add", "p", "--wire", "chat", "--endpoint", "u", "--model", "m1", "--model", "m2")
	if len(cmd.models) != 2 || cmd.baseURL != "u" {
		t.Fatalf("providers add parse: %+v", cmd)
	}
	cmd = mustParse(t, "integrations", "apply", "omp")
	if cmd.verb != "integrations-apply" || cmd.clientID != "omp" {
		t.Fatalf("integrations apply parse: %+v", cmd)
	}
}

func TestEscapePath(t *testing.T) {
	if got := escapePath("a/b"); got != "a%2Fb" {
		t.Fatalf("escapePath: %q", got)
	}
	if got := escapePath("plain-1.2"); got != "plain-1.2" {
		t.Fatalf("escapePath: %q", got)
	}
}

func TestTargetParsingVariants(t *testing.T) {
	tgt, err := parseTarget("codex/gpt-5.3:2")
	if err != nil || tgt.Provider != "codex" || tgt.Model != "gpt-5.3" || tgt.Weight != 2 {
		t.Fatalf("target: %+v err=%v", tgt, err)
	}
	tgt, err = parseTarget("codex/gpt-5.3")
	if err != nil || tgt.Weight != 0 {
		t.Fatalf("target: %+v err=%v", tgt, err)
	}
	if _, err = parseTarget("noprovider"); err == nil {
		t.Fatal("expected failure")
	}
	if _, err = parseTarget("a/b:-1"); err == nil {
		t.Fatal("expected failure for negative weight")
	}
}

func TestStatsParseRanges(t *testing.T) {
	cmd := mustParse(t, "stats")
	if cmd.verb != "stats" || cmd.statsRange != "24h" || cmd.json {
		t.Fatalf("stats default parse: %+v", cmd)
	}
	for _, rng := range []string{"1h", "24h", "7d", "30d", "all"} {
		cmd := mustParse(t, "stats", "--range", rng, "--json")
		if cmd.verb != "stats" || cmd.statsRange != rng || !cmd.json {
			t.Fatalf("stats --range %s parse: %+v", rng, cmd)
		}
	}
	if _, err := parseCommand([]string{"stats", "--range", "bogus"}); err == nil {
		t.Fatal("expected parse failure for invalid --range")
	} else if ue, ok := err.(*usageError); !ok || ue.help != helpStats {
		t.Fatalf("invalid --range error = %T %v, want usageError with stats help", err, err)
	}
	if _, err := parseCommand([]string{"stats", "extra"}); err == nil {
		t.Fatal("expected parse failure for unexpected argument")
	}
	if _, err := parseCommand([]string{"stats", "--bogus"}); err == nil {
		t.Fatal("expected parse failure for unknown flag")
	}
}

// --- connect ---

const connectKey = "sk-connect-secret-value"

func connectTestLink(id string, models ...string) string {
	return connectlink.Link{
		ID:        id,
		Wire:      "chat",
		Endpoints: []string{"http://10.0.0.1:8080/v1", "http://10.0.0.2:8080/v1"},
		Models:    models,
		Key:       connectKey,
	}.String()
}

func TestConnectAddsProviderWithoutPrintingKey(t *testing.T) {
	env := newDaemonEnv(t, nil)
	before := env.cfg.Get().Generation
	code, out, errOut := env.runCLI(t, "connect", connectTestLink("edge", "m1"))
	if code != exitOK {
		t.Fatalf("code=%d stderr=%s", code, errOut)
	}
	saved := fmt.Sprintf("provider saved: edge (generation %d)", before+1)
	for _, want := range []string{"id:       edge", "endpoint: http://10.0.0.1:8080/v1 (primary)", "endpoint: http://10.0.0.2:8080/v1", "mode:     failover", "models:   m1", "key:      sk-c…", saved} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out+errOut, connectKey) {
		t.Fatalf("key printed: stdout=%q stderr=%q", out, errOut)
	}
	p, ok := env.cfg.Get().Config.Providers["edge"]
	if !ok || p.BaseURL != "http://10.0.0.1:8080/v1" || !slices.Equal(p.FallbackBaseURLs, []string{"http://10.0.0.2:8080/v1"}) || !slices.Equal(p.Models, []string{"m1"}) {
		t.Fatalf("stored = %+v", p)
	}
	list, err := env.clientList(t)
	if err != nil {
		t.Fatal(err)
	}
	for _, pr := range list.Providers {
		if pr.ID == "edge" && pr.Credential.State != "set" {
			t.Fatalf("credential state = %q", pr.Credential.State)
		}
	}

	code, out, errOut = env.runCLI(t, "connect", connectTestLink("gw"), "--json")
	if code != exitOK {
		t.Fatalf("json code=%d stderr=%s", code, errOut)
	}
	if m := decodeJSON(t, out); m["applied"] != true || m["provider"] == nil {
		t.Fatalf("connect json: %v", m)
	}
	if !strings.Contains(errOut, "warning:") {
		t.Fatalf("missing discovery warning on stderr: %q", errOut)
	}
	if strings.Contains(out+errOut, connectKey) {
		t.Fatalf("key printed: stdout=%q stderr=%q", out, errOut)
	}
}

func TestConnectDryRunChangesNothing(t *testing.T) {
	env := newDaemonEnv(t, nil)
	before := env.cfg.Get().Generation
	code, out, errOut := env.runCLI(t, "connect", connectTestLink("edge", "m1"), "--dry-run")
	if code != exitOK {
		t.Fatalf("code=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "nothing changed") || strings.Contains(out, "provider saved") || strings.Contains(out+errOut, connectKey) {
		t.Fatalf("dry run output: %q", out)
	}
	snap := env.cfg.Get()
	if _, ok := snap.Config.Providers["edge"]; ok || snap.Generation != before {
		t.Fatalf("dry run wrote: generation %d -> %d", before, snap.Generation)
	}
}

func TestConnectDryRunPrintsModelWires(t *testing.T) {
	env := newDaemonEnv(t, nil)
	link := "prism://connect?v=1&id=edge&wire=responses&endpoint=http://10.0.0.1:8080/v1&model=m1&model=m2&modelWire=m2:messages&key=" + connectKey
	code, out, errOut := env.runCLI(t, "connect", link, "--dry-run")
	if code != exitOK {
		t.Fatalf("code=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "wire:     responses\n") || !strings.Contains(out, "wire:     messages for m2\n") || strings.Contains(out, "for m1") {
		t.Fatalf("dry run output: %q", out)
	}
}

func TestConnectAcceptsWebLink(t *testing.T) {
	env := newDaemonEnv(t, nil)
	web := "https://edge.example/connect#" + strings.TrimPrefix(connectTestLink("edge", "m1"), "prism://connect?")
	code, out, errOut := env.runCLI(t, "connect", web)
	if code != exitOK {
		t.Fatalf("code=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "provider saved: edge") || strings.Contains(out+errOut, connectKey) {
		t.Fatalf("web link output: stdout=%q stderr=%q", out, errOut)
	}
	if p, ok := env.cfg.Get().Config.Providers["edge"]; !ok || p.BaseURL != "http://10.0.0.1:8080/v1" {
		t.Fatalf("stored = %+v", p)
	}
}

func TestConnectRefusals(t *testing.T) {
	env := newDaemonEnv(t, nil)
	before := env.cfg.Get().Generation
	code, _, errOut := env.runCLI(t, "connect", "prism://connect?v=2&id=edge&wire=chat&endpoint=http://10.0.0.1:8080/v1&key="+connectKey)
	if code != exitFailure || !strings.Contains(errOut, "invalid_link") || strings.Contains(errOut, connectKey) {
		t.Fatalf("bad link: code=%d stderr=%q", code, errOut)
	}
	code, out, errOut := env.runCLI(t, "connect", connectTestLink("custom-resp", "m1"))
	if code != exitConflict || !strings.Contains(errOut, "already_exists") || strings.Contains(out+errOut, "re-run") {
		t.Fatalf("existing id: code=%d stderr=%q", code, errOut)
	}
	if env.cfg.Get().Generation != before {
		t.Fatal("refused connect changed the config")
	}
	for _, args := range [][]string{
		{"connect"},
		{"connect", connectTestLink("edge"), "--stdin"},
		{"connect", connectTestLink("edge"), connectTestLink("gw")},
	} {
		if code, _, _ := env.runCLI(t, args...); code != exitUsage {
			t.Errorf("%v: code=%d want %d", args[:1], code, exitUsage)
		}
	}
	if cmd := mustParse(t, "connect", "--stdin", "--dry-run", "--json"); !cmd.linkStdin || !cmd.dryRun || !cmd.json || cmd.link != "" {
		t.Fatalf("connect --stdin parse: %+v", cmd)
	}
}
