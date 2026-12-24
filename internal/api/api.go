// Package api is the entrance for programs: an HTTP interface under /api/v1 and an MCP
// server under /mcp, both on a listener of their own that is never published. Every
// request needs a token. The operations themselves are in internal/agent, so neither
// of the two can do more than the other.
package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/daknoblo/MediaManager/internal/agent"
	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/domain"
)

// Prefix is the path of the HTTP interface.
const Prefix = "/api/v1"

const (
	maxBody      = 1 << 20
	perMinute    = 600 // requests of one token
	burst        = 100
	strangers    = 5 // refused requests per second that are looked at
	strangeBurst = 30
	atOnce       = 16 // requests of one token that are being answered
)

// Options are the parts of the application the entrance needs.
type Options struct {
	Accounts *auth.Accounts
	Hosts    auth.Hosts
	Agent    *agent.Service
	Audit    *audit.Log
	Log      *slog.Logger
}

type server struct {
	Options
	refused *rate.Limiter
	warn    rate.Sometimes

	mu     sync.Mutex
	limits map[string]*rate.Limiter
	busy   map[string]int
}

// New returns the handler of the listener. It knows no pages of the interface.
func New(o Options) http.Handler {
	s := &server{Options: o, refused: rate.NewLimiter(strangers, strangeBurst), warn: rate.Sometimes{First: 1, Interval: 10 * time.Second}, limits: map[string]*rate.Limiter{}, busy: map[string]int{}}
	mux := http.NewServeMux()
	mux.Handle("/mcp", s.mcp())
	for _, op := range o.Agent.Operations() {
		mux.HandleFunc(pattern(op), s.operation(op))
	}
	mux.HandleFunc("GET "+Prefix+"/openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
		_, _ = w.Write(openapi)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		fail(w, http.StatusNotFound, agent.CodeNotFound, "there is nothing here; see "+Prefix+"/openapi.yaml")
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		r, ok := s.admit(w, r)
		if !ok {
			return
		}
		leave, ok := s.enter(auth.ActorFrom(r.Context()).Key())
		if !ok {
			w.Header().Set("Retry-After", "5")
			fail(w, http.StatusTooManyRequests, agent.CodeBusy, "too many requests at the same time")
			return
		}
		defer leave()
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		if r.URL.Path == "/mcp" && r.Method == http.MethodPost && !single(w, r) {
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// enter bounds what one token keeps busy at the same time: each answer is built in memory.
func (s *server) enter(key string) (leave func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy[key] >= atOnce {
		return nil, false
	}
	s.busy[key]++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.busy[key]--; s.busy[key] <= 0 {
			delete(s.busy, key)
		}
	}, true
}

// single makes sure that a message is not a batch. Old versions of MCP allowed many calls
// in one request, which would get around the limits.
func single(w http.ResponseWriter, r *http.Request) bool {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		fail(w, http.StatusRequestEntityTooLarge, agent.CodeInvalid, "the message has to be at most 1 MB")
		return false
	}
	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
		fail(w, http.StatusBadRequest, agent.CodeInvalid, "several messages in one request are not supported")
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	return true
}

// admit checks where a request comes from and which token it has.
func (s *server) admit(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	refuse := func(status int, code, message, reason string) (*http.Request, bool) {
		s.warn.Do(func() { s.Log.Warn("request of a program refused", "reason", reason) })
		fail(w, status, code, message)
		return r, false
	}
	// Names resolve to whatever somebody wants, and browsers send requests for pages
	// of strangers. Neither is a program that was given a token.
	if !s.Hosts.Allowed(r.Host) {
		return refuse(http.StatusMisdirectedRequest, agent.CodeForbidden, "unexpected host name, see MM_ALLOWED_HOSTS", "host")
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		if u, err := url.Parse(origin); err != nil || !s.Hosts.Allowed(u.Host) {
			return refuse(http.StatusForbidden, agent.CodeForbidden, "requests of web pages are not accepted", "origin")
		}
	}
	scheme, secret, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	secret = strings.TrimSpace(secret)
	if !strings.EqualFold(scheme, "Bearer") || secret == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="MediaManager"`)
		return refuse(http.StatusUnauthorized, "unauthorized", "a token is needed: Authorization: Bearer mm_…", "no token")
	}
	if s.refused.Tokens() < 1 {
		// Somebody is guessing. Known tokens are still found, only more slowly.
		time.Sleep(200 * time.Millisecond)
	}
	actor, err := s.Accounts.Program(r.Context(), secret)
	switch {
	case errors.Is(err, auth.ErrInvalidToken):
		s.refused.Allow()
		s.Audit.Record(r.Context(), domain.Actor{Type: domain.ActorService, Label: "unknown token"}, audit.Event{Action: "agent.sign_in", Outcome: audit.Rejected, Detail: "unknown"})
		w.Header().Set("WWW-Authenticate", `Bearer realm="MediaManager", error="invalid_token"`)
		return refuse(http.StatusUnauthorized, "unauthorized", "the token is unknown or was revoked", "unknown token")
	case errors.Is(err, auth.ErrTokenLocked):
		s.Audit.Record(r.Context(), actor, audit.Event{Action: "agent.sign_in", Outcome: audit.Rejected, Detail: "locked"})
		return refuse(http.StatusForbidden, agent.CodeForbidden, "the account behind the token is not active", "locked account")
	case err != nil:
		if r.Context().Err() == nil {
			s.Log.Error("token could not be checked", "err", err)
		}
		fail(w, http.StatusInternalServerError, agent.CodeInternal, "internal error")
		return r, false
	}
	if !s.limit(actor.Key()).Allow() {
		w.Header().Set("Retry-After", "5")
		fail(w, http.StatusTooManyRequests, agent.CodeBusy, "too many requests")
		return r, false
	}
	return r.WithContext(auth.WithActor(r.Context(), actor)), true
}

func (s *server) limit(key string) *rate.Limiter {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.limits[key]
	if l == nil {
		if len(s.limits) > 1000 {
			clear(s.limits)
		}
		l = rate.NewLimiter(perMinute/60, burst)
		s.limits[key] = l
	}
	return l
}

func pattern(op *agent.Op) string {
	method, path, _ := strings.Cut(op.Route, " ")
	return method + " " + Prefix + path
}

// operation translates between HTTP and an operation.
func (s *server) operation(op *agent.Op) http.HandlerFunc {
	params := pathParams(op.Route)
	return func(w http.ResponseWriter, r *http.Request) {
		input := map[string]any{}
		if r.Method == http.MethodGet {
			for name, values := range r.URL.Query() {
				v, ok := value(op, name, values)
				if !ok {
					s.refuseInput(w, r, op, "unknown or unusable parameter "+clip(name))
					return
				}
				input[name] = v
			}
		} else if err := readBody(r, &input); err != nil {
			s.refuseInput(w, r, op, "the body has to be a JSON object of at most 1 MB")
			return
		}
		for _, name := range params {
			v, ok := value(op, name, []string{r.PathValue(name)})
			if !ok {
				s.refuseInput(w, r, op, "unusable "+name)
				return
			}
			input[name] = v
		}
		raw, err := json.Marshal(input)
		if err != nil {
			s.refuseInput(w, r, op, "unusable input")
			return
		}
		s.answer(w, r, op, raw)
	}
}

func (s *server) answer(w http.ResponseWriter, r *http.Request, op *agent.Op, raw json.RawMessage) {
	out, failure := s.Agent.Call(r.Context(), auth.ActorFrom(r.Context()), op.Name, raw)
	if failure != nil {
		fail(w, status(failure.Code), failure.Code, failure.Message)
		return
	}
	body, err := json.Marshal(out)
	if err != nil {
		s.Log.Error("answer for a program could not be written", "operation", op.Name, "err", err)
		fail(w, http.StatusInternalServerError, agent.CodeInternal, "internal error")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(append(body, '\n'))
}

// refuseInput answers input that does not even reach the operation. A missing
// permission still comes first, and both end up in the audit log.
func (s *server) refuseInput(w http.ResponseWriter, r *http.Request, op *agent.Op, message string) {
	if _, failure := s.Agent.Call(r.Context(), auth.ActorFrom(r.Context()), op.Name, json.RawMessage(`{"":""}`)); failure != nil && failure.Code != agent.CodeInvalid {
		fail(w, status(failure.Code), failure.Code, failure.Message)
		return
	}
	fail(w, http.StatusBadRequest, agent.CodeInvalid, message)
}

func clip(text string) string {
	r := []rune(text)
	return string(r[:min(len(r), 50)])
}

func readBody(r *http.Request, out *map[string]any) error {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return err
	}
	if *out == nil {
		*out = map[string]any{}
	}
	return nil
}

func pathParams(route string) []string {
	var out []string
	for _, part := range strings.Split(route, "/") {
		if strings.HasPrefix(part, "{") {
			out = append(out, strings.Trim(part, "{}"))
		}
	}
	return out
}

// value reads a parameter of an address the way the operation expects it.
func value(op *agent.Op, name string, values []string) (any, bool) {
	p := op.Input.Properties[name]
	if p == nil || len(values) != 1 {
		return nil, false
	}
	kinds := append([]string{p.Type}, p.Types...)
	for _, kind := range kinds {
		switch kind {
		case "string":
			return values[0], true
		case "integer", "number", "boolean":
			var v any
			if json.Unmarshal([]byte(values[0]), &v) != nil {
				return nil, false
			}
			switch v.(type) {
			case float64, bool:
				return v, true
			}
			return nil, false
		}
	}
	return nil, false
}

func status(code string) int {
	switch code {
	case agent.CodeForbidden, agent.CodePersonal:
		return http.StatusForbidden
	case agent.CodeInvalid:
		return http.StatusBadRequest
	case agent.CodeNotFound:
		return http.StatusNotFound
	case agent.CodeConflict, agent.CodeActive, agent.CodeLoaded, agent.CodeStale, agent.CodeOutdated, agent.CodeSetup, agent.CodeUnchanged:
		return http.StatusConflict
	case agent.CodeBusy, agent.CodeLimit:
		return http.StatusTooManyRequests
	case agent.CodeUnavailable:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func fail(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]agent.Error{"error": {Code: code, Message: message}})
}

// Listen returns a server for the handler with the usual limits.
func Listen(address string, handler http.Handler, log *slog.Logger) *http.Server {
	return &http.Server{Addr: address, Handler: handler, ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelError), MaxHeaderBytes: 32 << 10,
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 120 * time.Second}
}
