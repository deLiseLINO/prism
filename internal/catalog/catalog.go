package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
)

const Endpoint = "https://models.dev/api.json"

const cacheName = "model-catalog.json"

type Budget struct {
	Min int `json:"min,omitempty"`
	Max int `json:"max,omitempty"`
}

type Facts struct {
	ContextWindow int      `json:"contextWindow,omitempty"`
	MaxOutput     int      `json:"maxOutput,omitempty"`
	Image         *bool    `json:"image,omitempty"`
	Efforts       []string `json:"efforts,omitempty"`
	Budget        *Budget  `json:"budget,omitempty"`
	// Cost is the list price; nil when the catalog does not agree on one.
	Cost *Cost `json:"cost,omitempty"`
}

// Cost is a model's list price in USD per million tokens, the unit both
// models.dev and omp's models.yml use.
type Cost struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cacheRead,omitempty"`
	CacheWrite float64 `json:"cacheWrite,omitempty"`
	// LongContext is the price once a request's input exceeds InputThreshold
	// tokens; nil when the model has no context tier.
	LongContext *LongContext `json:"longContext,omitempty"`
}

type LongContext struct {
	InputThreshold int     `json:"inputThreshold"`
	Input          float64 `json:"input"`
	Output         float64 `json:"output"`
	CacheRead      float64 `json:"cacheRead,omitempty"`
	CacheWrite     float64 `json:"cacheWrite,omitempty"`
}

func (f Facts) empty() bool {
	return f.ContextWindow == 0 && f.MaxOutput == 0 && f.Image == nil && len(f.Efforts) == 0 && f.Budget == nil && f.Cost == nil
}

func (f Facts) clone() Facts {
	f.Efforts = slices.Clone(f.Efforts)
	if f.Budget != nil {
		b := *f.Budget
		f.Budget = &b
	}
	if f.Cost != nil {
		c := *f.Cost
		if c.LongContext != nil {
			lc := *c.LongContext
			c.LongContext = &lc
		}
		f.Cost = &c
	}
	return f
}

type Index struct {
	mu    sync.RWMutex
	dir   string
	rows  map[string]Facts
	lower map[string]Facts
	subs  []chan struct{}
}

func Empty() *Index {
	return &Index{rows: map[string]Facts{}, lower: map[string]Facts{}}
}

func Open(dir string) (*Index, error) {
	x := &Index{dir: dir, rows: map[string]Facts{}, lower: map[string]Facts{}}
	if dir == "" {
		return x, nil
	}
	b, err := os.ReadFile(filepath.Join(dir, cacheName))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return x, nil
		}
		return x, nil
	}
	rows, err := decodeCache(b)
	if err != nil {
		return x, nil
	}
	x.rows = rows
	x.lower = buildLowerIndex(rows)
	return x, nil
}

func (x *Index) Lookup(modelID string) Facts {
	if x == nil || modelID == "" {
		return Facts{}
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	if facts, ok := x.rows[modelID]; ok {
		return facts.clone()
	}
	if strings.HasPrefix(strings.TrimSpace(modelID), "@") {
		return Facts{}
	}
	for _, candidate := range lookupSteps(modelID) {
		facts, ok := x.rows[candidate.id]
		if !ok {
			facts, ok = x.lower[strings.ToLower(candidate.id)]
		}
		if !ok {
			continue
		}
		facts = facts.clone()
		if candidate.marked {
			// Billing and routing markers (-free, :nitro, -thinking) share the
			// base model's limits, not its price.
			facts.Cost = nil
		}
		return facts
	}
	return Facts{}
}

// Subscribe returns a channel signalled after a refresh changes the loaded
// facts, so consumers that baked facts into client configs can rewrite them.
// Signals coalesce; a refresh that lands the same facts sends none.
func (x *Index) Subscribe() <-chan struct{} {
	ch := make(chan struct{}, 1)
	if x == nil {
		return ch
	}
	x.mu.Lock()
	x.subs = append(x.subs, ch)
	x.mu.Unlock()
	return ch
}

func (x *Index) Refresh(ctx context.Context, client *http.Client) error {
	if x == nil {
		return errors.New("catalog: nil index")
	}
	if client == nil {
		client = http.DefaultClient
	}
	body, err := fetch(ctx, client)
	if err != nil {
		return err
	}
	rows, err := Parse(body)
	if err != nil {
		return err
	}
	if err := x.store(rows); err != nil {
		return err
	}
	return nil
}

func fetch(ctx context.Context, client *http.Client) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, Endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, resp.Body)
		return nil, fmt.Errorf("catalog: %s: %s", Endpoint, resp.Status)
	}
	return io.ReadAll(resp.Body)
}

func (x *Index) store(rows map[string]Facts) error {
	if x.dir != "" {
		if err := writeCache(filepath.Join(x.dir, cacheName), rows); err != nil {
			return err
		}
	}
	x.mu.Lock()
	changed := !reflect.DeepEqual(x.rows, rows)
	x.rows = rows
	x.lower = buildLowerIndex(rows)
	subs := x.subs
	x.mu.Unlock()
	if changed {
		for _, ch := range subs {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
	return nil
}

type fieldVote[T comparable] struct {
	value T
	set   bool
	split bool
}

func (f *fieldVote[T]) add(v T, present bool) {
	if !present || f.split {
		return
	}
	if !f.set {
		f.value = v
		f.set = true
		return
	}
	if f.value != v {
		f.split = true
	}
}

func (f fieldVote[T]) decided() (T, bool) {
	return f.value, f.set && !f.split
}

type providerSlot struct {
	window      fieldVote[int]
	output      fieldVote[int]
	image       fieldVote[bool]
	efforts     fieldVote[string]
	budget      fieldVote[Budget]
	price       fieldVote[pricePair]
	cacheRead   fieldVote[float64]
	cacheWrite  fieldVote[float64]
	longContext fieldVote[LongContext]
}

// pricePair is voted as one value so input and output always come from the
// same listing; cache rates and the context tier are voted under the pair
// they were listed with, so a listing that omits them never splits the pair.
type pricePair struct {
	input  float64
	output float64
}

type priceBallot struct {
	pair    pricePair
	pairOK  bool
	read    float64
	readOK  bool
	write   float64
	writeOK bool
	tier    LongContext
	tierOK  bool
}

type vote struct {
	windows map[int]int
	outputs map[int]int
	images  map[bool]int
	efforts map[string]int
	budgets map[Budget]int
	prices  map[pricePair]int
	reads   map[pricePair]map[float64]int
	writes  map[pricePair]map[float64]int
	tiers   map[pricePair]map[LongContext]int
}

func tallyUnder[K comparable](counts *map[pricePair]map[K]int, pair pricePair, key K) {
	if *counts == nil {
		*counts = map[pricePair]map[K]int{}
	}
	inner := (*counts)[pair]
	if inner == nil {
		inner = map[K]int{}
		(*counts)[pair] = inner
	}
	inner[key]++
}

func (v *vote) addPrice(p priceBallot) {
	if !p.pairOK {
		return
	}
	tally(&v.prices, p.pair)
	if p.readOK {
		tallyUnder(&v.reads, p.pair, p.read)
	}
	if p.writeOK {
		tallyUnder(&v.writes, p.pair, p.write)
	}
	if p.tierOK {
		tallyUnder(&v.tiers, p.pair, p.tier)
	}
}

func tally[K comparable](counts *map[K]int, key K) {
	if *counts == nil {
		*counts = map[K]int{}
	}
	(*counts)[key]++
}

func (v *vote) add(row Facts) {
	if row.ContextWindow > 0 {
		tally(&v.windows, row.ContextWindow)
	}
	if row.MaxOutput > 0 {
		tally(&v.outputs, row.MaxOutput)
	}
	if row.Image != nil {
		tally(&v.images, *row.Image)
	}
	if len(row.Efforts) > 0 {
		tally(&v.efforts, strings.Join(row.Efforts, ","))
	}
	if row.Budget != nil {
		tally(&v.budgets, *row.Budget)
	}
}

func majority[K comparable](counts map[K]int) (K, bool) {
	var best K
	bestN, second := 0, 0
	for value, n := range counts {
		if n > bestN {
			second = bestN
			best, bestN = value, n
		} else if n > second {
			second = n
		}
	}
	if bestN == 0 || bestN == second {
		var zero K
		return zero, false
	}
	return best, true
}

func (v vote) facts() Facts {
	out := Facts{}
	if n, ok := majority(v.windows); ok {
		out.ContextWindow = n
	}
	if n, ok := majority(v.outputs); ok {
		out.MaxOutput = n
	}
	if on, ok := majority(v.images); ok {
		out.Image = &on
	}
	if key, ok := majority(v.efforts); ok {
		out.Efforts = strings.Split(key, ",")
	}
	if b, ok := majority(v.budgets); ok {
		out.Budget = &b
	}
	if pair, ok := majority(v.prices); ok {
		cost := &Cost{Input: pair.input, Output: pair.output}
		if n, ok := majority(v.reads[pair]); ok {
			cost.CacheRead = n
		}
		if n, ok := majority(v.writes[pair]); ok {
			cost.CacheWrite = n
		}
		if tier, ok := majority(v.tiers[pair]); ok {
			cost.LongContext = &tier
		}
		out.Cost = cost
	}
	return out
}

func Parse(body []byte) (map[string]Facts, error) {
	var providers map[string]json.RawMessage
	if err := json.Unmarshal(body, &providers); err != nil {
		return nil, fmt.Errorf("catalog: %w", err)
	}
	if providers == nil {
		return nil, errors.New("catalog: body is not an object")
	}
	acc := map[string]*vote{}
	for _, raw := range providers {
		var provider struct {
			Models map[string]json.RawMessage `json:"models"`
		}
		if err := json.Unmarshal(raw, &provider); err != nil {
			continue
		}
		local := map[string]*providerSlot{}
		for key, modelRaw := range provider.Models {
			row, ok := parseModel(key, modelRaw)
			if !ok {
				continue
			}
			for _, match := range matchKeys(row.id) {
				slot := local[match]
				if slot == nil {
					slot = &providerSlot{}
					local[match] = slot
				}
				slot.window.add(row.facts.ContextWindow, row.facts.ContextWindow > 0)
				slot.output.add(row.facts.MaxOutput, row.facts.MaxOutput > 0)
				if row.facts.Image != nil {
					slot.image.add(*row.facts.Image, true)
				}
				slot.efforts.add(strings.Join(row.facts.Efforts, ","), len(row.facts.Efforts) > 0)
				if row.facts.Budget != nil {
					slot.budget.add(*row.facts.Budget, true)
				}
				slot.price.add(row.price.pair, row.price.pairOK)
				slot.cacheRead.add(row.price.read, row.price.pairOK && row.price.readOK)
				slot.cacheWrite.add(row.price.write, row.price.pairOK && row.price.writeOK)
				slot.longContext.add(row.price.tier, row.price.pairOK && row.price.tierOK)
			}
		}
		for match, slot := range local {
			ballot := Facts{}
			if n, ok := slot.window.decided(); ok {
				ballot.ContextWindow = n
			}
			if n, ok := slot.output.decided(); ok {
				ballot.MaxOutput = n
			}
			if on, ok := slot.image.decided(); ok {
				ballot.Image = &on
			}
			if key, ok := slot.efforts.decided(); ok {
				ballot.Efforts = strings.Split(key, ",")
			}
			if b, ok := slot.budget.decided(); ok {
				ballot.Budget = &b
			}
			var price priceBallot
			price.pair, price.pairOK = slot.price.decided()
			if price.pairOK {
				price.read, price.readOK = slot.cacheRead.decided()
				price.write, price.writeOK = slot.cacheWrite.decided()
				price.tier, price.tierOK = slot.longContext.decided()
			}
			if ballot.empty() && !price.pairOK {
				continue
			}
			v := acc[match]
			if v == nil {
				v = &vote{}
				acc[match] = v
			}
			v.add(ballot)
			v.addPrice(price)
		}
	}
	out := make(map[string]Facts, len(acc))
	for id, v := range acc {
		facts := v.facts()
		if facts.empty() {
			continue
		}
		out[id] = facts
	}
	return out, nil
}

type parsedModel struct {
	id    string
	facts Facts
	price priceBallot
}

func parseModel(key string, raw json.RawMessage) (parsedModel, bool) {
	var row struct {
		ID    string `json:"id"`
		Limit struct {
			Context json.RawMessage `json:"context"`
			Output  json.RawMessage `json:"output"`
		} `json:"limit"`
		Modalities struct {
			Input json.RawMessage `json:"input"`
		} `json:"modalities"`
		ReasoningOptions json.RawMessage `json:"reasoning_options"`
		Cost             json.RawMessage `json:"cost"`
	}
	if err := json.Unmarshal(raw, &row); err != nil {
		return parsedModel{}, false
	}
	id := row.ID
	if id == "" {
		id = key
	}
	if id == "" {
		return parsedModel{}, false
	}
	efforts, budget := reasoningOptions(row.ReasoningOptions)
	return parsedModel{id: id, facts: Facts{
		ContextWindow: windowVote(row.Limit.Context),
		MaxOutput:     windowVote(row.Limit.Output),
		Image:         imageVote(row.Modalities.Input),
		Efforts:       efforts, Budget: budget,
	}, price: priceVote(row.Cost)}, true
}

var effortRungs = []string{"minimal", "low", "medium", "high", "xhigh", "max"}

func reasoningOptions(raw json.RawMessage) ([]string, *Budget) {
	var options []struct {
		Type     string   `json:"type"`
		Values   []string `json:"values"`
		Min, Max json.RawMessage
	}
	if len(raw) == 0 || json.Unmarshal(raw, &options) != nil {
		return nil, nil
	}
	var efforts []string
	var budget *Budget
	for _, option := range options {
		switch option.Type {
		case "effort":
			for _, rung := range effortRungs {
				if slices.Contains(option.Values, rung) && !slices.Contains(efforts, rung) {
					efforts = append(efforts, rung)
				}
			}
		case "budget_tokens":
			lo, hi := windowVote(option.Min), windowVote(option.Max)
			if hi == 0 || hi >= lo {
				budget = &Budget{Min: lo, Max: hi}
			}
		}
	}
	return efforts, budget
}

func windowVote(raw json.RawMessage) int {
	if len(raw) == 0 || string(raw) == "null" {
		return 0
	}
	var n float64
	if err := json.Unmarshal(raw, &n); err != nil || n <= 0 || n != float64(int(n)) {
		return 0
	}
	return int(n)
}

func imageVote(raw json.RawMessage) *bool {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil
	}
	on := false
	for _, item := range list {
		if item == "image" {
			on = true
			break
		}
	}
	return &on
}

func matchKeys(id string) []string {
	if i := strings.LastIndex(id, "/"); i >= 0 && i < len(id)-1 {
		tail := id[i+1:]
		if tail != id {
			return []string{id, tail}
		}
	}
	return []string{id}
}

// lookupSuffixes are billing, routing, precision, and effort markers appended
// to model IDs by gateways and resellers that share the base model's limits.
var lookupSuffixes = []string{
	"-contributor",
	"-customtools",
	"-extra-high",
	"-optimized",
	"-original",
	"-thinking",
	"-minimal",
	"-medium",
	"-search",
	"-exacto",
	"-xhigh",
	"-cloud",
	"-nitro",
	"-nvfp4",
	"-free",
	"-high",
	"-none",
	"-bf16",
	"-int8",
	"-int4",
	"-maas",
	"-low",
	"-max",
	"-fp8",
	"-fp4",
	"-tee",
	"-wm",
	":customtools",
	":optimized",
	":original",
	":thinking",
	":minimal",
	":medium",
	":search",
	":exacto",
	":xhigh",
	":cloud",
	":nitro",
	":nvfp4",
	":free",
	":high",
	":bf16",
	":int8",
	":int4",
	":maas",
	":low",
	":fp8",
	":fp4",
	":tee",
}

func buildLowerIndex(rows map[string]Facts) map[string]Facts {
	out := make(map[string]Facts, len(rows))
	keys := make([]string, 0, len(rows))
	for k := range rows {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		low := strings.ToLower(k)
		if _, exists := out[low]; !exists || k == low {
			out[low] = rows[k]
		}
	}
	return out
}

// lookupStep is one fallback spelling of a model ID; marked means a billing,
// routing, or effort marker was stripped on the way, so only the base model's
// limits carry over.
type lookupStep struct {
	id     string
	marked bool
}

func lookupSteps(modelID string) []lookupStep {
	seen := map[string]bool{}
	queue := []lookupStep{{id: modelID}}
	out := make([]lookupStep, 0, 8)
	push := func(s string, marked bool) {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		step := lookupStep{id: s, marked: marked}
		queue = append(queue, step)
		out = append(out, step)
	}
	for i := 0; i < len(queue); i++ {
		cur := strings.TrimSpace(queue[i].id)
		marked := queue[i].marked
		if cur == "" {
			continue
		}
		if i == 0 {
			seen[cur] = true
		}
		for _, stripped := range stripBracketAffixes(cur) {
			push(stripped, marked)
		}
		if slash := strings.LastIndex(cur, "/"); slash >= 0 && slash < len(cur)-1 {
			push(cur[slash+1:], marked)
		}
		if strings.Contains(cur, ":") {
			push(strings.ReplaceAll(cur, ":", "-"), marked)
		}
		if low := strings.ToLower(cur); low != cur {
			push(low, marked)
		}
		if stripped := stripTrailingMarker(cur); stripped != "" {
			push(stripped, true)
		}
	}
	return out
}

func stripTrailingMarker(id string) string {
	low := strings.ToLower(id)
	best := 0
	for _, suffix := range lookupSuffixes {
		if len(suffix) <= best || len(suffix) >= len(low) {
			continue
		}
		if !strings.HasSuffix(low, suffix) {
			continue
		}
		if suffix == "-max" && strings.HasPrefix(bareID(low), "qwen") {
			continue
		}
		best = len(suffix)
	}
	if best == 0 {
		return ""
	}
	return id[:len(id)-best]
}

func bareID(id string) string {
	if slash := strings.LastIndex(id, "/"); slash >= 0 && slash < len(id)-1 {
		return id[slash+1:]
	}
	return id
}

func stripBracketAffixes(id string) []string {
	noLead := stripLeadingBrackets(id)
	noTrail := stripTrailingBrackets(id)
	noBoth := stripTrailingBrackets(noLead)
	var out []string
	for _, cand := range []string{noBoth, noLead, noTrail} {
		cand = strings.TrimSpace(cand)
		if cand != "" && cand != id && !slices.Contains(out, cand) {
			out = append(out, cand)
		}
	}
	return out
}

func stripLeadingBrackets(s string) string {
	for {
		s = strings.TrimSpace(s)
		closeTok, openLen := bracketClose(s)
		if openLen == 0 {
			return s
		}
		end := strings.Index(s[openLen:], closeTok)
		if end < 0 {
			return s
		}
		s = s[openLen+end+len(closeTok):]
	}
}

func stripTrailingBrackets(s string) string {
	for {
		s = strings.TrimSpace(s)
		openTok, closeLen := bracketOpenAtEnd(s)
		if closeLen == 0 {
			return s
		}
		start := strings.LastIndex(s[:len(s)-closeLen], openTok)
		if start < 0 {
			return s
		}
		s = s[:start]
	}
}

func bracketClose(s string) (string, int) {
	switch {
	case strings.HasPrefix(s, "["):
		return "]", 1
	case strings.HasPrefix(s, "【"):
		return "】", len("【")
	default:
		return "", 0
	}
}

func bracketOpenAtEnd(s string) (string, int) {
	switch {
	case strings.HasSuffix(s, "]"):
		return "[", 1
	case strings.HasSuffix(s, "】"):
		return "【", len("】")
	default:
		return "", 0
	}
}

func decodeCache(b []byte) (map[string]Facts, error) {
	var rows map[string]Facts
	if err := json.Unmarshal(b, &rows); err != nil {
		return nil, err
	}
	if rows == nil {
		rows = map[string]Facts{}
	}
	return rows, nil
}

func writeCache(path string, rows map[string]Facts) error {
	b, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, cacheName+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// priceVote reads a models.dev cost object. Input and output must both be
// numbers; an all-zero pair is a free tier or an unpriced listing, not the
// model's price, so it abstains. Malformed cost never drops the row's limits.
func priceVote(raw json.RawMessage) priceBallot {
	if len(raw) == 0 || string(raw) == "null" {
		return priceBallot{}
	}
	var cost struct {
		Input      json.RawMessage   `json:"input"`
		Output     json.RawMessage   `json:"output"`
		CacheRead  json.RawMessage   `json:"cache_read"`
		CacheWrite json.RawMessage   `json:"cache_write"`
		Tiers      []json.RawMessage `json:"tiers"`
	}
	if err := json.Unmarshal(raw, &cost); err != nil {
		return priceBallot{}
	}
	in, inOK := rateVote(cost.Input)
	out, outOK := rateVote(cost.Output)
	if !inOK || !outOK || (in == 0 && out == 0) {
		return priceBallot{}
	}
	p := priceBallot{pair: pricePair{input: in, output: out}, pairOK: true}
	p.read, p.readOK = rateVote(cost.CacheRead)
	p.write, p.writeOK = rateVote(cost.CacheWrite)
	p.tier, p.tierOK = contextTier(cost.Tiers, p)
	return p
}

// contextTier picks the lowest context tier, the only one omp can bill:
// models.yml carries a single longContext threshold. A tier that omits a cache
// rate scales the base one by the tier's input markup. context_over_200k is
// not read: models.dev mirrors the first tier there whatever its size.
func contextTier(tiers []json.RawMessage, base priceBallot) (LongContext, bool) {
	var best LongContext
	for _, raw := range tiers {
		var row struct {
			Tier struct {
				Type string `json:"type"`
				Size int    `json:"size"`
			} `json:"tier"`
			Input      json.RawMessage `json:"input"`
			Output     json.RawMessage `json:"output"`
			CacheRead  json.RawMessage `json:"cache_read"`
			CacheWrite json.RawMessage `json:"cache_write"`
		}
		if json.Unmarshal(raw, &row) != nil || row.Tier.Type != "context" || row.Tier.Size <= 0 {
			continue
		}
		if best.InputThreshold != 0 && best.InputThreshold <= row.Tier.Size {
			continue
		}
		in, inOK := rateVote(row.Input)
		out, outOK := rateVote(row.Output)
		if !inOK || !outOK {
			continue
		}
		tier := LongContext{InputThreshold: row.Tier.Size, Input: in, Output: out}
		// Multiply before dividing so a 2x tier lands on exact decimals.
		scale := func(rate float64) float64 {
			if base.pair.input == 0 {
				return 0
			}
			return math.Round(rate*in/base.pair.input*1e9) / 1e9
		}
		if n, ok := rateVote(row.CacheRead); ok {
			tier.CacheRead = n
		} else if base.readOK {
			tier.CacheRead = scale(base.read)
		}
		if n, ok := rateVote(row.CacheWrite); ok {
			tier.CacheWrite = n
		} else if base.writeOK {
			tier.CacheWrite = scale(base.write)
		}
		best = tier
	}
	return best, best.InputThreshold != 0
}

func rateVote(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false
	}
	var n float64
	if err := json.Unmarshal(raw, &n); err != nil || n < 0 {
		return 0, false
	}
	return n, true
}
