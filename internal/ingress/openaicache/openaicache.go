// Package openaicache reads OpenAI's prompt caching controls,
// prompt_cache_options on the request and prompt_cache_breakpoint on a content
// block, for the Chat Completions and Responses ingress. OpenAI's lifetimes map
// to the closest Anthropic ones: "30m" to 5 minutes, "12h" to 1 hour.
package openaicache

import (
	"errors"
	"fmt"

	"github.com/deLiseLINO/prism/internal/canon"
)

// Options reads prompt_cache_options, decoded from JSON. A missing or null
// value is OpenAI's default: implicit caching with the default lifetime.
func Options(v any) (canon.PromptCacheOptions, error) {
	var out canon.PromptCacheOptions
	if v == nil {
		return out, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return out, errors.New("must be an object")
	}
	switch mode := m["mode"]; mode {
	case nil, "implicit":
	case "explicit":
		out.Explicit = true
	default:
		return out, fmt.Errorf("unsupported mode %v", mode)
	}
	ttl, err := ttlOf(m["ttl"])
	out.TTL = ttl
	return out, err
}

// Breakpoint reads a content block's prompt_cache_breakpoint, decoded from
// JSON. A breakpoint without a ttl is CacheDefault: it takes the request's
// lifetime. No breakpoint is CacheNone.
func Breakpoint(v any) (canon.CacheHint, error) {
	if v == nil {
		return canon.CacheNone, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return canon.CacheNone, errors.New("must be an object")
	}
	if mode := m["mode"]; mode != nil && mode != "explicit" {
		return canon.CacheNone, fmt.Errorf("unsupported mode %v", mode)
	}
	ttl, err := ttlOf(m["ttl"])
	if err != nil || ttl != canon.CacheNone {
		return ttl, err
	}
	return canon.CacheDefault, nil
}

func ttlOf(v any) (canon.CacheHint, error) {
	switch v {
	case nil:
		return canon.CacheNone, nil
	case "30m":
		return canon.Cache5m, nil
	case "12h":
		return canon.Cache1h, nil
	}
	return canon.CacheNone, fmt.Errorf("unsupported ttl %v", v)
}
