package protocol

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"sync"
	"time"
)

const (
	defaultTimeout = 60 * time.Second
	closeGrace     = 5 * time.Second
)

// Handler answers one method.
type Handler func(ctx context.Context, req *Request) (any, error)

// Server answers requests until its input closes.
type Server struct {
	Provider string
	Version  string
	Methods  map[string]Handler

	secrets *redactor
	out     io.Writer
	outMu   sync.Mutex

	mu      sync.Mutex
	pending map[string]struct{}
	greeted bool
}

// Serve reads requests from in and writes answers to out. Logs go to logs.
func (s *Server) Serve(ctx context.Context, in io.Reader, out, logs io.Writer) error {
	s.secrets = newRedactor()
	s.out = out
	s.pending = map[string]struct{}{}
	log := slog.New(slog.NewJSONHandler(redactingWriter{logs, s.secrets}, nil))

	ctx, stop := context.WithCancel(withLogger(ctx, log))
	defer stop()

	var running sync.WaitGroup
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64<<10), MaxLineBytes)

	var failure error
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			failure = errors.New("a message was not valid JSON")
			break
		}
		s.secrets.learn(req.Connection)
		if !s.greeted {
			if err := s.greet(&req); err != nil {
				return err
			}
			continue
		}
		s.start(ctx, &req, &running)
	}
	if err := scanner.Err(); err != nil && failure == nil {
		failure = fmt.Errorf("reading requests: %w", err)
	}

	stop()
	done := make(chan struct{})
	go func() { running.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(closeGrace):
	}
	return failure
}

func (s *Server) greet(req *Request) error {
	if req.Method != "hello" {
		s.reply(req.ID, nil, Errorf(InvalidRequest, "The first message must be hello."))
		return errors.New("the first message was not hello")
	}
	var p helloParams
	_ = json.Unmarshal(req.Params, &p)
	if !slices.Contains(p.Contracts, Version) {
		s.reply(req.ID, nil, Errorf(UnsupportedContract,
			"This module speaks contract %s and Flui offered %v.", Version, p.Contracts))
		return errors.New("no contract version in common")
	}
	s.greeted = true
	s.reply(req.ID, Hello{s.Provider, s.Version, Version}, nil)
	return nil
}

func (s *Server) start(ctx context.Context, req *Request, running *sync.WaitGroup) {
	handler, ok := s.Methods[req.Method]
	if !ok {
		s.reply(req.ID, nil, Errorf(NotSupported, "%s does not offer %s.", s.Provider, req.Method))
		return
	}
	timeout := time.Duration(req.TimeoutMs) * time.Millisecond
	if timeout <= 0 || timeout > defaultTimeout {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)

	s.mu.Lock()
	if _, busy := s.pending[req.ID]; busy || req.ID == "" {
		s.mu.Unlock()
		cancel()
		s.reply(req.ID, nil, Errorf(InvalidRequest, "Every request needs an id of its own."))
		return
	}
	s.pending[req.ID] = struct{}{}
	s.mu.Unlock()

	running.Go(func() {
		defer func() {
			cancel()
			s.mu.Lock()
			delete(s.pending, req.ID)
			s.mu.Unlock()
		}()
		result, err := call(ctx, handler, req)
		if err != nil {
			s.reply(req.ID, nil, asError(ctx, err))
			return
		}
		s.reply(req.ID, result, nil)
	})
}

func call(ctx context.Context, h Handler, req *Request) (result any, err error) {
	defer func() {
		if p := recover(); p != nil {
			Log(ctx).Error("panic", "method", req.Method, "value", fmt.Sprint(p))
			result, err = nil, Errorf(Internal, "The provider module failed while answering %s.", req.Method)
		}
	}()
	if req.Operation != nil && !labelValue.MatchString(req.Operation.Key) {
		return nil, Invalid("key", "The key of an operation has to fit in a label: up to 63 letters, digits, dots, dashes and underscores.")
	}
	return h(ctx, req)
}

// labelValue is what every provider takes as the value of a label.
var labelValue = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9_.-]{0,61}[A-Za-z0-9])?$`)

func (s *Server) reply(id string, result any, failure *Error) {
	if result == nil && failure == nil {
		result = struct{}{}
	}
	line, err := json.Marshal(response{ID: id, Result: result, Error: failure})
	if err != nil {
		line, _ = json.Marshal(response{ID: id, Error: Errorf(Internal, "The answer could not be written.")})
	}
	if clean := s.secrets.clean(line); failure == nil && !bytes.Equal(clean, line) {
		// Masked, an id would be stored and be of no use.
		line, _ = json.Marshal(response{ID: id, Error: Errorf(Internal, "The answer held a secret and was not sent.")})
	} else {
		line = clean
	}
	if len(line) >= MaxLineBytes {
		line, _ = json.Marshal(response{ID: id, Error: Errorf(Internal, "The answer was too long to send.")})
	}
	s.outMu.Lock()
	defer s.outMu.Unlock()
	_, _ = s.out.Write(append(line, '\n'))
}

type redactingWriter struct {
	w io.Writer
	r *redactor
}

func (w redactingWriter) Write(p []byte) (int, error) {
	if _, err := w.w.Write(w.r.clean(p)); err != nil {
		return 0, err
	}
	return len(p), nil
}

type logKey struct{}

func withLogger(ctx context.Context, l *slog.Logger) context.Context {
	return context.WithValue(ctx, logKey{}, l)
}

// Log returns the logger of this request. Secrets are removed from its output.
func Log(ctx context.Context) *slog.Logger {
	if l, ok := ctx.Value(logKey{}).(*slog.Logger); ok {
		return l
	}
	return slog.New(slog.DiscardHandler)
}
