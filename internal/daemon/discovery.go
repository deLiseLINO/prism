package daemon

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// discoveryLedger remembers when each provider last listed its models, so a
// restart inside the refresh window lists nothing and serves the models the
// config already holds. An empty path keeps the ledger in memory.
type discoveryLedger struct {
	path     string
	mu       sync.Mutex
	entries  map[string]discoveryEntry
	inflight map[string]discoveryEntry
}

type discoveryEntry struct {
	At      time.Time `json:"at"`
	BaseURL string    `json:"baseURL"`
	Failed  bool      `json:"failed,omitempty"`
	// restored marks an entry read from disk and not yet confirmed by a
	// listing of this process.
	restored bool
}

func newDiscoveryLedger(path string) *discoveryLedger {
	l := &discoveryLedger{path: path, entries: map[string]discoveryEntry{}, inflight: map[string]discoveryEntry{}}
	if path == "" {
		return l
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("prism: discovery ledger %s: %v", path, err)
		}
		return l
	}
	if err := json.Unmarshal(raw, &l.entries); err != nil {
		log.Printf("prism: discovery ledger %s: %v; listing every provider again", path, err)
		l.entries = map[string]discoveryEntry{}
	}
	for id, e := range l.entries {
		e.restored = true
		l.entries[id] = e
	}
	return l
}

// claim reports whether provider id is due for a listing at now and marks
// it in flight when it is. A listing is due an hour after the last one,
// five minutes after a failed one, or at once when the base URL changed.
// A provider without models whose last listing is only known from disk is
// due too: the config lost what that listing found.
func (l *discoveryLedger) claim(id, baseURL string, empty bool, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, busy := l.inflight[id]; busy {
		return false
	}
	if last, ok := l.entries[id]; ok && last.BaseURL == baseURL && !last.At.After(now) && !(empty && last.restored) {
		wait := discoverEvery
		if last.Failed {
			wait = discoverRetryAfter
		}
		if now.Sub(last.At) < wait {
			return false
		}
	}
	l.inflight[id] = discoveryEntry{At: now, BaseURL: baseURL}
	return true
}

// finish records the outcome of a claimed listing and reports whether it is
// a new failure, one that follows a working listing or none at all.
func (l *discoveryLedger) finish(id string, ok bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, claimed := l.inflight[id]
	if !claimed {
		return false
	}
	delete(l.inflight, id)
	last, seen := l.entries[id]
	entry.Failed = !ok
	l.entries[id] = entry
	l.saveLocked()
	return !ok && (!seen || !last.Failed)
}

// release drops the claim on id without recording an outcome, so the next
// pass lists it again.
func (l *discoveryLedger) release(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.inflight, id)
}

// expire makes provider id due again without touching a listing in flight.
func (l *discoveryLedger) expire(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.entries[id]; !ok {
		return
	}
	delete(l.entries, id)
	l.saveLocked()
}

// forget drops everything known about provider id.
func (l *discoveryLedger) forget(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.inflight, id)
	if _, ok := l.entries[id]; !ok {
		return
	}
	delete(l.entries, id)
	l.saveLocked()
}

func (l *discoveryLedger) saveLocked() {
	if l.path == "" {
		return
	}
	raw, err := json.Marshal(l.entries)
	if err != nil {
		log.Printf("prism: discovery ledger: %v", err)
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(l.path), filepath.Base(l.path)+".tmp-*")
	if err != nil {
		log.Printf("prism: discovery ledger: %v", err)
		return
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		log.Printf("prism: discovery ledger: %v", err)
		return
	}
	if err := tmp.Close(); err != nil {
		log.Printf("prism: discovery ledger: %v", err)
		return
	}
	if err := os.Rename(tmp.Name(), l.path); err != nil {
		log.Printf("prism: discovery ledger: %v", err)
	}
}
