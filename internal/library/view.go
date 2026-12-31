// Package library answers questions about the inventory: what is owned, what is
// missing and which titles the household tracks. The user interface asks this
// service and never reads storage or media servers itself.
package library

import (
	"context"
	"slices"
	"sort"
	"strings"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/media"
)

// View is one consistent reading of the inventory and the latest comparison.
type View struct {
	Settings config.Settings
	Catalog  media.Catalog
	Saved    *media.ScanRun // as published
	Run      *media.ScanRun // with current memberships
	Err      error
}

// View reads the inventory and the latest comparison.
func (s *Service) View(ctx context.Context) *View {
	v := &View{Settings: s.cfg.Get()}
	v.Saved, v.Err = s.store.LatestSuccessfulRun(ctx)
	if v.Err == nil {
		v.Catalog, v.Err = s.Catalog(ctx)
	}
	if v.Err == nil {
		v.Run = v.Saved
		if v.Saved != nil {
			// Preserve the saved reference list for links to older scan results.
			run := *v.Saved
			if run.Metadata.Basis != "" {
				overlayMembership(&run, v.Settings, v.Catalog)
			}
			v.Err = s.setAside(ctx, &run)
			v.Run = &run
		}
	}
	return v
}

// CurrentRun overlays live membership on saved metadata without a server or
// TMDB request. Deletions/disablement affect ownership immediately; gap and
// release evaluations remain explicitly pending until recomputation finishes.
//
// What is hidden does not count in it.
func (s *Service) CurrentRun(ctx context.Context) (*media.ScanRun, error) {
	run, err := s.currentRun(ctx)
	if err != nil || run == nil {
		return run, err
	}
	return run, s.setAside(ctx, run)
}

// currentRun is the same with everything that is hidden.
func (s *Service) currentRun(ctx context.Context) (*media.ScanRun, error) {
	run, err := s.store.LatestSuccessfulRun(ctx)
	if err != nil || run == nil || run.Metadata.Basis == "" {
		return run, err
	}
	catalog, err := s.Catalog(ctx)
	if err != nil {
		return nil, err
	}
	overlayMembership(run, s.cfg.Get(), catalog)
	return run, nil
}

func overlayMembership(run *media.ScanRun, settings config.Settings, catalog media.Catalog) {
	run.Metadata.Pending = run.Metadata.SourcesToken != settings.SourcesToken() || run.Metadata.Revision != catalog.Revision
	if run.FinishedAt != nil && catalog.UpdatedAt.After(*run.FinishedAt) {
		run.Metadata.Pending = true
	}
	// A warning about one title must not put every other result in doubt.
	unconfirmed := run.Metadata.Pending || catalog.UnknownInventory
	byKey := map[string]media.Item{}
	byLocal := map[string]media.Item{}
	for _, item := range catalog.Items {
		byKey[item.Key()] = item
		byLocal[item.ID] = item
	}
	stats := []media.MediaStat{}
	statIndex := map[string]int{}
	canonicalMetadata := map[string]bool{}
	for _, m := range run.Media {
		kind := media.Movie
		if m.Type == media.MediaSeries {
			kind = media.Series
		}
		item, ok := byKey[media.Key(kind, m.TMDBID)]
		if !ok && m.TMDBID <= 0 {
			item, ok = byLocal[m.CatalogID]
			ok = ok && item.Type == kind
		}
		if !ok {
			continue
		}
		key := item.Key()
		matchedCanonical := m.TMDBID > 0 && m.TMDBID == item.TMDBID()
		if m.TMDBID != item.TMDBID() || m.WatchOnly != item.WatchOnly || !sameMemberships(m.References, item.References) {
			run.Metadata.Pending = true
		}
		if _, exists := statIndex[key]; exists && (canonicalMetadata[key] || !matchedCanonical) {
			continue
		}
		if m.TMDBID != item.TMDBID() {
			m.MetadataUnavailable = true
		}
		if m.TMDBID <= 0 {
			m.Title, m.Year = item.Name, item.ProductionYear
		}
		m.TMDBID, m.CatalogID = item.TMDBID(), item.ID
		m.References, m.WatchOnly = item.References, item.WatchOnly
		m.LibraryID, m.LibraryName = currentLibrary(m.LibraryID, m.LibraryName, m.References)
		m.Unconfirmed = m.Unconfirmed || unconfirmed || run.Metadata.Pending || item.Stale() || item.Incomplete
		if m.Type == media.MediaSeries {
			oldEpisodes := m.Episodes
			present := map[[2]int]bool{}
			for _, ep := range item.Episodes {
				if ep.ParentIndexNumber != nil && ep.IndexNumber != nil && (*ep.ParentIndexNumber != 0 || settings.Scan.IncludeSpecials) {
					present[[2]int{*ep.ParentIndexNumber, *ep.IndexNumber}] = true
				}
			}
			if m.MetadataUnavailable || m.TMDBID <= 0 {
				known := map[int]bool{}
				for _, sn := range m.Seasons {
					known[sn.Number] = true
				}
				for key := range present {
					if !known[key[0]] {
						m.Seasons = append(m.Seasons, media.SeasonStat{Number: key[0]})
						known[key[0]] = true
					}
				}
				sort.Slice(m.Seasons, func(i, j int) bool { return m.Seasons[i].Number < m.Seasons[j].Number })
			}
			m.Episodes, m.Minutes = 0, 0
			for i := range m.Seasons {
				sn := &m.Seasons[i]
				sn.Episodes = 0
				for key := range present {
					if key[0] == sn.Number {
						sn.Episodes++
					}
				}
				m.Episodes += sn.Episodes
				m.Minutes += sn.Episodes * m.Runtime
				for j := range sn.Ratings {
					rating := &sn.Ratings[j]
					rating.Owned = present[[2]int{sn.Number, rating.Number}]
					if rating.Owned && rating.Minutes > 0 {
						m.Minutes += rating.Minutes - m.Runtime
					}
				}
			}
			if oldEpisodes != m.Episodes {
				run.Metadata.Pending = true
			}
		}
		if i, exists := statIndex[key]; exists {
			stats[i] = m
		} else {
			statIndex[key] = len(stats)
			stats = append(stats, m)
		}
		canonicalMetadata[key] = matchedCanonical
	}
	if run.Metadata.Pending {
		for i := range stats {
			stats[i].Unconfirmed = true
		}
		unconfirmed = true
	}
	run.Media = stats
	// A media folder can be hidden from everybody at any moment, also its name.
	run.Libraries = slices.DeleteFunc(slices.Clone(run.Libraries), func(lib media.LibrarySummary) bool {
		return strings.HasPrefix(lib.ID, media.Disk+"/") && !slices.ContainsFunc(catalog.Libraries, func(l media.Library) bool { return l.ID == lib.ID })
	})
	run.ItemsScanned = 0
	for _, m := range stats {
		if !m.WatchOnly {
			run.ItemsScanned++
		}
	}
	for i := range run.Libraries {
		lib := &run.Libraries[i]
		lib.Total, lib.Scanned = 0, 0
		for _, m := range stats {
			for _, ref := range m.References {
				if ref.LibraryID == lib.ID {
					lib.Total++
					lib.Scanned++
					break
				}
			}
		}
	}
	upcoming := []media.UpcomingItem{}
	for _, u := range run.Upcoming {
		saved := u.Unconfirmed
		u.Unconfirmed = saved || unconfirmed
		keep := false
		var direct *media.MediaStat
		collectionContext := media.Provenance{WatchOnly: true}
		for _, m := range stats {
			if u.MediaType == media.MediaSeries && m.Type == media.MediaSeries && u.TMDBID == m.TMDBID {
				keep = true
				u.Provenance = m.Provenance
			}
			if u.MediaType == media.MediaMovie {
				if m.Type == media.MediaMovie && u.TMDBID == m.TMDBID {
					direct = &m
					if m.WatchOnly {
						keep = true
					}
				}
				if u.Kind == media.UpcomingCollectionPart && m.Type == media.MediaMovie && m.CollectionID > 0 && m.CollectionID == u.SourceTMDBID {
					keep = true
					collectionContext.ContextReferences = append(collectionContext.ContextReferences, m.References...)
					collectionContext.WatchOnly = collectionContext.WatchOnly && m.WatchOnly
				}
			}
		}
		if keep {
			if u.MediaType == media.MediaMovie {
				u.Provenance = collectionContext
				if direct != nil {
					u.Provenance = direct.Provenance
				}
				u.Unconfirmed = saved || u.Unconfirmed || unconfirmed
				refs := u.References
				if direct == nil {
					refs = u.ContextReferences
				}
				u.LibraryID, u.LibraryName, u.JellyfinID = "", "", ""
				if len(refs) > 0 {
					primary := refs[0]
					for _, ref := range refs {
						if ref.Type != media.Virtual {
							primary = ref
							break
						}
					}
					u.LibraryID, u.LibraryName = primary.LibraryID, primary.LibraryName
					if direct != nil {
						u.JellyfinID = primary.ItemID
					}
				}
			}
			upcoming = append(upcoming, u)
		}
	}
	run.Upcoming = upcoming
}

func sameMemberships(a, b []media.Reference) bool {
	if len(a) != len(b) {
		return false
	}
	key := func(ref media.Reference) string {
		return ref.ID + "\x00" + ref.LibraryID + "\x00" + ref.ItemID
	}
	counts := map[string]int{}
	for _, ref := range a {
		counts[key(ref)]++
	}
	for _, ref := range b {
		k := key(ref)
		if counts[k] == 0 {
			return false
		}
		counts[k]--
	}
	return true
}

// currentLibrary replaces the library a comparison has stored if the title is no
// longer there. The name of a media folder may have become a secret.
func currentLibrary(id, name string, refs []media.Reference) (string, string) {
	if !strings.HasPrefix(id, media.Disk+"/") || slices.ContainsFunc(refs, func(r media.Reference) bool { return r.LibraryID == id }) {
		return id, name
	}
	for _, r := range refs {
		if r.LibraryID != "" {
			return r.LibraryID, r.LibraryName
		}
	}
	return "", ""
}

// Findings returns the gaps of run that count, with their current memberships. Nothing else
// reads them, so what is hidden here is hidden everywhere.
func (s *Service) Findings(ctx context.Context, run *media.ScanRun) ([]media.Finding, error) {
	all, err := s.gaps(ctx, run)
	if err != nil {
		return nil, err
	}
	h, err := s.hiding(ctx)
	if err != nil {
		return nil, err
	}
	of, out := collections(run), []media.Finding{}
	for _, f := range all {
		if f, _, ok := h.strip(f, of); ok {
			out = append(out, f)
		}
	}
	return out, nil
}

// gaps returns the gaps of run, also the hidden ones.
func (s *Service) gaps(ctx context.Context, run *media.ScanRun) ([]media.Finding, error) {
	fs, err := s.store.FindingsForRun(ctx, run.ID)
	if err != nil || run.Metadata.Basis == "" {
		return fs, err
	}
	inv, err := s.inventory(ctx)
	if err != nil {
		return nil, err
	}
	out := []media.Finding{}
	for _, f := range fs {
		if run.Metadata.Pending {
			missing := false
			if f, missing = inv.closed(f); !missing {
				continue
			}
		}
		refs := []media.Reference{}
		watchOnly := true
		unconfirmed := f.Unconfirmed || run.Metadata.Pending
		for _, m := range run.Media {
			matches := m.Type == f.MediaType && m.TMDBID == f.TMDBID
			if f.Kind == media.KindMissingCollection {
				matches = m.Type == media.MediaMovie && m.CollectionID == f.TMDBID
			}
			if !matches {
				continue
			}
			if f.Kind == media.KindMissingMovie && !m.WatchOnly {
				continue
			}
			refs = append(refs, m.References...)
			watchOnly = watchOnly && m.WatchOnly
			unconfirmed = unconfirmed || m.Unconfirmed
		}
		if len(refs) == 0 {
			continue
		}
		f.WatchOnly = watchOnly
		f.Unconfirmed = unconfirmed
		f.LibraryID, f.LibraryName = currentLibrary(f.LibraryID, f.LibraryName, refs)
		if f.Kind == media.KindMissingCollection {
			f.ContextReferences = refs
		} else {
			f.References = refs
		}
		out = append(out, f)
	}
	return out, nil
}
