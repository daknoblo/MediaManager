package suggest

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/daknoblo/MediaManager/internal/activity"
)

const RefreshInterval = 12 * time.Hour
const resultCacheKey = "suggestions.result.v1"

type persistedCache struct {
	Version            int
	SettingsKey        string
	AttemptedAt        time.Time
	Result             *Result
	Diagnostics        []activity.Diagnostic
	Truncated          bool
	IdentityResolvedAt time.Time
}

// settingsKey names what stored suggestions depend on. Another API key gives the
// same answers, so not even a hash of it is stored.
func (s *Service) settingsKey() string {
	cfg := s.cfg.Get().TMDB
	return fmt.Sprintf("%t %s %s", cfg.APIKey != "", cfg.Language, cfg.Region)
}

func (s *Service) loadCache() {
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	raw, found, err := s.store.GetKV(ctx, resultCacheKey)
	if err != nil {
		s.cacheLoadError(err)
		return
	}
	if !found {
		return
	}
	var cached persistedCache
	if err := json.Unmarshal([]byte(raw), &cached); err != nil {
		s.cacheLoadError(err)
		return
	}
	if cached.Version != 1 || cached.AttemptedAt.IsZero() || (cached.Result != nil && cached.Result.GeneratedAt.IsZero()) {
		s.cacheLoadError(fmt.Errorf("unsupported or incomplete suggestion cache"))
		return
	}
	if cached.SettingsKey != s.settingsKey() {
		return
	}
	s.result, s.cacheKey, s.lastAttempt = cached.Result, cached.SettingsKey, cached.AttemptedAt
	s.identityResolvedAt = cached.IdentityResolvedAt
	// Revalidate persisted reason codes and labels through the normal bounded
	// activity API, without pretending a generation ran during startup.
	tracker := activity.New()
	run := tracker.Start(activity.Suggestions)
	for _, diagnostic := range cached.Diagnostics {
		run.Report(diagnostic.WithFallbackTime(cached.AttemptedAt))
	}
	run.Finish(ctx, activity.Completed, 0)
	s.savedDiagnostics = tracker.Snapshot()[2]
	s.savedDiagnostics.StartedAt = cached.AttemptedAt
	if cached.Result != nil {
		s.savedDiagnostics.StartedAt = cached.Result.GeneratedAt
	}
	s.savedDiagnostics.EndedAt = cached.AttemptedAt
	s.savedDiagnostics.UpdatedAt = cached.AttemptedAt
	s.savedDiagnostics.DiagnosticsTruncated = s.savedDiagnostics.DiagnosticsTruncated || cached.Truncated
}

func (s *Service) cacheLoadError(err error) {
	s.log.Error("suggestion cache could not be loaded", "err", err)
	run := s.activities.Start(activity.Suggestions)
	run.Report(activity.Diagnostic{Reason: activity.StorageUnavailable, Severity: activity.Error})
	run.Finish(context.Background(), activity.Failed, 0)
}

func (s *Service) SavedDiagnostics() activity.State {
	key := s.settingsKey()
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cacheKey != key {
		return activity.State{}
	}
	state := s.savedDiagnostics
	state.Diagnostics = append([]activity.Diagnostic(nil), state.Diagnostics...)
	return state
}

func hasSuggestions(r *Result) bool {
	return len(r.Trending)+len(r.Similar)+len(r.UpcomingTaste)+len(r.UpcomingRegion) > 0
}

// Record a clean scan's evidence once, without expiring the recommendation
// cache. Keeping this watermark prevents old warnings returning after a later,
// unrelated source outage. Callers hold normal maintenance admission.
func (s *Service) ConfirmIdentityResolution(ctx context.Context, scanStarted time.Time) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cacheKey != s.settingsKey() {
		return time.Time{}, nil
	}
	if s.identityResolvedAt.After(s.savedDiagnostics.EndedAt) || !scanStarted.After(s.identityResolvedAt) || !scanStarted.After(s.savedDiagnostics.EndedAt) ||
		s.savedDiagnostics.EndedAt.IsZero() || s.savedDiagnostics.DiagnosticsTruncated {
		return s.identityResolvedAt, nil
	}
	hasUnresolved := false
	for _, d := range s.savedDiagnostics.Diagnostics {
		hasUnresolved = hasUnresolved || (d.Reason == activity.Unresolved && d.Severity == activity.Skip)
	}
	if !hasUnresolved {
		return s.identityResolvedAt, nil
	}
	raw, found, err := s.store.GetKV(ctx, resultCacheKey)
	if err != nil {
		return s.identityResolvedAt, err
	}
	if !found {
		return s.identityResolvedAt, fmt.Errorf("suggestion cache missing while recording resolved diagnostics")
	}
	var cached persistedCache
	if err := json.Unmarshal([]byte(raw), &cached); err != nil {
		return s.identityResolvedAt, err
	}
	cached.IdentityResolvedAt = scanStarted
	payload, err := json.Marshal(cached)
	if err == nil {
		err = s.store.SetKV(ctx, resultCacheKey, string(payload))
	}
	if err != nil {
		return s.identityResolvedAt, err
	}
	s.identityResolvedAt = scanStarted
	return scanStarted, nil
}

// keepFailedSections adopts a partly failed generation. Only sections that came
// out empty keep their previous content, so one permanently failing lookup
// cannot freeze every recommendation. A generation without any result keeps the
// previous one as a whole.
func keepFailedSections(previous, next *Result) *Result {
	if !hasSuggestions(next) {
		return previous
	}
	merged := *next
	keep := func(current *[]Item, old []Item) {
		if len(*current) == 0 {
			*current = old
		}
	}
	keep(&merged.Trending, previous.Trending)
	keep(&merged.Similar, previous.Similar)
	keep(&merged.UpcomingTaste, previous.UpcomingTaste)
	keep(&merged.UpcomingRegion, previous.UpcomingRegion)
	return &merged
}

func (s *Service) publish(ctx context.Context, res *Result, epoch uint64, key string, run *activity.Run) activity.Status {
	state := s.activities.Snapshot()[2]
	diagnostics := make([]activity.Diagnostic, 0, len(state.Diagnostics))
	failed := state.Failures > 0
	for _, diagnostic := range state.Diagnostics {
		if !diagnostic.Previous {
			diagnostics = append(diagnostics, diagnostic)
			failed = failed || diagnostic.Severity == activity.Error
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil || epoch != s.epoch || key != s.settingsKey() {
		return activity.Cancelled
	}
	result := res
	if failed {
		switch {
		case s.result != nil:
			result = keepFailedSections(s.result, res)
		case !hasSuggestions(res):
			result = nil
		}
	}
	cached := persistedCache{
		Version: 1, SettingsKey: key, AttemptedAt: s.now(),
		Result: result, Diagnostics: diagnostics, Truncated: state.DiagnosticsTruncated,
		IdentityResolvedAt: s.identityResolvedAt,
	}
	raw, err := json.Marshal(cached)
	if err == nil {
		err = s.store.SetKV(ctx, resultCacheKey, string(raw))
	}
	if err != nil {
		s.log.Error("suggestion cache could not be saved", "err", err)
		run.Report(activity.Diagnostic{Reason: activity.StorageUnavailable, Severity: activity.Error})
		return activity.Failed
	}
	s.result, s.cacheKey, s.lastAttempt = result, key, cached.AttemptedAt
	state.Diagnostics = diagnostics
	state.EndedAt = cached.AttemptedAt
	state.PreviousSeverity = ""
	state.Status = activity.Completed
	if len(diagnostics) > 0 || state.Warnings > 0 || state.Failures > 0 || state.Skipped > 0 {
		state.Status = activity.Partial
	}
	s.savedDiagnostics = state
	return activity.Completed
}

// Run refreshes a due cache without requiring an open browser. A timer owns no
// maintenance admission while idle; each generation takes its own lease.
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	s.run(ctx, ticker.C)
}

func (s *Service) run(ctx context.Context, ticks <-chan time.Time) {
	defer s.Close()
	if ctx.Err() != nil || s.ctx.Err() != nil {
		return
	}
	s.scheduled(s.now())
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.ctx.Done():
			return
		case due, ok := <-ticks:
			if !ok {
				return
			}
			s.scheduled(due)
		}
	}
}

func (s *Service) scheduled(due time.Time) {
	if s.cfg.Get().TMDB.APIKey != "" && s.NeedsRefresh(s.ctx) {
		s.generate(due, true)
	}
}
