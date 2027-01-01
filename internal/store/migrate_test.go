package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// openAt builds a database that has applied only the migrations up to version.
func openAt(t *testing.T, path string, all []migration, version int) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{db: db, path: path}
	var upTo []migration
	for _, m := range all {
		if m.version <= version {
			upTo = append(upTo, m)
		}
	}
	if err := s.migrate(upTo); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestOpenUpgradesFromEveryVersionAndBacksUp(t *testing.T) {
	all, err := loadMigrations(migrationsFS)
	if err != nil {
		t.Fatal(err)
	}
	latest := all[len(all)-1].version
	for version := 1; version < latest; version++ {
		dir := t.TempDir()
		path := filepath.Join(dir, "mediamanager.db")
		openAt(t, path, all, version)
		s, err := Open(path)
		if err != nil {
			t.Fatalf("upgrade from %d: %v", version, err)
		}
		var got int
		if err := s.db.QueryRowContext(context.Background(), `SELECT MAX(version) FROM schema_migrations`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		_ = s.Close()
		if got != latest {
			t.Fatalf("upgrade from %d ended at %d, want %d", version, got, latest)
		}
		backups, err := filepath.Glob(filepath.Join(dir, "backup", "mediamanager-v*.db"))
		if err != nil || len(backups) != 1 {
			t.Fatalf("upgrade from %d: backups %v, %v", version, backups, err)
		}
	}
}

// A database of the first stage keeps its virtual collection, accounts and
// inventory, and the collection moves to the title model.
func TestUpgradeFromTheFirstStageKeepsData(t *testing.T) {
	all, err := loadMigrations(migrationsFS)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mediamanager.db")
	openAt(t, path, all, 13)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
        INSERT INTO virtual_entries VALUES('Movie', 5, 'Tracked movie', 2010, '/m.jpg', '2026-01-02T03:04:05Z'), ('Series', 5, 'Tracked series', 2015, '', '2026-01-01T03:04:05Z');
        UPDATE catalog_revision SET revision = 7;
        INSERT INTO users(email, name, role_id, created_at) SELECT 'admin@example.com', 'Admin', id, '2026-01-01T00:00:00Z' FROM roles WHERE builtin = 'admin';
        INSERT INTO tmdb_cache(cache_key, payload, fetched_at, last_used_at) VALUES('/movie/5?language=de-DE', '{"id":5}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
        INSERT INTO source_snapshots VALUES('home', 'print', '{"items":[],"libraries":[]}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '');`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := t.Context()
	entries, revision, err := s.VirtualEntries(ctx)
	if err != nil || revision != 7 || len(entries) != 2 {
		t.Fatalf("%+v, revision %d, %v", entries, revision, err)
	}
	if first, second := entries[0], entries[1]; first.Type != media.Series || first.TMDBID != 5 || first.Title != "Tracked series" || first.AddedAt.Year() != 2026 ||
		second.Type != media.Movie || second.Year != 2010 || second.Poster != "/m.jpg" {
		t.Fatalf("collection changed: %+v", entries)
	}
	if users, err := s.Users(ctx); err != nil || len(users) != 1 || users[0].Role != domain.RoleAdmin {
		t.Fatalf("accounts %+v, %v", users, err)
	}
	if snapshot, err := s.SourceSnapshot(ctx, "home", "print"); err != nil || snapshot.Snapshot == nil {
		t.Fatalf("inventory %+v, %v", snapshot, err)
	}
	if payload, fresh, err := s.TMDBCacheGet(ctx, "/movie/5?language=de-DE"); err != nil || len(payload) == 0 || fresh {
		t.Fatalf("old responses must stay usable but count as expired: %q, %v, %v", payload, fresh, err)
	}
	if err := s.MutateVirtual(ctx, media.VirtualEntry{Type: media.Movie, TMDBID: 5}, true); err != nil {
		t.Fatal(err)
	}
	if entries, _, err := s.VirtualEntries(ctx); err != nil || len(entries) != 1 {
		t.Fatalf("after removal: %+v, %v", entries, err)
	}
}

// Lists people keep since the second stage stay their own decisions: a history
// they import later must not overrule them.
func TestUpgradeFromTheSecondStageKeepsLists(t *testing.T) {
	all, err := loadMigrations(migrationsFS)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mediamanager.db")
	openAt(t, path, all, 16)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
        INSERT INTO users(email, name, role_id, created_at) SELECT 'user@example.com', '', id, '2026-01-01T00:00:00Z' FROM roles WHERE builtin = 'user';
        INSERT INTO titles(kind, tmdb_id, name) VALUES('series', 5, 'Dropped series');
        INSERT INTO user_titles(user_id, title_id, status, updated_at) SELECT u.id, t.id, 'dropped', '2026-01-01T00:00:00Z' FROM users u, titles t;`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	u, err := s.UserByEmail(t.Context(), "user@example.com")
	if err != nil {
		t.Fatal(err)
	}
	list, err := s.UserTitles(t.Context(), u.ID)
	if err != nil || len(list) != 1 || list[0].Status != domain.StatusDropped {
		t.Fatalf("%+v, %v", list, err)
	}
	var source string
	if err := s.db.QueryRowContext(t.Context(), `SELECT source FROM user_titles`).Scan(&source); err != nil || source == "history" {
		t.Fatalf("source %q, %v", source, err)
	}
}

// Histories, wishes and the consent to AI of the third stage survive, and there
// are no media folders until an administrator chooses some.
func TestUpgradeFromTheThirdStageKeepsPersonalData(t *testing.T) {
	all, err := loadMigrations(migrationsFS)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mediamanager.db")
	openAt(t, path, all, 18)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
        INSERT INTO users(email, name, role_id, created_at) SELECT 'user@example.com', '', id, '2026-01-01T00:00:00Z' FROM roles WHERE builtin = 'user';
        INSERT INTO titles(kind, tmdb_id, name) VALUES('series', 5, 'Watched series');
        INSERT INTO watch_events(user_id, title_id, season, number, watched_on, source) SELECT u.id, t.id, 1, 2, '2026-01-01', 'manual' FROM users u, titles t;
        INSERT INTO wishes(user_id, title_id, season, state, created_at) SELECT u.id, t.id, 2, 'approved', '2026-01-01T00:00:00Z' FROM users u, titles t;
        INSERT INTO user_settings SELECT id, 'ai', 'service' FROM users;`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for table, want := range map[string]int{"watch_events": 1, "wishes": 1, "user_settings": 1, "titles": 1, "folders": 0, "files": 0} {
		var got int
		if err := s.db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM `+table).Scan(&got); err != nil || got != want {
			t.Errorf("%s: %d rows, want %d, %v", table, got, want, err)
		}
	}
}

// Media folders with their files survive, and so does the account with a role that happens
// to be called like the one that came later.
func TestUpgradeFromTheFourthStageKeepsFiles(t *testing.T) {
	all, err := loadMigrations(migrationsFS)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mediamanager.db")
	openAt(t, path, all, 19)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
        INSERT INTO roles(name) VALUES('Agent');
        INSERT INTO users(email, name, role_id, created_at) SELECT 'user@example.com', '', id, '2026-01-01T00:00:00Z' FROM roles WHERE name = 'Agent';
        INSERT INTO titles(kind, tmdb_id, name) VALUES('movie', 5, 'Some movie');
        INSERT INTO wishes(user_id, title_id, season, state, created_at) SELECT u.id, t.id, 0, 'approved', '2026-01-01T00:00:00Z' FROM users u, titles t;
        INSERT INTO folders(path, role, admin_only, created_at) VALUES('movies', 'movies', 1, '2026-01-01T00:00:00Z');
        INSERT INTO files(folder_id, path, size, mtime_ns, first_seen, last_seen, match, title_id) SELECT f.id, 'a.mkv', 1, 1, 'x', 'x', 'manual', t.id FROM folders f, titles t;`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for query, want := range map[string]int{
		`SELECT COUNT(*) FROM files f JOIN folders d ON d.id = f.folder_id AND d.admin_only = 1 JOIN titles t ON t.id = f.title_id WHERE f.match = 'manual'`: 1,
		`SELECT COUNT(*) FROM wishes WHERE state = 'approved'`: 1,
		`SELECT COUNT(*) FROM users WHERE role = 'user'`:       1,
		`SELECT COUNT(*) FROM user_modules`:                    0,
		`SELECT COUNT(*) FROM downloads`:                       0,
	} {
		var got int
		if err := s.db.QueryRowContext(t.Context(), query).Scan(&got); err != nil || got != want {
			t.Errorf("%s: %d, want %d, %v", query, got, want, err)
		}
	}
}

// Whatever an installation had chosen before, no update lets MediaManager change files.
func TestUpgradeFromTheFifthStageOnlyShowsChanges(t *testing.T) {
	all, err := loadMigrations(migrationsFS)
	if err != nil {
		t.Fatal(err)
	}
	for before, want := range map[string]string{
		`{"whatIf":false,"agentsMayDelete":true}`: `1 1 1`,
		`{"whatIf":true,"agentsMayDelete":false}`: `1 0 0`,
		`{"agentsMayDelete":false}`:               `1 1 0`,
	} {
		path := filepath.Join(t.TempDir(), "mediamanager.db")
		openAt(t, path, all, 22)
		db, err := sql.Open("sqlite", "file:"+path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`
        INSERT INTO settings(key, value, updated_at) VALUES('safety', ?, 'x'), ('downloads', '{"sabnzbd":{}}', 'x');
        INSERT INTO users(email, name, role_id, created_at) SELECT 'user@example.com', '', id, 'x' FROM roles WHERE builtin = 'agent';
        INSERT INTO api_tokens(token_hash, name, user_id, role_id, created_at) SELECT 'h', 'program', u.id, u.role_id, 'x' FROM users u WHERE email = 'user@example.com';
        INSERT INTO titles(kind, tmdb_id, name) VALUES('movie', 5, 'Some movie');
        INSERT INTO folders(path, role, admin_only, created_at) VALUES('in', 'download', 0, 'x'), ('films', 'movies', 1, 'x');
        INSERT INTO files(folder_id, path, size, mtime_ns, first_seen, last_seen, match, title_id) SELECT f.id, 'a.mkv', 1, 1, 'x', 'x', 'manual', t.id FROM folders f, titles t;
        INSERT INTO searches(title_id, purpose, origin, state, created_at) SELECT id, 'missing', 'person', 'done', 'x' FROM titles;
        INSERT INTO releases(search_id, identity, name, indexer_id, indexer, size, link) SELECT id, 'r', 'Some.movie', 1, 'One', 1, 'l' FROM searches;
        INSERT INTO downloads(title_id, purpose, identity, release, indexer_id, indexer, size, link, origin, state, job, storage, created_at, updated_at)
            SELECT id, 'missing', 'r', 'Some.movie', 1, 'One', 1, 'l', 'person', 'done', 'j', '/data/in/Some.movie', 'x', 'x' FROM titles;
        INSERT INTO removals(id, actor, items, created_at) VALUES('old', 'user:1', '[]', 'x');`, before); err != nil {
			t.Fatal(err)
		}
		_ = db.Close()
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		var got string
		if err := s.db.QueryRowContext(t.Context(), `SELECT json_extract(value, '$.whatIf') || ' ' || json_extract(value, '$.loadInPreview') || ' ' || json_extract(value, '$.agentsMayDelete') FROM settings WHERE key = 'safety'`).Scan(&got); err != nil || got != want {
			t.Errorf("%s: %q, want %q, %v", before, got, want, err)
		}
		for table, want := range map[string]int{"files": 2, "folders": 2, "downloads": 1, "releases": 1, "removals": 1, "api_tokens": 1, "users": 1, "file_plans": 0, "intake_items": 0} {
			var got int
			if err := s.db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM `+table).Scan(&got); err != nil || got != want {
				t.Errorf("%s: %d, want %d, %v", table, got, want, err)
			}
		}
		_ = s.Close()
	}
}

// What was sorted before the update remembers where it came from as well, and nothing that
// was collected in preview mode is lost.
func TestUpgradeFromTheSixthStageKeepsThePreview(t *testing.T) {
	all, err := loadMigrations(migrationsFS)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mediamanager.db")
	openAt(t, path, all, 25)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
        INSERT INTO settings(key, value, updated_at) VALUES('safety', '{"whatIf":true,"loadInPreview":true,"agentsMayDelete":false}', 'x');
        INSERT INTO folders(path, role, admin_only, created_at) VALUES('in', 'download', 0, 'x'), ('films', 'movies', 0, 'x');
        INSERT INTO files(folder_id, path, size, mtime_ns, first_seen, last_seen) SELECT id, 'A (2011)/a.mkv', 10, 1, 'x', 'x' FROM folders WHERE path = 'films';
        INSERT INTO files(folder_id, path, size, mtime_ns, first_seen, last_seen) SELECT id, 'B (2011)/b.mkv', 20, 1, 'x', 'x' FROM folders WHERE path = 'films';
        INSERT INTO files(folder_id, path, size, mtime_ns, first_seen, last_seen) SELECT id, 'C (2011)/c.mkv', 30, 1, 'x', 'x' FROM folders WHERE path = 'films';
        INSERT INTO files(folder_id, path, size, mtime_ns, first_seen, last_seen) SELECT id, 'E (2011)/e.mkv', 50, 1, 'x', 'x' FROM folders WHERE path = 'films';
        INSERT INTO intake_items(folder_id, name, directory, state, stable_since, first_seen, updated_at) SELECT id, 'A.1982', 1, 'certain', 'x', 'x', 'x' FROM folders WHERE path = 'in';
        INSERT INTO sort_decisions(folder_id, item, source, size, mtime_ns, action, target, decided_at, left_at, outcome, found) VALUES
            (1, 'A.1982', 'in/A.1982/a.mkv', 10, 1, 'move', 'films/A (1982)/a.mkv', 'x', 'x', 'title', 'films/A (2011)/a.mkv'),
            (1, 'E.1982', 'in/E.1982/e.mkv', 50, 1, 'move', '', 'x', 'x', 'title', 'films/E (2011)/e.mkv'),
            (1, 'D', 'in/D.mkv', 40, 1, 'move', 'films/D/D.mkv', 'x', NULL, '', '');
        INSERT INTO file_plans(id, kind, actor_type, actor, state, created_at) VALUES('p', 'sort', 'user', 'a', 'done', 'x');
        INSERT INTO file_steps(plan_id, seq, kind, source, target, size, note, state) VALUES
            ('p', 0, 'move', 'in/B.1982/b.mkv', 'films/B (2011)/b [new].mkv', 20, '{"tmdbId":5}', 'done'),
            ('p', 1, 'move', 'films/B (2011)/b [new].mkv', 'films/B (2011)/b.mkv', 20, '{"tmdbId":5}', 'done'),
            ('p', 3, 'move', 'in/E/e.mkv', 'films/E (2011)/e.mkv', 45, '{}', 'done'),
            ('p', 2, 'move', 'in/C.1982/c.mkv', 'films/C (2011)/c.mkv', 30, '{}', 'failed');`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	files, err := s.Files(t.Context())
	if err != nil || len(files) != 4 {
		t.Fatalf("%d files, %v", len(files), err)
	}
	for _, f := range files {
		if want := map[string]string{"A (2011)/a.mkv": "A.1982/a.mkv", "B (2011)/b.mkv": "B.1982/b.mkv B (2011)/b [new].mkv", "E (2011)/e.mkv": "E.1982/e.mkv"}[f.Path]; strings.Join(f.Origins, " ") != want {
			t.Errorf("%s came from %q", f.Path, f.Origins)
		}
	}
	var kept string
	if err := s.db.QueryRowContext(t.Context(), `SELECT json_extract(value, '$.whatIf') || (SELECT COUNT(*) FROM sort_decisions) || (SELECT state FROM intake_items) FROM settings WHERE key = 'safety'`).Scan(&kept); err != nil || kept != "13certain" {
		t.Errorf("%q, %v", kept, err)
	}
}

func TestUpgradeFromTheSeventhStageKeepsThePreview(t *testing.T) {
	all, err := loadMigrations(migrationsFS)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mediamanager.db")
	openAt(t, path, all, 26)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	const everything = `SELECT value FROM settings UNION ALL SELECT source || target || outcome || found || decided_by FROM sort_decisions
        UNION ALL SELECT name || state || reason FROM intake_items UNION ALL SELECT path || size || match FROM files UNION ALL SELECT source || target || state FROM file_steps`
	read := func(q interface {
		QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	}) []string {
		rows, err := q.QueryContext(t.Context(), everything)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				t.Fatal(err)
			}
			out = append(out, v)
		}
		return out
	}
	if _, err := db.Exec(`
        INSERT INTO settings(key, value, updated_at) VALUES('safety', '{"whatIf":true,"loadInPreview":false,"agentsMayDelete":false}', 'x');
        INSERT INTO folders(path, role, admin_only, created_at) VALUES('in', 'download', 0, 'x'), ('films', 'movies', 0, 'x');
        INSERT INTO files(folder_id, path, size, mtime_ns, match, first_seen, last_seen) VALUES(2, 'A (2011)/a.mkv', 10, 1, 'manual', 'x', 'x');
        INSERT INTO intake_items(folder_id, name, directory, state, stable_since, first_seen, updated_at) VALUES(1, 'A.2011', 1, 'certain', 'x', 'x', 'x');
        INSERT INTO sort_decisions(folder_id, item, source, size, mtime_ns, action, target, decided_at, left_at, outcome, found) VALUES
            (1, 'A.2011', 'in/A.2011/a.mkv', 10, 1, 'move', 'films/A (2011)/a.mkv', 'x', 'x', 'same', 'films/A (2011)/a.mkv'),
            (1, 'D', 'in/D.mkv', 40, 1, 'move', 'films/D/D.mkv', 'x', NULL, '', '');
        INSERT INTO file_plans(id, kind, actor_type, actor, state, created_at) VALUES('p', 'sort', 'user', 'a', 'confirmed', 'x');
        INSERT INTO file_steps(plan_id, seq, kind, source, target, size, note, state) VALUES('p', 0, 'move', 'in/B.mkv', 'films/B/B.mkv', 20, '{}', 'planned');`); err != nil {
		t.Fatal(err)
	}
	before := read(db)
	_ = db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if after := read(s.db); !slices.Equal(before, after) || len(after) != 6 {
		t.Errorf("before %q\nafter  %q", before, after)
	}
	files, err := s.Files(t.Context())
	if err != nil || len(files) != 1 || files[0].Settled != "" {
		t.Errorf("nobody has confirmed the folder of an older assignment: %v, %v", files, err)
	}
	if asked, err := s.Surveys(t.Context()); err != nil || len(asked) != 0 {
		t.Errorf("%d titles were asked for, %v", len(asked), err)
	}
}

func TestOpenRejectsNewerDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mediamanager.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(context.Background(),
		`INSERT INTO schema_migrations(version, applied_at) VALUES(9999, 'x')`); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "newer than this build") {
		t.Fatalf("newer database accepted: %v", err)
	}
}

func TestLoadMigrationsUsesFileNumbers(t *testing.T) {
	got, err := loadMigrations(fstest.MapFS{
		"migrations/0010_b.sql": {Data: []byte("b")},
		"migrations/0002_a.sql": {Data: []byte("a")},
	})
	if err != nil || len(got) != 2 || got[0].version != 2 || got[1].version != 10 {
		t.Fatalf("unexpected order %+v, %v", got, err)
	}
	if _, err := loadMigrations(fstest.MapFS{
		"migrations/0002_a.sql": {}, "migrations/2_b.sql": {},
	}); err == nil {
		t.Fatal("duplicate version accepted")
	}
}

// What was sorted and deleted of a concealed download before the update is concealed after it.
func TestOldPlansOfConcealedDownloadsAreConcealed(t *testing.T) {
	all, err := loadMigrations(migrationsFS)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mediamanager.db")
	openAt(t, path, all, 28)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
        INSERT INTO titles(id, kind, tmdb_id, name) VALUES(1, 'movie', 7, 'Glasshouse');
        INSERT INTO downloads(title_id, purpose, identity, release, indexer_id, indexer, size, link, origin, concealed, state, job, storage, created_at, updated_at) VALUES
            (1, 'better', 'a', 'Glasshouse.2015-GRP', 1, 'One', 1, '', 'person', 1, 'done', 'job1', '/data/loading/Glasshouse.2015-GRP', 'x', 'x'),
            (1, 'better', 'b', 'Other.2015-GRP', 1, 'One', 1, '', 'person', 0, 'done', 'job2', '/data/loading/Other.2015-GRP', 'x', 'x');
        INSERT INTO file_plans(id, kind, ref, actor_type, actor, state, created_at) VALUES('load', 'download', 'job1', 'user', 'a', 'done', 'x'), ('sort', 'sort', '5', 'user', 'a', 'done', 'x'),
            ('open', 'sort', '6', 'user', 'a', 'done', 'x'), ('other', 'download', 'job2', 'user', 'a', 'done', 'x'), ('deep', 'sort', '8', 'user', 'a', 'done', 'x'), ('flat', 'sort', '7', 'user', 'a', 'done', 'x');
        INSERT INTO file_steps(plan_id, seq, kind, source, target, size, note, state) VALUES('load', 0, 'delete', 'loading/Glasshouse.2015-GRP/x/a.mkv', '', 1, '{}', 'done'),
            ('deep', 0, 'delete', 'loading/Glasshouse.2015-GRP/Sample/b.mkv', '', 1, '{}', 'done'), ('deep', 1, 'tidy', 'loading/Glasshouse.2015-GRP', '', 0, '{}', 'done'), ('other', 1, 'tidy', 'loading/Other.2015-GRP', '', 0, '{}', 'done'), ('sort', 0, 'delete', 'loading/Glasshouse.2015-GRP/a.nfo', '', 1, '{}', 'done'),
            ('open', 0, 'delete', 'loading/Other.2015-GRP/a.nfo', '', 1, '{}', 'done'), ('other', 0, 'delete', 'loading/Other.2015-GRP/a.mkv', '', 1, '{}', 'done'), ('flat', 0, 'move', 'loading/b.mkv', 'films/b.mkv', 1, '{}', 'done');`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var concealed string
	if err := s.db.QueryRowContext(t.Context(), `SELECT group_concat(id, ' ') FROM (SELECT id FROM file_plans WHERE concealed = 1 ORDER BY id)`).Scan(&concealed); err != nil || concealed != "deep load sort" {
		t.Errorf("concealed: %q, %v", concealed, err)
	}
}

// Roles become modules. Nobody gains or loses anything, except that settings and accounts
// belong to administrators only.
func TestRolesBecomeModules(t *testing.T) {
	all, err := loadMigrations(migrationsFS)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mediamanager.db")
	openAt(t, path, all, 31)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
        PRAGMA foreign_keys = ON;
        INSERT INTO roles(id, name) VALUES(11, 'Wishes'), (12, 'Manager'), (13, 'Everything'), (14, 'Admin 2'), (15, 'Unused');
        INSERT INTO role_permissions VALUES(11, 'wish'),
            (12, 'users'), (12, 'settings'), (12, 'library.view'), (12, 'sort'),
            (13, 'library.view'), (13, 'sort'), (13, 'download'), (13, 'delete'), (13, 'wish'), (13, 'wish.approve'), (13, 'settings'), (13, 'users'),
            (14, 'settings'), (14, 'users'), (15, 'delete');
        INSERT INTO role_permissions SELECT id, 'wish.approve' FROM roles WHERE builtin = 'user';
        INSERT INTO users(id, email, name, role_id, disabled, locale, created_at, last_seen)
            SELECT v.value ->> 0, v.value ->> 1, 'Name', COALESCE(v.value ->> 2, (SELECT id FROM roles WHERE builtin = v.value ->> 3)), v.value ->> 4, 'de', '2026-01-01T00:00:00Z', '2026-02-01T00:00:00Z'
            FROM json_each('[[1,"admin@example.com",null,"admin",0],[2,"plain@example.com",null,"user",0],[3,"wisher@example.com",11,"",0],
                [4,"manager@example.com",12,"",0],[5,"everything@example.com",13,"",0],[6,"titled@example.com",14,"",0],
                [7,"waiting@example.com",null,"",0],[8,"locked@example.com",13,"",1],[9,"lockedadmin@example.com",null,"admin",1],
                [10,"program@example.com",null,"agent",0],[11,"lockedwaiting@example.com",null,"",1]]') v;
        INSERT INTO sessions(token_hash, user_id, expires_at) VALUES('session', 3, '2099-01-01T00:00:00.000Z');
        INSERT INTO api_tokens(id, token_hash, name, user_id, role_id, personal, created_at, last_used_at)
            SELECT v.value ->> 0, v.value ->> 1, v.value ->> 1, v.value ->> 2, COALESCE(v.value ->> 3, (SELECT id FROM roles WHERE builtin = v.value ->> 4)), v.value ->> 5, '2026-01-01T00:00:00.000Z', NULL
            FROM json_each('[[1,"gateway",1,null,"agent",0],[2,"all",1,null,"admin",1],[3,"managed",5,12,"",0],[4,"plain",3,null,"user",0]]') v;
        INSERT INTO titles(id, kind, tmdb_id, name) VALUES(1, 'movie', 5, 'Some movie');
        INSERT INTO downloads(id, title_id, purpose, identity, release, indexer_id, indexer, size, link, origin, user_id, agent, state, created_at, updated_at)
            SELECT v.value ->> 0, 1, 'missing', v.value ->> 0, 'R', 1, 'I', 1, 'x', 'person', v.value ->> 1, v.value ->> 2, 'waiting', '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z'
            FROM json_each('[[1,5,""],[2,1,"gateway"],[3,1,"revoked"],[4,null,""]]') v;`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := t.Context()
	users, err := s.Users(ctx)
	if err != nil || len(users) != 11 {
		t.Fatalf("%d accounts, %v", len(users), err)
	}
	type account struct {
		role     domain.Role
		disabled bool
		modules  []domain.Permission
	}
	want := map[string]account{
		"admin@example.com":         {role: domain.RoleAdmin},
		"plain@example.com":         {domain.RoleUser, false, []domain.Permission{domain.WishApprove}},
		"wisher@example.com":        {domain.RoleUser, false, []domain.Permission{domain.Wish}},
		"manager@example.com":       {domain.RoleUser, false, []domain.Permission{domain.LibraryView, domain.Sort}},
		"everything@example.com":    {domain.RoleUser, false, domain.Modules},
		"titled@example.com":        {role: domain.RoleUser},
		"waiting@example.com":       {},
		"locked@example.com":        {domain.RoleUser, true, domain.Modules},
		"lockedadmin@example.com":   {role: domain.RoleAdmin, disabled: true},
		"program@example.com":       {domain.RoleUser, false, []domain.Permission{domain.LibraryView, domain.Sort, domain.Download, domain.Wish}},
		"lockedwaiting@example.com": {disabled: true},
	}
	for _, u := range users {
		w := want[u.Email]
		if u.Role != w.role || u.Disabled != w.disabled || !slices.Equal(u.Modules, w.modules) || u.Name != "Name" || u.Locale != "de" || u.LastSeen == nil {
			t.Errorf("%+v, want %+v", u, w)
		}
		if u.Can(domain.Settings) != (u.Email == "admin@example.com") || u.Can(domain.Users) != (u.Email == "admin@example.com") {
			t.Errorf("%s may change settings or accounts: %v", u.Email, u.Can(domain.Settings))
		}
	}
	tokens, err := s.Tokens(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	modules := map[string][]domain.Permission{
		"gateway": {domain.LibraryView, domain.Sort, domain.Download, domain.Wish}, "all": domain.Modules, "managed": {domain.LibraryView, domain.Sort}, "plain": {domain.WishApprove},
	}
	for _, v := range tokens {
		if !slices.Equal(v.Modules, modules[v.Name]) || v.Personal != (v.Name == "all") {
			t.Errorf("token %s: %v, personal %v", v.Name, v.Modules, v.Personal)
		}
		if same, err := s.TokenByHash(ctx, v.Name); err != nil || same.ID != v.ID {
			t.Errorf("token %s does not work any more: %v", v.Name, err)
		}
	}
	if len(tokens) != len(modules) {
		t.Errorf("%d tokens", len(tokens))
	}
	if u, err := s.SessionUser(ctx, "session", "", time.Now()); err != nil || u.ID != 3 {
		t.Errorf("a session ended: %v", err)
	}
	// Downloads that wait go on for whoever confirmed them, if they still may.
	for id, want := range map[int64]bool{1: true, 2: true, 3: false, 4: false} {
		d, err := s.Download(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		who, err := s.Confirmer(ctx, d.Confirmed)
		if (err == nil && who.Can(domain.Download)) != want || err == nil && who.Agent() != d.Agent {
			t.Errorf("download %d: %+v, %v", id, who, err)
		}
	}
	entries, err := s.AuditEntries(ctx, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	details := map[string]string{}
	for _, e := range entries {
		if e.Action == "user.migrate" {
			details[e.ObjectID] = e.Detail
			if e.At.IsZero() {
				t.Errorf("no time: %+v", e)
			}
		}
	}
	if len(details) != 7 || !strings.Contains(details["4"], "Manager → user [library.view sort], dropped: settings users") || !strings.HasSuffix(details["3"], "Wishes → user [wish]") {
		t.Errorf("audit log: %v", details)
	}
	// Deleting an account still takes everything that belongs to it along.
	if err := s.DeleteUser(ctx, 5); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := s.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM user_modules WHERE user_id = 5) + (SELECT COUNT(*) FROM api_tokens WHERE user_id = 5) + (SELECT COUNT(*) FROM token_modules WHERE token_id = 3) + (SELECT COUNT(*) FROM pragma_foreign_key_check)`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d rows left, %v", left, err)
	}
}

// Wishes get a state more. All of them stay, and numbers are not used twice.
func TestWishesSurviveANewState(t *testing.T) {
	all, err := loadMigrations(migrationsFS)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mediamanager.db")
	openAt(t, path, all, 32)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	const everything = `SELECT group_concat(id || user_id || title_id || season || note || state || answer || COALESCE(decided_by, '-') || COALESCE(decided_at, '-') || seen || created_at, '|') FROM (SELECT * FROM wishes ORDER BY id)`
	var before string
	if _, err := db.Exec(`
        INSERT INTO users(id, email, name, role, created_at) VALUES(1, 'a@example.com', '', 'user', 'x'), (2, 'b@example.com', '', 'admin', 'x');
        INSERT INTO titles(id, kind, tmdb_id, name) VALUES(1, 'movie', 5, 'Some movie'), (2, 'series', 6, 'Some series');
        INSERT INTO wishes(id, user_id, title_id, season, note, state, answer, decided_by, decided_at, seen, created_at) VALUES
            (3, 1, 1, 0, 'please', 'open', '', NULL, NULL, 1, 'x'), (4, 1, 2, 2, '', 'approved', 'yes', 2, 'y', 0, 'x'), (5, 1, 2, 1, '', 'rejected', '', 2, 'y', 1, 'x'), (6, 2, 1, 0, '', 'withdrawn', '', NULL, NULL, 1, 'x'), (9, 2, 2, 0, '', 'open', '', NULL, NULL, 1, 'x');
        DELETE FROM wishes WHERE id = 9;`); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(everything).Scan(&before); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := t.Context()
	var after string
	if err := s.db.QueryRowContext(ctx, everything).Scan(&after); err != nil || after != before {
		t.Fatalf("%s\n%s, %v", before, after, err)
	}
	if n, err := s.FulfilWishes(ctx, []int64{3, 4, 5, 6}); err != nil || n != 1 {
		t.Errorf("%d wishes fulfilled, %v", n, err)
	}
	if err := s.DecideWish(ctx, 3, 2, domain.WishApproved, ""); err == nil {
		t.Error("a fulfilled wish was approved")
	}
	// The same can be wished for again.
	if err := s.AddWish(ctx, 1, media.Title{Kind: media.MediaMovie, TMDBID: 5, Name: "Some movie"}, 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.AddWish(ctx, 1, media.Title{Kind: media.MediaMovie, TMDBID: 5, Name: "Some movie"}, 0, ""); !errors.Is(err, domain.ErrDuplicate) {
		t.Errorf("the same wish twice: %v", err)
	}
	// What ends after the list was shown is still news.
	if err := s.MarkWishesSeen(ctx, 1, []int64{3}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.CountUnseenWishes(ctx, 1); err != nil || n != 1 {
		t.Errorf("%d news, %v", n, err)
	}
	var last, broken int
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(id), (SELECT COUNT(*) FROM pragma_foreign_key_check) FROM wishes`).Scan(&last, &broken); err != nil || last != 10 || broken != 0 {
		t.Errorf("last number %d, %d broken references, %v", last, broken, err)
	}
	if err := s.DeleteUser(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if list, err := s.AllWishes(ctx, domain.WishFulfilled, 9); err != nil || len(list) != 0 {
		t.Errorf("wishes of a deleted account: %+v, %v", list, err)
	}
}

// Searches and what they found survive that the list of their origins got longer.
func TestSearchesSurviveANewOrigin(t *testing.T) {
	all, err := loadMigrations(migrationsFS)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mediamanager.db")
	openAt(t, path, all, 34)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
        INSERT INTO titles(id, kind, tmdb_id, name) VALUES(1, 'movie', 7, 'Glasshouse');
        INSERT INTO searches(id, title_id, purpose, origin, agent, state, problem, names, report, created_at, finished_at) VALUES
            (3, 1, 'missing', 'wish', '', 'done', '', '["Glasshouse"]', '[{"indexer":"One","found":2}]', '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:01.000Z'),
            (8, 1, 'better', 'agent', 'gateway', 'waiting', 'reserve', '[]', '[]', '2026-01-02T00:00:00.000Z', NULL), (9, 1, 'missing', 'person', '', 'done', '', '[]', '[]', 'x', 'x');
        INSERT INTO releases(id, search_id, identity, name, indexer_id, indexer, size, grabs, by_id, published, link) VALUES(5, 3, 'a', 'A', 1, 'One', 10, 2, 1, NULL, 'http://a'), (6, 3, 'b', 'B', 1, 'One', 20, 0, 0, NULL, 'http://b'), (7, 9, 'c', 'C', 1, 'One', 1, 0, 0, NULL, '');
        DELETE FROM releases WHERE id = 7; DELETE FROM searches WHERE id = 9;`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	list, err := s.Searches(t.Context(), 10)
	if err != nil || len(list) != 2 || list[0].ID != 8 || list[0].Agent != "gateway" || list[0].Problem != "reserve" || list[1].Origin != domain.OriginWish || list[1].Found != 2 || len(list[1].Report) != 1 {
		t.Fatalf("%+v, %v", list, err)
	}
	if hits, err := s.Hits(t.Context(), 3); err != nil || len(hits) != 2 || hits[0].ID != 5 || hits[0].Link != "http://a" || !hits[0].ByID {
		t.Fatalf("%+v, %v", hits, err)
	}
	id, _, err := s.AddSearch(t.Context(), Search{Title: list[0].Title, Purpose: domain.PurposeMissing, Origin: domain.OriginGap}, nil, func(int64) (domain.Task, error) { return domain.Task{Type: "x", Key: "x"}, nil })
	if err != nil || id != 10 {
		t.Fatalf("the number of a deleted search is used again: %d, %v", id, err)
	}
	if _, err := s.db.ExecContext(t.Context(), `DELETE FROM searches WHERE id = 3`); err != nil {
		t.Fatal(err)
	}
	if hits, _ := s.Hits(t.Context(), 3); len(hits) != 0 {
		t.Error("releases outlive their search")
	}
}

// Searches, releases, downloads and their files survive that they can also be about a title
// TMDB does not know.
func TestDownloadsSurviveTitlesOfTheirOwn(t *testing.T) {
	all, err := loadMigrations(migrationsFS)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mediamanager.db")
	openAt(t, path, all, 35)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
        INSERT INTO titles(id, kind, tmdb_id, name) VALUES(1, 'movie', 7, 'Glasshouse');
        INSERT INTO searches(id, title_id, purpose, origin, state, names, report, created_at, finished_at) VALUES
            (3, 1, 'missing', 'gap', 'done', '["Glasshouse"]', '[{"indexer":"One","found":1}]', '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:01.000Z'), (9, 1, 'missing', 'person', 'done', '[]', '[]', 'x', 'x');
        INSERT INTO releases(id, search_id, identity, name, indexer_id, indexer, size, by_id, link) VALUES(5, 3, 'a', 'A', 1, 'One', 10, 1, 'http://a');
        INSERT INTO downloads(id, title_id, purpose, identity, release, indexer_id, indexer, size, link, origin, concealed, state, job, known_jobs, percent, storage, created_at, updated_at, confirmed_type, confirmed_user) VALUES
            (4, 1, 'missing', 'a', 'A', 1, 'One', 10, 'http://a', 'person', 1, 'waiting', '', '["x"]', 40, '', '2026-01-02T00:00:00.000Z', '2026-01-02T00:00:00.000Z', 'user', 2),
            (6, 1, 'missing', 'a', 'A', 1, 'One', 10, 'http://a', 'person', 0, 'waiting', '', '[]', 0, '', '2026-01-02T00:00:00.000Z', '2026-01-02T00:00:00.000Z', 'user', 3),
            (8, 1, 'missing', 'b', 'B', 1, 'One', 10, '', 'person', 0, 'done', 'j', '[]', 100, '/in/B', 'x', 'x', '', 0);
        INSERT INTO download_files(download_id, data) VALUES(4, x'0102');
        DELETE FROM searches WHERE id = 9; DELETE FROM downloads WHERE id = 8;`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	found, err := s.Searches(t.Context(), 9)
	if err != nil || len(found) != 1 || found[0].ID != 3 || found[0].Origin != domain.OriginGap || found[0].Title.Name != "Glasshouse" || found[0].Found != 1 || found[0].Term != "" {
		t.Fatalf("%+v, %v", found, err)
	}
	if hits, err := s.Hits(t.Context(), 3); err != nil || len(hits) != 1 || !hits[0].ByID || hits[0].ByTerm || hits[0].Link != "http://a" {
		t.Errorf("%+v, %v", hits, err)
	}
	// The same release can be on its way twice, if the two must not know about each other.
	list, err := s.Downloads(t.Context(), 9)
	if err != nil || len(list) != 2 || list[1].ID != 4 || !list[1].Loaded || !list[1].Concealed || list[1].Percent != 40 || list[1].Confirmed.User != 2 || len(list[1].KnownJobs) != 1 {
		t.Fatalf("%+v, %v", list, err)
	}
	task := func(int64) (domain.Task, error) { return domain.Task{Type: "x", Key: "x"}, nil }
	if id, _, err := s.AddSearch(t.Context(), Search{Title: found[0].Title, Purpose: domain.PurposeMissing, Origin: domain.OriginPerson}, nil, task); err != nil || id != 10 {
		t.Errorf("search %d, %v", id, err)
	}
	own, err := s.AddOwnTitle(t.Context(), media.Title{Kind: media.MediaMovie, Name: "Harbour Voices"}, false)
	if err != nil {
		t.Fatal(err)
	}
	id, fresh, err := s.AddDownload(t.Context(), Download{Title: own, Purpose: domain.PurposeMissing, Identity: "c", Release: "C", Origin: domain.OriginPerson}, nil, func(int64) (domain.Task, error) { return domain.Task{Type: "y", Key: "y"}, nil })
	if err != nil || !fresh || id != 9 {
		t.Fatalf("download %d %v, %v", id, fresh, err)
	}
	if of, err := s.DownloadsOf(t.Context(), own.Kind, own.TMDBID); err != nil || len(of) != 1 || of[0].Title.Name != "Harbour Voices" || of[0].Title.TMDBID != own.TMDBID {
		t.Errorf("%+v, %v", of, err)
	}
	if of, err := s.DownloadsOf(t.Context(), media.MediaMovie, 7); err != nil || len(of) != 2 {
		t.Errorf("%+v, %v", of, err)
	}
	var broken int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&broken); err != nil || broken != 0 {
		t.Errorf("%d broken references, %v", broken, err)
	}
}

// The journal of changes survives that a plan can also be about whole titles.
func TestTheJournalSurvivesWholeTitles(t *testing.T) {
	all, err := loadMigrations(migrationsFS)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mediamanager.db")
	openAt(t, path, all, 37)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
        INSERT INTO file_plans(id, kind, ref, actor_type, user_id, actor, concealed, state, created_at, confirmed_at, finished_at, left_at) VALUES
            ('a', 'versions', '', 'user', 2, 'somebody', 1, 'done', '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:01.000Z', '2026-01-01T00:00:02.000Z', NULL),
            ('b', 'download', 'job', 'system', 0, 'system', 0, 'confirmed', '2026-01-02T00:00:00.000Z', '2026-01-02T00:00:00.000Z', NULL, 'x');
        INSERT INTO file_steps(plan_id, seq, kind, source, size, state, aside, finished_at) VALUES('a', 0, 'delete', 'movies/a.mkv', 10, 'done', 'movies/.mm-x', '2026-01-01T00:00:02.000Z'), ('b', 0, 'delete', 'in/b.mkv', 20, 'planned', '', NULL);`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	a, err := s.Plan(t.Context(), "a")
	if err != nil || a.Kind != domain.PlanVersions || !a.Concealed || a.UserID != 2 || len(a.Steps) != 1 || a.Steps[0].Stamp.Size != 10 || a.Steps[0].Aside == "" {
		t.Errorf("%+v, %v", a, err)
	}
	b, err := s.Plan(t.Context(), "b")
	if err != nil || b.Kind != domain.PlanDownload || b.Ref != "job" || b.State != domain.PlanConfirmed || len(b.Steps) != 1 {
		t.Errorf("%+v, %v", b, err)
	}
	if err := s.AddPlan(t.Context(), domain.Plan{ID: "c", Kind: domain.PlanTitles, CreatedAt: time.Now()}); err != nil {
		t.Error(err)
	}
	if err := s.AddPlan(t.Context(), domain.Plan{ID: "d", Kind: "anything", CreatedAt: time.Now()}); err == nil {
		t.Error("any kind is accepted")
	}
	// Goes with its plan.
	if err := s.SaveTitleRemoval(t.Context(), "c", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM file_plans WHERE id = 'c'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TitleRemoval(t.Context(), "c"); !errors.Is(err, domain.ErrNotFound) {
		t.Error(err)
	}
}
