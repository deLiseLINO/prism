package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/deLiseLINO/prism/internal/account"
	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/catalog"
	"github.com/deLiseLINO/prism/internal/execution"
	"github.com/deLiseLINO/prism/internal/quota"
)

type Wire uint8

const (
	WireCodex Wire = iota + 1
	WireAntigravity
	WireResponses
	WireMessages
	WireChat
	WireGoogle
)

type Target struct {
	Provider         account.ProviderID
	Wire             Wire
	BaseURL          string
	FallbackBaseURLs []string
	SpreadEndpoints  bool
	APIKeyRef        string
	Model            canon.ModelID
	ImageInput       bool
	AudioInput       bool
	VideoInput       bool
	MaxOutputTokens  int
	NamedEffort      bool
	ThinkingBudget   *catalog.Budget
	Timeout          time.Duration
	Policy           account.SelectionPolicy
	Wait             WaitPolicy
	// AutoPromptCache lets a Messages runner add implicit cache breakpoints
	// to a request that allows them (canon.PromptCacheOptions.Implicit).
	AutoPromptCache bool
}

type CommitState uint8

const (
	NotStarted CommitState = iota
	ResponseStarted
	OutputCommitted
)

type RunErrorKind uint8

const (
	TerminalEmitted RunErrorKind = iota + 1
	TerminalOmitted
	Retryable
	UnsafeReplay
)

type ErrorClass uint8

const (
	ClassUnauthorized ErrorClass = iota + 1
	ClassForbidden
	ClassRateLimited
	ClassQuotaExhausted
	ClassNotFound
	ClassTimeout
	ClassServer
	ClassTransport
	ClassInvalidRequest
	ClassContextLength
)

type RunError struct {
	Kind       RunErrorKind
	Class      ErrorClass
	Accepted   bool
	ReplaySafe bool
	RetryAfter time.Duration
	Cause      error
	Reported   *canon.ProviderError
}

func (e RunError) Error() string {
	return fmt.Sprintf("provider: run error kind=%d class=%d accepted=%t replaySafe=%t retryAfter=%s", e.Kind, e.Class, e.Accepted, e.ReplaySafe, e.RetryAfter)
}

func (e RunError) Unwrap() error {
	return e.Cause
}

// CredentialRunError maps a credential-source failure to a RunError. A
// provider-rejected grant fails over as unauthorized; transient refresh
// failures stay retryable; unknown sources of failure remain retryable
// transport-class so a store hiccup never marks an account for re-auth.
func CredentialRunError(err error) RunError {
	switch {
	case errors.Is(err, account.ErrNeedsReauth):
		return RunError{Kind: TerminalOmitted, Class: ClassUnauthorized, ReplaySafe: true, Cause: err}
	case errors.Is(err, account.ErrRefreshTransient):
		return RunError{Kind: Retryable, Class: ClassTransport, ReplaySafe: true, Cause: err}
	default:
		return RunError{Kind: Retryable, Class: ClassTransport, ReplaySafe: true, Cause: err}
	}
}

// CredentialRenewalRunError retains the inference refusal while the renewal
// failure determines whether the account needs re-authentication. A replica
// waiting for the main machine reports that wait instead of the refusal, so
// the user is not told to sign in again.
func CredentialRenewalRunError(err error, rejection RunError) RunError {
	failure := CredentialRunError(err)
	failure.Accepted = rejection.Accepted
	failure.RetryAfter = rejection.RetryAfter
	if !errors.Is(err, account.ErrAwaitingMain) {
		failure.Reported = rejection.Reported
	}
	return failure
}

func (k RunErrorKind) FailoverAllowed() bool {
	switch k {
	case TerminalEmitted, UnsafeReplay:
		return false
	case TerminalOmitted, Retryable:
		return true
	default:
		return false
	}
}

func (c ErrorClass) FailoverAllowed() bool {
	switch c {
	case ClassForbidden, ClassInvalidRequest, ClassContextLength:
		return false
	default:
		return true
	}
}

type Sink interface {
	Emit(canon.Event) error
}

type RunRequest struct {
	Request            canon.Request
	Target             Target
	Lease              account.Lease
	Facts              execution.Facts
	Progress           Progress
	AttemptObserver    func(NetworkAttempt)
	CredentialObserver func(account.CredentialGeneration)
}

type Runner interface {
	Run(ctx context.Context, req RunRequest, sink Sink) error
}

type ModelCaps struct {
	Reasoning     bool
	CustomTools   bool
	LocalShell    bool
	ToolSearch    bool
	Compaction    bool
	CountTokens   bool
	ParallelTools bool
}

type Model struct {
	ID    canon.ModelID
	Alias string
	Caps  ModelCaps
}

type Catalog interface {
	Models(ctx context.Context) ([]Model, error)
}

type QuotaSource interface {
	Quota(ctx context.Context, id account.AccountID) (quota.Snapshot, error)
	RefreshQuota(ctx context.Context, id account.AccountID) (quota.Snapshot, error)
}

type CompactRequest struct {
	Target             Target
	Lease              account.Lease
	Facts              execution.Facts
	Instructions       []canon.Content
	Input              []canon.Item
	Kept               []canon.ItemID
	Budget             int
	AttemptObserver    func(NetworkAttempt)
	CredentialObserver func(account.CredentialGeneration)
}

type CompactResult struct {
	Summary canon.Message
	Output  []json.RawMessage
	Usage   canon.Usage
}

type Compactor interface {
	Compact(ctx context.Context, req CompactRequest) (CompactResult, error)
}

type CountTokensRequest struct {
	Target       Target
	Lease        account.Lease
	Facts        execution.Facts
	Instructions []canon.Content
	Input        []canon.Item
	Tools        []canon.Tool
}

type TokenCount struct{ InputTokens int64 }

type TokenCounter interface {
	CountTokens(ctx context.Context, req CountTokensRequest) (TokenCount, error)
}

// ImageRequest is one standalone image generation call. Body is the client's
// JSON request with model already set to the upstream model id.
type ImageRequest struct {
	Target          Target
	Lease           account.Lease
	Body            []byte
	AttemptObserver func(NetworkAttempt)
}

// ImageResponse is the upstream answer, success or error, as received.
type ImageResponse struct {
	Status int
	Body   []byte
}

// ImageGenerator is implemented by runners whose upstream serves the images
// route. Generation is paid and not idempotent: one call is one upstream
// attempt, never retried by the implementation.
type ImageGenerator interface {
	GenerateImage(ctx context.Context, req ImageRequest) (ImageResponse, error)
}

type Registry struct {
	mu      sync.RWMutex
	runners map[account.ProviderID]Runner
}

func NewRegistry() *Registry {
	return &Registry{runners: make(map[account.ProviderID]Runner)}
}

var ErrUpstreamStall = errors.New("provider: upstream stall")

var ErrDuplicateProvider = errors.New("provider: duplicate registration")

func (r *Registry) Register(id account.ProviderID, runner Runner) error {
	if id == "" {
		return errors.New("provider: empty provider id")
	}
	if runner == nil {
		return errors.New("provider: nil runner")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.runners[id]; ok {
		return ErrDuplicateProvider
	}
	r.runners[id] = runner
	return nil
}

func (r *Registry) Replace(id account.ProviderID, runner Runner) error {
	if id == "" {
		return errors.New("provider: empty provider id")
	}
	if runner == nil {
		return errors.New("provider: nil runner")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runners[id] = runner
	return nil
}

// Remove drops the runner of id. Requests already holding it finish.
func (r *Registry) Remove(id account.ProviderID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.runners, id)
}

func (r *Registry) Lookup(id account.ProviderID) (Runner, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	runner, ok := r.runners[id]
	return runner, ok
}
