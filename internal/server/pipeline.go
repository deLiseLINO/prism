package server

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/deLiseLINO/prism/internal/canon"
	"github.com/deLiseLINO/prism/internal/egress"
	egresschat "github.com/deLiseLINO/prism/internal/egress/chat"
	egressgemini "github.com/deLiseLINO/prism/internal/egress/gemini"
	egressmessages "github.com/deLiseLINO/prism/internal/egress/messages"
	egressresponses "github.com/deLiseLINO/prism/internal/egress/responses"
	"github.com/deLiseLINO/prism/internal/execution"
	ingresschat "github.com/deLiseLINO/prism/internal/ingress/chat"
	ingressmessages "github.com/deLiseLINO/prism/internal/ingress/messages"
	ingressresponses "github.com/deLiseLINO/prism/internal/ingress/responses"
	"github.com/deLiseLINO/prism/internal/promptcache"
	"github.com/deLiseLINO/prism/internal/routing"
	"github.com/deLiseLINO/prism/internal/stream"
)

type protocol uint8

const (
	protocolResponses protocol = iota + 1
	protocolChat
	protocolMessages
	protocolGemini
)

func (p protocol) String() string {
	switch p {
	case protocolResponses:
		return "responses"
	case protocolChat:
		return "chat"
	case protocolGemini:
		return "gemini"
	default:
		return "messages"
	}
}

var errTerminalWritten = errors.New("server: terminal already emitted")

type streamSink interface {
	Begin() error
	Frame(canon.Event) error
	Flush() error
	Lifecycle() routing.ResponseLifecycle
	Close()
}

type responsesSink struct {
	e      *egressresponses.Egress
	header egress.ResponseHeader
}

func (s *responsesSink) Begin() error                         { return s.e.Begin(s.header) }
func (s *responsesSink) Frame(ev canon.Event) error           { return s.e.Frame(ev) }
func (s *responsesSink) Flush() error                         { return s.e.Flush() }
func (s *responsesSink) Lifecycle() routing.ResponseLifecycle { return s.e.Lifecycle() }
func (s *responsesSink) Close()                               { s.e.Close() }

type chatSink struct {
	c      *egresschat.Chat
	header egresschat.ResponseHeader
}

func (s *chatSink) Begin() error                         { return s.c.Begin(s.header) }
func (s *chatSink) Frame(ev canon.Event) error           { return s.c.Frame(ev) }
func (s *chatSink) Flush() error                         { return s.c.Flush() }
func (s *chatSink) Lifecycle() routing.ResponseLifecycle { return s.c.Lifecycle() }
func (s *chatSink) Close()                               {}

type messagesSink struct {
	e      egressmessages.Egress
	header egressmessages.ResponseHeader
}

func (s *messagesSink) Begin() error                         { return s.e.Begin(s.header) }
func (s *messagesSink) Frame(ev canon.Event) error           { return s.e.Frame(ev) }
func (s *messagesSink) Flush() error                         { return s.e.Flush() }
func (s *messagesSink) Lifecycle() routing.ResponseLifecycle { return s.e.Lifecycle() }
func (s *messagesSink) Close()                               { s.e.Close() }

type geminiSink struct {
	*egressgemini.Egress
	header egress.ResponseHeader
}

func (s *geminiSink) Begin() error { return s.Egress.Begin(s.header) }
func (s *geminiSink) Close()       {}

type pipeline struct {
	sink            streamSink
	buffered        bool
	tracker         *stream.Tracker
	mu              sync.Mutex
	terminalWritten bool
}

func (s *Server) handleResponses(w http.ResponseWriter, r *http.Request) {
	s.turn(w, r, protocolResponses)
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	s.turn(w, r, protocolChat)
}

func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	s.turn(w, r, protocolMessages)
}

func (s *Server) handleGemini(w http.ResponseWriter, r *http.Request) {
	s.turn(w, r, protocolGemini)
}

func (s *Server) parse(proto protocol, r *http.Request) (canon.Request, execution.Facts, error) {
	switch proto {
	case protocolResponses:
		return s.ingressResponses.Parse(r.Context(), r)
	case protocolChat:
		return s.ingressChat.Parse(r.Context(), r)
	case protocolGemini:
		return s.ingressGemini.Parse(r.Context(), r)
	default:
		return s.ingressMessages.Parse(r.Context(), r)
	}
}

func (s *Server) turn(w http.ResponseWriter, r *http.Request, proto protocol) {
	req, facts, err := s.parse(proto, r)
	if err != nil {
		s.writeParseError(w, proto, err)
		return
	}
	cfg := s.cfg.Get().Config
	facts.RequestID = execution.RequestID(newRequestID())
	if sidecar, ok := s.visionSidecar(cfg.VisionSidecar, req); ok {
		req = sidecar.describeImages(r.Context(), req)
	}
	// Chat Completions and Responses clients expect OpenAI's prompt caching;
	// Messages clients place their own cache_control. Each Messages target
	// adds the implicit breakpoints it allows.
	if proto != protocolMessages {
		promptcache.Prepare(&req)
	}
	start := s.clock.Now()
	sink := s.newSink(w, proto, req, facts)
	defer sink.Close()
	p := &pipeline{sink: sink, tracker: stream.NewTracker(), buffered: !req.Stream}
	if err := sink.Begin(); err != nil {
		return
	}
	res := s.router.Turn(r.Context(), req, facts, sink.Lifecycle(), p)
	if !req.Stream {
		if res.RetryAfter > 0 {
			seconds := res.RetryAfter / time.Second
			if res.RetryAfter%time.Second != 0 {
				seconds++
			}
			w.Header().Set("Retry-After", strconv.FormatInt(int64(seconds), 10))
		}
		status := bufferedStatus(proto, res.Terminal)
		if status == http.StatusOK && proto == protocolMessages {
			if terminal, ok := res.Terminal.(routing.Finished); ok {
				if failure, failed := sink.(*messagesSink).e.ResponseFailure(terminal.Event); failed {
					status = failureStatus(failure)
				}
			}
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
		}
	}
	p.finish(res)
	s.recordUsage(usageClientLabel(r), facts, req, proto, res, start)
}

func bufferedStatus(proto protocol, terminal routing.Terminal) int {
	switch t := terminal.(type) {
	case routing.Failed:
		return failureStatus(t.Event.Failure)
	case routing.Finished:
		if proto == protocolResponses {
			return http.StatusOK
		}
		if reason, incomplete := t.Event.Status.Reason(); incomplete {
			switch reason {
			case canon.IncompleteMaxOutputTokens, canon.IncompleteContentFilter:
				return http.StatusOK
			case canon.IncompleteUpstreamStall:
				return http.StatusGatewayTimeout
			case canon.IncompleteClientDisconnected:
				return 499
			default:
				return http.StatusBadGateway
			}
		}
	}
	return http.StatusOK
}

func failureStatus(f canon.Failure) int {
	if f.Provider != nil && f.Provider.Status >= 400 && f.Provider.Status <= 599 {
		return f.Provider.Status
	}
	switch f.Reason {
	case canon.FailUnauthorized:
		return http.StatusUnauthorized
	case canon.FailForbidden:
		return http.StatusForbidden
	case canon.FailRateLimited:
		return http.StatusTooManyRequests
	case canon.FailQuotaExhausted:
		return http.StatusTooManyRequests
	case canon.FailContextLength:
		return http.StatusRequestEntityTooLarge
	case canon.FailInvalidRequest, canon.FailToolUndeclared, canon.FailToolArgsMalformed:
		return http.StatusBadRequest
	case canon.FailNotFound:
		return http.StatusNotFound
	case canon.FailTimeout:
		return http.StatusGatewayTimeout
	case canon.FailClientClosed:
		return 499
	case canon.FailAccountUnavailable:
		return http.StatusServiceUnavailable
	default:
		return http.StatusBadGateway
	}
}

func (s *Server) newSink(w http.ResponseWriter, proto protocol, req canon.Request, facts execution.Facts) streamSink {
	id := string(facts.RequestID)
	now := s.clock.Now()
	switch proto {
	case protocolResponses:
		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			e := egressresponses.NewWithClock(w, facts, s.clock, req.ToolRoutes)
			return &responsesSink{e: e, header: egress.ResponseHeader{ID: id, Model: req.Model, CreatedAt: now}}
		}
		w.Header().Set("Content-Type", "application/json")
		e := egressresponses.NewBufferedWithClock(w, facts, s.clock, req.ToolRoutes)
		return &responsesSink{e: e, header: egress.ResponseHeader{ID: id, Model: req.Model, CreatedAt: now}}
	case protocolChat:
		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		c := egresschat.New(w, req.Stream)
		return &chatSink{c: c, header: egresschat.ResponseHeader{ID: id, Model: req.Model, CreatedAt: now}}
	case protocolGemini:
		return &geminiSink{Egress: egressgemini.New(w, req.Stream, failureStatus), header: egress.ResponseHeader{ID: id, Model: req.Model, CreatedAt: now}}
	default:
		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		m := egressmessages.New(w, req.Stream)
		return &messagesSink{e: m, header: egressmessages.ResponseHeader{ID: id, Model: req.Model, CreatedAt: now}}
	}
}

func (p *pipeline) Emit(ev canon.Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.terminalWritten {
		return errTerminalWritten
	}
	if err := p.tracker.Apply(ev); err != nil {
		return err
	}
	if p.buffered {
		switch ev.(type) {
		case canon.TurnFinished, canon.TurnFailed:
			return nil
		}
	}
	if err := p.sink.Frame(ev); err != nil {
		return err
	}
	switch ev.(type) {
	case canon.TurnFinished, canon.TurnFailed:
		p.terminalWritten = true
	}
	return nil
}
func (p *pipeline) finish(res routing.TurnResult) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.terminalWritten {
		p.terminalWritten = true
		switch t := res.Terminal.(type) {
		case routing.Failed:
			if err := p.sink.Frame(t.Event); err != nil {
				log.Printf("server: writing terminal: %v", err)
			}
		case routing.Finished:
			if err := p.sink.Frame(t.Event); err != nil {
				log.Printf("server: writing terminal: %v", err)
			}
		}
	}
	if err := p.sink.Flush(); err != nil {
		log.Printf("server: flushing response: %v", err)
	}
}
func (s *Server) writeParseError(w http.ResponseWriter, proto protocol, err error) {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		writeJSON(w, http.StatusRequestEntityTooLarge, errorEnvelope{Error: errorObject{
			Code:    "request_too_large",
			Message: "request body exceeds " + strconv.FormatInt(mbe.Limit, 10) + " bytes",
		}})
		return
	}
	switch proto {
	case protocolResponses:
		var pe *ingressresponses.ParseError
		if errors.As(err, &pe) {
			status := pe.Status
			if status == 0 {
				status = http.StatusBadRequest
			}
			writeJSON(w, status, errorEnvelope{Error: errorObject{
				Code:    pe.Reason.String(),
				Message: pe.Error(),
				Param:   pe.Field,
			}})
			return
		}
		writeJSON(w, http.StatusBadRequest, errorEnvelope{Error: errorObject{
			Code:    "invalid_request",
			Message: err.Error(),
		}})
	case protocolChat:
		var pe *ingresschat.ParseError
		if errors.As(err, &pe) {
			writeJSON(w, http.StatusBadRequest, chatErrorEnvelope{Error: chatErrorBody{
				Message: pe.Error(),
				Type:    "invalid_request_error",
				Code:    pe.Reason.String(),
				Param:   pe.Field,
			}})
			return
		}
		writeJSON(w, http.StatusBadRequest, chatErrorEnvelope{Error: chatErrorBody{
			Message: err.Error(),
			Type:    "invalid_request_error",
			Code:    "invalid_request",
		}})
	case protocolGemini:
		writeJSON(w, http.StatusBadRequest, egressgemini.ErrorBody(http.StatusBadRequest, err.Error()))
	default:
		var pe *ingressmessages.ParseError
		if errors.As(err, &pe) {
			writeJSON(w, http.StatusBadRequest, messagesErrorEnvelope{Type: "error", Error: messagesErrorBody{
				Type:    "invalid_request_error",
				Message: pe.Error(),
			}})
			return
		}
		writeJSON(w, http.StatusBadRequest, messagesErrorEnvelope{Type: "error", Error: messagesErrorBody{
			Type:    "invalid_request_error",
			Message: err.Error(),
		}})
	}
}
