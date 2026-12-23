package foundry

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"
)

// catalogTTL is how long a successful discovery is reused. Deployments change
// rarely, and every refresh costs two Azure round trips.
const catalogTTL = 5 * time.Minute

// failedCatalogTTL retries a failed or partial discovery quickly, so fixing a
// permission does not leave the settings page stale for minutes.
const failedCatalogTTL = 15 * time.Second

// ErrNotConfigured is returned when no Foundry identity is configured at all.
var ErrNotConfigured = errors.New("no Azure Foundry identity is configured")

// Provider caches the discovery result of the configured account and its
// resource group and serialises refreshes, so concurrent settings requests and
// scans share a single Azure round trip.
type Provider struct {
	enabled  bool
	client   *Client
	setupErr error
	gate     chan struct{}

	mu          sync.Mutex
	snapshot    Snapshot
	refreshErr  error
	lastAttempt time.Time
}

// NewProvider builds a provider. A partially filled identity still enables
// Foundry mode and surfaces its validation error, rather than silently falling
// back to the manual endpoint fields.
func NewProvider(identity Identity) *Provider {
	p := &Provider{enabled: identity.Configured(), gate: make(chan struct{}, 1)}
	if p.enabled {
		if p.client, p.setupErr = New(identity); p.setupErr != nil {
			p.setupErr = identityError{p.setupErr}
		}
	}
	return p
}

// Enabled reports whether the application runs in Foundry mode.
func (p *Provider) Enabled() bool { return p != nil && p.enabled }

// Result is what the last discovery found.
type Result struct {
	Snapshot Snapshot
	Err      error
	Known    bool // there was an attempt
	Current  bool // no need to ask Azure again
}

// Cached returns the last result without asking Azure.
func (p *Provider) Cached() Result {
	if !p.Enabled() {
		return Result{Err: ErrNotConfigured, Known: true, Current: true}
	}
	if p.setupErr != nil {
		return Result{Err: p.setupErr, Known: true, Current: true}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return Result{Snapshot: p.snapshot, Err: p.refreshErr, Known: !p.lastAttempt.IsZero(), Current: p.current()}
}

// current reports whether the last result is recent enough. Callers hold mu.
func (p *Provider) current() bool {
	ttl := catalogTTL
	if p.refreshErr != nil || len(p.snapshot.Warnings) > 0 {
		ttl = failedCatalogTTL
	}
	return !p.lastAttempt.IsZero() && time.Since(p.lastAttempt) < ttl
}

// Catalog returns the current snapshot, discovering it when it is missing,
// stale or explicitly forced.
func (p *Provider) Catalog(ctx context.Context, force bool) (Snapshot, error) {
	if !p.Enabled() {
		return Snapshot{}, ErrNotConfigured
	}
	if p.setupErr != nil {
		return Snapshot{}, p.setupErr
	}
	if p.client == nil {
		return Snapshot{}, ErrNotConfigured
	}
	select {
	case p.gate <- struct{}{}:
		defer func() { <-p.gate }()
	case <-ctx.Done():
		return Snapshot{}, errors.New("loading the Azure deployments was cancelled")
	}

	p.mu.Lock()
	snapshot, refreshErr, current := p.snapshot, p.refreshErr, p.current()
	p.mu.Unlock()
	if !force && current {
		return snapshot, refreshErr
	}

	// The previous result only backs up accounts that fail now; a group-wide
	// failure never discards it.
	snapshot, err := p.client.RefreshGroup(ctx, snapshot)
	if err != nil {
		snapshot = Snapshot{}
	}
	p.mu.Lock()
	p.snapshot, p.refreshErr, p.lastAttempt = snapshot, err, time.Now()
	p.mu.Unlock()
	return snapshot, err
}

// Authorize signs a verified chat request with a fresh inference token.
func (p *Provider) Authorize(req *http.Request) error {
	if !p.Enabled() || p.client == nil {
		return ErrNotConfigured
	}
	return p.client.Authorize(req)
}

// NewProviderWith is NewProvider with another HTTP client, for tests of packages
// that build on this one. The client must not follow redirects.
func NewProviderWith(identity Identity, client *http.Client) *Provider {
	p := NewProvider(identity)
	if p.client != nil {
		p.client.httpClient = client
	}
	return p
}
