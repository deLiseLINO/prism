package integrations

type ID string

const (
	Codex    ID = "codex"
	Grok     ID = "grok"
	Omp      ID = "omp"
	Claude   ID = "claude"
	Pi       ID = "pi"
	Opencode ID = "opencode"
	Hermes   ID = "hermes"
)

var IDs = []ID{Codex, Grok, Omp, Claude, Pi, Opencode, Hermes}

func ValidID(s string) (ID, bool) {
	for _, id := range IDs {
		if ID(s) == id {
			return id, true
		}
	}
	return "", false
}

type Model struct {
	ID                     string
	Name                   string
	ContextWindow          int
	MaxOutputTokens        int
	ImageInput             bool
	AudioInput             bool
	VideoInput             bool
	ReasoningEfforts       []string
	DefaultReasoningEffort string
	API                    string
	// NoVerbosity marks a model whose upstream wire has no verbosity setting.
	NoVerbosity bool
	// Cost is the list price in USD per million tokens; nil leaves the
	// client's own pricing in charge.
	Cost *ModelCost
	// ThinkingBudget marks a messages model that takes a thinking token
	// budget instead of a named effort.
	ThinkingBudget bool
}

type ModelCost struct {
	Input      float64
	Output     float64
	CacheRead  float64
	CacheWrite float64
	// LongContext replaces the rates once input passes InputThreshold tokens.
	LongContext *ModelLongContext
}

type ModelLongContext struct {
	InputThreshold int
	Input          float64
	Output         float64
	CacheRead      float64
	CacheWrite     float64
}

// DefaultPrismModels mirrors the daemon's default combo targets
// (internal/config: codex-main/gpt-5.2-codex, gpt-5.2, and ag/gemini-3-pro),
// namespaced in the provider/model form the chat ingress resolves; the bare
// spellings are rejected there with 400.
var DefaultPrismModels = []Model{
	{ID: "codex-main/gpt-5.2-codex", Name: "GPT-5.2 Codex"},
	{ID: "codex-main/gpt-5.2", Name: "GPT-5.2"},
	{ID: "ag/gemini-3-pro", Name: "Gemini 3 Pro"},
}

// chatEffortVocabulary is the reasoning-effort set the daemon's chat
// completions ingress honors; any other value silently no-ops there, so it is
// never advertised to a chat-wire client.
var chatEffortVocabulary = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

// responsesEffortVocabulary is the set the responses ingress honors, which
// grok's api_backend = "responses" tables ride.
var responsesEffortVocabulary = []string{"off", "low", "medium", "high", "xhigh", "max"}

// ompThinkingEfforts is the effort ladder omp's thinking block accepts: the
// chat-honored rungs minus off (a thinking level, not an effort).
var ompThinkingEfforts = []string{"minimal", "low", "medium", "high", "xhigh", "max"}

// piThinkingLevels are the picker levels pi's thinkingLevelMap keys; each
// maps to the wire effort it names, or null when the wire does not honor it.
var piThinkingLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

const maxOutputTokenBudget = 32000

// maxTokensFor is the output budget written beside a known context window;
// client schemas require a value. It is the model's own output limit when
// known, else a fixed budget, and never exceeds half the window: an output
// cap equal to the window leaves the client no input room, so its compaction
// re-triggers on every turn and loops without ever reaching the model's answer.
func maxTokensFor(model Model) int {
	budget := maxOutputTokenBudget
	if model.MaxOutputTokens > 0 {
		budget = model.MaxOutputTokens
	}
	return min(budget, model.ContextWindow/2)
}

// effortsFor projects a model's declared reasoning ladder onto the vocabulary
// the receiving wire honors: declared rungs survive in order minus unknowns
// and duplicates, and an undeclared ladder means the daemon's full steering
// range, which every ingress accepts.
func effortsFor(model Model, vocabulary []string) []string {
	if len(model.ReasoningEfforts) == 0 {
		return append([]string(nil), vocabulary...)
	}
	out := make([]string, 0, len(model.ReasoningEfforts))
	for _, effort := range model.ReasoningEfforts {
		if !containsString(vocabulary, effort) || containsString(out, effort) {
			continue
		}
		out = append(out, effort)
	}
	return out
}

// defaultEffort resolves the rung a client config pins as its default: the
// model's configured default when it survived projection, then medium, then
// high, then the first rung.
func defaultEffort(efforts []string, configured string) string {
	if configured != "" && containsString(efforts, configured) {
		return configured
	}
	if containsString(efforts, "medium") {
		return "medium"
	}
	if containsString(efforts, "high") {
		return "high"
	}
	if len(efforts) > 0 {
		return efforts[0]
	}
	return ""
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// CodeNoModels marks a refusal the user fixes on the Providers page: no
// enabled provider has an enabled model.
const CodeNoModels = "no_models"

// resolveModels picks the model list a client config carries. A configured
// live source that advertises nothing is a named refusal: hardcoded fallback
// ids are rejected by the daemon's ingress, so writing them would point the
// client at models it can never call.
func resolveModels(fallback []Model, src func() []Model, id ID) ([]Model, *WriteOutcome) {
	if src == nil {
		return fallback, nil
	}
	if models := src(); len(models) > 0 {
		return models, nil
	}
	return nil, &WriteOutcome{
		Kind:   OutcomeRefused,
		Code:   CodeNoModels,
		Reason: "Prism has no models to add to " + string(id) + ". Add a provider, or turn on models in an existing one, then apply again.",
	}
}

type ApplyResult struct {
	OK        bool     `json:"ok"`
	ID        ID       `json:"id"`
	Reason    string   `json:"reason,omitempty"`
	Code      string   `json:"code,omitempty"`
	Retryable bool     `json:"retryable,omitempty"`
	Conflict  string   `json:"conflict,omitempty"`
	Backup    string   `json:"backup,omitempty"`
	Backups   []string `json:"backups,omitempty"`
}

const ConflictJournal = "journal"

type Status struct {
	ID         ID      `json:"id"`
	Installed  bool    `json:"installed"`
	Managed    bool    `json:"managed"`
	Enabled    bool    `json:"enabled"`
	TargetPath *string `json:"targetPath"`
	Endpoint   *string `json:"endpoint"`
	Drift      bool    `json:"drift"`
	Detail     string  `json:"detail"`
	Conflict   string  `json:"conflict,omitempty"`
	Blocked    bool    `json:"blocked,omitempty"`
	// LastRefusal is why the latest automatic apply left the config alone. It
	// is absent once an apply succeeds or auto-apply is off.
	LastRefusal *Refusal `json:"lastRefusal,omitempty"`
}

type Refusal struct {
	Reason string `json:"reason"`
	Code   string `json:"code,omitempty"`
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
