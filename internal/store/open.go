package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	sqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Open opens or creates the cache database at repoRoot/.lcn_cache.db.
// WAL mode is enabled, FTS5 availability is verified, and schema is migrated.
// Stale or corrupt caches are removed and rebuilt; Rebuilt() reports that case.
func Open(repoRoot string) (*Store, error) {
	dbPath := filepath.Join(repoRoot, CacheDBName)

	st, err := openExisting(dbPath)
	if err != nil {
		if !isCorruptOrNotADB(err) {
			return nil, err
		}
		fmt.Fprintf(os.Stderr, "litos-mcp: cache corrupt (%v); rebuilding %s\n", err, CacheDBName)
		return rebuildCache(repoRoot, dbPath)
	}

	hasTables, err := st.hasUserTables()
	if err != nil {
		_ = st.Close()
		if isCorruptOrNotADB(err) {
			fmt.Fprintf(os.Stderr, "litos-mcp: cache corrupt (%v); rebuilding %s\n", err, CacheDBName)
			return rebuildCache(repoRoot, dbPath)
		}
		return nil, err
	}

	version, err := st.userVersion()
	if err != nil {
		_ = st.Close()
		if isCorruptOrNotADB(err) {
			fmt.Fprintf(os.Stderr, "litos-mcp: cache corrupt (%v); rebuilding %s\n", err, CacheDBName)
			return rebuildCache(repoRoot, dbPath)
		}
		return nil, err
	}

	if hasTables && version != SchemaVersion {
		fmt.Fprintf(os.Stderr, "litos-mcp: cache schema v%d -> v%d; rebuilding %s\n", version, SchemaVersion, CacheDBName)
		_ = st.Close()
		return rebuildCache(repoRoot, dbPath)
	}

	if !hasTables {
		if err := st.initSchema(); err != nil {
			_ = st.Close()
			return nil, err
		}
		if err := st.setUserVersion(SchemaVersion); err != nil {
			_ = st.Close()
			return nil, err
		}
		return st, nil
	}

	// Matching version: keep CREATE IF NOT EXISTS / trigger refresh idempotent.
	if err := st.initSchema(); err != nil {
		_ = st.Close()
		return nil, err
	}
	return st, nil
}

// OpenMemory opens an in-memory database with the same schema (for tests).
func OpenMemory() (*Store, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, fmt.Errorf("open in-memory sqlite: %w", err)
	}

	if err := probeFTS5(db); err != nil {
		_ = db.Close()
		return nil, err
	}

	st := &Store{db: db, path: ":memory:"}
	if err := st.initSchema(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := st.setUserVersion(SchemaVersion); err != nil {
		_ = db.Close()
		return nil, err
	}
	return st, nil
}

func openExisting(dbPath string) (*Store, error) {
	// modernc applies _pragma= on each new connection; also set via Exec for clarity.
	absPath := dbPath
	if !filepath.IsAbs(absPath) {
		if a, err := filepath.Abs(absPath); err == nil {
			absPath = a
		}
	}
	dsn := "file://" + filepath.ToSlash(absPath) + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, wrapBusy(fmt.Errorf("open sqlite database: %w", err))
	}

	// Serialize writers within a process; WAL still allows concurrent readers across processes.
	db.SetMaxOpenConns(1)

	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		_ = db.Close()
		return nil, wrapBusy(fmt.Errorf("enable WAL mode: %w", err))
	}
	if _, err := db.Exec("PRAGMA busy_timeout=5000"); err != nil {
		_ = db.Close()
		return nil, wrapBusy(fmt.Errorf("set busy_timeout: %w", err))
	}
	if _, err := db.Exec("PRAGMA synchronous=NORMAL"); err != nil {
		_ = db.Close()
		return nil, wrapBusy(fmt.Errorf("set synchronous=NORMAL: %w", err))
	}

	if err := probeFTS5(db); err != nil {
		_ = db.Close()
		return nil, err
	}

	return &Store{db: db, path: dbPath}, nil
}

func rebuildCache(repoRoot, dbPath string) (*Store, error) {
	if _, err := RemoveCache(repoRoot); err != nil {
		return nil, wrapBusy(err)
	}
	st, err := openExisting(dbPath)
	if err != nil {
		return nil, err
	}
	st.rebuilt = true
	if err := st.initSchema(); err != nil {
		_ = st.Close()
		return nil, wrapBusy(err)
	}
	if err := st.setUserVersion(SchemaVersion); err != nil {
		_ = st.Close()
		return nil, wrapBusy(err)
	}
	return st, nil
}

func (s *Store) initSchema() error {
	if _, err := s.db.Exec(schemaDDL); err != nil {
		return fmt.Errorf("create schema: %w", err)
	}
	if _, err := s.db.Exec(triggerDDL); err != nil {
		return fmt.Errorf("create fts triggers: %w", err)
	}
	return nil
}

func (s *Store) userVersion() (int, error) {
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return 0, fmt.Errorf("read user_version: %w", err)
	}
	return version, nil
}

func (s *Store) setUserVersion(version int) error {
	if _, err := s.db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, version)); err != nil {
		return fmt.Errorf("set user_version: %w", err)
	}
	return nil
}

func (s *Store) hasUserTables() (bool, error) {
	var n int
	err := s.db.QueryRow(`
		SELECT COUNT(*) FROM sqlite_master
		WHERE type = 'table' AND name NOT LIKE 'sqlite_%'
	`).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("list user tables: %w", err)
	}
	return n > 0, nil
}

func isCorruptOrNotADB(err error) bool {
	if err == nil {
		return false
	}
	var se *sqlite.Error
	if errors.As(err, &se) {
		switch se.Code() & 0xff {
		case sqlite3.SQLITE_CORRUPT, sqlite3.SQLITE_NOTADB:
			return true
		}
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "corrupt") ||
		strings.Contains(msg, "malformed") ||
		strings.Contains(msg, "not a database") ||
		strings.Contains(msg, "sqlite_notadb")
}

// IsBusy reports whether err is (or wraps) SQLITE_BUSY / SQLITE_LOCKED.
func IsBusy(err error) bool {
	if err == nil {
		return false
	}
	var se *sqlite.Error
	if errors.As(err, &se) {
		switch se.Code() & 0xff {
		case sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED:
			return true
		}
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "sqlite_busy") ||
		strings.Contains(msg, "sqlite_locked") ||
		strings.Contains(msg, "database is locked")
}

func wrapBusy(err error) error {
	if err == nil || !IsBusy(err) {
		return err
	}
	return fmt.Errorf("%w (database busy; stop concurrent litos-mcp serve/init and retry)", err)
}
