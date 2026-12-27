package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/deLiseLINO/prism/internal/account"
	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/catalog"
	"github.com/deLiseLINO/prism/internal/compaction"
	"github.com/deLiseLINO/prism/internal/config"
	"github.com/deLiseLINO/prism/internal/execution"
	"github.com/deLiseLINO/prism/internal/provider"
	"github.com/deLiseLINO/prism/internal/routing"
)

type modelArchitectureWire struct {
	InputModalities []string `json:"input_modalities,omitempty"`
}

type modelCapabilitiesWire struct {
	InputModalities []string `json:"input_modalities,omitempty"`
	SupportsVision  *bool    `json:"supports_vision,omitempty"`
}

// modelWire is one /v1/models row. Chat rows also carry the routing facts
// Prism knows, in the fields OpenAI-compatible gateways and OpenRouter-style
// clients read; a fact Prism does not know is left out.
type modelWire struct {
	Type                     string                 `json:"type"`
	ID                       string                 `json:"id"`
	DisplayName              string                 `json:"display_name"`
	Object                   string                 `json:"object"`
	OwnedBy                  string                 `json:"owned_by,omitempty"`
	InputModalities          []string               `json:"input_modalities,omitempty"`
	OutputModalities         []string               `json:"output_modalities,omitempty"`
	Architecture             *modelArchitectureWire `json:"architecture,omitempty"`
	Capabilities             *modelCapabilitiesWire `json:"capabilities,omitempty"`
	ContextLength            int                    `json:"context_length,omitempty"`
	MaxOutputTokens          int                    `json:"max_output_tokens,omitempty"`
	TopProvider              *modelTopProviderWire  `json:"top_provider,omitempty"`
	SupportedReasoningLevels []string               `json:"supported_reasoning_levels,omitempty"`
	DefaultReasoningLevel    string                 `json:"default_reasoning_level,omitempty"`
	Metadata                 *modelMetadataWire     `json:"metadata,omitempty"`
	Pricing                  *modelPricingWire      `json:"pricing,omitempty"`
}

// modelPricingWire is the OpenRouter pricing object: USD per token, as
// decimal strings. Cache legs are left out when the model has no such price.
type modelPricingWire struct {
	Prompt          string `json:"prompt"`
	Completion      string `json:"completion"`
	InputCacheRead  string `json:"input_cache_read,omitempty"`
	InputCacheWrite string `json:"input_cache_write,omitempty"`
}

// perTokenString divides a per-million price by 1e6 by moving the decimal
// point of its shortest representation, so no float rounding noise appears.
func perTokenString(perMillion float64) string {
	s := strconv.FormatFloat(perMillion, 'f', -1, 64)
	intPart, frac, _ := strings.Cut(s, ".")
	if len(intPart) < 7 {
		intPart = strings.Repeat("0", 7-len(intPart)) + intPart
	}
	cut := len(intPart) - 6
	out := strings.TrimLeft(intPart[:cut], "0")
	if out == "" {
		out = "0"
	}
	tail := strings.TrimRight(intPart[cut:]+frac, "0")
	if tail == "" {
		return out
	}
	return out + "." + tail
}

// pricingWire renders a list price per token. A manual price states every
// leg, so its zero cache legs are sent as "0" rather than omitted.
func pricingWire(c *catalog.Cost, manual bool) *modelPricingWire {
	if c == nil {
		return nil
	}
	perToken := func(perMillion float64) string {
		if perMillion <= 0 {
			if manual {
				return "0"
			}
			return ""
		}
		return perTokenString(perMillion)
	}
	out := &modelPricingWire{Prompt: perToken(c.Input), Completion: perToken(c.Output), InputCacheRead: perToken(c.CacheRead), InputCacheWrite: perToken(c.CacheWrite)}
	if out.Prompt == "" {
		out.Prompt = "0"
	}
	if out.Completion == "" {
		out.Completion = "0"
	}
	return out
}

type modelTopProviderWire struct {
	ContextLength       int `json:"context_length,omitempty"`
	MaxCompletionTokens int `json:"max_completion_tokens,omitempty"`
}

type modelMetadataWire struct {
	DisplayName string `json:"display_name"`
}

type modelsWire struct {
	Object string      `json:"object"`
	Data   []modelWire `json:"data"`
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	d := s.cfg.Get().Config
	ids := map[string]struct{}{}
	for k := range d.Routes {
		ids[k] = struct{}{}
	}
	for k := range d.Aliases {
		ids[k] = struct{}{}
	}
	for k := range d.Combos {
		ids[k] = struct{}{}
	}
	keys := make([]string, 0, len(ids))
	for k := range ids {
		if keyBlocked(d, k) {
			continue
		}
		keys = append(keys, k)
	}
	// Claude Code discovers routed models through this endpoint when gateway
	// model discovery is on: every enabled provider/model pair is listed under
	// its claude alias so the native model picker accepts them. Image
	// generation models are listed under their provider/model id instead,
	// marked by output_modalities, for clients of the images route.
	images := map[string]string{}
	for providerName, p := range d.Providers {
		if !p.IsEnabled() {
			continue
		}
		for _, model := range p.Models {
			if slices.Contains(p.DisabledModels, model) {
				continue
			}
			exposed := p.ExposedName(model)
			if d.ImageModel(providerName, model) {
				id := providerName + "/" + exposed
				if _, exists := ids[id]; !exists {
					keys = append(keys, id)
					ids[id] = struct{}{}
					images[id] = providerName
				}
				continue
			}
			alias := "claude-" + providerName + "--" + exposed
			if keyBlocked(d, alias) {
				continue
			}
			if _, exists := ids[alias]; !exists {
				keys = append(keys, alias)
				ids[alias] = struct{}{}
			}
		}
	}
	sort.Strings(keys)
	data := make([]modelWire, 0, len(keys))
	for _, k := range keys {
		row := modelWire{Type: "model", ID: k, DisplayName: k, Object: "model"}
		if owner, ok := images[k]; ok {
			row.OwnedBy = owner
			row.OutputModalities = []string{"image"}
		} else {
			f := resolveListedFacts(d, k)
			vision, known := resolveListedVision(d, k)
			if known || f.audio || f.video {
				modalities := []string{"text"}
				if vision {
					modalities = append(modalities, "image")
				}
				if f.audio {
					modalities = append(modalities, "audio")
				}
				if f.video {
					modalities = append(modalities, "video")
				}
				row.InputModalities = modalities
				row.Architecture = &modelArchitectureWire{InputModalities: modalities}
				row.Capabilities = &modelCapabilitiesWire{InputModalities: modalities}
				if known {
					row.Capabilities.SupportsVision = &vision
				}
			}
			row.ContextLength = f.window
			row.MaxOutputTokens = f.maxOutput
			if f.window > 0 || f.maxOutput > 0 {
				row.TopProvider = &modelTopProviderWire{ContextLength: f.window, MaxCompletionTokens: f.maxOutput}
			}
			row.SupportedReasoningLevels = f.efforts
			row.DefaultReasoningLevel = config.DefaultReasoningEffort(f.efforts)
			if f.name != "" {
				row.Metadata = &modelMetadataWire{DisplayName: f.name}
			}
			row.Pricing = pricingWire(f.cost, f.costManual)
		}
		data = append(data, row)
	}
	writeJSON(w, http.StatusOK, modelsWire{Object: "list", Data: data})
}

// listedFacts are the routing facts a /v1/models row carries. A zero window
// or output limit and a nil effort list mean Prism does not know the fact, and
// the row omits it: clients such as omp take a listed value over their own
// catalog, so a guessed default would hide a correct one.
type listedFacts struct {
	window    int
	maxOutput int
	efforts   []string
	name      string
	// cost is the list price; nil when unknown, or when a combo's targets
	// do not agree on one.
	cost *catalog.Cost
	// costManual is set when every price behind cost is a manual override.
	costManual bool
	// audio and video are set when every target takes that input.
	audio, video bool
}

// resolveListedFacts resolves the facts behind a /v1/models row the way the
// planner resolves its targets: a route or alias takes its target's facts, a
// combo the facts every enabled target shares, and a claude-<provider>--<model>
// row its provider model's facts. Image generation rows never get here.
func resolveListedFacts(d config.Document, key string) listedFacts {
	if v, ok := d.Routes[key]; ok {
		return resolveValueFacts(d, v)
	}
	if v, ok := d.Aliases[key]; ok {
		return resolveValueFacts(d, v)
	}
	if c, ok := d.Combos[key]; ok {
		return resolveComboFacts(d, c)
	}
	if providerID, model, err := parseAliasKey(d, key); err == nil {
		f := resolveTargetFacts(d, providerID, model)
		f.name = providerID + "/" + d.Providers[providerID].ExposedName(model)
		return f
	}
	return listedFacts{}
}

func resolveValueFacts(d config.Document, v string) listedFacts {
	if c, ok := d.Combos[v]; ok {
		return resolveComboFacts(d, c)
	}
	providerID, model, ok := strings.Cut(v, "/")
	if !ok {
		return listedFacts{}
	}
	return resolveTargetFacts(d, providerID, d.Providers[providerID].ResolveModelName(model))
}

// resolveComboFacts lists what holds for whichever enabled target serves the
// request: the smallest window and output limit, and the efforts every target
// accepts. A fact one target does not know is omitted for the whole combo.
func resolveComboFacts(d config.Document, c config.Combo) listedFacts {
	f := listedFacts{name: c.DisplayName}
	first := true
	for _, t := range c.Targets {
		if targetDisabled(d, t.Provider, t.Model) {
			continue
		}
		tf := resolveTargetFacts(d, t.Provider, d.Providers[t.Provider].ResolveModelName(t.Model))
		if first {
			f.window, f.maxOutput, f.efforts, f.cost, f.costManual = tf.window, tf.maxOutput, slices.Clone(tf.efforts), tf.cost, tf.costManual
			f.audio, f.video = tf.audio, tf.video
			first = false
			continue
		}
		if !sameLegs(f.cost, tf.cost) {
			f.cost = nil
		}
		f.costManual = f.costManual && tf.costManual
		f.audio = f.audio && tf.audio
		f.video = f.video && tf.video
		f.window = minKnown(f.window, tf.window)
		f.maxOutput = minKnown(f.maxOutput, tf.maxOutput)
		if f.efforts != nil {
			f.efforts = slices.DeleteFunc(f.efforts, func(e string) bool { return !slices.Contains(tf.efforts, e) })
			if len(f.efforts) == 0 {
				f.efforts = nil
			}
		}
	}
	return f
}

func sameLegs(a, b *catalog.Cost) bool {
	return a != nil && b != nil && a.Input == b.Input && a.Output == b.Output && a.CacheRead == b.CacheRead && a.CacheWrite == b.CacheWrite
}

// minKnown is the smaller of two limits, or zero (unknown) when either is.
func minKnown(a, b int) int {
	if a == 0 || b == 0 {
		return 0
	}
	return min(a, b)
}

func resolveTargetFacts(d config.Document, providerID, model string) listedFacts {
	cs := d.ResolveCostSource(providerID, model)
	f := listedFacts{
		maxOutput:  d.ResolveMaxOutputSource(providerID, model).MaxOutput,
		efforts:    d.ResolveEffortsSource(providerID, model).Efforts,
		cost:       cs.Cost,
		costManual: cs.Source == "manual",
		audio:      d.ResolveAudioInput(providerID, model),
		video:      d.ResolveVideoInput(providerID, model),
	}
	if s, ok := d.Providers[providerID].ModelSettings[model]; ok && s.ContextWindow > 0 {
		f.window = s.ContextWindow
	} else if src := d.ResolveContextSource(providerID, model); src.Source != "global" {
		f.window = src.Window
	}
	return f
}

// resolveListedVision reports whether a chat model listed on /v1/models
// accepts image input, and whether Prism has an explicit answer (from manual
// settings, upstream /models discovery, the catalog, or a combo's ImageInput
// flag, plus the vision sidecar when active). Unknown models return (_, false)
// so /v1/models omits capability fields rather than claiming text-only.
func resolveListedVision(d config.Document, key string) (bool, bool) {
	sidecar := d.VisionSidecarActive()
	if v, ok := d.Routes[key]; ok {
		return resolveValueVision(d, v, sidecar)
	}
	if v, ok := d.Aliases[key]; ok {
		return resolveValueVision(d, v, sidecar)
	}
	if c, ok := d.Combos[key]; ok {
		return resolveComboVision(d, c, sidecar)
	}
	if providerID, model, err := parseAliasKey(d, key); err == nil {
		return resolveTargetVision(d, providerID, model, sidecar)
	}
	if providerID, model, ok := strings.Cut(key, "/"); ok {
		return resolveTargetVision(d, providerID, d.Providers[providerID].ResolveModelName(model), sidecar)
	}
	return false, false
}

func resolveValueVision(d config.Document, v string, sidecar bool) (bool, bool) {
	if c, ok := d.Combos[v]; ok {
		return resolveComboVision(d, c, sidecar)
	}
	providerID, model, ok := strings.Cut(v, "/")
	if !ok {
		return false, false
	}
	return resolveTargetVision(d, providerID, d.Providers[providerID].ResolveModelName(model), sidecar)
}

func resolveComboVision(d config.Document, c config.Combo, sidecar bool) (bool, bool) {
	if c.ImageInput || sidecar {
		return true, true
	}
	// Any text-only target makes the combo text-only; otherwise one target
	// with unknown support leaves the whole combo unknown.
	unknown, enabled := false, false
	for _, t := range c.Targets {
		if targetDisabled(d, t.Provider, t.Model) {
			continue
		}
		enabled = true
		img, known := resolveTargetVision(d, t.Provider, t.Model, false)
		if !known {
			unknown = true
			continue
		}
		if !img {
			return false, true
		}
	}
	if unknown || !enabled {
		return false, false
	}
	return true, true
}

func resolveTargetVision(d config.Document, providerID, model string, sidecar bool) (bool, bool) {
	src := d.ResolveImageSource(providerID, model)
	if src.Source != "none" {
		if !src.Image && sidecar {
			return true, true
		}
		return src.Image, true
	}
	if sidecar {
		return true, true
	}
	return false, false
}

func keyBlocked(d config.Document, key string) bool {
	if v, ok := d.Routes[key]; ok {
		return routeValueBlocked(d, v)
	}
	if v, ok := d.Aliases[key]; ok {
		return routeValueBlocked(d, v)
	}
	if c, ok := d.Combos[key]; ok {
		return comboBlocked(d, c)
	}
	return false
}

func routeValueBlocked(d config.Document, v string) bool {
	if c, ok := d.Combos[v]; ok {
		return comboBlocked(d, c)
	}
	providerID, model, ok := strings.Cut(v, "/")
	if !ok {
		return false
	}
	return targetDisabled(d, providerID, model)
}

func comboBlocked(d config.Document, c config.Combo) bool {
	if len(c.Targets) == 0 {
		return false
	}
	for _, t := range c.Targets {
		if !targetDisabled(d, t.Provider, t.Model) {
			return false
		}
	}
	return true
}

type countTokensResponse struct {
	InputTokens int64 `json:"input_tokens"`
}

func (s *Server) handleCountTokens(w http.ResponseWriter, r *http.Request) {
	counted, err := parseCountTokensBody(r)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeJSON(w, http.StatusRequestEntityTooLarge, errorEnvelope{Error: errorObject{
				Code:    "request_too_large",
				Message: "request body exceeds " + strconv.FormatInt(mbe.Limit, 10) + " bytes",
			}})
			return
		}
		writeJSON(w, http.StatusBadRequest, messagesErrorEnvelope{Type: "error", Error: messagesErrorBody{
			Type:    "invalid_request_error",
			Message: err.Error(),
		}})
		return
	}
	if plan, ok := s.planner.Plan(counted.model); !ok || len(plan.Targets) == 0 {
		writeJSON(w, http.StatusNotFound, messagesErrorEnvelope{Type: "error", Error: messagesErrorBody{
			Type:    "not_found_error",
			Message: routing.NoTargetMessage(counted.model, ok),
		}})
		return
	}
	writeJSON(w, http.StatusOK, countTokensResponse{InputTokens: counted.tokens})
}

type countedBody struct {
	model  canon.ModelID
	tokens int64
}

// parseCountTokensBody applies the Anthropic count_tokens contract, not the
// /v1/messages one: only a non-empty model is required, and messages, system,
// and tools ride along unvalidated (a count_tokens body never carries
// max_tokens, which the messages ingress would reject).
func parseCountTokensBody(r *http.Request) (countedBody, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return countedBody{}, fmt.Errorf("count_tokens: reading body: %w", err)
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return countedBody{}, errors.New("count_tokens: request body must be a JSON object")
	}
	var model string
	if raw, ok := root["model"]; ok {
		_ = json.Unmarshal(raw, &model)
	}
	if model == "" {
		return countedBody{}, errors.New("count_tokens: model is required")
	}
	return countedBody{model: canon.ModelID(model), tokens: estimateCountTokens(root)}, nil
}

// estimateCountTokens charges token counting the way count_tokens semantics
// expect: system, messages, and tools are joined as text and charged ~4
// chars/token, while base64 attachment payloads are blanked before that
// charge and counted through a bounded per-attachment estimate instead. A
// 2MB screenshot is ~2.7M base64 chars; as raw text that reports hundreds of
// thousands of tokens against a real cost around 1.6k. tool_use input and
// tool schemas can legitimately hold attachment-shaped JSON, so only
// protocol content positions (message blocks and tool_result blocks) are
// sanitized.
func estimateCountTokens(root map[string]json.RawMessage) int64 {
	var attachments int64
	var parts []string
	if raw, ok := root["system"]; ok && string(raw) != "null" {
		var sys any
		if err := json.Unmarshal(raw, &sys); err == nil {
			if s, isStr := sys.(string); isStr {
				parts = append(parts, s)
			} else if sys != nil {
				if b, err := json.Marshal(sys); err == nil {
					parts = append(parts, string(b))
				}
			}
		}
	}
	if raw, ok := root["messages"]; ok && string(raw) != "null" {
		var messages any
		if err := json.Unmarshal(raw, &messages); err == nil {
			messages = blankAttachments(messages, &attachments)
			if b, err := json.Marshal(messages); err == nil {
				parts = append(parts, string(b))
			}
		}
	}
	if raw, ok := root["tools"]; ok && string(raw) != "null" {
		parts = append(parts, string(raw))
	}
	total := textTokens(strings.Join(parts, "\n")) + attachments
	if total < 1 {
		total = 1
	}
	return total
}

func blankAttachments(v any, attachments *int64) any {
	msgs, ok := v.([]any)
	if !ok {
		return v
	}
	out := make([]any, len(msgs))
	for i, msg := range msgs {
		rec, ok := msg.(map[string]any)
		if !ok {
			out[i] = msg
			continue
		}
		blocks, ok := rec["content"].([]any)
		if !ok {
			out[i] = msg
			continue
		}
		next := cloneMap(rec)
		next["content"] = blankAttachmentBlocks(blocks, attachments)
		out[i] = next
	}
	return out
}

func blankAttachmentBlocks(blocks []any, attachments *int64) []any {
	out := make([]any, len(blocks))
	for i, b := range blocks {
		out[i] = blankAttachmentBlock(b, attachments)
	}
	return out
}

func blankAttachmentBlock(b any, attachments *int64) any {
	rec, ok := b.(map[string]any)
	if !ok {
		return b
	}
	switch rec["type"] {
	case "image", "document":
		src, ok := rec["source"].(map[string]any)
		if !ok || src["type"] != "base64" {
			return b
		}
		data, ok := src["data"].(string)
		if !ok {
			return b
		}
		*attachments += base64AttachmentTokens(data)
		next := cloneMap(rec)
		source := cloneMap(src)
		source["data"] = ""
		next["source"] = source
		return next
	case "tool_result":
		blocks, ok := rec["content"].([]any)
		if !ok {
			return b
		}
		next := cloneMap(rec)
		next["content"] = blankAttachmentBlocks(blocks, attachments)
		return next
	}
	return b
}

func cloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// base64AttachmentTokens charges one attachment by its decoded byte size at
// ~512 bytes per token, floored at 256.
func base64AttachmentTokens(data string) int64 {
	unpadded := len(data)
	if strings.HasSuffix(data, "==") {
		unpadded -= 2
	} else if strings.HasSuffix(data, "=") {
		unpadded -= 1
	}
	tokens := (int64(unpadded)*3/4 + 511) / 512
	if tokens < 256 {
		tokens = 256
	}
	return tokens
}

func textTokens(s string) int64 {
	if s == "" {
		return 0
	}
	return int64(len(s)+3) / 4
}

const compactPrompt = `You are performing a CONTEXT CHECKPOINT COMPACTION. Create a handoff summary for another LLM that will resume the task.

Include:
- Current progress and key decisions made
- Important context, constraints, and user preferences
- What remains to be done (clear next steps)
- Any critical data, examples, or references needed to continue

Be concise, structured, and focused on helping the next LLM seamlessly continue the work.`

// compactRetainedCharBudget mirrors codex-rs COMPACT_USER_MESSAGE_MAX_TOKENS
// of 20k tokens at ~4 chars/token.
const compactRetainedCharBudget = 20_000 * 4

type compactOutputContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type compactOutputMessage struct {
	Type    string                 `json:"type"`
	Role    string                 `json:"role"`
	Content []compactOutputContent `json:"content"`
}

// compactResponse matches the codex CompactHistoryResponse contract: the
// client deserializes only {output: [ResponseItem]} and installs it as the
// replacement history. Items carry no id: the client replays them verbatim
// on later turns and treats minted ids as modified history.
type compactResponse struct {
	Output []compactOutputMessage `json:"output"`
}

func (s *Server) handleCompact(w http.ResponseWriter, r *http.Request) {
	req, facts, err := s.ingressResponses.Parse(r.Context(), r)
	if err != nil {
		s.writeParseError(w, protocolResponses, err)
		return
	}
	plan, ok := s.planner.Plan(req.Model)
	if !ok || len(plan.Targets) == 0 {
		writeJSON(w, http.StatusNotFound, errorEnvelope{Error: errorObject{
			Code:    "not_found",
			Message: routing.NoTargetMessage(req.Model, ok),
		}})
		return
	}
	facts.RequestID = execution.RequestID(newRequestID())
	start := s.clock.Now()
	sink := &summarySink{}
	turnReq := summaryRequest(req)
	turnReq.Stream = false
	router := routing.NewRouter(s.pool, operationRunners{registry: s.registry, input: req.Input, output: &sink.output}, s.planner, s.group, s.rlog)
	res := router.Turn(r.Context(), turnReq, facts, notStartedLifecycle{}, sink)
	s.recordUsage(usageClientLabel(r), facts, req, protocolResponses, res, start)
	if failed, ok := res.Terminal.(routing.Failed); ok {
		if res.RetryAfter > 0 {
			seconds := int64(res.RetryAfter / time.Second)
			if res.RetryAfter%time.Second != 0 {
				seconds++
			}
			w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
		}
		failure := failed.Event.Failure
		var body any = errorEnvelope{Error: errorObject{Code: "compact_failed", Message: failure.Message}}
		if failure.HasProvider() {
			payload := make(map[string]json.RawMessage)
			if len(failure.Provider.Error) > 0 {
				payload["error"] = failure.Provider.Error
			}
			if len(failure.Provider.StatusDetails) > 0 {
				details, _ := json.Marshal(map[string]json.RawMessage{"error": failure.Provider.StatusDetails})
				payload["status_details"] = details
			}
			body = payload
		}
		writeJSON(w, failureStatus(failure), body)
		return
	}
	finished, ok := res.Terminal.(routing.Finished)
	if !ok || finished.Event.Status.Kind() != canon.StatusCompleted {
		writeJSON(w, http.StatusBadGateway, errorEnvelope{Error: errorObject{Code: "compact_failed", Message: "compaction turn did not complete"}})
		return
	}
	writeCompact(w, http.StatusOK, req.Input, provider.CompactResult{Summary: canon.Message{Role: canon.RoleUser, Content: []canon.Content{canon.TextContent{Text: sink.assistantText()}}}, Output: sink.output, Usage: finished.Event.Usage})
}

type operationRunners struct {
	registry *provider.Registry
	input    []canon.Item
	output   *[]json.RawMessage
}

func (r operationRunners) Lookup(id account.ProviderID) (provider.Runner, bool) {
	runner, ok := r.registry.Lookup(id)
	if !ok {
		return nil, false
	}
	return compactionRunner{inner: runner, input: r.input, output: r.output}, true
}

type compactionRunner struct {
	inner  provider.Runner
	input  []canon.Item
	output *[]json.RawMessage
}

func (r compactionRunner) Run(ctx context.Context, req provider.RunRequest, sink provider.Sink) error {
	attempt := &summarySink{progress: req.Progress}
	var err error
	var output []json.RawMessage
	if comp, ok := r.inner.(provider.Compactor); ok {
		input := withoutMedia(r.input, req.Target.ImageInput)
		result, compactErr := comp.Compact(ctx, provider.CompactRequest{Target: req.Target, Lease: req.Lease, Facts: req.Facts, Instructions: req.Request.Instructions, Input: input, AttemptObserver: req.AttemptObserver, CredentialObserver: req.CredentialObserver})
		err = compactErr
		if err == nil {
			output = result.Output
			if len(output) == 0 {
				if emitErr := attempt.Emit(canon.ItemFinished{Item: canon.Message{Role: canon.RoleAssistant, Content: []canon.Content{canon.TextContent{Text: summaryText(result.Summary)}}}}); emitErr != nil {
					return emitErr
				}
			}
			if emitErr := attempt.Emit(canon.TurnFinished{Status: canon.Completed(), Usage: result.Usage}); emitErr != nil {
				return emitErr
			}
		}
	} else {
		err = r.inner.Run(ctx, req, attempt)
	}
	if failed, ok := attempt.terminal.(canon.TurnFailed); ok {
		if emitErr := sink.Emit(failed); emitErr != nil {
			return emitErr
		}
		return err
	}
	if err != nil {
		return err
	}
	finished, ok := attempt.terminal.(canon.TurnFinished)
	if !ok {
		return nil
	}
	if finished.Status.Kind() == canon.StatusCompleted {
		text := attempt.assistantText()
		if len(output) == 0 && strings.TrimSpace(text) == "" {
			failure := canon.TurnFailed{Failure: canon.Failure{Reason: canon.FailServerOverloaded, Message: "compaction turn produced no summary text"}, Usage: finished.Usage}
			if err := sink.Emit(failure); err != nil {
				return err
			}
			return provider.RunError{Kind: provider.TerminalEmitted, Class: provider.ClassServer, Accepted: true, ReplaySafe: true, Cause: errors.New(failure.Failure.Message)}
		}
		if len(output) > 0 {
			*r.output = output
		} else if err := sink.Emit(canon.ItemFinished{Item: canon.Message{Role: canon.RoleAssistant, Content: []canon.Content{canon.TextContent{Text: text}}}}); err != nil {
			return err
		}
	}
	return sink.Emit(finished)
}

func summaryRequest(req canon.Request) canon.Request {
	req.Input = compactionTurnInput(req.Input)
	req.Tools = nil
	req.ToolChoice = nil
	req.Sampling.ParallelToolCalls = nil
	req.Text = canon.TextOutput{}
	return req
}

// compactionTurnInput prepares the summarizer turn's input: media become a
// text marker (a summary needs none and text-only gateways reject them) and
// the compaction prompt lands as the final user message, in place of the
// client's compaction request.
func compactionTurnInput(input []canon.Item) []canon.Item {
	if compaction.Requested(input) {
		input = input[:len(input)-1]
	}
	return append(withoutMedia(input, false), canon.Message{
		Role:    canon.RoleUser,
		Content: []canon.Content{canon.TextContent{Text: compactPrompt}},
	})
}

// withoutMedia replaces sound, video and, unless keepImages, images with a
// text marker. The steps of a video_read exchange are dropped: they mean
// nothing without the frames, and neither does the reasoning that led to a
// call: an upstream refuses reasoning whose next item is gone.
func withoutMedia(input []canon.Item, keepImages bool) []canon.Item {
	strip := func(parts []canon.Content) []canon.Content {
		content := make([]canon.Content, len(parts))
		for i, c := range parts {
			content[i] = c
			switch c.(type) {
			case canon.ImageContent:
				if !keepImages {
					content[i] = canon.TextContent{Text: "[image omitted for compaction]"}
				}
			case canon.AudioContent:
				content[i] = canon.TextContent{Text: "[audio omitted for compaction]"}
			case canon.VideoContent, canon.VideoReference:
				content[i] = canon.TextContent{Text: "[video omitted for compaction]"}
			}
		}
		return content
	}
	out := make([]canon.Item, 0, len(input))
	for _, item := range input {
		switch v := item.(type) {
		case canon.Message:
			v.Content = strip(v.Content)
			out = append(out, v)
		case canon.FunctionOutput:
			v.Output = strip(v.Output)
			out = append(out, v)
		case canon.CustomToolOutput:
			if v.Content != nil {
				v.Content = strip(v.Content)
			}
			out = append(out, v)
		case canon.VideoReadItem:
			for len(out) > 0 {
				if _, ok := out[len(out)-1].(canon.ReasoningItem); !ok {
					break
				}
				out = out[:len(out)-1]
			}
		default:
			out = append(out, item)
		}
	}
	return out
}

type summarySink struct {
	mu       sync.Mutex
	parts    []string
	terminal canon.Event
	progress provider.Progress
	output   []json.RawMessage
}

func (s *summarySink) Emit(ev canon.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.terminal != nil {
		return errors.New("compaction: event after terminal")
	}
	provider.Mark(s.progress)
	switch ev.(type) {
	case canon.TurnFinished, canon.TurnFailed:
		s.terminal = ev
	}
	if finished, ok := ev.(canon.ItemFinished); ok {
		m, ok := finished.Item.(canon.Message)
		if !ok || m.Role != canon.RoleAssistant {
			return nil
		}
		for _, c := range m.Content {
			if t, ok := c.(canon.TextContent); ok {
				s.parts = append(s.parts, t.Text)
			}
		}
	}
	return nil
}

func (s *summarySink) assistantText() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.parts, "")
}

type notStartedLifecycle struct{}

func (notStartedLifecycle) CommitState() provider.CommitState { return provider.NotStarted }

func writeCompact(w http.ResponseWriter, status int, input []canon.Item, result provider.CompactResult) {
	if len(result.Output) > 0 {
		writeJSON(w, status, struct {
			Output []json.RawMessage `json:"output"`
		}{Output: result.Output})
		return
	}
	writeJSON(w, status, compactResponse{Output: compactOutputItems(input, summaryText(result.Summary))})
}

// compactOutputItems mirrors codex-rs build_compacted_history: recent
// plain-text user messages within the retention budget, then one user
// message carrying the summary behind the prefix codex detects on replay.
func compactOutputItems(input []canon.Item, summary string) []compactOutputMessage {
	texts := retainedUserTexts(input)
	items := make([]compactOutputMessage, 0, len(texts)+1)
	for _, text := range texts {
		items = append(items, compactUserMessageItem(text))
	}
	if strings.TrimSpace(summary) == "" {
		summary = "(no summary available)"
	} else {
		summary = compaction.Replay(summary)
	}
	return append(items, compactUserMessageItem(summary))
}

func compactUserMessageItem(text string) compactOutputMessage {
	return compactOutputMessage{
		Type:    "message",
		Role:    "user",
		Content: []compactOutputContent{{Type: "input_text", Text: text}},
	}
}

func retainedUserTexts(input []canon.Item) []string {
	var texts []string
	for _, item := range input {
		m, ok := item.(canon.Message)
		if !ok || m.Role != canon.RoleUser {
			continue
		}
		var text strings.Builder
		for _, c := range m.Content {
			if t, ok := c.(canon.TextContent); ok {
				text.WriteString(t.Text)
			}
		}
		if s := text.String(); strings.TrimSpace(s) != "" {
			texts = append(texts, s)
		}
	}
	selected := make([]string, 0, len(texts))
	remaining := compactRetainedCharBudget
	for i := len(texts) - 1; i >= 0 && remaining > 0; i-- {
		msg := texts[i]
		if len(msg) <= remaining {
			selected = append(selected, msg)
			remaining -= len(msg)
			continue
		}
		// The budget partially covers this older message: keep its tail and
		// stop. The tail must not start mid-rune or it would be invalid UTF-8.
		start := len(msg) - remaining
		for start > 0 && !utf8.RuneStart(msg[start]) {
			start--
		}
		selected = append(selected, msg[start:])
		break
	}
	slices.Reverse(selected)
	return selected
}

func summaryText(m canon.Message) string {
	var out string
	for _, c := range m.Content {
		if t, ok := c.(canon.TextContent); ok {
			if out != "" {
				out += "\n"
			}
			out += t.Text
		}
	}
	return out
}
