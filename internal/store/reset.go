package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/daknoblo/MediaManager/internal/media"
)

type ResetScope string

const (
	ResetMetadata ResetScope = "metadata"
	ResetMedia    ResetScope = "media"
	ResetFactory  ResetScope = "factory"
)

func (s ResetScope) Valid() bool { return s == ResetMetadata || s == ResetMedia || s == ResetFactory }

type ResetState struct {
	Epoch, FactoryEpoch int64
	FactoryPending      bool
}

func (s *Store) ResetState(ctx context.Context) (ResetState, error) {
	var state ResetState
	err := s.db.QueryRowContext(ctx, `SELECT epoch,factory_epoch,factory_pending FROM reset_state WHERE id=1`).Scan(&state.Epoch, &state.FactoryEpoch, &state.FactoryPending)
	return state, err
}

// ResetData requires exclusive application admission. FULL synchronous mode
// makes the journal durable before a factory reset replaces the settings.
func (s *Store) ResetData(ctx context.Context, scope ResetScope) (result ResetState, resultErr error) {
	if !scope.Valid() {
		return ResetState{}, errors.New("unknown reset scope")
	}
	conn, tx, err := s.beginDurableReset(ctx)
	if err != nil {
		return ResetState{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, conn.Close()) }()
	defer func() { _ = tx.Rollback() }()
	defer s.inventory.Add(1)
	defer s.files.Add(1)
	// Whatever is going on with a file is known from its plan and its folder only.
	var unfinished int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM file_plans WHERE state = 'confirmed'`).Scan(&unfinished); err != nil {
		return ResetState{}, err
	}
	if unfinished > 0 && scope != ResetMetadata {
		return ResetState{}, ErrUnfinished
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM findings; DELETE FROM scan_runs; DELETE FROM kv; DELETE FROM tasks; DELETE FROM schedules; UPDATE catalog_revision SET revision=revision+1 WHERE id=1`); err != nil {
		return ResetState{}, err
	}
	switch scope {
	case ResetMetadata:
		// Titles stay assigned, only what TMDB could not explain is looked up again.
		_, err = tx.ExecContext(ctx, `UPDATE files SET match='new', reason='' WHERE match='review' AND reason IN ('unknown','ambiguous','otherYear')`)
	case ResetMedia:
		_, err = tx.ExecContext(ctx, `DELETE FROM files; DELETE FROM quality_advice; UPDATE folders SET scanned_at=NULL, attempted_at=NULL, problem='', unfinished=0;
            DELETE FROM intake_items; UPDATE surveys SET done_at=NULL, names='[]', hits='[]'; UPDATE gap_searches SET done_at=NULL, tries=0; DELETE FROM searches WHERE origin='gap'`)
	case ResetFactory:
		_, err = tx.ExecContext(ctx, `DELETE FROM folders; DELETE FROM quality_advice; DELETE FROM inventory_settings;
            DELETE FROM searches; DELETE FROM downloads; DELETE FROM removals;
            DELETE FROM file_plans; DELETE FROM folder_notes; DELETE FROM sort_decisions; DELETE FROM file_origins; DELETE FROM surveys; DELETE FROM own_titles; DELETE FROM own_places;
            DELETE FROM hidden_gaps; DELETE FROM gap_searches; DELETE FROM search_terms;
            DELETE FROM size_points; DELETE FROM imported_savings; DELETE FROM kept_titles`)
	}
	if err != nil {
		return ResetState{}, err
	}
	if scope == ResetFactory {
		// The media servers are gone, so nobody has an account there any more.
		if _, err := tx.ExecContext(ctx, `DELETE FROM media_server_users; UPDATE titles SET monitored=0, monitored_at=NULL WHERE monitored=1`); err != nil {
			return ResetState{}, err
		}
	}
	if scope == ResetMetadata || scope == ResetFactory {
		if err := clearMetadata(ctx, tx); err != nil {
			return ResetState{}, err
		}
	}
	if scope == ResetMedia || scope == ResetFactory {
		if _, err := tx.ExecContext(ctx, `DELETE FROM source_snapshots`); err != nil {
			return ResetState{}, err
		}
	} else {
		rows, err := tx.QueryContext(ctx, `SELECT source_id,snapshot_json FROM source_snapshots WHERE snapshot_json IS NOT NULL`)
		if err != nil {
			return ResetState{}, err
		}
		type snapshotRow struct {
			id       string
			snapshot media.Snapshot
		}
		var snapshots []snapshotRow
		for rows.Next() {
			var row snapshotRow
			var raw string
			if err := rows.Scan(&row.id, &raw); err != nil {
				_ = rows.Close()
				return ResetState{}, err
			}
			if err := json.Unmarshal([]byte(raw), &row.snapshot); err != nil {
				_ = rows.Close()
				return ResetState{}, err
			}
			snapshots = append(snapshots, row)
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return ResetState{}, err
		}
		var clearAliases func(*media.Item)
		clearAliases = func(item *media.Item) {
			item.ResolvedTMDBID, item.ResolutionInput = 0, ""
			for i := range item.Episodes {
				clearAliases(&item.Episodes[i])
			}
		}
		for _, row := range snapshots {
			for i := range row.snapshot.Items {
				clearAliases(&row.snapshot.Items[i])
			}
			raw, err := json.Marshal(row.snapshot)
			if err != nil {
				return ResetState{}, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE source_snapshots SET snapshot_json=? WHERE source_id=?`, string(raw), row.id); err != nil {
				return ResetState{}, err
			}
		}
	}
	if scope == ResetFactory {
		if _, err := tx.ExecContext(ctx, `UPDATE reset_state SET factory_pending=1,factory_epoch=epoch+1 WHERE id=1`); err != nil {
			return ResetState{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE reset_state SET epoch=epoch+1 WHERE id=1`); err != nil {
		return ResetState{}, err
	}
	var state ResetState
	if err := tx.QueryRowContext(ctx, `SELECT epoch,factory_epoch,factory_pending FROM reset_state WHERE id=1`).Scan(&state.Epoch, &state.FactoryEpoch, &state.FactoryPending); err != nil {
		return ResetState{}, err
	}
	if err := tx.Commit(); err != nil {
		return ResetState{}, err
	}
	return state, nil
}

// clearMetadata forgets everything requested from TMDB. Titles of the virtual
// collection, those with files and those that belong to somebody remain as
// placeholders and are requested again.
func clearMetadata(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `
        DELETE FROM tmdb_cache;
        DELETE FROM seasons; DELETE FROM title_releases; DELETE FROM title_providers; DELETE FROM collections;
        DELETE FROM titles AS t WHERE t.monitored = 0 AND NOT `+onDisk+` AND NOT `+personal+`;
        UPDATE titles SET language = '', region = '', genres = '[]', overview = '', next_episode = NULL,
            fetched_at = NULL, expires_at = NULL, attempted_at = NULL, used_at = NULL, viewed_at = NULL`)
	return err
}

// FinishFactoryReset is its own durable boundary: startup recovery uses a fresh
// NORMAL connection and does not run ResetData again before clearing the marker.
func (s *Store) FinishFactoryReset(ctx context.Context) (resultErr error) {
	conn, tx, err := s.beginDurableReset(ctx)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, conn.Close()) }()
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE reset_state SET factory_pending=0 WHERE id=1`); err != nil {
		return err
	}
	return tx.Commit()
}

// Keep the pragma and commit on one pinned connection. FULL remains in effect
// for that connection, matching ResetData; reopening Store still defaults NORMAL.
func (s *Store) beginDurableReset(ctx context.Context) (*sql.Conn, *sql.Tx, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA synchronous=FULL`); err != nil {
		return nil, nil, errors.Join(err, conn.Close())
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, errors.Join(err, conn.Close())
	}
	return conn, tx, nil
}
