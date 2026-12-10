package server

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"sync"
	"time"

	"github.com/deLiseLINO/prism/internal/canon"
)

const (
	imageDescriptionTimeout     = 20 * time.Second
	imageDescriptionSettleGrace = time.Second
	imageDescriptionConcurrency = 4
	failedDescriptionRetry      = 60 * time.Second
	imageDescriptionCacheSize   = 512

	descriptionPendingNote = "[Image description pending: the vision model has not finished describing this image yet.]"
)

type describeFunc func(ctx context.Context, img canon.ImageContent) (string, error)

type descriptionOutcome int

const (
	outcomeNone descriptionOutcome = iota
	outcomeDescribed
	outcomeFailed
)

type descriptionEntry struct {
	key     string
	text    string
	outcome descriptionOutcome
	retryAt time.Time
	pending chan struct{}
}

type dueImage struct {
	entry *descriptionEntry
	image canon.ImageContent
}

// imageDescriptions remembers what the vision sidecar said about each image,
// so a history replayed on every turn is described once per sidecar target.
type imageDescriptions struct {
	mu      sync.Mutex
	order   *list.List
	entries map[string]*list.Element
	clock   Clock
	timeout time.Duration
}

func newImageDescriptions(clock Clock) *imageDescriptions {
	return &imageDescriptions{
		order:   list.New(),
		entries: map[string]*list.Element{},
		clock:   clock,
		timeout: imageDescriptionTimeout,
	}
}

func descriptionKey(target string, img canon.ImageContent) string {
	sum := sha256.Sum256(img.Data)
	return target + "\x00" + img.MIMEType + "\x00" + hex.EncodeToString(sum[:])
}

func (d *imageDescriptions) lookup(key string) *descriptionEntry {
	el, ok := d.entries[key]
	if !ok {
		return nil
	}
	d.order.MoveToFront(el)
	return el.Value.(*descriptionEntry)
}

func (d *imageDescriptions) insert(key string) *descriptionEntry {
	entry := &descriptionEntry{key: key}
	d.entries[key] = d.order.PushFront(entry)
	for d.order.Len() > imageDescriptionCacheSize {
		oldest := d.order.Back()
		d.order.Remove(oldest)
		delete(d.entries, oldest.Value.(*descriptionEntry).key)
	}
	return entry
}

// prepare starts descriptions for the images that need one and waits about
// one request timeout for them. The work is detached from ctx: a cancelled or
// timed-out caller leaves the descriptions to finish for the next turn.
func (d *imageDescriptions) prepare(ctx context.Context, target string, images []canon.ImageContent, describe describeFunc) {
	now := d.clock.Now()
	var waits []chan struct{}
	var due []dueImage
	claimed := map[string]bool{}
	d.mu.Lock()
	for _, img := range images {
		if len(img.Data) == 0 {
			continue
		}
		key := descriptionKey(target, img)
		entry := d.lookup(key)
		switch {
		case entry != nil && entry.pending != nil:
			waits = append(waits, entry.pending)
			continue
		case entry != nil && entry.outcome == outcomeDescribed:
			continue
		case entry != nil && entry.outcome == outcomeFailed && now.Before(entry.retryAt):
			continue
		case claimed[key]:
			continue
		}
		if entry == nil {
			entry = d.insert(key)
		}
		claimed[key] = true
		due = append(due, dueImage{entry: entry, image: img})
	}
	if len(due) > 0 {
		done := make(chan struct{})
		for _, item := range due {
			item.entry.pending = done
		}
		waits = append(waits, done)
		go d.run(context.WithoutCancel(ctx), target, due, describe, done)
	}
	d.mu.Unlock()
	if len(waits) == 0 {
		return
	}
	settled := make(chan struct{})
	go func() {
		for _, w := range waits {
			<-w
		}
		close(settled)
	}()
	select {
	case <-settled:
	case <-d.clock.After(d.timeout + imageDescriptionSettleGrace):
		log.Printf("server: vision sidecar target=%q images still pending after %s, sending notes", target, d.timeout+imageDescriptionSettleGrace)
	case <-ctx.Done():
	}
}

// run describes the newest images first, so the image the current prompt asks
// about does not wait behind the history. After one failure the rest of the
// batch waits for the retry delay instead of piling requests on a failing model.
func (d *imageDescriptions) run(ctx context.Context, target string, due []dueImage, describe describeFunc, done chan struct{}) {
	defer func() {
		d.mu.Lock()
		for _, item := range due {
			if item.entry.pending == done {
				item.entry.pending = nil
			}
		}
		d.mu.Unlock()
		close(done)
	}()
	var mu sync.Mutex
	next := len(due)
	failing := false
	var wg sync.WaitGroup
	for range min(imageDescriptionConcurrency, len(due)) {
		wg.Go(func() {
			for {
				mu.Lock()
				if next == 0 {
					mu.Unlock()
					return
				}
				next--
				item := due[next]
				skip := failing
				mu.Unlock()
				if skip {
					d.settle(item.entry, "", false)
					continue
				}
				callCtx, cancel := context.WithTimeout(ctx, d.timeout)
				text, err := describe(callCtx, item.image)
				cancel()
				if err != nil {
					log.Printf("server: vision sidecar target=%q description failed, retry in %s: %v", target, failedDescriptionRetry, err)
					mu.Lock()
					failing = true
					mu.Unlock()
				}
				d.settle(item.entry, text, err == nil)
			}
		})
	}
	wg.Wait()
}

func (d *imageDescriptions) settle(entry *descriptionEntry, text string, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if ok {
		entry.text = text
		entry.outcome = outcomeDescribed
		entry.retryAt = time.Time{}
		return
	}
	entry.outcome = outcomeFailed
	entry.retryAt = d.clock.Now().Add(failedDescriptionRetry)
}

// text is what replaces img for target: the description, or a note when there
// is none, because an image left in the request fails routing to a text-only
// target.
func (d *imageDescriptions) text(target string, img canon.ImageContent) string {
	if len(img.Data) == 0 {
		return descriptionUnavailableNote
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	entry := d.lookup(descriptionKey(target, img))
	switch {
	case entry == nil:
		return descriptionPendingNote
	case entry.outcome == outcomeDescribed:
		return entry.text
	case entry.outcome == outcomeFailed:
		return descriptionUnavailableNote
	default:
		return descriptionPendingNote
	}
}
