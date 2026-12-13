package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

const Endpoint = "https://models.dev/api.json"

const cacheName = "model-catalog.json"

type Facts struct {
	ContextWindow int      `json:"contextWindow,omitempty"`
	MaxOutput     int      `json:"maxOutput,omitempty"`
	Image         *bool    `json:"image,omitempty"`
	Efforts       []string `json:"efforts,omitempty"`
	Cost          *Cost    `json:"cost,omitempty"`
}

func (f Facts) empty() bool {
	return f.ContextWindow == 0 && f.MaxOutput == 0 && f.Image == nil && len(f.Efforts) == 0 && f.Cost == nil
}

type Index struct {
	mu    sync.RWMutex
	dir   string
	rows  map[string]Facts
	lower map[string]Facts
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
		facts.Efforts = slices.Clone(facts.Efforts)
		return facts
	}
	if strings.HasPrefix(strings.TrimSpace(modelID), "@") {
		return Facts{}
	}
	for _, candidate := range lookupCandidates(modelID) {
		if facts, ok := x.rows[candidate]; ok {
			facts.Efforts = slices.Clone(facts.Efforts)
			return facts
		}
		if facts, ok := x.lower[strings.ToLower(candidate)]; ok {
			facts.Efforts = slices.Clone(facts.Efforts)
			return facts
		}
	}
	return Facts{}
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
	x.rows = rows
	x.lower = buildLowerIndex(rows)
	x.mu.Unlock()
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
	window  fieldVote[int]
	output  fieldVote[int]
	image   fieldVote[bool]
	efforts fieldVote[string]
	cost    fieldVote[Cost]
}

type vote struct {
	windows map[int]int
	outputs map[int]int
	images  map[bool]int
	efforts map[string]int
	costs   map[Cost]int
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
	if row.Cost != nil {
		tally(&v.costs, *row.Cost)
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
	if cost, ok := majority(v.costs); ok {
		out.Cost = &cost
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
				if cost := row.facts.Cost; cost != nil {
					slot.cost.add(*cost, true)
				}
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
			if cost, ok := slot.cost.decided(); ok {
				ballot.Cost = &cost
			}
			if ballot.empty() {
				continue
			}
			v := acc[match]
			if v == nil {
				v = &vote{}
				acc[match] = v
			}
			v.add(ballot)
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
		Cost             json.RawMessage `json:"cost"`
		ReasoningOptions json.RawMessage `json:"reasoning_options"`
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
	return parsedModel{id: id, facts: Facts{
		ContextWindow: windowVote(row.Limit.Context),
		MaxOutput:     windowVote(row.Limit.Output),
		Image:         imageVote(row.Modalities.Input),
		Efforts:       effortVote(row.ReasoningOptions),
		Cost:          parseCost(row.Cost),
	}}, true
}

var effortRungs = []string{"minimal", "low", "medium", "high", "xhigh", "max"}

func effortVote(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var options []struct {
		Type   string   `json:"type"`
		Values []string `json:"values"`
	}
	if err := json.Unmarshal(raw, &options); err != nil {
		return nil
	}
	for _, option := range options {
		if option.Type != "effort" {
			continue
		}
		var out []string
		for _, rung := range effortRungs {
			for _, value := range option.Values {
				if value == rung {
					out = append(out, rung)
					break
				}
			}
		}
		return out
	}
	return nil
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

func lookupCandidates(modelID string) []string {
	seen := map[string]bool{}
	queue := []string{modelID}
	out := make([]string, 0, 8)
	push := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		queue = append(queue, s)
		out = append(out, s)
	}
	for i := 0; i < len(queue); i++ {
		cur := strings.TrimSpace(queue[i])
		if cur == "" {
			continue
		}
		if i == 0 {
			seen[cur] = true
		}
		for _, stripped := range stripBracketAffixes(cur) {
			push(stripped)
		}
		if slash := strings.LastIndex(cur, "/"); slash >= 0 && slash < len(cur)-1 {
			push(cur[slash+1:])
		}
		if strings.Contains(cur, ":") {
			push(strings.ReplaceAll(cur, ":", "-"))
		}
		if low := strings.ToLower(cur); low != cur {
			push(low)
		}
		if stripped := stripTrailingMarker(cur); stripped != "" {
			push(stripped)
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
