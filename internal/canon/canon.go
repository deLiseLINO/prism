package canon

type ModelID string
type ItemID string
type CallID string
type ToolName string

type CacheHint uint8

const (
	CacheNone CacheHint = iota
	CacheDefault
	Cache5m
	Cache1h
)

// StoreWire marks an OpaqueRef whose Key is the client-visible encrypted
// payload itself (Responses encrypted_content), so it round-trips through the
// client without a server-side store.
const StoreWire = "wire"

type OpaqueRef struct {
	Store string
	Key   string
}

func (r OpaqueRef) IsEmpty() bool { return r.Store == "" && r.Key == "" }

type Request struct {
	Model           ModelID
	Stream          bool
	Cache           CacheHint
	Instructions    []Content
	Input           []Item
	Tools           []Tool
	ToolRoutes      map[ToolName]ToolRoute
	ToolChoice      ToolChoice
	Reasoning       ReasoningConfig
	MaxOutputTokens int
	Sampling        Sampling
	Text            TextOutput
	// PromptCache is an OpenAI-protocol client's prompt_cache_options.
	PromptCache PromptCacheOptions
}

// PromptCacheOptions is how an OpenAI Chat Completions or Responses client
// asked for prompt caching. The zero value is OpenAI's default: implicit
// caching with the default lifetime.
type PromptCacheOptions struct {
	// Explicit caches only at the client's own prompt_cache_breakpoint marks.
	Explicit bool
	// TTL is the lifetime of breakpoints that set none; CacheNone is the default.
	TTL CacheHint
	// Implicit lets a Messages target that allows automatic caching add
	// breakpoints of its own. Prism sets it for implicit-mode OpenAI requests.
	Implicit bool
}

type ToolRoute struct {
	Namespace string
	Name      string
}

type ReasoningConfig struct {
	Effort       ReasoningEffort
	Summary      ReasoningSummary
	BetweenTools bool
}

type Sampling struct {
	Temperature       *float64
	TopP              *float64
	Stop              []string
	ParallelToolCalls *bool
	PresencePenalty   *float64
	FrequencyPenalty  *float64
	ServiceTier       ServiceTier
}

type TextOutput struct {
	Verbosity TextVerbosity
	Format    *TextFormat
}
type TextFormat struct {
	Type        string
	Name        string
	Description string
	Schema      []byte
	Strict      *bool
}

type Content interface{ content() }

type TextContent struct {
	Text  string
	Cache CacheHint
}

type ImageContent struct {
	MIMEType string
	Data     []byte
	Detail   string
	Cache    CacheHint
}

// AudioContent and VideoContent are media files sent inside the request. Data
// is the base64 payload as the client sent it: every wire takes base64.
type AudioContent struct {
	MIMEType string
	Data     string
}

type VideoContent struct {
	MIMEType string
	Data     string
}

// VideoReference names a video the model inspects through the Responses
// video_read tool; the file itself never enters the request.
type VideoReference struct {
	Execution string
	VideoID   string
	FileID    string
}

func (TextContent) content()    {}
func (ImageContent) content()   {}
func (AudioContent) content()   {}
func (VideoContent) content()   {}
func (VideoReference) content() {}

type Item interface{ item() }

type MessagePhase string

const (
	PhaseNone        MessagePhase = ""
	PhaseCommentary  MessagePhase = "commentary"
	PhaseFinalAnswer MessagePhase = "final_answer"
)

func ParseMessagePhase(s string) MessagePhase {
	switch p := MessagePhase(s); p {
	case PhaseCommentary, PhaseFinalAnswer:
		return p
	}
	return PhaseNone
}

type Message struct {
	ID      ItemID
	Role    Role
	Phase   MessagePhase
	Content []Content
}

type ReasoningItem struct {
	ID        ItemID
	Content   string
	Signature string
	Summary   []TextContent
	State     OpaqueRef
}

type FunctionCall struct {
	ID        ItemID
	CallID    CallID
	Name      ToolName
	Arguments []byte
	State     OpaqueRef
	Cache     CacheHint
}

type FunctionOutput struct {
	ID     ItemID
	CallID CallID
	Output []Content
	Cache  CacheHint
}

type CustomToolCall struct {
	ID     ItemID
	CallID CallID
	Name   ToolName
	Input  string
	State  OpaqueRef
}

type CustomToolOutput struct {
	ID      ItemID
	CallID  CallID
	Output  string
	Content []Content
}

type LocalShellCall struct {
	ID      ItemID
	CallID  CallID
	Command string
}

type LocalShellOutput struct {
	ID       ItemID
	CallID   CallID
	ExitCode int
	Output   string
}

type ToolSearchCall struct {
	ID     ItemID
	CallID CallID
	Query  string
}

type ToolSearchOutput struct {
	ID      ItemID
	CallID  CallID
	Results []ToolSearchResult
}

type ToolSearchResult struct {
	ToolName ToolName
	Summary  string
}

type CompactionMarker struct {
	ID    ItemID
	Kind  CompactionKind
	Type  string
	State OpaqueRef
}

// VideoReadItem is a call of the Responses video_read tool or its result.
// Only the Responses wire has these items, so Raw keeps the JSON as it came.
type VideoReadItem struct {
	ID   ItemID
	Type string
	Raw  []byte
}

// IsVideoReadItem reports whether a Responses item type is a VideoReadItem.
func IsVideoReadItem(typ string) bool {
	switch typ {
	case "video_metadata_call", "video_metadata_call_output", "video_read_call", "video_read_call_output":
		return true
	}
	return false
}

func (Message) item()          {}
func (ReasoningItem) item()    {}
func (FunctionCall) item()     {}
func (FunctionOutput) item()   {}
func (CustomToolCall) item()   {}
func (CustomToolOutput) item() {}
func (LocalShellCall) item()   {}
func (LocalShellOutput) item() {}
func (ToolSearchCall) item()   {}
func (ToolSearchOutput) item() {}
func (CompactionMarker) item() {}
func (VideoReadItem) item()    {}

type Tool interface{ tool() }

type FunctionTool struct {
	Name        ToolName
	Description string
	Parameters  []byte
	Strict      *bool
	Cache       CacheHint
}

type CustomToolDef struct {
	Name        ToolName
	Description string
	Format      CustomToolFormat
	Grammar     *ToolGrammar
}

type ToolGrammar struct {
	Syntax     string
	Definition string
}

type LocalShellToolDef struct{}

type ToolSearchToolDef struct{ Limit int }

// VideoReadTool is the native Responses tool that lets a model ask for frames
// and sound of a referenced video.
type VideoReadTool struct{ Execution string }

func (FunctionTool) tool()      {}
func (CustomToolDef) tool()     {}
func (LocalShellToolDef) tool() {}
func (ToolSearchToolDef) tool() {}
func (VideoReadTool) tool()     {}

type ToolChoice interface{ toolChoice() }

type ToolAuto struct{}
type ToolNone struct{}
type ToolRequired struct{}
type ToolNamed struct{ Name ToolName }

type AllowedToolMode uint8

const (
	AllowedAuto AllowedToolMode = iota + 1
	AllowedRequired
)

type ToolAllowed struct {
	Mode  AllowedToolMode
	Tools []ToolName
}

func (ToolAllowed) toolChoice() {}

func (ToolAuto) toolChoice()     {}
func (ToolNone) toolChoice()     {}
func (ToolRequired) toolChoice() {}
func (ToolNamed) toolChoice()    {}

type Role uint8

const (
	RoleUser Role = iota + 1
	RoleAssistant
	RoleSystem
	RoleDeveloper
)

type ReasoningEffort uint8

const (
	EffortMinimal ReasoningEffort = iota + 1
	EffortLow
	EffortMedium
	EffortHigh
	EffortXHigh
	EffortMax
	EffortOff
)

type ReasoningSummary uint8

const (
	SummaryNone ReasoningSummary = iota + 1
	SummaryAuto
	SummaryConcise
	SummaryDetailed
)

type ServiceTier uint8

const (
	TierDefault ServiceTier = iota + 1
	TierFlex
	TierPriority
)

type TextVerbosity uint8

const (
	VerbosityDefault TextVerbosity = iota + 1
	VerbosityLow
	VerbosityMedium
	VerbosityHigh
)

type CustomToolFormat uint8

const (
	FormatText CustomToolFormat = iota + 1
	FormatJSON
	FormatGrammar
)

type CompactionKind uint8

const (
	// CompactionAuto asks for a compaction of the input before it.
	CompactionAuto CompactionKind = iota + 1
	// CompactionExplicit stands for history an earlier compaction replaced.
	CompactionExplicit
)

type Event interface{ event() }

type ItemStarted struct{ Item Item }

type TextDelta struct {
	ItemID ItemID
	Text   string
}

type ReasoningDelta struct {
	ItemID ItemID
	Text   string
}

type ToolArgumentsDelta struct {
	ItemID ItemID
	Bytes  []byte
}

type CustomToolInputDelta struct {
	ItemID ItemID
	Text   string
}

type ItemStateAvailable struct {
	ItemID ItemID
	State  OpaqueRef
}

type ItemFinished struct{ Item Item }

type TurnFinished struct {
	Status Status
	Usage  Usage
	// StopDetails is the upstream stop_details JSON object of a refused
	// turn, kept verbatim so Messages clients receive the refusal category,
	// explanation and fallback fields. A string keeps events comparable.
	StopDetails string
}

type TurnFailed struct {
	Failure Failure
	Usage   Usage
}

func (ItemStarted) event()          {}
func (TextDelta) event()            {}
func (ReasoningDelta) event()       {}
func (ToolArgumentsDelta) event()   {}
func (CustomToolInputDelta) event() {}
func (ItemStateAvailable) event()   {}
func (ItemFinished) event()         {}
func (TurnFinished) event()         {}
func (TurnFailed) event()           {}

type Status struct {
	kind   StatusKind
	reason IncompleteReason
}

func Completed() Status { return Status{kind: StatusCompleted} }

func Incomplete(r IncompleteReason) Status {
	return Status{kind: StatusIncomplete, reason: r}
}

func (s Status) Kind() StatusKind { return s.kind }

func (s Status) Reason() (IncompleteReason, bool) {
	return s.reason, s.kind == StatusIncomplete
}

type StatusKind uint8

const (
	StatusCompleted StatusKind = iota + 1
	StatusIncomplete
)

type IncompleteReason uint8

const (
	IncompleteMaxOutputTokens IncompleteReason = iota + 1
	IncompleteContentFilter
	IncompleteUpstreamStall
	IncompleteAdapterEOF
	IncompleteClientDisconnected
	IncompleteBufferLimit
)

type Failure struct {
	Reason   FailureReason
	Message  string
	Provider *ProviderError
}

type ProviderError struct {
	Error         []byte
	StatusDetails []byte
	Status        int
}

func (f Failure) HasProvider() bool {
	return f.Provider != nil && (len(f.Provider.Error) > 0 || len(f.Provider.StatusDetails) > 0)
}

type FailureReason uint8

const (
	FailUnauthorized FailureReason = iota + 1
	FailForbidden
	FailRateLimited
	FailQuotaExhausted
	FailServerOverloaded
	FailContextLength
	FailInvalidRequest
	FailOriginRejected
	FailCyberPolicy
	FailToolUndeclared
	FailToolArgsMalformed
	FailUpstreamTransport
	FailNotFound
	FailTimeout
	FailUnknown
	FailClientClosed
	FailAccountUnavailable
)

type Usage struct {
	InputTokens           int64
	OutputTokens          int64
	CachedInputTokens     int64
	CacheWriteInputTokens int64
	ReasoningTokens       int64
	TotalTokens           int64
}

func HasImage(req Request) bool {
	return len(CollectImages(req)) > 0
}

func CollectImages(req Request) []ImageContent {
	var images []ImageContent
	appendImages := func(content []Content) {
		for _, c := range content {
			if img, ok := c.(ImageContent); ok {
				images = append(images, img)
			}
		}
	}
	appendImages(req.Instructions)
	for _, item := range req.Input {
		if m, ok := item.(Message); ok {
			appendImages(m.Content)
		}
		if o, ok := item.(FunctionOutput); ok {
			appendImages(o.Output)
		}
		if o, ok := item.(CustomToolOutput); ok {
			appendImages(o.Content)
		}
	}
	return images
}

// MediaInput tells which sound and video a request carries.
type MediaInput struct {
	Audio bool
	// Video is a video file inside the request.
	Video bool
	// VideoRead is any part of the Responses video_read exchange.
	VideoRead bool
}

func RequestMedia(req Request) MediaInput {
	var m MediaInput
	scan := func(content []Content) {
		for _, c := range content {
			switch c.(type) {
			case AudioContent:
				m.Audio = true
			case VideoContent:
				m.Video = true
			case VideoReference:
				m.VideoRead = true
			}
		}
	}
	for _, item := range req.Input {
		switch item := item.(type) {
		case Message:
			scan(item.Content)
		case FunctionOutput:
			scan(item.Output)
		case CustomToolOutput:
			scan(item.Content)
		case VideoReadItem:
			m.VideoRead = true
		}
	}
	for _, tool := range req.Tools {
		if _, ok := tool.(VideoReadTool); ok {
			m.VideoRead = true
		}
	}
	return m
}
