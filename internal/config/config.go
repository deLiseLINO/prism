package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/deLiseLINO/prism/internal/catalog"
	"github.com/deLiseLINO/prism/internal/integrations"
)

const SchemaVersion = 1

type Wire string

const (
	WireCodex             Wire = "codex"
	WireAntigravity       Wire = "antigravity"
	WireOpenAIResponses   Wire = "responses"
	WireAnthropicMessages Wire = "messages"
	WireOpenAIChat        Wire = "chat"
	WireCline             Wire = "cline"
	WireGoogle            Wire = "google"
)

func (w Wire) valid() bool {
	switch w {
	case WireCodex, WireAntigravity, WireOpenAIResponses, WireAnthropicMessages, WireOpenAIChat, WireCline, WireGoogle:
		return true
	}
	return false
}

func (w Wire) Custom() bool {
	return w == WireOpenAIResponses || w == WireAnthropicMessages || w == WireOpenAIChat || w == WireGoogle
}

// RotatesRefreshToken reports whether a login wire's token endpoint issues a
// new refresh token on every refresh and voids the old one. Such a grant can
// live on one machine only.
func (w Wire) RotatesRefreshToken() bool {
	return w == WireCodex || w == WireCline
}

// SingleAccount reports whether a login wire keeps one signed-in account per
// provider: a new login replaces the previous one.
func (w Wire) SingleAccount() bool {
	return w == WireCline
}

type ComboStrategy string

const (
	ComboFailover   ComboStrategy = "failover"
	ComboRoundRobin ComboStrategy = "round_robin"
)

var (
	ErrStaleGeneration      = errors.New("config: stale generation")
	ErrCorrupt              = errors.New("config: corrupt document")
	ErrUnknownWire          = errors.New("config: unknown wire")
	ErrUnknownComboStrategy = errors.New("config: unknown combo strategy")
	ErrMalformedAlias       = errors.New("config: malformed alias")
	ErrInvalidTarget        = errors.New("config: invalid route target")
	ErrInvalidValue         = errors.New("config: invalid value")
	ErrEmptyField           = errors.New("config: empty field")
)

type Document struct {
	Version       int                            `json:"version"`
	Daemon        Daemon                         `json:"daemon"`
	ContextWindow int                            `json:"contextWindow,omitempty"`
	Providers     map[string]Provider            `json:"providers"`
	Combos        map[string]Combo               `json:"combos"`
	Routes        map[string]string              `json:"routes"`
	Aliases       map[string]string              `json:"aliases"`
	Hosts         map[string]Host                `json:"hosts,omitempty"`
	Integrations  map[string]IntegrationSettings `json:"integrations,omitempty"`
	VisionSidecar VisionSidecarSettings          `json:"visionSidecar,omitempty"`
	// AutoPromptCache nil means on: Prism adds OpenAI-style implicit cache
	// breakpoints to Chat Completions and Responses requests bound for an
	// Anthropic target.
	AutoPromptCache *bool `json:"autoPromptCache,omitempty"`
	// Experimental holds the app's experimental flags someone has switched,
	// on or off. They belong to this machine; only the provider layout flags
	// sync to hosts.
	Experimental map[string]bool `json:"experimental,omitempty"`
	// ProviderRenames is the append-only rename ledger; see ProviderRename.
	ProviderRenames []ProviderRename `json:"providerRenames,omitempty"`
	catalog         catalogLookup    `json:"-"`
}

// AutoPromptCacheEnabled reports whether Prism adds implicit cache
// breakpoints to Chat Completions and Responses requests.
func (d Document) AutoPromptCacheEnabled() bool {
	return d.AutoPromptCache == nil || *d.AutoPromptCache
}

// The experimental flags that change how client configs name the providers.
const (
	// FlagSplitProviders gives a client one provider per Prism provider.
	FlagSplitProviders = "splitProviders"
	// FlagDirectProviders does the same and points each one at its upstream,
	// so requests bypass the daemon. It wins over FlagSplitProviders.
	FlagDirectProviders = "directProviders"
)

type IntegrationSettings struct {
	Enabled bool `json:"enabled"`
}

// Host is a remote machine that runs its own prismd. DaemonPort is zero until
// that daemon is installed and registered. AutoSync nil means on: the main
// daemon pushes its portable config to the host.
type Host struct {
	Address    string `json:"address"`
	DaemonPort int    `json:"daemonPort,omitempty"`
	AutoSync   *bool  `json:"autoSync,omitempty"`
}

func (h Host) SyncEnabled() bool { return h.AutoSync == nil || *h.AutoSync }

type Daemon struct {
	Listen string `json:"listen"`
}

type ModelMode string

const (
	// ModelModeLogical stores collapsed family ids; the antigravity runner
	// resolves the wire id per request. ModelModeRaw stores the raw wire ids
	// discovery reported; routing and the request envelope pass them through.
	ModelModeLogical ModelMode = "logical"
	ModelModeRaw     ModelMode = "raw"
)

func (m ModelMode) Valid() bool { return m == "" || m == ModelModeLogical || m == ModelModeRaw }

// EndpointMode says how requests use a provider's BaseURL and
// FallbackBaseURLs. Failover, the default, sends every request to BaseURL
// first. Spread pins each client session to one of all the addresses.
type EndpointMode string

const (
	EndpointModeFailover EndpointMode = "failover"
	EndpointModeSpread   EndpointMode = "spread"
)

func (m EndpointMode) Valid() bool {
	return m == "" || m == EndpointModeFailover || m == EndpointModeSpread
}

// Spread reports whether requests are spread across all addresses.
func (p Provider) Spread() bool { return p.EndpointMode == EndpointModeSpread }

type ModelCatalog struct {
	BaseURL   string   `json:"baseURL"`
	Account   string   `json:"account"`
	Project   string   `json:"project"`
	RawModels []string `json:"rawModels"`
}

type Provider struct {
	Wire    Wire   `json:"wire"`
	BaseURL string `json:"baseURL,omitempty"`
	// FallbackBaseURLs are further instances of the same service, tried
	// when an address is unreachable, unavailable or rate limited. They
	// share BaseURL's credential.
	FallbackBaseURLs []string                   `json:"fallbackBaseURLs,omitempty"`
	EndpointMode     EndpointMode               `json:"endpointMode,omitempty"`
	APIKeyRef        string                     `json:"apiKeyRef,omitempty"`
	DefaultModel     string                     `json:"defaultModel,omitempty"`
	ModelMode        ModelMode                  `json:"modelMode,omitempty"`
	ModelCatalogs    []ModelCatalog             `json:"modelCatalogs,omitempty"`
	Models           []string                   `json:"models,omitempty"`
	DisabledModels   []string                   `json:"disabledModels,omitempty"`
	SyncedModels     []string                   `json:"syncedModels,omitempty"`
	Discovered       map[string]DiscoveredFacts `json:"discovered,omitempty"`
	ModelSettings    map[string]ModelSettings   `json:"modelSettings,omitempty"`
	Enabled          *bool                      `json:"enabled,omitempty"`
	// Discovery turns model discovery off when false. With it on, the
	// daemon keeps adding the models the provider lists to Models, next to
	// the ones set by hand.
	Discovery *bool         `json:"discovery,omitempty"`
	Pool      *PoolSettings `json:"pool,omitempty"`
	Wait      *WaitSettings `json:"wait,omitempty"`
	// AutoPromptCache overrides the document's AutoPromptCache for this
	// provider; nil follows it.
	AutoPromptCache *bool `json:"autoPromptCache,omitempty"`
	// Direct overrides FlagDirectProviders for this provider; nil follows it.
	// On, clients that can hold several providers call it without the daemon.
	Direct *bool `json:"direct,omitempty"`
}

func (p Provider) IsEnabled() bool { return p.Enabled == nil || *p.Enabled }

// DiscoveryEnabled reports whether the daemon lists the provider's models.
func (p Provider) DiscoveryEnabled() bool { return p.Discovery == nil || *p.Discovery }

// ResolveAutoPromptCache reports whether Prism adds implicit cache breakpoints
// to OpenAI-protocol requests sent to providerID: the provider's own setting,
// else the document's.
func (d Document) ResolveAutoPromptCache(providerID string) bool {
	if v := d.Providers[providerID].AutoPromptCache; v != nil {
		return *v
	}
	return d.AutoPromptCacheEnabled()
}

// DirectProvider reports whether clients should call providerID themselves
// instead of going through the daemon.
func (d Document) DirectProvider(providerID string) bool {
	if v := d.Providers[providerID].Direct; v != nil {
		return *v
	}
	return d.Experimental[FlagDirectProviders]
}

// AnyDirectProvider reports whether a provider's own setting makes it direct.
func (d Document) AnyDirectProvider() bool {
	for _, p := range d.Providers {
		if p.Direct != nil && *p.Direct {
			return true
		}
	}
	return false
}

const DefaultContextWindow = 256000

type ModelSettings struct {
	ContextWindow int `json:"contextWindow,omitempty"`
	// MaxOutput overrides the model's output token limit; zero keeps the
	// listing or catalog value.
	MaxOutput        int      `json:"maxOutput,omitempty"`
	ImageInput       *bool    `json:"imageInput,omitempty"`
	AudioInput       *bool    `json:"audioInput,omitempty"`
	VideoInput       *bool    `json:"videoInput,omitempty"`
	ReasoningEfforts []string `json:"reasoningEfforts,omitempty"`
	Wire             Wire     `json:"wire,omitempty"`
	// Cost overrides the model's list price. Nil keeps the catalog price; a
	// price with every leg zero marks the model free.
	Cost *ModelCost `json:"cost,omitempty"`
	// Alias is the name clients see and request for this model instead of
	// its stored id. The stored id stays the upstream id: discovery, sync,
	// disabled models and these settings keep keying on it, and requests
	// reach the upstream under it. Empty means no alias.
	Alias string `json:"alias,omitempty"`
}

// ModelCost is a manually set list price in USD per million tokens.
type ModelCost struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cacheRead"`
	CacheWrite float64 `json:"cacheWrite"`
}

func (c ModelCost) valid() bool {
	for _, v := range []float64{c.Input, c.Output, c.CacheRead, c.CacheWrite} {
		if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return true
}

// ExposedName is the name clients use for a stored model: its alias when one
// is set, the stored id otherwise.
func (p Provider) ExposedName(model string) string {
	if alias := p.ModelSettings[model].Alias; alias != "" {
		return alias
	}
	return model
}

// ResolveModelName maps a name a client used back to the stored model id: the
// model that carries name as its alias, else name itself. Validation keeps an
// alias off every stored id, so a stored id always resolves to itself and a
// route, combo or client config written before an alias was set keeps working.
func (p Provider) ResolveModelName(name string) string {
	for model, s := range p.ModelSettings {
		if s.Alias != "" && s.Alias == name && model != name {
			return model
		}
	}
	return name
}

// ModelKind separates listed models that do not serve chat turns from the
// chat models every other surface routes to. The zero value is a chat model.
type ModelKind string

// ModelKindImage marks a model that only generates images; it is served by
// the images route and kept out of chat routing and chat client models.
const ModelKindImage ModelKind = "image"

type DiscoveredFacts struct {
	ContextWindow *int  `json:"contextWindow,omitempty"`
	MaxOutput     *int  `json:"maxOutput,omitempty"`
	Image         *bool `json:"image,omitempty"`
	Audio         *bool `json:"audio,omitempty"`
	Video         *bool `json:"video,omitempty"`
	// VideoRead is set for a model whose Responses API runs the video_read
	// tool.
	VideoRead bool      `json:"videoRead,omitempty"`
	Kind      ModelKind `json:"kind,omitempty"`
}

func (d *DiscoveredFacts) UnmarshalJSON(b []byte) error {
	var raw struct {
		ContextWindow *int      `json:"contextWindow"`
		MaxOutput     *int      `json:"maxOutput"`
		Image         *bool     `json:"image"`
		Audio         *bool     `json:"audio"`
		Video         *bool     `json:"video"`
		VideoRead     bool      `json:"videoRead"`
		Kind          ModelKind `json:"kind"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	d.Image, d.Audio, d.Video, d.VideoRead = raw.Image, raw.Audio, raw.Video, raw.VideoRead
	if raw.ContextWindow != nil && *raw.ContextWindow > 0 {
		d.ContextWindow = raw.ContextWindow
	}
	if raw.MaxOutput != nil && *raw.MaxOutput > 0 {
		d.MaxOutput = raw.MaxOutput
	}
	d.Kind = ""
	if raw.Kind == ModelKindImage {
		d.Kind = raw.Kind
	}
	return nil
}

// ImageModel reports whether a configured model of an OpenAI-compatible
// provider was listed as an image generation model.
func (d Document) ImageModel(providerID, model string) bool {
	p, ok := d.Providers[providerID]
	if !ok || !slices.Contains(p.Models, model) || p.Discovered[model].Kind != ModelKindImage {
		return false
	}
	switch d.ResolveWire(providerID, model) {
	case WireOpenAIChat, WireOpenAIResponses:
		return true
	}
	return false
}

type catalogLookup interface {
	Lookup(modelID string) catalog.Facts
}

func (d *Document) setCatalog(c catalogLookup) {
	if d == nil {
		return
	}
	d.catalog = c
}

func (d Document) catalogFacts(model string) catalog.Facts {
	if d.catalog == nil {
		return catalog.Facts{}
	}
	return d.catalog.Lookup(model)
}

func (d Document) MessagesThinking(model string) (bool, *catalog.Budget) {
	facts := d.catalogFacts(model)
	return len(facts.Efforts) > 0, facts.Budget
}

// CostSource is a model's list price and where it came from: "manual"
// (modelSettings), "catalog", or "none" with a nil Cost.
type CostSource struct {
	Cost   *catalog.Cost
	Source string
}

// ResolveCost is the model's list price, nil when unknown.
func (d Document) ResolveCost(providerID, model string) *catalog.Cost {
	return d.ResolveCostSource(providerID, model).Cost
}

func (d Document) ResolveCostSource(providerID, model string) CostSource {
	if s, ok := d.Providers[providerID].ModelSettings[model]; ok && s.Cost != nil {
		c := &catalog.Cost{Input: s.Cost.Input, Output: s.Cost.Output, CacheRead: s.Cost.CacheRead, CacheWrite: s.Cost.CacheWrite}
		if base := d.catalogFacts(model).Cost; base != nil {
			c.LongContext = base.LongContext
		}
		return CostSource{Cost: c, Source: "manual"}
	}
	return d.ResolveCostFallback(model)
}

// ResolveCostFallback is the price without the manual override.
func (d Document) ResolveCostFallback(model string) CostSource {
	if c := d.catalogFacts(model).Cost; c != nil {
		return CostSource{Cost: c, Source: "catalog"}
	}
	return CostSource{Source: "none"}
}

func (d Document) ResolveContextWindow(providerID, model string) int {
	n, _ := d.contextFallback(providerID, model, true)
	return n
}

func (d Document) ResolveMaxOutput(providerID, model string) int {
	return d.ResolveMaxOutputSource(providerID, model).MaxOutput
}

func (d Document) ResolveMaxOutputSource(providerID, model string) MaxOutputSource {
	if s, ok := d.Providers[providerID].ModelSettings[model]; ok && s.MaxOutput > 0 {
		return MaxOutputSource{MaxOutput: s.MaxOutput, Source: "manual"}
	}
	return d.ResolveMaxOutputFallback(providerID, model)
}

// ResolveMaxOutputFallback is the output limit without the manual override:
// what the model returns to when the override is cleared.
func (d Document) ResolveMaxOutputFallback(providerID, model string) MaxOutputSource {
	if facts, ok := d.Providers[providerID].Discovered[model]; ok && facts.MaxOutput != nil && *facts.MaxOutput > 0 {
		return MaxOutputSource{MaxOutput: *facts.MaxOutput, Source: "listing"}
	}
	if n := d.catalogFacts(model).MaxOutput; n > 0 {
		return MaxOutputSource{MaxOutput: n, Source: "catalog"}
	}
	return MaxOutputSource{Source: "none"}
}

func (d Document) contextFallback(providerID, model string, includeManual bool) (int, string) {
	if p, ok := d.Providers[providerID]; ok {
		if includeManual {
			if s, ok := p.ModelSettings[model]; ok && s.ContextWindow > 0 {
				return s.ContextWindow, "manual"
			}
		}
		if facts, ok := p.Discovered[model]; ok && facts.ContextWindow != nil && *facts.ContextWindow > 0 {
			return *facts.ContextWindow, "listing"
		}
	}
	if n := d.catalogFacts(model).ContextWindow; n > 0 {
		return n, "catalog"
	}
	if d.ContextWindow > 0 {
		return d.ContextWindow, "global"
	}
	return DefaultContextWindow, "global"
}

func (d Document) ResolveImageInput(providerID, model string) bool {
	on, _ := d.imageResolution(providerID, model)
	return on
}

func (d Document) ResolveWire(providerID, model string) Wire {
	p := d.Providers[providerID]
	if s, ok := p.ModelSettings[model]; ok && s.Wire != "" {
		return s.Wire
	}
	return p.Wire
}

func (d Document) imageResolution(providerID, model string) (bool, string) {
	if s, ok := d.Providers[providerID].ModelSettings[model]; ok && s.ImageInput != nil {
		return *s.ImageInput, "manual"
	}
	return d.imageFallback(providerID, model)
}

// ResolveImageFallback is the image input without the manual override: what
// the model returns to when the override is cleared.
func (d Document) ResolveImageFallback(providerID, model string) bool {
	on, _ := d.imageFallback(providerID, model)
	return on
}

func (d Document) imageFallback(providerID, model string) (bool, string) {
	if facts, ok := d.Providers[providerID].Discovered[model]; ok && facts.Image != nil {
		return *facts.Image, "listing"
	}
	if img := d.catalogFacts(model).Image; img != nil && *img {
		return true, "catalog"
	}
	return false, "none"
}

// ResolveAudioInput reports whether a model takes sound. The catalog is not
// asked: it describes the model, while a gateway in front of it may refuse
// the files.
func (d Document) ResolveAudioInput(providerID, model string) bool {
	if !d.ResolveWire(providerID, model).carriesMedia() {
		return false
	}
	if on := d.Providers[providerID].ModelSettings[model].AudioInput; on != nil {
		return *on
	}
	return d.ResolveAudioFallback(providerID, model)
}

// ResolveAudioFallback is the audio input without the manual override.
func (d Document) ResolveAudioFallback(providerID, model string) bool {
	on := d.Providers[providerID].Discovered[model].Audio
	return on != nil && *on
}

// ResolveVideoInput reports whether a model takes video.
func (d Document) ResolveVideoInput(providerID, model string) bool {
	if !d.ResolveWire(providerID, model).carriesMedia() {
		return false
	}
	if on := d.Providers[providerID].ModelSettings[model].VideoInput; on != nil {
		return *on
	}
	return d.ResolveVideoFallback(providerID, model)
}

// ResolveVideoFallback is the video input without the manual override. On the
// Responses wire video goes through the video_read tool, and a listing that
// only names video does not promise that tool. A model listed with the tool
// takes video through it alone, so the other wires leave video off.
func (d Document) ResolveVideoFallback(providerID, model string) bool {
	facts := d.Providers[providerID].Discovered[model]
	if d.ResolveWire(providerID, model) == WireOpenAIResponses {
		return facts.VideoRead
	}
	return facts.Video != nil && *facts.Video && !facts.VideoRead
}

// carriesMedia reports whether requests on w can hold sound and video.
func (w Wire) carriesMedia() bool {
	switch w {
	case WireOpenAIChat, WireOpenAIResponses, WireGoogle:
		return true
	}
	return false
}

type ContextSource struct {
	Window int
	Source string
}

type ImageSource struct {
	Image  bool
	Source string
}

type MaxOutputSource struct {
	MaxOutput int
	Source    string
}

func (d Document) ResolveContextSource(providerID, model string) ContextSource {
	n, src := d.contextFallback(providerID, model, false)
	return ContextSource{Window: n, Source: src}
}

func (d Document) ResolveImageSource(providerID, model string) ImageSource {
	on, src := d.imageResolution(providerID, model)
	return ImageSource{Image: on, Source: src}
}

type EffortsSource struct {
	Efforts []string
	Source  string
}

func (d Document) ResolveReasoningEfforts(providerID, model string) []string {
	return d.ResolveEffortsSource(providerID, model).Efforts
}

func (d Document) ResolveEffortsSource(providerID, model string) EffortsSource {
	if p, ok := d.Providers[providerID]; ok {
		if s, ok := p.ModelSettings[model]; ok && len(s.ReasoningEfforts) > 0 {
			return EffortsSource{Efforts: slices.Clone(s.ReasoningEfforts), Source: "manual"}
		}
	}
	if efforts := d.catalogFacts(model).Efforts; len(efforts) > 0 {
		return EffortsSource{Efforts: efforts, Source: "catalog"}
	}
	return EffortsSource{Source: "none"}
}

// DefaultReasoningEffort is the rung a client starts on for a model with
// these efforts: medium when the ladder carries it, else high, else the first
// rung. It is empty when the efforts are unknown.
func DefaultReasoningEffort(efforts []string) string {
	for _, want := range []string{"medium", "high"} {
		if slices.Contains(efforts, want) {
			return want
		}
	}
	if len(efforts) > 0 {
		return efforts[0]
	}
	return ""
}

type PoolSettings struct {
	PinnedAccount string `json:"pinnedAccount,omitempty"`
	AccountsPath  string `json:"accountsPath,omitempty"`
}

// WaitSettings bounds how long a provider may stay silent during a streamed
// response. A nil field takes the runtime default, an explicit zero disables
// that budget, and a positive value is milliseconds.
type WaitSettings struct {
	FirstProgressMs *int64 `json:"firstProgressMs,omitempty"`
	IdleMs          *int64 `json:"idleMs,omitempty"`
}

const maxWaitMs = int64(math.MaxInt64 / int64(time.Millisecond))

func (w WaitSettings) IsZero() bool { return w.FirstProgressMs == nil && w.IdleMs == nil }

func (w WaitSettings) validate() error {
	if w.FirstProgressMs != nil && (*w.FirstProgressMs < 0 || *w.FirstProgressMs > maxWaitMs) {
		return fmt.Errorf("%w: firstProgressMs %d", ErrInvalidValue, *w.FirstProgressMs)
	}
	if w.IdleMs != nil && (*w.IdleMs < 0 || *w.IdleMs > maxWaitMs) {
		return fmt.Errorf("%w: idleMs %d", ErrInvalidValue, *w.IdleMs)
	}
	return nil
}

func (w *WaitSettings) clone() *WaitSettings {
	if w == nil {
		return nil
	}
	out := WaitSettings{}
	if w.FirstProgressMs != nil {
		v := *w.FirstProgressMs
		out.FirstProgressMs = &v
	}
	if w.IdleMs != nil {
		v := *w.IdleMs
		out.IdleMs = &v
	}
	return &out
}

type Target struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Weight   int    `json:"weight"`
}

type Combo struct {
	Targets     []Target      `json:"targets"`
	Strategy    ComboStrategy `json:"strategy"`
	StickyLimit int           `json:"stickyLimit"`
	Alias       string        `json:"alias,omitempty"`
	NativeAlias string        `json:"nativeAlias,omitempty"`
	DisplayName string        `json:"displayName,omitempty"`
	ImageInput  bool          `json:"imageInput,omitempty"`
}

func (d Document) validate() error {
	if d.Version != SchemaVersion {
		return fmt.Errorf("%w: version %d", ErrCorrupt, d.Version)
	}
	if d.Daemon.Listen != "" {
		if _, _, err := net.SplitHostPort(d.Daemon.Listen); err != nil {
			return fmt.Errorf("%w: daemon.listen %q", ErrInvalidValue, d.Daemon.Listen)
		}
	}
	if d.ContextWindow < 0 {
		return fmt.Errorf("%w: contextWindow %d", ErrInvalidValue, d.ContextWindow)
	}
	for id, p := range d.Providers {
		if id == "" {
			return fmt.Errorf("%w: provider id", ErrEmptyField)
		}
		if !p.ModelMode.Valid() {
			return fmt.Errorf("%w: providers.%s.modelMode %q", ErrInvalidValue, id, p.ModelMode)
		}
		if !p.Wire.valid() {
			return fmt.Errorf("%w: providers.%s.wire %q", ErrUnknownWire, id, p.Wire)
		}
		if needsBaseURL(p.Wire) && p.BaseURL == "" {
			return fmt.Errorf("%w: providers.%s.baseURL required for wire %q", ErrInvalidValue, id, p.Wire)
		}
		if err := p.validateEndpoints(id); err != nil {
			return err
		}
		for _, m := range p.DisabledModels {
			if !contains(p.Models, m) {
				return fmt.Errorf("%w: providers.%s.disabledModels %q does not name a configured model", ErrInvalidValue, id, m)
			}
		}
		if err := p.validateModelSettings(id); err != nil {
			return err
		}
		if p.Pool != nil {
			if err := p.Pool.validate(); err != nil {
				return fmt.Errorf("providers.%s.pool: %w", id, err)
			}
		}
		if p.Wait != nil {
			if err := p.Wait.validate(); err != nil {
				return fmt.Errorf("providers.%s.wait: %w", id, err)
			}
		}
	}
	for id, c := range d.Combos {
		if id == "" {
			return fmt.Errorf("%w: combo id", ErrEmptyField)
		}
		switch c.Strategy {
		case ComboFailover, ComboRoundRobin:
		default:
			return fmt.Errorf("%w: combos.%s.strategy %q", ErrUnknownComboStrategy, id, c.Strategy)
		}
		if c.StickyLimit < 0 {
			return fmt.Errorf("%w: combos.%s.stickyLimit %d", ErrInvalidValue, id, c.StickyLimit)
		}
		if len(c.Targets) == 0 {
			return fmt.Errorf("%w: combos.%s.targets", ErrEmptyField, id)
		}
		for _, t := range c.Targets {
			if err := d.validateTarget(t.Provider, t.Model); err != nil {
				return fmt.Errorf("combos.%s.targets: %w", id, err)
			}
			if t.Weight < 0 {
				return fmt.Errorf("%w: combos.%s.targets.weight %d", ErrInvalidValue, id, t.Weight)
			}
		}
	}
	if d.VisionSidecar.Enabled {
		if err := d.validateVisionSidecar(); err != nil {
			return err
		}
	}
	for k, v := range d.Routes {
		if err := d.validateAliasKey(k); err != nil {
			return err
		}
		if err := d.validateRouteValue(v); err != nil {
			return fmt.Errorf("routes.%s: %w", k, err)
		}
	}
	for k, v := range d.Aliases {
		if err := d.validateAliasKey(k); err != nil {
			return err
		}
		if err := d.validateRouteValue(v); err != nil {
			return fmt.Errorf("aliases.%s: %w", k, err)
		}
	}
	for id, h := range d.Hosts {
		if id == "" {
			return fmt.Errorf("%w: host id", ErrEmptyField)
		}
		if strings.TrimSpace(h.Address) == "" {
			return fmt.Errorf("%w: hosts.%s.address", ErrEmptyField, id)
		}
		if h.DaemonPort < 0 || h.DaemonPort > 65535 {
			return fmt.Errorf("%w: hosts.%s.daemonPort", ErrInvalidValue, id)
		}
	}
	for id := range d.Integrations {
		if id == "" {
			return fmt.Errorf("%w: integration id", ErrEmptyField)
		}
		if _, ok := integrations.ValidID(id); !ok {
			return fmt.Errorf("%w: integrations.%s", ErrInvalidValue, id)
		}
	}
	return d.validateRenames()
}

func (p Provider) validateModelSettings(providerID string) error {
	if err := p.validateModelAliases(providerID); err != nil {
		return err
	}
	for model, s := range p.ModelSettings {
		if model == "" {
			return fmt.Errorf("%w: providers.%s.modelSettings model key", ErrEmptyField, providerID)
		}
		if len(p.Models) > 0 && !slices.Contains(p.Models, model) {
			return fmt.Errorf("%w: providers.%s.modelSettings[%s] does not name a configured model", ErrInvalidValue, providerID, model)
		}

		if s.ContextWindow < 0 {
			return fmt.Errorf("%w: providers.%s.modelSettings[%s].contextWindow", ErrInvalidValue, providerID, model)
		}
		if s.MaxOutput < 0 {
			return fmt.Errorf("%w: providers.%s.modelSettings[%s].maxOutput", ErrInvalidValue, providerID, model)
		}
		if s.Cost != nil && !s.Cost.valid() {
			return fmt.Errorf("%w: providers.%s.modelSettings[%s].cost", ErrInvalidValue, providerID, model)
		}

		for _, e := range s.ReasoningEfforts {
			if !validReasoningEffort(e) {
				return fmt.Errorf("%w: providers.%s.modelSettings[%s].reasoningEfforts %q", ErrInvalidValue, providerID, model, e)
			}
		}

		if s.Wire != "" {
			if !s.Wire.Custom() {
				return fmt.Errorf("%w: providers.%s.modelSettings[%s].wire %q", ErrUnknownWire, providerID, model, s.Wire)
			}
			if !p.Wire.Custom() {
				return fmt.Errorf("%w: providers.%s.modelSettings[%s].wire not allowed for provider wire %q", ErrInvalidValue, providerID, model, p.Wire)
			}
			if needsBaseURL(s.Wire) && p.BaseURL == "" {
				return fmt.Errorf("%w: providers.%s.baseURL required for modelSettings[%s].wire %q", ErrInvalidValue, providerID, model, s.Wire)
			}
		}
	}
	return nil
}

var aliasPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/+-]*$`)

// validateModelAliases keeps aliases usable as a name clients request: no
// surrounding or inner whitespace and no control characters, never the stored
// id of another model, and unique within the provider.
func (p Provider) validateModelAliases(providerID string) error {
	models := make([]string, 0, len(p.ModelSettings))
	for model, s := range p.ModelSettings {
		if s.Alias != "" {
			models = append(models, model)
		}
	}
	slices.Sort(models)
	owner := make(map[string]string, len(models))
	for _, model := range models {
		alias := p.ModelSettings[model].Alias
		if !aliasPattern.MatchString(alias) || strings.Contains(alias, "//") {
			return fmt.Errorf("%w: providers.%s.modelSettings[%s].alias %q", ErrInvalidValue, providerID, model, alias)
		}
		if alias != model {
			if _, isSettingsKey := p.ModelSettings[alias]; isSettingsKey || slices.Contains(p.Models, alias) {
				return fmt.Errorf("%w: providers.%s.modelSettings[%s].alias %q is the id of another model", ErrInvalidValue, providerID, model, alias)
			}
		}
		if other, taken := owner[alias]; taken {
			return fmt.Errorf("%w: providers.%s.modelSettings[%s].alias %q is already the alias of %q", ErrInvalidValue, providerID, model, alias, other)
		}
		owner[alias] = model
	}
	return nil
}

func (p Provider) validateEndpoints(providerID string) error {
	if !p.EndpointMode.Valid() {
		return fmt.Errorf("%w: providers.%s.endpointMode %q (want failover or spread)", ErrInvalidValue, providerID, p.EndpointMode)
	}
	if p.Spread() && !p.Wire.Custom() {
		return fmt.Errorf("%w: providers.%s.endpointMode %q not allowed for wire %q", ErrInvalidValue, providerID, p.EndpointMode, p.Wire)
	}
	if len(p.FallbackBaseURLs) == 0 {
		return nil
	}
	if !p.Wire.Custom() {
		return fmt.Errorf("%w: providers.%s.fallbackBaseURLs not allowed for wire %q", ErrInvalidValue, providerID, p.Wire)
	}
	if p.BaseURL == "" {
		return fmt.Errorf("%w: providers.%s.fallbackBaseURLs need a baseURL", ErrInvalidValue, providerID)
	}
	seen := []string{strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")}
	for _, raw := range p.FallbackBaseURLs {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || raw != strings.TrimSpace(raw) {
			return fmt.Errorf("%w: providers.%s.fallbackBaseURLs %q is not an http(s) URL", ErrInvalidValue, providerID, raw)
		}
		key := strings.TrimRight(raw, "/")
		if slices.Contains(seen, key) {
			return fmt.Errorf("%w: providers.%s.fallbackBaseURLs %q repeats another base URL", ErrInvalidValue, providerID, raw)
		}
		seen = append(seen, key)
	}
	return nil
}

func needsBaseURL(w Wire) bool {
	return w == WireOpenAIResponses || w == WireOpenAIChat || w == WireGoogle
}

func validReasoningEffort(e string) bool {
	switch e {
	case "minimal", "low", "medium", "high", "xhigh", "max":
		return true
	}
	return false
}

func (d Document) validateAliasKey(k string) error {
	if k == "" {
		return fmt.Errorf("%w: alias key", ErrEmptyField)
	}
	switch {
	case strings.HasPrefix(k, ClaudeAliasPrefix):
		if _, _, err := ParseClaudeAlias(k); err != nil {
			return fmt.Errorf("%w: %q", ErrMalformedAlias, k)
		}
	}
	return nil
}

func (d Document) validateRouteValue(v string) error {
	if v == "" {
		return fmt.Errorf("%w: empty target", ErrInvalidTarget)
	}
	if _, ok := d.Combos[v]; ok {
		return nil
	}
	provider, model, ok := strings.Cut(v, "/")
	if !ok || provider == "" || model == "" {
		return fmt.Errorf("%w: %q", ErrInvalidTarget, v)
	}
	p, ok := d.Providers[provider]
	if !ok {
		return fmt.Errorf("%w: unknown provider %q in %q", ErrInvalidTarget, provider, v)
	}
	model = p.ResolveModelName(model)
	if len(p.Models) > 0 && !contains(p.Models, model) {
		return fmt.Errorf("%w: unknown model %q for provider %q", ErrInvalidTarget, model, provider)
	}
	if d.ImageModel(provider, model) {
		return fmt.Errorf("%w: model %q of provider %q generates images, not chat", ErrInvalidTarget, model, provider)
	}
	return nil
}

func (d Document) validateTarget(provider, model string) error {
	if provider == "" || model == "" {
		return fmt.Errorf("%w: target %q/%q", ErrEmptyField, provider, model)
	}
	p, ok := d.Providers[provider]
	if !ok {
		return fmt.Errorf("%w: unknown provider %q", ErrInvalidTarget, provider)
	}
	model = p.ResolveModelName(model)
	if len(p.Models) > 0 && !contains(p.Models, model) {
		return fmt.Errorf("%w: unknown model %q for provider %q", ErrInvalidTarget, model, provider)
	}
	if d.ImageModel(provider, model) {
		return fmt.Errorf("%w: model %q of provider %q generates images, not chat", ErrInvalidTarget, model, provider)
	}
	return nil
}

func (p PoolSettings) validate() error {
	if p.PinnedAccount != "" && strings.ContainsFunc(p.PinnedAccount, unicode.IsSpace) {
		return fmt.Errorf("%w: pinnedAccount %q", ErrInvalidValue, p.PinnedAccount)
	}
	return nil
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

type VisionSidecarSettings struct {
	Enabled bool   `json:"enabled,omitempty"`
	Target  string `json:"target,omitempty"`
}

// VisionSidecarActive reports whether images sent to text-only models are
// described by an enabled, image-capable sidecar target.
func (d Document) VisionSidecarActive() bool {
	if !d.VisionSidecar.Enabled || d.VisionSidecar.Target == "" {
		return false
	}
	providerID, model, ok := strings.Cut(d.VisionSidecar.Target, "/")
	if !ok {
		return false
	}
	p, ok := d.Providers[providerID]
	if ok && (!p.IsEnabled() || contains(p.DisabledModels, model)) {
		return false
	}
	return d.ResolveImageInput(providerID, model)
}

func (d Document) validateVisionSidecar() error {
	v := d.VisionSidecar.Target
	if v == "" {
		return fmt.Errorf("%w: visionSidecar.target", ErrEmptyField)
	}
	if _, ok := d.Combos[v]; ok {
		return fmt.Errorf("%w: visionSidecar.target %q must name a provider/model", ErrInvalidTarget, v)
	}
	providerID, model, ok := strings.Cut(v, "/")
	if !ok || providerID == "" || model == "" {
		return fmt.Errorf("%w: visionSidecar.target %q", ErrInvalidTarget, v)
	}
	p, ok := d.Providers[providerID]
	if !ok {
		return fmt.Errorf("%w: visionSidecar.target unknown provider %q", ErrInvalidTarget, providerID)
	}
	if !p.IsEnabled() {
		return fmt.Errorf("%w: visionSidecar.target provider %q is disabled", ErrInvalidTarget, providerID)
	}
	model = p.ResolveModelName(model)
	if len(p.Models) > 0 && !contains(p.Models, model) {
		return fmt.Errorf("%w: visionSidecar.target unknown model %q for provider %q", ErrInvalidTarget, model, providerID)
	}
	if d.ImageModel(providerID, model) {
		return fmt.Errorf("%w: visionSidecar.target model %q generates images, not chat", ErrInvalidTarget, model)
	}
	if contains(p.DisabledModels, model) {
		return fmt.Errorf("%w: visionSidecar.target model %q is disabled", ErrInvalidTarget, model)
	}
	if !d.ResolveImageInput(providerID, model) {
		return fmt.Errorf("%w: visionSidecar.target model %q requires imageInput", ErrInvalidTarget, model)
	}
	return nil
}
