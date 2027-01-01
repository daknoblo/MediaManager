// Package ai is the one connection to language models. It is set up once, through
// Azure AI Foundry or any OpenAI-compatible endpoint, and used by every feature
// that needs a model.
package ai

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/foundry"
)

// Task is something a model is asked to do. Each can use a model of its own.
type Task string

const (
	// Suggestions recommends titles.
	Suggestions Task = "suggestions"
	// Quality compares versions of the same video.
	Quality Task = "quality"
	// Sorting recognizes downloads by their names.
	Sorting Task = "sorting"
	// Terms suggests what to search for at indexers.
	Terms Task = "terms"
)

const (
	askTimeout      = 2 * time.Minute
	checkTimeout    = 45 * time.Second
	discoverTimeout = time.Minute
	// How long a page waits for the first list of deployments.
	pageTimeout = 3 * time.Second
)

// Service answers questions with the configured model.
type Service struct {
	cfg      *config.Manager
	identity foundry.Identity
	azure    *foundry.Provider
	log      *slog.Logger

	mu      sync.Mutex
	loading chan struct{} // closed when the running discovery ends
}

// New builds the service. An identity from the environment selects Azure AI
// Foundry and takes precedence over an endpoint in the settings.
func New(cfg *config.Manager, identity foundry.Identity, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	s := &Service{cfg: cfg, identity: identity, azure: foundry.NewProvider(identity), log: log}
	// The environment can name another resource than before the restart.
	if backend := s.backend(); cfg.Get().AI.Backend != backend {
		if _, err := cfg.UpdateGlobals(func(c *config.Settings) error { c.AI.Backend = backend; return nil }); err != nil {
			log.Error("AI service could not be recorded", "err", err)
		}
	}
	return s
}

// backend identifies what the environment selects.
func (s *Service) backend() string {
	if !s.Azure() {
		return "endpoint"
	}
	sum := sha256.Sum256([]byte(strings.ToLower(s.identity.TenantID + " " + s.identity.ResourceID)))
	return "azure " + hex.EncodeToString(sum[:8])
}

// Azure reports whether the environment selects Azure AI Foundry.
func (s *Service) Azure() bool { return s.azure.Enabled() }

// Ready reports whether AI is switched on and configured. It does not say that
// the service answers.
func (s *Service) Ready() bool { return s.ready(s.cfg.Get().AI) }

func (s *Service) ready(settings config.AISettings) bool {
	if !settings.Enabled {
		return false
	}
	if s.Azure() {
		return len(s.identity.Missing()) == 0
	}
	return settings.Endpoint != ""
}

// Destination names the service for people who decide whether something may be
// sent there. It is empty while AI is off.
func (s *Service) Destination() string { return s.destination(s.cfg.Get().AI) }

func (s *Service) destination(settings config.AISettings) string {
	if !s.ready(settings) {
		return ""
	}
	if s.Azure() {
		return "Azure AI Foundry"
	}
	u, err := url.Parse(settings.Endpoint)
	if err != nil {
		return ""
	}
	return u.Host
}

// DestinationID identifies the service with its complete address and since when it is
// used. Consent given for one does not extend to another, not even to an earlier one
// that is used again.
func (s *Service) DestinationID() string { return s.destinationID(s.cfg.Get().AI) }

func (s *Service) destinationID(settings config.AISettings) string {
	if s.destination(settings) == "" {
		return ""
	}
	address := s.backend()
	if !s.Azure() {
		address = strings.TrimSpace(settings.Endpoint)
	}
	sum := sha256.Sum256([]byte(address + "\x00" + settings.Generation))
	return hex.EncodeToString(sum[:16])
}

func (s *Service) choice(task Task, settings config.AISettings) string {
	model, own := settings.Model, settings.SuggestionsModel
	if s.Azure() {
		model, own = settings.Deployment, settings.SuggestionsDeployment
	}
	if task == Suggestions && own != "" {
		return own
	}
	return model
}

// connect returns the client for a task and the name of its model.
func (s *Service) connect(ctx context.Context, task Task, settings config.AISettings) (*client, string, error) {
	choice := s.choice(task, settings)
	if !s.Azure() {
		c, err := newClient(settings.Endpoint, settings.APIKey, choice)
		return c, choice, err
	}
	snapshot, err := s.azure.Catalog(ctx, false)
	if err != nil {
		return nil, "", err
	}
	var account foundry.Account
	var deployment foundry.Deployment
	if choice != "" {
		var listed bool
		name, model := SplitDeployment(choice)
		if account, deployment, listed, err = snapshot.Resolve(name, model); err != nil || !listed {
			return nil, choice, ErrModel
		}
	} else {
		var found bool
		if deployment, found = snapshot.Best(); !found {
			return nil, "", ErrModel
		}
		if account, _, _, err = snapshot.Resolve(deployment.Account, deployment.Name); err != nil {
			return nil, "", ErrModel
		}
	}
	c, err := newClient(account.Endpoint, "", deployment.Name)
	if err != nil {
		return nil, "", err
	}
	c.authorize = s.azure.Authorize
	return c, deployment.Name, nil
}

// JoinDeployment and SplitDeployment convert the stored form of a deployment. A
// name is unique only together with its account.
func JoinDeployment(account, name string) string { return account + "/" + name }

// SplitDeployment is the reverse of JoinDeployment.
func SplitDeployment(v string) (account, name string) {
	account, name, found := strings.Cut(v, "/")
	if !found {
		return "", v
	}
	return account, name
}

// Question is something a model is asked.
type Question struct {
	Task   Task
	System string
	User   string
	// Destination is the service somebody agreed to, see DestinationID. No other
	// service gets the question. Empty accepts any.
	Destination string
	// Allowed is asked directly before every attempt to send the question, because
	// finding the model and waiting for a busy service take time. An error keeps
	// the question here.
	Allowed func(context.Context) error
}

// Ask sends a question to the model of its task and expects a JSON object.
func (s *Service) Ask(ctx context.Context, q Question) (string, error) {
	settings := s.cfg.Get().AI
	if !s.ready(settings) {
		return "", ErrNotConfigured
	}
	if q.Destination != "" && q.Destination != s.destinationID(settings) {
		return "", ErrNotAllowed
	}
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	c, _, err := s.connect(ctx, q.Task, settings)
	if err != nil {
		return "", err
	}
	c.allowed = q.Allowed
	return c.ask(ctx, q.System, q.User, true)
}

// Check asks the default model for a sign of life and returns its name.
func (s *Service) Check(ctx context.Context, settings config.AISettings) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	c, model, err := s.connect(ctx, Suggestions, settings)
	if err != nil {
		return model, err
	}
	_, err = c.ask(ctx, "Answer with the single word OK.", "ping", false)
	return model, err
}

// Problem names a reason for display. Azure problems start with "azure.".
func Problem(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrNotConfigured):
		return "notConfigured"
	case errors.Is(err, ErrDenied):
		return "denied"
	case errors.Is(err, ErrModel):
		return "model"
	case errors.Is(err, ErrBusy):
		return "busy"
	case errors.Is(err, ErrUnavailable), errors.Is(err, context.DeadlineExceeded):
		return "unavailable"
	default:
		return "azure." + foundry.Problem(err)
	}
}

// Model can be chosen for a task.
type Model struct {
	Value string // as stored
	Label string
}

// Account is a resource the deployments were read from.
type Account struct {
	Name        string
	Location    string
	Deployments int
}

// Notice is a part of the discovery that did not work.
type Notice struct {
	Code    string
	Account string
}

// View is what the settings show about Azure AI Foundry.
type View struct {
	Azure     bool
	Missing   []string // variables that are not set
	Loading   bool
	Problem   string // see Problem
	Models    []Model
	Accounts  []Account
	Notices   []Notice
	Automatic string // the model used without a choice
	At        time.Time
}

// View returns the state of the discovery and starts one if it is missing or
// outdated. With refresh set, Azure is asked in any case.
func (s *Service) View(ctx context.Context, refresh bool) View {
	v := View{Azure: s.Azure()}
	if !v.Azure {
		return v
	}
	if v.Missing = s.identity.Missing(); len(v.Missing) > 0 {
		return v
	}
	result := s.azure.Cached()
	if refresh || !result.Current {
		done := s.discover()
		if refresh || !result.Known {
			select {
			case <-done:
			case <-ctx.Done():
			case <-time.After(pageTimeout):
				v.Loading = true
			}
			result = s.azure.Cached()
		}
	}
	if !result.Known {
		v.Loading = true
		return v
	}
	if result.Err != nil {
		v.Problem = Problem(result.Err)
		return v
	}
	v.At = result.Snapshot.RefreshedAt
	several := len(result.Snapshot.Accounts) > 1
	label := func(d foundry.Deployment) string {
		text := d.Name
		if !strings.EqualFold(d.Name, d.ModelName) {
			text += " (" + d.ModelName + ")"
		}
		if several {
			text += " · " + d.Account
		}
		return text
	}
	for _, d := range result.Snapshot.Deployments {
		v.Models = append(v.Models, Model{Value: JoinDeployment(d.Account, d.Name), Label: label(d)})
	}
	for _, a := range result.Snapshot.Accounts {
		v.Accounts = append(v.Accounts, Account{Name: a.Name, Location: a.Location, Deployments: len(a.Deployments)})
	}
	for _, w := range result.Snapshot.Warnings {
		v.Notices = append(v.Notices, Notice{Code: w.Code, Account: w.Account})
	}
	if best, ok := result.Snapshot.Best(); ok {
		v.Automatic = label(best)
	}
	return v
}

// discover asks Azure in the background, once for everybody who waits.
func (s *Service) discover() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loading != nil {
		return s.loading
	}
	done := make(chan struct{})
	s.loading = done
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), discoverTimeout)
		defer cancel()
		snapshot, err := s.azure.Catalog(ctx, true)
		if err != nil {
			s.log.Warn("Azure AI Foundry is not available", "problem", foundry.Problem(err), "err", err)
		} else {
			s.log.Info("Azure AI Foundry deployments loaded", "accounts", len(snapshot.Accounts), "deployments", len(snapshot.Deployments), "warnings", len(snapshot.Warnings))
		}
		s.mu.Lock()
		s.loading = nil
		s.mu.Unlock()
		close(done)
	}()
	return done
}
