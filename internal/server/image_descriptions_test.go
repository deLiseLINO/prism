package server

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/deLiseLINO/prism/internal/canon"
)

func testImage(b byte) canon.ImageContent {
	return canon.ImageContent{MIMEType: "image/png", Data: []byte{b}}
}

type stubDescriber struct {
	mu       sync.Mutex
	calls    []byte
	inFlight atomic.Int32
	peak     atomic.Int32
	release  chan struct{}
	fail     func(b byte) bool
}

func (s *stubDescriber) describe(ctx context.Context, img canon.ImageContent) (string, error) {
	n := s.inFlight.Add(1)
	defer s.inFlight.Add(-1)
	for {
		p := s.peak.Load()
		if n <= p || s.peak.CompareAndSwap(p, n) {
			break
		}
	}
	s.mu.Lock()
	s.calls = append(s.calls, img.Data[0])
	s.mu.Unlock()
	if s.release != nil {
		select {
		case <-s.release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if s.fail != nil && s.fail(img.Data[0]) {
		return "", errors.New("vision down")
	}
	return "image " + string('0'+img.Data[0]), nil
}

func (s *stubDescriber) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func TestImageDescriptionsDescribeOncePerTarget(t *testing.T) {
	d := newImageDescriptions(newFakeClock())
	stub := &stubDescriber{}
	img := testImage(1)
	for range 3 {
		d.prepare(context.Background(), "p/vision", []canon.ImageContent{img, img}, stub.describe)
	}
	if got := d.text("p/vision", img); got != "image 1" {
		t.Fatalf("text = %q", got)
	}
	if stub.callCount() != 1 {
		t.Fatalf("calls = %d, want 1", stub.callCount())
	}
	d.prepare(context.Background(), "p/other", []canon.ImageContent{img}, stub.describe)
	if stub.callCount() != 2 {
		t.Fatalf("calls after target change = %d, want 2", stub.callCount())
	}
}

func TestImageDescriptionsConcurrentRequestsShareOneCall(t *testing.T) {
	d := newImageDescriptions(newFakeClock())
	stub := &stubDescriber{release: make(chan struct{})}
	img := testImage(1)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			d.prepare(context.Background(), "p/vision", []canon.ImageContent{img}, stub.describe)
		})
	}
	for stub.callCount() == 0 {
		time.Sleep(time.Millisecond)
	}
	close(stub.release)
	wg.Wait()
	if stub.callCount() != 1 {
		t.Fatalf("calls = %d, want 1", stub.callCount())
	}
	if got := d.text("p/vision", img); got != "image 1" {
		t.Fatalf("text = %q", got)
	}
}

func TestImageDescriptionsRetryFailureAfterDelay(t *testing.T) {
	clock := newFakeClock()
	d := newImageDescriptions(clock)
	failing := true
	stub := &stubDescriber{fail: func(byte) bool { return failing }}
	img := testImage(1)
	d.prepare(context.Background(), "p/vision", []canon.ImageContent{img}, stub.describe)
	if got := d.text("p/vision", img); got != descriptionUnavailableNote {
		t.Fatalf("failed text = %q", got)
	}
	failing = false
	d.prepare(context.Background(), "p/vision", []canon.ImageContent{img}, stub.describe)
	if stub.callCount() != 1 {
		t.Fatalf("calls before retry delay = %d, want 1", stub.callCount())
	}
	clock.Advance(failedDescriptionRetry + time.Second)
	d.prepare(context.Background(), "p/vision", []canon.ImageContent{img}, stub.describe)
	if got := d.text("p/vision", img); got != "image 1" || stub.callCount() != 2 {
		t.Fatalf("after retry text = %q calls = %d", got, stub.callCount())
	}
}

func TestImageDescriptionsBoundConcurrencyNewestFirst(t *testing.T) {
	d := newImageDescriptions(newFakeClock())
	stub := &stubDescriber{release: make(chan struct{})}
	var images []canon.ImageContent
	for i := range 10 {
		images = append(images, testImage(byte(i)))
	}
	done := make(chan struct{})
	go func() {
		d.prepare(context.Background(), "p/vision", images, stub.describe)
		close(done)
	}()
	for stub.callCount() < imageDescriptionConcurrency {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(10 * time.Millisecond)
	if n := stub.callCount(); n != imageDescriptionConcurrency {
		t.Fatalf("calls while blocked = %d, want %d", n, imageDescriptionConcurrency)
	}
	close(stub.release)
	<-done
	if peak := stub.peak.Load(); peak > imageDescriptionConcurrency {
		t.Fatalf("peak in flight = %d, want <= %d", peak, imageDescriptionConcurrency)
	}
	if stub.callCount() != 10 {
		t.Fatalf("calls = %d, want 10", stub.callCount())
	}
	first := stub.calls[:imageDescriptionConcurrency]
	for _, b := range first {
		if b < 10-imageDescriptionConcurrency {
			t.Fatalf("first calls = %v, want the newest images first", first)
		}
	}
}

func TestImageDescriptionsStopBatchAfterFailure(t *testing.T) {
	d := newImageDescriptions(newFakeClock())
	stub := &stubDescriber{fail: func(byte) bool { return true }}
	var images []canon.ImageContent
	for i := range 8 {
		images = append(images, testImage(byte(i)))
	}
	d.prepare(context.Background(), "p/vision", images, stub.describe)
	if n := stub.callCount(); n > imageDescriptionConcurrency {
		t.Fatalf("calls = %d, want at most %d after the first failure", n, imageDescriptionConcurrency)
	}
	for _, img := range images {
		if got := d.text("p/vision", img); got != descriptionUnavailableNote {
			t.Fatalf("image %d text = %q, want unavailable note", img.Data[0], got)
		}
	}
	d.prepare(context.Background(), "p/vision", images, stub.describe)
	if n := stub.callCount(); n > imageDescriptionConcurrency {
		t.Fatalf("calls after rerun = %d, want no requests before the retry delay", n)
	}
}

func TestImageDescriptionsOutliveCancelledCaller(t *testing.T) {
	d := newImageDescriptions(newFakeClock())
	stub := &stubDescriber{release: make(chan struct{})}
	img := testImage(1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		d.prepare(ctx, "p/vision", []canon.ImageContent{img}, stub.describe)
		close(done)
	}()
	for stub.callCount() == 0 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	if got := d.text("p/vision", img); got != descriptionPendingNote {
		t.Fatalf("text while pending = %q", got)
	}
	close(stub.release)
	d.prepare(context.Background(), "p/vision", []canon.ImageContent{img}, stub.describe)
	if got := d.text("p/vision", img); got != "image 1" || stub.callCount() != 1 {
		t.Fatalf("text = %q calls = %d, want the detached description reused", got, stub.callCount())
	}
}

func TestImageDescriptionsWaitIsBounded(t *testing.T) {
	clock := newFakeClock()
	d := newImageDescriptions(clock)
	stub := &stubDescriber{release: make(chan struct{})}
	img := testImage(1)
	done := make(chan struct{})
	go func() {
		d.prepare(context.Background(), "p/vision", []canon.ImageContent{img}, stub.describe)
		close(done)
	}()
	for !clockHasWaiter(clock) {
		time.Sleep(time.Millisecond)
	}
	clock.Advance(imageDescriptionTimeout + imageDescriptionSettleGrace)
	<-done
	if got := d.text("p/vision", img); got != descriptionPendingNote {
		t.Fatalf("text = %q, want pending note", got)
	}
	close(stub.release)
}

func clockHasWaiter(c *fakeClock) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.waiters) > 0
}

func TestImageDescriptionsEvictLeastRecentlyUsed(t *testing.T) {
	d := newImageDescriptions(newFakeClock())
	stub := &stubDescriber{}
	first := canon.ImageContent{MIMEType: "image/png", Data: []byte{0, 0}}
	d.prepare(context.Background(), "p/vision", []canon.ImageContent{first}, stub.describe)
	for i := range imageDescriptionCacheSize {
		img := canon.ImageContent{MIMEType: "image/png", Data: []byte{1, byte(i), byte(i >> 8)}}
		d.prepare(context.Background(), "p/vision", []canon.ImageContent{img}, stub.describe)
	}
	if got := d.text("p/vision", first); got != descriptionPendingNote {
		t.Fatalf("evicted text = %q, want pending note", got)
	}
	if len(d.entries) != imageDescriptionCacheSize {
		t.Fatalf("entries = %d, want %d", len(d.entries), imageDescriptionCacheSize)
	}
}
