package source

import (
	"context"
	"fmt"

	"github.com/daknoblo/MediaManager/internal/activity"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

// Catalog loads only saved snapshots unless refresh was explicitly requested.
// Remote failures are safe bounded warnings, not raw URLs or credentials.
func Catalog(ctx context.Context, st *store.Store, settings config.Settings, refresh bool, factory Factory) (media.Catalog, error) {
	var refreshIDs []string
	if refresh {
		for _, src := range settings.Sources {
			refreshIDs = append(refreshIDs, src.ID)
		}
	}
	return CatalogForSources(ctx, st, settings, refreshIDs, factory)
}

// CatalogForSources combines all enabled sources' saved inventory, refreshing
// only the requested real sources. Nil or empty IDs never contact a provider.
func CatalogForSources(ctx context.Context, st *store.Store, settings config.Settings, refreshIDs []string, factory Factory) (media.Catalog, error) {
	refresh := make(map[string]bool, len(refreshIDs))
	for _, id := range refreshIDs {
		refresh[id] = true
	}
	out := media.Catalog{}
	run := activity.FromContext(ctx)
	run.Phase(activity.Inventory, -1)
	if factory == nil {
		factory = New
	}
	named, err := ownFilesOf(ctx, st)
	if err != nil {
		return out, err
	}
	for _, src := range settings.Sources {
		if !src.Enabled || src.Type == media.Virtual {
			continue
		}
		fp := src.Fingerprint()
		run.Subject(src.Name)
		run.Current("")
		if refresh[src.ID] {
			adapter, err := factory(src)
			var snapshot media.Snapshot
			if err == nil {
				snapshot, err = adapter.Snapshot(ctx)
			}
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			var saveErr error
			run.Phase(activity.Persistence, -1)
			run.Subject(src.Name)
			if err != nil {
				saveErr = st.SaveSourceAttempt(ctx, src.ID, fp, nil, "Source refresh failed; check connection and access.")
			} else {
				saveErr = st.SaveSourceAttempt(ctx, src.ID, fp, &snapshot, "")
			}
			if saveErr != nil {
				return out, saveErr
			}
			run.Phase(activity.Inventory, -1)
			run.Subject(src.Name)
		}
		saved, err := st.SourceSnapshot(ctx, src.ID, fp)
		if err != nil {
			return out, err
		}
		if saved.AttemptedAt.After(out.UpdatedAt) {
			out.UpdatedAt = saved.AttemptedAt
		}
		if saved.Snapshot == nil {
			out.Warnings = append(out.Warnings, fmt.Sprintf("%s: unknown inventory; refresh required", src.Name))
			out.UnknownInventory = true
			run.Report(activity.Diagnostic{Reason: activity.SourceUnknown, Severity: activity.Warning, Phase: activity.Inventory, Subject: src.Name})
			run.Warnings(len(out.Warnings))
			continue
		}
		stale := saved.Error != ""
		out.StaleInventory = out.StaleInventory || stale
		for _, warning := range saved.Snapshot.Warnings {
			out.Warnings = append(out.Warnings, src.Name+": "+warning)
			run.ReportLegacy(warning, src.Name)
		}
		if stale {
			out.Warnings = append(out.Warnings, fmt.Sprintf("%s: stale inventory (last successful snapshot)", src.Name))
			run.Report(activity.Diagnostic{Reason: activity.SourceStale, Severity: activity.Warning, Phase: activity.Inventory, Subject: src.Name})
		}
		run.Warnings(len(out.Warnings))
		items, _ := named.split(saved.Snapshot.Items)
		for _, item := range items {
			for i := range item.References {
				item.References[i].Name = src.Name
				item.References[i].Stale = stale
				if src.Type == media.Jellyfin {
					item.References[i].ServerURL = src.Jellyfin.URL
				}
			}
			out.Items = append(out.Items, item)
		}
		for _, lib := range saved.Snapshot.Libraries {
			for _, selected := range src.Libraries {
				if media.Qualify(src.ID, selected.ID) == lib.ID {
					lib.Name = src.Name + " · " + selected.Name
					break
				}
			}
			out.Libraries = append(out.Libraries, lib)
		}
	}
	files, err := st.SourceSnapshot(ctx, media.Disk, media.Disk)
	if err != nil {
		return out, err
	}
	if files.Snapshot != nil {
		if files.AttemptedAt.After(out.UpdatedAt) {
			out.UpdatedAt = files.AttemptedAt
		}
		out.Items = append(out.Items, files.Snapshot.Items...)
		out.Libraries = append(out.Libraries, files.Snapshot.Libraries...)
	}
	entries, revision, err := st.VirtualEntries(ctx)
	if err != nil {
		return out, err
	}
	out.Revision = revision
	virtual, err := Virtual(entries).Snapshot(ctx)
	if err != nil {
		return out, err
	}
	out.Libraries = append(out.Libraries, virtual.Libraries...)
	out.Items = append(out.Items, virtual.Items...)
	out.Items = media.Merge(out.Items)
	return out, nil
}

// Saved returns what the enabled media servers have, each server on its own and
// without the media folders.
func Saved(ctx context.Context, st *store.Store, settings config.Settings) ([]media.Item, error) {
	items, _, err := saved(ctx, st, settings)
	return items, err
}

func saved(ctx context.Context, st *store.Store, settings config.Settings) (rest, own []media.Item, err error) {
	named, err := ownFilesOf(ctx, st)
	if err != nil {
		return nil, nil, err
	}
	for _, src := range settings.Sources {
		if !src.Enabled || src.Type == media.Virtual {
			continue
		}
		saved, err := st.SourceSnapshot(ctx, src.ID, src.Fingerprint())
		if err != nil {
			return nil, nil, err
		}
		if saved.Snapshot != nil {
			theirs, ours := named.split(saved.Snapshot.Items) // each server has names of its own
			rest, own = append(rest, theirs...), append(own, ours...)
		}
	}
	return rest, own, nil
}
