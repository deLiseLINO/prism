package catalog

import (
	"context"
	"reflect"
	"testing"
)

const costFixture = `{
  "a": {"models": {"m": {"id": "gpt-x", "cost": {"input": 8, "output": 40, "cache_read": 0.4, "cache_write": 10}}}},
  "b": {"models": {"m": {"id": "openai/gpt-x", "cost": {"input": 8, "output": 40, "cache_read": 0.4}}}},
  "c": {"models": {"m": {"id": "gpt-x", "cost": {"input": 6.8, "output": 34, "cache_read": 0.34}}}},
  "free": {"models": {"m": {"id": "gpt-x", "cost": {"input": 0, "output": 0}}}},
  "split": {"models": {
    "m1": {"id": "gpt-x", "cost": {"input": 1, "output": 2}},
    "m2": {"id": "gpt-x", "cost": {"input": 3, "output": 4}}
  }},
  "t1": {"models": {"m": {"id": "tie", "cost": {"input": 1, "output": 2}}}},
  "t2": {"models": {"m": {"id": "tie", "cost": {"input": 3, "output": 4}}}},
  "bad": {"models": {
    "m": {"id": "bad-cost", "limit": {"context": 1000}, "cost": "x"},
    "h": {"id": "half-cost", "limit": {"context": 2000}, "cost": {"input": 1}}
  }}
}`

func TestParseCostMajority(t *testing.T) {
	rows, err := Parse([]byte(costFixture))
	if err != nil {
		t.Fatal(err)
	}
	x := Empty()
	if err := x.store(rows); err != nil {
		t.Fatal(err)
	}
	want := &Cost{Input: 8, Output: 40, CacheRead: 0.4, CacheWrite: 10}
	for _, id := range []string{"gpt-x", "openrouter/gpt-x", "GPT-X"} {
		if got := x.Lookup(id).Cost; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s cost = %+v, want %+v", id, got, want)
		}
	}
	// An exact prefixed row answers from its own listing only.
	prefixed := &Cost{Input: 8, Output: 40, CacheRead: 0.4}
	if got := x.Lookup("openai/gpt-x").Cost; !reflect.DeepEqual(got, prefixed) {
		t.Fatalf("openai/gpt-x cost = %+v, want %+v", got, prefixed)
	}
	if got := x.Lookup("tie"); got.Cost != nil {
		t.Fatalf("tie cost = %+v, want unknown", got.Cost)
	}
	for id, window := range map[string]int{"bad-cost": 1000, "half-cost": 2000} {
		if got := x.Lookup(id); got.ContextWindow != window || got.Cost != nil {
			t.Fatalf("%s = %+v, want window %d and no cost", id, got, window)
		}
	}
}

func TestParseCostLongContextTier(t *testing.T) {
	rows, err := Parse([]byte(`{
  "a": {"models": {"m": {"id": "wide", "cost": {"input": 8, "output": 40, "cache_read": 0.4, "cache_write": 10, "tiers": [
    {"tier": {"type": "context", "size": 1000000}, "input": 32, "output": 80},
    {"tier": {"type": "context", "size": 272000}, "input": 16, "output": 60, "cache_read": 0.8, "cache_write": 20}
  ]}}}},
  "b": {"models": {"m": {"id": "wide", "cost": {"input": 8, "output": 40, "cache_read": 0.4, "cache_write": 10, "tiers": [
    {"tier": {"type": "context", "size": 272000}, "input": 16, "output": 60, "cache_read": 0.8, "cache_write": 20}
  ]}}}},
  "c": {"models": {"m": {"id": "wide", "cost": {"input": 8, "output": 40, "cache_read": 0.4, "cache_write": 10}}}},
  "d": {"models": {"m": {"id": "scaled", "cost": {"input": 0.2, "output": 1.2, "cache_read": 0.02, "tiers": [
    {"tier": {"type": "context", "size": 200000}, "input": 0.4, "output": 1.8},
    {"tier": {"type": "request", "size": 1}, "input": 9, "output": 9}
  ]}}}}
}`))
	if err != nil {
		t.Fatal(err)
	}
	x := Empty()
	if err := x.store(rows); err != nil {
		t.Fatal(err)
	}
	// The listing without tiers keeps the base price and does not cancel the tier.
	wide := &Cost{Input: 8, Output: 40, CacheRead: 0.4, CacheWrite: 10,
		LongContext: &LongContext{InputThreshold: 272000, Input: 16, Output: 60, CacheRead: 0.8, CacheWrite: 20}}
	if got := x.Lookup("wide").Cost; !reflect.DeepEqual(got, wide) {
		t.Fatalf("wide cost = %+v, want %+v", got, wide)
	}
	// A tier without cache rates scales the base ones by its input markup.
	scaled := &Cost{Input: 0.2, Output: 1.2, CacheRead: 0.02,
		LongContext: &LongContext{InputThreshold: 200000, Input: 0.4, Output: 1.8, CacheRead: 0.04}}
	if got := x.Lookup("scaled").Cost; !reflect.DeepEqual(got, scaled) {
		t.Fatalf("scaled cost = %+v, want %+v", got, scaled)
	}
	x.Lookup("wide").Cost.LongContext.Input = 999
	if got := x.Lookup("wide").Cost.LongContext.Input; got != 16 {
		t.Fatalf("index mutated through lookup: long-context input = %v", got)
	}
}

func TestLookupMarkerDropsCost(t *testing.T) {
	rows, err := Parse([]byte(costFixture))
	if err != nil {
		t.Fatal(err)
	}
	x := Empty()
	if err := x.store(rows); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"gpt-x-free", "gpt-x:nitro", "openrouter/gpt-x:free"} {
		if got := x.Lookup(id).Cost; got != nil {
			t.Fatalf("%s cost = %+v, want none through a marker", id, got)
		}
	}
}

func TestLookupCostIsCopy(t *testing.T) {
	rows, _ := Parse([]byte(costFixture))
	x := Empty()
	if err := x.store(rows); err != nil {
		t.Fatal(err)
	}
	x.Lookup("gpt-x").Cost.Input = 999
	if got := x.Lookup("gpt-x").Cost.Input; got != 8 {
		t.Fatalf("index mutated through lookup: input = %v", got)
	}
}

func TestCostSurvivesCacheAndSignalsChange(t *testing.T) {
	dir := t.TempDir()
	x, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ch := x.Subscribe()
	if err := x.Refresh(context.Background(), fixtureClient(costFixture)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ch:
	default:
		t.Fatal("refresh with new facts sent no signal")
	}
	if err := x.Refresh(context.Background(), fixtureClient(costFixture)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ch:
		t.Fatal("refresh with the same facts signalled")
	default:
	}
	reloaded, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := &Cost{Input: 8, Output: 40, CacheRead: 0.4, CacheWrite: 10}
	if got := reloaded.Lookup("gpt-x").Cost; !reflect.DeepEqual(got, want) {
		t.Fatalf("cached cost = %+v, want %+v", got, want)
	}
	later := reloaded.Subscribe()
	if err := reloaded.Refresh(context.Background(), fixtureClient(costFixture)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-later:
		t.Fatal("refresh matching the cache signalled")
	default:
	}
}
