package gemini

import (
	"bytes"
	"container/list"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/deLiseLINO/prism/internal/account"
	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/provider"
	"github.com/deLiseLINO/prism/internal/providers/freeform"
	"github.com/deLiseLINO/prism/internal/providers/openaierr"
	"github.com/deLiseLINO/prism/internal/wirejson"
)

// KeyResolver returns the API key of the target.
type KeyResolver func(ctx context.Context, target provider.Target, lease account.Lease) (string, error)

// Runner sends canonical requests to a Gemini generateContent endpoint.
type Runner struct {
	resolve KeyResolver
	client  *http.Client
	sigs    *signatureCache
}

var _ provider.Runner = (*Runner)(nil)

// signatureCapacity bounds the thought signatures kept for clients that send
// function calls back without them.
const signatureCapacity = 4096

func New(resolve KeyResolver, client *http.Client) *Runner {
	return &Runner{resolve: resolve, client: client, sigs: newSignatureCache(signatureCapacity)}
}

func (r *Runner) Run(ctx context.Context, req provider.RunRequest, sink provider.Sink) error {
	if req.Target.Wire != provider.WireGoogle {
		return invalidRequest(fmt.Errorf("gemini: target wire %d is not gemini", req.Target.Wire))
	}
	if req.Target.BaseURL == "" {
		return invalidRequest(errors.New("gemini: target base url is required"))
	}
	var key string
	if req.Target.APIKeyRef != "" {
		var err error
		key, err = r.resolve(ctx, req.Target, req.Lease)
		if err != nil {
			return provider.RunError{Kind: provider.TerminalOmitted, Class: provider.ClassTransport, Cause: err}
		}
		if strings.TrimSpace(key) == "" {
			return invalidRequest(fmt.Errorf("apiKeyRef %q on provider %s resolved to an empty credential", req.Target.APIKeyRef, req.Target.Provider))
		}
	}
	body, err := BuildRequest(req.Request, signatureOrigin(req), r.sigs.get, true)
	if err != nil {
		return invalidRequest(err)
	}
	if req.Target.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, req.Target.Timeout)
		defer cancel()
	}
	u := StreamURL(req.Target.BaseURL, string(req.Request.Model))
	err = r.runOnce(ctx, req, u, key, body, sink)
	var refused streamArgsRefused
	if errors.As(err, &refused) {
		// An endpoint without streamed call arguments gets whole calls.
		body.ToolConfig.FunctionCallingConfig.StreamFunctionCallArguments = false
		if body.ToolConfig.FunctionCallingConfig.Mode == "" {
			body.ToolConfig = nil
		}
		err = r.runOnce(ctx, req, u, key, body, sink)
	}
	return err
}

// signatureOrigin names who issues and verifies the thought signatures of a
// run: one model behind one provider.
func signatureOrigin(req provider.RunRequest) string {
	return "gemini/" + string(req.Target.Provider) + "/" + string(req.Request.Model)
}

// streamArgsRefused is a 400 that names streamed call arguments.
type streamArgsRefused struct{ error }

var streamArgsError = regexp.MustCompile(`(?i)stream_?function_?call_?arguments`)

func (r *Runner) runOnce(ctx context.Context, req provider.RunRequest, u, key string, body Request, sink provider.Sink) (result error) {
	raw, err := wirejson.Marshal(body)
	if err != nil {
		return invalidRequest(err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(raw))
	if err != nil {
		return invalidRequest(err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	if key != "" {
		httpReq.Header.Set("x-goog-api-key", key)
	}
	client := r.client
	if client == nil {
		client = http.DefaultClient
	}
	started := time.Now()
	resp, err := client.Do(httpReq)
	if req.AttemptObserver != nil {
		defer func() {
			attempt := provider.NetworkAttempt{StartedAt: started, FinishedAt: time.Now(), Err: result}
			if resp != nil {
				attempt.StatusCode = resp.StatusCode
			}
			req.AttemptObserver(attempt)
		}()
	}
	if err != nil {
		class := provider.ClassTransport
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			class = provider.ClassTimeout
		}
		return provider.RunError{Kind: provider.Retryable, Class: class, ReplaySafe: true, Cause: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return statusError(resp, body.ToolConfig != nil && body.ToolConfig.FunctionCallingConfig.StreamFunctionCallArguments)
	}
	origin := signatureOrigin(req)
	emit := func(ev canon.Event) error {
		if f, ok := ev.(canon.ItemFinished); ok {
			switch call := f.Item.(type) {
			case canon.FunctionCall:
				r.remember(origin, call.CallID, call.State)
			case canon.CustomToolCall:
				r.remember(origin, call.CallID, call.State)
			}
		}
		return sink.Emit(ev)
	}
	return DecodeStream(provider.LiveBody(resp.Body, req.Progress), emit, DecodeOptions{
		Wire:      wireName,
		Origin:    origin,
		NewCallID: newCallID,
		Custom:    freeform.NamesOf(req.Request.Tools),
	})
}

func (r *Runner) remember(origin string, id canon.CallID, state canon.OpaqueRef) {
	if state.Store == origin {
		r.sigs.put(origin, id, state.Key)
	}
}

// statusError classifies a refused request. Nothing was streamed, so every
// failure may go to the next provider; Google's 429 and 503 arrive here.
func statusError(resp *http.Response, streamArgs bool) error {
	captured, _ := openaierr.Capture(resp)
	message := openaierr.Text(captured.Reported)
	if message == "" {
		message = fmt.Sprintf("upstream http %d", resp.StatusCode)
	}
	class := openaierr.ClassForStatus(resp.StatusCode, "")
	if resp.StatusCode == http.StatusBadRequest && (openaierr.ContextOverflow(message) || strings.Contains(message, "input token count")) {
		class = provider.ClassContextLength
	}
	err := provider.RunError{
		Kind:       provider.Retryable,
		Class:      class,
		Accepted:   resp.StatusCode >= 500,
		ReplaySafe: true,
		RetryAfter: provider.HTTPRetryAfterDelay(resp),
		Cause:      fmt.Errorf("gemini: upstream status %d: %s", resp.StatusCode, message),
		Reported:   &captured.Reported,
	}
	if streamArgs && resp.StatusCode == http.StatusBadRequest && streamArgsError.MatchString(string(captured.Body)) {
		return streamArgsRefused{err}
	}
	return err
}

func invalidRequest(err error) error {
	return provider.RunError{Kind: provider.TerminalOmitted, Class: provider.ClassInvalidRequest, Cause: err}
}

// newCallID names a call Google sent without an id. The name must not repeat
// across responses: clients send it back and signatures are kept under it.
func newCallID(int) canon.CallID {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return canon.CallID("call_" + hex.EncodeToString(b[:]))
}

var versionSegment = regexp.MustCompile(`^v\d+([a-z]+\d*)?$`)

// APIBase resolves a configured base URL to the API root: a base ending in a
// version segment (/v1beta, /v1) is kept, any other gets /v1beta, and a base
// that already ends in /models loses it.
func APIBase(base string) string {
	u := strings.TrimRight(strings.TrimSpace(base), "/")
	u = strings.TrimRight(strings.TrimSuffix(u, "/models"), "/")
	if i := strings.LastIndex(u, "/"); i >= 0 && !strings.HasSuffix(u, "//") && versionSegment.MatchString(u[i+1:]) {
		return u
	}
	return u + "/v1beta"
}

// StreamURL is the streamGenerateContent endpoint of model.
func StreamURL(base, model string) string {
	model = strings.TrimPrefix(model, "models/")
	return APIBase(base) + "/models/" + url.PathEscape(model) + ":streamGenerateContent?alt=sse"
}

// signatureCache keeps the latest thought signatures of function calls by
// origin and call id. Chat Completions clients send calls back without them; a missed
// one falls back to the sentinel, which Google accepts.
type signatureCache struct {
	mu    sync.Mutex
	cap   int
	order *list.List
	byKey map[signatureKey]*list.Element
}

type signatureKey struct {
	origin string
	id     canon.CallID
}

type signatureEntry struct {
	key signatureKey
	sig string
}

func newSignatureCache(capacity int) *signatureCache {
	return &signatureCache{cap: capacity, order: list.New(), byKey: map[signatureKey]*list.Element{}}
}

func (c *signatureCache) get(origin string, id canon.CallID) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.byKey[signatureKey{origin, id}]; ok {
		c.order.MoveToFront(e)
		return e.Value.(*signatureEntry).sig
	}
	return ""
}

func (c *signatureCache) put(origin string, id canon.CallID, sig string) {
	if id == "" || sig == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	key := signatureKey{origin, id}
	if e, ok := c.byKey[key]; ok {
		e.Value.(*signatureEntry).sig = sig
		c.order.MoveToFront(e)
		return
	}
	c.byKey[key] = c.order.PushFront(&signatureEntry{key: key, sig: sig})
	for c.order.Len() > c.cap {
		last := c.order.Back()
		c.order.Remove(last)
		delete(c.byKey, last.Value.(*signatureEntry).key)
	}
}

// ListedModel is one generateContent model of a model listing.
type ListedModel struct {
	ID              string
	InputTokenLimit int
	OutputLimit     int
}

// ParseModelList reads a models listing and keeps the models that serve
// generateContent.
func ParseModelList(body []byte) ([]ListedModel, error) {
	var listing struct {
		Models []struct {
			Name                       string   `json:"name"`
			InputTokenLimit            int      `json:"inputTokenLimit"`
			OutputTokenLimit           int      `json:"outputTokenLimit"`
			SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &listing); err != nil || listing.Models == nil {
		return nil, errors.New("malformed models response")
	}
	out := make([]ListedModel, 0, len(listing.Models))
	for _, m := range listing.Models {
		id := strings.TrimPrefix(m.Name, "models/")
		if id == "" {
			continue
		}
		if m.SupportedGenerationMethods != nil && !slices.Contains(m.SupportedGenerationMethods, "generateContent") &&
			!slices.Contains(m.SupportedGenerationMethods, "streamGenerateContent") {
			continue
		}
		out = append(out, ListedModel{ID: id, InputTokenLimit: m.InputTokenLimit, OutputLimit: m.OutputTokenLimit})
	}
	return out, nil
}
