package anthropic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/deLiseLINO/prism/internal/execution"
	"github.com/deLiseLINO/prism/internal/promptcache"
	"github.com/deLiseLINO/prism/internal/provider"
	"github.com/deLiseLINO/prism/internal/providers/freeform"
	"github.com/deLiseLINO/prism/internal/providers/openaierr"
)

const (
	DefaultBaseURL        = "https://api.anthropic.com"
	DefaultAPIVersion     = "2023-06-01"
	unknownModelMaxTokens = 64000
	thinkingHeadroom      = 8192
	minThinkingBudget     = 1024
	maxErrorBodyBytes     = 1 << 20
	stateStoreName        = "anthropic"
	promptCacheKeyNote    = "anthropic: prompt_cache_key accepted but not forwarded; client x-session-id forwarded on the messages run path when non-empty; cache_control comes from the request's cache hints"
)

type Options struct {
	BaseURL          string
	AnthropicVersion string
	Beta             []string
	HTTP             *http.Client
	Log              *slog.Logger
}

type Runner struct {
	opts         Options
	http         *http.Client
	log          *slog.Logger
	state        *stateStore
	cacheKeyOnce sync.Once
}

var (
	_ provider.Runner       = (*Runner)(nil)
	_ provider.TokenCounter = (*Runner)(nil)
)

func New(opts Options) *Runner {
	if opts.HTTP == nil {
		opts.HTTP = http.DefaultClient
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	return &Runner{
		opts:  opts,
		http:  opts.HTTP,
		log:   opts.Log,
		state: newStateStore(),
	}
}

func (r *Runner) notePromptCacheKey() {
	r.cacheKeyOnce.Do(func() {
		r.log.Info(promptCacheKeyNote)
	})
}

func (r *Runner) baseURL(target provider.Target) string {
	if target.BaseURL != "" {
		return target.BaseURL
	}
	if r.opts.BaseURL != "" {
		return r.opts.BaseURL
	}
	return DefaultBaseURL
}

func (r *Runner) apiVersion() string {
	if r.opts.AnthropicVersion != "" {
		return r.opts.AnthropicVersion
	}
	return DefaultAPIVersion
}

func stripMessagesPath(base string) string {
	trimmed := strings.TrimRight(base, "/")
	trimmed = strings.TrimSuffix(trimmed, "/v1/messages")
	trimmed = strings.TrimSuffix(trimmed, "/v1")
	return strings.TrimRight(trimmed, "/")
}

// APIBase is the versioned root of the API at base.
func APIBase(base string) string {
	return stripMessagesPath(base) + "/v1"
}

func messagesURL(base string) string {
	return stripMessagesPath(base) + "/v1/messages"
}

func countTokensURL(base string) string {
	return stripMessagesPath(base) + "/v1/messages/count_tokens"
}

type header struct {
	name  string
	value string
}

type headers []header

func (hs headers) Get(name string) (string, bool) {
	for _, h := range hs {
		if strings.EqualFold(h.name, name) {
			return h.value, true
		}
	}
	return "", false
}

func (r *Runner) buildHeaders(accept, apiKey string, beta []string) headers {
	hs := headers{
		{"Content-Type", "application/json"},
		{"Accept", accept},
		{"x-api-key", apiKey},
		{"anthropic-version", r.apiVersion()},
	}
	for _, b := range beta {
		hs = append(hs, header{"anthropic-beta", b})
	}
	return hs
}

type outbound struct {
	url     string
	headers headers
	body    []byte
}

func (r *Runner) Run(ctx context.Context, req provider.RunRequest, sink provider.Sink) (runErr error) {
	r.notePromptCacheKey()
	out, err := r.buildRequest(req)
	if err != nil {
		return buildFailure(err)
	}
	if req.Target.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, req.Target.Timeout)
		defer cancel()
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, out.url, bytes.NewReader(out.body))
	if err != nil {
		return &provider.RunError{Kind: provider.TerminalOmitted, Class: provider.ClassInvalidRequest, Cause: err}
	}
	for _, h := range out.headers {
		httpReq.Header.Add(h.name, h.value)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	startedAt := time.Now()
	statusCode := 0
	defer func() {
		if req.AttemptObserver != nil {
			req.AttemptObserver(provider.NetworkAttempt{StartedAt: startedAt, FinishedAt: time.Now(), StatusCode: statusCode, Err: runErr})
		}
	}()
	resp, err := r.http.Do(httpReq)
	if err != nil {
		return &provider.RunError{Kind: provider.TerminalOmitted, Class: provider.ClassTransport, Cause: err}
	}
	statusCode = resp.StatusCode
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return upstreamError(resp)
	}
	origin := signatureOrigin(&req.Target, req.Request.Model)
	if mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mediaType == "application/json" {
		return r.streamDocument(provider.LiveBody(resp.Body, req.Progress), sink, freeform.NamesOf(req.Request.Tools), origin)
	}
	return r.stream(provider.LiveBody(resp.Body, req.Progress), sink, freeform.NamesOf(req.Request.Tools), origin)
}

func (r *Runner) buildRequest(req provider.RunRequest) (*outbound, error) {
	request := req.Request
	if req.Target.AutoPromptCache {
		request = promptcache.Place(request)
	}
	out, err := r.render(request, &req.Target, true)
	if err != nil {
		return nil, err
	}
	out.url = messagesURL(r.baseURL(req.Target))
	out.headers = r.buildHeaders("text/event-stream", req.Target.APIKeyRef, r.opts.Beta)
	if v, ok := req.Facts.Forward.Get(execution.ForwardSessionID); ok && strings.TrimSpace(v) != "" {
		out.headers = append(out.headers, header{"x-session-id", v})
	}
	return out, nil
}

func buildFailure(err error) *provider.RunError {
	return &provider.RunError{Kind: provider.TerminalOmitted, Class: provider.ClassInvalidRequest, Cause: err}
}

func upstreamError(resp *http.Response) *provider.RunError {
	captured, _ := openaierr.Capture(resp)
	message := openaierr.Text(captured.Reported)
	if message == "" {
		message = fmt.Sprintf("upstream status %d", resp.StatusCode)
	}
	cause := fmt.Errorf("anthropic: %s (status=%d)", message, resp.StatusCode)
	class := errorClassForStatus(resp.StatusCode)
	if class == provider.ClassInvalidRequest && openaierr.ContextOverflow(message) {
		class = provider.ClassContextLength
	}
	return &provider.RunError{Kind: provider.TerminalOmitted, Class: class, RetryAfter: provider.HTTPRetryAfterDelay(resp), Cause: cause, Reported: &captured.Reported}
}

func errorClassForStatus(status int) provider.ErrorClass {
	switch status {
	case http.StatusBadRequest:
		return provider.ClassInvalidRequest
	case http.StatusUnauthorized:
		return provider.ClassUnauthorized
	case http.StatusForbidden:
		return provider.ClassForbidden
	case http.StatusNotFound:
		return provider.ClassNotFound
	case http.StatusRequestTimeout:
		return provider.ClassTimeout
	case http.StatusRequestEntityTooLarge:
		return provider.ClassContextLength
	case http.StatusTooManyRequests:
		return provider.ClassRateLimited
	}
	if status >= 500 {
		return provider.ClassServer
	}
	return provider.ClassInvalidRequest
}

var errNoTerminal = errors.New("anthropic: stream ended without message_stop")
