package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const (
	busyRetryAttempts = 50
	busyRetryDelay    = 100 * time.Millisecond
)

const CacheDBName = ".lcn_cache.db"

// ErrFTS5Unavailable indicates the SQLite build lacks FTS5 support.
var ErrFTS5Unavailable = fmt.Errorf("FTS5 is not available in this SQLite build; litos-mcp requires FTS5")

// Store wraps the SQLite index database.
type Store struct {
	db      *sql.DB
	path    string
	mu      sync.Mutex
	rebuilt bool
}

// Rebuilt reports whether Open removed a stale/corrupt cache and created a fresh schema.
func (s *Store) Rebuilt() bool {
	return s.rebuilt
}

// Path returns the absolute path to the database file.
func (s *Store) Path() string {
	return s.path
}

// Close closes the underlying database connection.
func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

// DB exposes the underlying connection for tests and future schema work.
func (s *Store) DB() *sql.DB {
	return s.db
}

// ProbeFTS5 verifies FTS5 support in the given database connection.
func ProbeFTS5(db *sql.DB) error {
	return probeFTS5(db)
}

func probeFTS5(db *sql.DB) error {
	if _, err := db.Exec(`CREATE VIRTUAL TABLE IF NOT EXISTS _fts_probe USING fts5(x)`); err != nil {
		return fmt.Errorf("%w: %v", ErrFTS5Unavailable, err)
	}
	if _, err := db.Exec(`DROP TABLE IF EXISTS _fts_probe`); err != nil {
		return fmt.Errorf("fts5 probe cleanup: %w", err)
	}
	return nil
}

// Exists reports whether the cache database file exists at repoRoot.
func Exists(repoRoot string) bool {
	path := filepath.Join(repoRoot, CacheDBName)
	_, err := os.Stat(path)
	return err == nil
}

// CachePaths returns the cache database path and SQLite WAL sidecar paths at repoRoot.
func CachePaths(repoRoot string) []string {
	dbPath := filepath.Join(repoRoot, CacheDBName)
	return []string{
		dbPath,
		dbPath + "-wal",
		dbPath + "-shm",
	}
}

// RemoveCache deletes .lcn_cache.db and SQLite WAL sidecars at repoRoot.
// Missing files are ignored. Returns paths removed (for logging).
func RemoveCache(repoRoot string) (removed []string, err error) {
	for _, path := range CachePaths(repoRoot) {
		if err := os.Remove(path); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return removed, fmt.Errorf("remove %s: %w", path, err)
		}
		removed = append(removed, path)
	}
	return removed, nil
}

func (s *Store) withBusyRetry(op func() error) error {
	var err error
	for attempt := 0; attempt < busyRetryAttempts; attempt++ {
		err = op()
		if err == nil || !IsBusy(err) {
			return err
		}
		time.Sleep(busyRetryDelay)
	}
	return wrapBusy(err)
}

// UpsertFile atomically replaces symbols, call sites, and imports for a file and updates file metadata.
// One transaction per file: DELETE existing rows → INSERT symbols → INSERT call sites → INSERT imports → upsert files row.
func (s *Store) UpsertFile(meta FileMeta, symbols []SymbolRecord, callSites []CallSiteRecord, imports []FileImport) error {
	return s.withBusyRetry(func() error {
		return s.upsertFileOnce(meta, symbols, callSites, imports)
	})
}

func (s *Store) upsertFileOnce(meta FileMeta, symbols []SymbolRecord, callSites []CallSiteRecord, imports []FileImport) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin upsert transaction: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM symbols WHERE file_path = ?`, meta.Path); err != nil {
		return fmt.Errorf("delete symbols for %s: %w", meta.Path, err)
	}
	if _, err := tx.Exec(`DELETE FROM call_sites WHERE file_path = ?`, meta.Path); err != nil {
		return fmt.Errorf("delete call sites for %s: %w", meta.Path, err)
	}
	if _, err := tx.Exec(`DELETE FROM file_imports WHERE file_path = ?`, meta.Path); err != nil {
		return fmt.Errorf("delete file imports for %s: %w", meta.Path, err)
	}

	fileClass := ClassifyFilePath(meta.Path)

	stmt, err := tx.Prepare(`
		INSERT INTO symbols (name, file_path, kind, scope, start_line, end_line, start_byte, end_byte,
			ordinal, signature, doc_comment, name_tokens, file_class)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return fmt.Errorf("prepare symbol insert: %w", err)
	}
	defer stmt.Close()

	symbols = AssignOrdinals(append([]SymbolRecord(nil), symbols...))
	for i := range symbols {
		symbols[i].FilePath = meta.Path
		if symbols[i].NameTokens == "" {
			symbols[i].NameTokens = NameTokensFor(symbols[i].Name, symbols[i].Scope)
		}
		symbols[i].FileClass = fileClass
	}
	for _, sym := range symbols {
		ordinal := sym.Ordinal
		if ordinal <= 0 {
			ordinal = 1
		}
		startByte, endByte := symbolByteColumns(sym)
		if _, err := stmt.Exec(
			sym.Name, meta.Path, sym.Kind, sym.Scope, sym.StartLine, sym.EndLine,
			startByte, endByte, ordinal, sym.Signature, sym.DocComment, sym.NameTokens, fileClass,
		); err != nil {
			return fmt.Errorf("insert symbol %q in %s: %w", sym.Name, meta.Path, err)
		}
	}

	callStmt, err := tx.Prepare(`
		INSERT INTO call_sites (callee_name, file_path, line, col, enclosing_name, enclosing_kind, enclosing_scope,
			qualifier, enclosing_symbol_id, file_class)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return fmt.Errorf("prepare call site insert: %w", err)
	}
	defer callStmt.Close()

	for _, call := range callSites {
		enclosingName, enclosingKind, enclosingScope := call.EnclosingName, call.EnclosingKind, call.EnclosingScope
		enclosingID := call.EnclosingSymbolID
		if enclosingName == "" && enclosingID == "" {
			if enc := ResolveEnclosingSymbolRecord(symbols, call.Line); enc != nil {
				enclosingName, enclosingKind, enclosingScope = enc.Name, enc.Kind, enc.Scope
				enclosingID = FormatSymbolID(*enc)
			}
		} else if enclosingID == "" {
			if enc := ResolveEnclosingSymbolRecord(symbols, call.Line); enc != nil {
				enclosingID = FormatSymbolID(*enc)
				if enclosingName == "" {
					enclosingName, enclosingKind, enclosingScope = enc.Name, enc.Kind, enc.Scope
				}
			}
		}
		qualifier := call.Qualifier
		if _, err := callStmt.Exec(
			call.CalleeName, meta.Path, call.Line, call.Col,
			enclosingName, enclosingKind, enclosingScope,
			qualifier, enclosingID, fileClass,
		); err != nil {
			return fmt.Errorf("insert call site %q in %s:%d: %w", call.CalleeName, meta.Path, call.Line, err)
		}
	}

	if len(imports) > 0 {
		impStmt, err := tx.Prepare(`
			INSERT INTO file_imports (file_path, local_name, import_path) VALUES (?, ?, ?)
		`)
		if err != nil {
			return fmt.Errorf("prepare file import insert: %w", err)
		}
		defer impStmt.Close()
		for _, imp := range imports {
			local := imp.LocalName
			path := imp.ImportPath
			if local == "" || path == "" {
				continue
			}
			if _, err := impStmt.Exec(meta.Path, local, path); err != nil {
				return fmt.Errorf("insert file import %q in %s: %w", local, meta.Path, err)
			}
		}
	}

	if _, err := tx.Exec(`
		INSERT INTO files (path, mtime_ns, size) VALUES (?, ?, ?)
		ON CONFLICT(path) DO UPDATE SET mtime_ns = excluded.mtime_ns, size = excluded.size
	`, meta.Path, meta.MtimeNs, meta.Size); err != nil {
		return fmt.Errorf("upsert file row for %s: %w", meta.Path, err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit upsert for %s: %w", meta.Path, err)
	}
	return nil
}

// RemoveFile deletes all symbols and the files row for a path no longer on disk.
func (s *Store) RemoveFile(path string) error {
	return s.withBusyRetry(func() error {
		return s.removeFileOnce(path)
	})
}

func (s *Store) removeFileOnce(path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin remove transaction: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM symbols WHERE file_path = ?`, path); err != nil {
		return fmt.Errorf("delete symbols for %s: %w", path, err)
	}
	if _, err := tx.Exec(`DELETE FROM call_sites WHERE file_path = ?`, path); err != nil {
		return fmt.Errorf("delete call sites for %s: %w", path, err)
	}
	if _, err := tx.Exec(`DELETE FROM file_imports WHERE file_path = ?`, path); err != nil {
		return fmt.Errorf("delete file imports for %s: %w", path, err)
	}
	if _, err := tx.Exec(`DELETE FROM files WHERE path = ?`, path); err != nil {
		return fmt.Errorf("delete file row for %s: %w", path, err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit remove for %s: %w", path, err)
	}
	return nil
}

// GetFileMeta returns indexed metadata for path, or false if not indexed.
func (s *Store) GetFileMeta(path string) (FileMeta, bool, error) {
	var meta FileMeta
	meta.Path = path
	err := s.db.QueryRow(`SELECT mtime_ns, size FROM files WHERE path = ?`, path).Scan(&meta.MtimeNs, &meta.Size)
	if err == sql.ErrNoRows {
		return FileMeta{}, false, nil
	}
	if err != nil {
		return FileMeta{}, false, fmt.Errorf("get file meta for %s: %w", path, err)
	}
	return meta, true, nil
}

// IsStale reports whether path needs reindexing compared to current filesystem metadata.
func (s *Store) IsStale(path string, mtimeNs, size int64) (bool, error) {
	meta, ok, err := s.GetFileMeta(path)
	if err != nil {
		return false, err
	}
	if !ok {
		return true, nil
	}
	return meta.MtimeNs != mtimeNs || meta.Size != size, nil
}

// ListFiles returns all indexed file metadata.
func (s *Store) ListFiles() ([]FileMeta, error) {
	rows, err := s.db.Query(`SELECT path, mtime_ns, size FROM files ORDER BY path`)
	if err != nil {
		return nil, fmt.Errorf("list files: %w", err)
	}
	defer rows.Close()

	var files []FileMeta
	for rows.Next() {
		var meta FileMeta
		if err := rows.Scan(&meta.Path, &meta.MtimeNs, &meta.Size); err != nil {
			return nil, fmt.Errorf("scan file row: %w", err)
		}
		files = append(files, meta)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate files: %w", err)
	}
	return files, nil
}

// SetMeta stores a key/value pair in the meta table.
func (s *Store) SetMeta(key, value string) error {
	return s.withBusyRetry(func() error {
		_, err := s.db.Exec(`
			INSERT INTO meta (key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value
		`, key, value)
		if err != nil {
			return fmt.Errorf("set meta %q: %w", key, err)
		}
		return nil
	})
}

// GetMeta returns the value for key, or false if absent.
func (s *Store) GetMeta(key string) (string, bool, error) {
	var value string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&value)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("get meta %q: %w", key, err)
	}
	return value, true, nil
}

// FileCount returns the number of indexed files.
func (s *Store) FileCount() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM files`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count files: %w", err)
	}
	return n, nil
}

// SymbolCount returns the number of indexed symbols.
func (s *Store) SymbolCount() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM symbols`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count symbols: %w", err)
	}
	return n, nil
}

// CallSiteCount returns the number of indexed call sites.
func (s *Store) CallSiteCount() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM call_sites`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count call sites: %w", err)
	}
	return n, nil
}

// FindCallers returns call sites that invoke the given callee name (exact, case-sensitive).
// dir, when non-empty, limits results to file_path values with that repo-relative prefix.
func (s *Store) FindCallers(name string, dir string, limit int) ([]CallerHit, error) {
	return s.FindCallersWithOptions(FindCallersOptions{Name: name, Dir: dir, Limit: limit})
}

// FindCallersWithOptions returns ranked call sites for a callee, optionally filtering tests
// and scoring hits against a target symbol via qualifier + file_imports.
func (s *Store) FindCallersWithOptions(opts FindCallersOptions) ([]CallerHit, error) {
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		return nil, nil
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 20
	}

	dir := strings.Trim(strings.TrimSpace(opts.Dir), "/")
	includeTests := opts.IncludeTests || IsTestDirectory(dir)

	var (
		query string
		args  []any
	)
	classFilter := ""
	if !includeTests {
		classFilter = " AND file_class = 0"
	}

	if dir == "" {
		query = `
			SELECT callee_name, file_path, line, col, qualifier,
				enclosing_name, enclosing_kind, enclosing_scope, enclosing_symbol_id, file_class
			FROM call_sites
			WHERE callee_name = ?` + classFilter + `
			ORDER BY file_path, line, col
		`
		args = []any{name}
	} else {
		prefix := dir + "/"
		query = `
			SELECT callee_name, file_path, line, col, qualifier,
				enclosing_name, enclosing_kind, enclosing_scope, enclosing_symbol_id, file_class
			FROM call_sites
			WHERE callee_name = ? AND (file_path = ? OR file_path LIKE ? ESCAPE '\')` + classFilter + `
			ORDER BY file_path, line, col
		`
		args = []any{name, dir, escapeLike(prefix) + "%"}
	}

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("find callers for %q: %w", name, err)
	}
	defer rows.Close()

	var hits []CallerHit
	for rows.Next() {
		var hit CallerHit
		if err := rows.Scan(
			&hit.CalleeName, &hit.FilePath, &hit.Line, &hit.Col, &hit.Qualifier,
			&hit.EnclosingSymbol, &hit.EnclosingKind, &hit.EnclosingScope, &hit.EnclosingSymbolID, &hit.FileClass,
		); err != nil {
			return nil, fmt.Errorf("scan caller hit: %w", err)
		}
		hits = append(hits, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate caller hits: %w", err)
	}

	// Zero-surprise fallback: retry with tests when production-only returned nothing.
	if !includeTests && len(hits) == 0 {
		opts.IncludeTests = true
		return s.FindCallersWithOptions(opts)
	}

	for i := range hits {
		if hits[i].EnclosingSymbolID != "" || hits[i].EnclosingSymbol == "" {
			continue
		}
		id, err := s.resolveEnclosingSymbolID(
			hits[i].FilePath, hits[i].EnclosingSymbol, hits[i].EnclosingKind, hits[i].EnclosingScope, hits[i].Line,
		)
		if err != nil {
			return nil, err
		}
		hits[i].EnclosingSymbolID = id
	}

	if opts.Target != nil {
		importsByFile, err := s.listFileImportsForHits(hits)
		if err != nil {
			return nil, err
		}
		for i := range hits {
			hits[i].Confidence = scoreCallerHit(hits[i], *opts.Target, importsByFile[hits[i].FilePath])
		}
		sort.SliceStable(hits, func(i, j int) bool {
			if hits[i].Confidence != hits[j].Confidence {
				return hits[i].Confidence > hits[j].Confidence
			}
			if hits[i].FileClass != hits[j].FileClass {
				return hits[i].FileClass < hits[j].FileClass
			}
			if hits[i].FilePath != hits[j].FilePath {
				return hits[i].FilePath < hits[j].FilePath
			}
			return hits[i].Line < hits[j].Line
		})
	}

	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

func (s *Store) resolveEnclosingSymbolID(filePath, name, kind, scope string, line int) (string, error) {
	var rec SymbolRecord
	err := s.db.QueryRow(`
		SELECT name, file_path, kind, scope, start_line, end_line, ordinal, signature, doc_comment
		FROM symbols
		WHERE file_path = ? AND name = ? AND kind = ? AND COALESCE(scope, '') = ?
			AND start_line <= ? AND end_line >= ?
		ORDER BY (end_line - start_line) ASC
		LIMIT 1
	`, filePath, name, kind, scope, line, line).Scan(
		&rec.Name, &rec.FilePath, &rec.Kind, &rec.Scope, &rec.StartLine, &rec.EndLine,
		&rec.Ordinal, &rec.Signature, &rec.DocComment,
	)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("resolve enclosing symbol id: %w", err)
	}
	return FormatSymbolID(rec), nil
}

func (s *Store) listFileImportsForHits(hits []CallerHit) (map[string][]FileImport, error) {
	out := make(map[string][]FileImport)
	seen := make(map[string]struct{})
	for _, h := range hits {
		if _, ok := seen[h.FilePath]; ok {
			continue
		}
		seen[h.FilePath] = struct{}{}
		imps, err := s.ListFileImports(h.FilePath)
		if err != nil {
			return nil, err
		}
		out[h.FilePath] = imps
	}
	return out, nil
}

// ListFileImports returns import bindings for a file.
func (s *Store) ListFileImports(filePath string) ([]FileImport, error) {
	rows, err := s.db.Query(`
		SELECT file_path, local_name, import_path
		FROM file_imports
		WHERE file_path = ?
		ORDER BY local_name, import_path
	`, filePath)
	if err != nil {
		return nil, fmt.Errorf("list file imports for %s: %w", filePath, err)
	}
	defer rows.Close()

	var imports []FileImport
	for rows.Next() {
		var imp FileImport
		if err := rows.Scan(&imp.FilePath, &imp.LocalName, &imp.ImportPath); err != nil {
			return nil, fmt.Errorf("scan file import: %w", err)
		}
		imports = append(imports, imp)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate file imports: %w", err)
	}
	return imports, nil
}

func scoreCallerHit(hit CallerHit, target SymbolRecord, imports []FileImport) int {
	targetDir := filepath.ToSlash(filepath.Dir(target.FilePath))
	hitDir := filepath.ToSlash(filepath.Dir(hit.FilePath))
	targetPkg := filepath.Base(targetDir)

	qual := hit.Qualifier
	if qual == "" {
		if hitDir == targetDir {
			return 3
		}
		return 1
	}
	if qual == "this" || qual == "self" {
		if hit.FilePath == target.FilePath {
			return 3
		}
		return 1
	}
	for _, imp := range imports {
		if imp.LocalName == qual && importResolvesTo(imp.ImportPath, targetDir, targetPkg) {
			return 3
		}
	}
	if qual == targetPkg || (target.Scope != "" && qual == target.Scope) {
		return 2
	}
	return 1
}

func importResolvesTo(importPath, targetDir, targetPkg string) bool {
	p := filepath.ToSlash(strings.Trim(importPath, `"'`))
	if p == "" {
		return false
	}
	base := filepath.Base(p)
	if base == targetPkg {
		return true
	}
	td := strings.Trim(targetDir, "/")
	if td == base || strings.HasSuffix(td, "/"+base) {
		return true
	}
	// Relative imports like ./billing or ../billing
	if strings.HasPrefix(p, ".") {
		return base == targetPkg
	}
	return false
}

// ListOutgoingCallsInRange returns call sites in filePath whose line is within [startLine, endLine].
func (s *Store) ListOutgoingCallsInRange(filePath string, startLine, endLine int) ([]OutgoingCallEntry, error) {
	if filePath == "" || startLine <= 0 || endLine < startLine {
		return nil, nil
	}

	rows, err := s.db.Query(`
		SELECT callee_name, file_path, line, MIN(enclosing_symbol_id)
		FROM call_sites
		WHERE file_path = ? AND line BETWEEN ? AND ?
		GROUP BY callee_name, file_path, line
		ORDER BY line, callee_name
	`, filePath, startLine, endLine)
	if err != nil {
		return nil, fmt.Errorf("list outgoing calls in range: %w", err)
	}
	defer rows.Close()

	var calls []OutgoingCallEntry
	for rows.Next() {
		var entry OutgoingCallEntry
		if err := rows.Scan(&entry.CalleeName, &entry.FilePath, &entry.Line, &entry.EnclosingSymbolID); err != nil {
			return nil, fmt.Errorf("scan outgoing call in range: %w", err)
		}
		calls = append(calls, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate outgoing calls in range: %w", err)
	}
	if calls == nil {
		calls = []OutgoingCallEntry{}
	}
	return calls, nil
}

// MapDirectory returns symbol definitions and outgoing calls under a repo-relative directory prefix.
func (s *Store) MapDirectory(dir string, defLimit, callLimit int) (DirectoryMap, error) {
	dir = strings.Trim(strings.TrimSpace(dir), "/")
	if dir == "" {
		return DirectoryMap{}, fmt.Errorf("dir is required")
	}
	if defLimit <= 0 {
		defLimit = 50
	}
	if callLimit <= 0 {
		callLimit = 50
	}

	where, args := dirPrefixWhere(dir)

	definitions, err := s.mapDirectoryDefinitions(where, args, defLimit)
	if err != nil {
		return DirectoryMap{}, err
	}
	defCount, err := s.countDirRows("symbols", where, args)
	if err != nil {
		return DirectoryMap{}, err
	}

	outgoing, err := s.mapDirectoryOutgoingCalls(where, args, callLimit)
	if err != nil {
		return DirectoryMap{}, err
	}
	callCount, err := s.countDirDistinctCallSites(where, args)
	if err != nil {
		return DirectoryMap{}, err
	}

	if definitions == nil {
		definitions = []OutlineEntry{}
	}
	if outgoing == nil {
		outgoing = []OutgoingCallEntry{}
	}

	return DirectoryMap{
		Dir:               dir,
		Definitions:       definitions,
		OutgoingCalls:     outgoing,
		DefinitionCount:   defCount,
		OutgoingCallCount: callCount,
	}, nil
}

func dirPrefixWhere(dir string) (string, []any) {
	prefix := dir + "/"
	return `(file_path = ? OR file_path LIKE ? ESCAPE '\')`, []any{dir, escapeLike(prefix) + "%"}
}

func (s *Store) mapDirectoryDefinitions(where string, args []any, limit int) ([]OutlineEntry, error) {
	sql := fmt.Sprintf(`
		SELECT name, file_path, kind, scope, start_line, end_line, ordinal, signature, doc_comment
		FROM symbols
		WHERE %s
		ORDER BY file_path, start_line
		LIMIT ?
	`, where)
	queryArgs := append(append([]any{}, args...), limit)

	rows, err := s.db.Query(sql, queryArgs...)
	if err != nil {
		return nil, fmt.Errorf("map directory definitions: %w", err)
	}
	defer rows.Close()

	var entries []OutlineEntry
	for rows.Next() {
		var rec SymbolRecord
		if err := rows.Scan(
			&rec.Name, &rec.FilePath, &rec.Kind, &rec.Scope, &rec.StartLine, &rec.EndLine,
			&rec.Ordinal, &rec.Signature, &rec.DocComment,
		); err != nil {
			return nil, fmt.Errorf("scan map definition: %w", err)
		}
		entries = append(entries, OutlineEntryFromRecord(rec))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate map definitions: %w", err)
	}
	return entries, nil
}

func (s *Store) mapDirectoryOutgoingCalls(where string, args []any, limit int) ([]OutgoingCallEntry, error) {
	sql := fmt.Sprintf(`
		SELECT callee_name, file_path, line, MIN(enclosing_symbol_id)
		FROM call_sites
		WHERE %s
		GROUP BY callee_name, file_path, line
		ORDER BY file_path, line
		LIMIT ?
	`, where)
	queryArgs := append(append([]any{}, args...), limit)

	rows, err := s.db.Query(sql, queryArgs...)
	if err != nil {
		return nil, fmt.Errorf("map directory outgoing calls: %w", err)
	}
	defer rows.Close()

	var calls []OutgoingCallEntry
	for rows.Next() {
		var entry OutgoingCallEntry
		if err := rows.Scan(&entry.CalleeName, &entry.FilePath, &entry.Line, &entry.EnclosingSymbolID); err != nil {
			return nil, fmt.Errorf("scan map outgoing call: %w", err)
		}
		calls = append(calls, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate map outgoing calls: %w", err)
	}
	return calls, nil
}

func (s *Store) countDirRows(table, where string, args []any) (int, error) {
	sql := fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE %s`, table, where)
	var n int
	if err := s.db.QueryRow(sql, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count %s rows: %w", table, err)
	}
	return n, nil
}

func (s *Store) countDirDistinctCallSites(where string, args []any) (int, error) {
	sql := fmt.Sprintf(`
		SELECT COUNT(*) FROM (
			SELECT DISTINCT callee_name, file_path, line
			FROM call_sites
			WHERE %s
		)
	`, where)
	var n int
	if err := s.db.QueryRow(sql, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count distinct call sites: %w", err)
	}
	return n, nil
}

// InsertCallSite inserts a single call site row without resolving enclosing symbols. For tests only.
func (s *Store) InsertCallSite(rec CallSiteRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	fileClass := rec.FileClass
	if fileClass == 0 {
		fileClass = ClassifyFilePath(rec.FilePath)
	}
	_, err := s.db.Exec(`
		INSERT INTO call_sites (callee_name, file_path, line, col, enclosing_name, enclosing_kind, enclosing_scope,
			qualifier, enclosing_symbol_id, file_class)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, rec.CalleeName, rec.FilePath, rec.Line, rec.Col, rec.EnclosingName, rec.EnclosingKind, rec.EnclosingScope,
		rec.Qualifier, rec.EnclosingSymbolID, fileClass)
	if err != nil {
		return fmt.Errorf("insert call site %q in %s:%d: %w", rec.CalleeName, rec.FilePath, rec.Line, err)
	}
	return nil
}

// LookupUniqueSymbolByName returns the symbol with the given name when exactly one exists.
func (s *Store) LookupUniqueSymbolByName(name string) (SymbolRecord, bool, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return SymbolRecord{}, false, nil
	}
	rows, err := s.db.Query(`
		SELECT `+symbolSelectCols+`
		FROM symbols
		WHERE name = ?
		ORDER BY file_path, start_line
	`, name)
	if err != nil {
		return SymbolRecord{}, false, fmt.Errorf("lookup symbol by name: %w", err)
	}
	defer rows.Close()

	var matches []SymbolRecord
	for rows.Next() {
		rec, err := scanSymbolRow(rows)
		if err != nil {
			return SymbolRecord{}, false, err
		}
		matches = append(matches, rec)
	}
	if err := rows.Err(); err != nil {
		return SymbolRecord{}, false, err
	}
	if len(matches) != 1 {
		return SymbolRecord{}, false, nil
	}
	return matches[0], true, nil
}

// Search queries FTS5 and returns ranked hits joined with line-range metadata.
func (s *Store) Search(query string, limit int) ([]SearchHit, error) {
	return s.SearchWithOptions(query, limit, SearchOptions{})
}

// SearchWithOptions queries FTS5 with optional match mode and LIKE fallback,
// or performs exact/contains symbol name lookup when NameMatch is set.
func (s *Store) SearchWithOptions(query string, limit int, opts SearchOptions) ([]SearchHit, error) {
	if limit <= 0 {
		limit = 10
	}

	includeTests := opts.IncludeTests || IsTestDirectory(opts.Dir)

	nameMatch, err := parseNameMatch(opts.NameMatch)
	if err != nil {
		return nil, err
	}
	if nameMatch != "" {
		hits, err := s.searchByName(query, limit, nameMatch, includeTests)
		if err != nil {
			return nil, err
		}
		if !includeTests && len(hits) == 0 {
			hits, err = s.searchByName(query, limit, nameMatch, true)
			if err != nil {
				return nil, err
			}
		}
		annotateMatchedIn(query, hits)
		return hits, nil
	}

	matchMode := normalizeMatchMode(opts.MatchMode)
	ftsQuery := BuildFTSQuery(query, matchMode)
	hits, err := s.searchFTS(ftsQuery, limit, includeTests)
	if err != nil || len(hits) == 0 {
		fallback, fbErr := s.searchLikeFallback(query, limit, matchMode, includeTests)
		if fbErr != nil {
			return nil, fbErr
		}
		if err != nil && len(fallback) == 0 {
			return nil, err
		}
		hits = fallback
	}
	if !includeTests && len(hits) == 0 {
		hits, err = s.searchFTS(ftsQuery, limit, true)
		if err != nil || len(hits) == 0 {
			fallback, fbErr := s.searchLikeFallback(query, limit, matchMode, true)
			if fbErr != nil {
				return nil, fbErr
			}
			if err != nil && len(fallback) == 0 {
				return nil, err
			}
			hits = fallback
		}
	}
	annotateMatchedIn(query, hits)
	return hits, nil
}

func normalizeMatchMode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), "or") {
		return "or"
	}
	return "and"
}

func parseNameMatch(mode string) (string, error) {
	trimmed := strings.TrimSpace(mode)
	if trimmed == "" {
		return "", nil
	}
	switch strings.ToLower(trimmed) {
	case "exact", "contains":
		return strings.ToLower(trimmed), nil
	default:
		return "", fmt.Errorf("invalid name_match %q: want exact or contains", mode)
	}
}

func (s *Store) searchByName(query string, limit int, mode string, includeTests bool) ([]SearchHit, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}

	classFilter := ""
	if !includeTests {
		classFilter = " AND file_class = 0"
	}

	var sql string
	var args []any
	if mode == "exact" {
		sql = `
			SELECT file_path, name, kind, start_line, end_line, scope, ordinal, signature
			FROM symbols
			WHERE name = ?` + classFilter + `
			ORDER BY file_class ASC, file_path, start_line
			LIMIT ?
		`
		args = []any{query, limit}
	} else {
		pattern := "%" + escapeLike(query) + "%"
		sql = `
			SELECT file_path, name, kind, start_line, end_line, scope, ordinal, signature
			FROM symbols
			WHERE name LIKE ? ESCAPE '\'` + classFilter + `
			ORDER BY file_class ASC, file_path, start_line
			LIMIT ?
		`
		args = []any{pattern, limit}
	}

	rows, err := s.db.Query(sql, args...)
	if err != nil {
		return nil, fmt.Errorf("name search: %w", err)
	}
	defer rows.Close()
	return scanSearchHits(rows)
}

func (s *Store) searchFTS(ftsQuery string, limit int, includeTests bool) ([]SearchHit, error) {
	classFilter := ""
	if !includeTests {
		classFilter = " AND s.file_class = 0"
	}
	// bm25 weights: name, name_tokens, scope, signature, doc_comment, file_path, kind
	rows, err := s.db.Query(`
		SELECT s.file_path, s.name, s.kind, s.start_line, s.end_line, s.scope, s.ordinal, s.signature
		FROM symbols_fts f
		JOIN symbols s ON f.rowid = s.id
		WHERE symbols_fts MATCH ?`+classFilter+`
		ORDER BY (bm25(symbols_fts, 10.0, 5.0, 2.5, 1.5, 1.0, 1.5, 0.5) + (s.file_class * 2.5)) ASC,
			s.file_path ASC, s.start_line ASC
		LIMIT ?
	`, ftsQuery, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanSearchHits(rows)
}

func (s *Store) searchLikeFallback(query string, limit int, matchMode string, includeTests bool) ([]SearchHit, error) {
	tokens := strings.Fields(strings.TrimSpace(query))
	if len(tokens) == 0 {
		return nil, nil
	}

	tokenClauses := make([]string, 0, len(tokens))
	args := make([]any, 0, len(tokens)*6)
	for _, tok := range tokens {
		pattern := "%" + escapeLike(tok) + "%"
		tokenClauses = append(tokenClauses,
			"(name LIKE ? ESCAPE '\\' OR name_tokens LIKE ? ESCAPE '\\' OR file_path LIKE ? ESCAPE '\\' OR scope LIKE ? ESCAPE '\\' OR signature LIKE ? ESCAPE '\\' OR doc_comment LIKE ? ESCAPE '\\')")
		args = append(args, pattern, pattern, pattern, pattern, pattern, pattern)
	}

	joiner := " AND "
	if matchMode == "or" {
		joiner = " OR "
	}

	classFilter := ""
	if !includeTests {
		classFilter = " AND file_class = 0"
	}

	sql := fmt.Sprintf(`
		SELECT file_path, name, kind, start_line, end_line, scope, ordinal, signature
		FROM symbols
		WHERE (%s)%s
		ORDER BY file_class ASC, file_path, start_line
		LIMIT ?
	`, strings.Join(tokenClauses, joiner), classFilter)
	args = append(args, limit)

	rows, err := s.db.Query(sql, args...)
	if err != nil {
		return nil, fmt.Errorf("like search: %w", err)
	}
	defer rows.Close()
	return scanSearchHits(rows)
}

func scanSearchHits(rows *sql.Rows) ([]SearchHit, error) {
	var hits []SearchHit
	for rows.Next() {
		var h SearchHit
		var ordinal int
		if err := rows.Scan(&h.FilePath, &h.Symbol, &h.Kind, &h.StartLine, &h.EndLine, &h.Scope, &ordinal, &h.Signature); err != nil {
			return nil, fmt.Errorf("scan search hit: %w", err)
		}
		h.SymbolID = FormatSymbolID(SymbolRecord{
			FilePath:  h.FilePath,
			Kind:      h.Kind,
			Name:      h.Symbol,
			Scope:     h.Scope,
			StartLine: h.StartLine,
			Ordinal:   ordinal,
			Signature: h.Signature,
		})
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate search hits: %w", err)
	}
	return hits, nil
}

const symbolSelectCols = `name, file_path, kind, scope, start_line, end_line, start_byte, end_byte, ordinal, signature, doc_comment`

func scanSymbolRow(scanner interface {
	Scan(dest ...any) error
}) (SymbolRecord, error) {
	var rec SymbolRecord
	var startByte, endByte sql.NullInt64
	if err := scanner.Scan(
		&rec.Name, &rec.FilePath, &rec.Kind, &rec.Scope, &rec.StartLine, &rec.EndLine,
		&startByte, &endByte, &rec.Ordinal, &rec.Signature, &rec.DocComment,
	); err != nil {
		return SymbolRecord{}, err
	}
	rec.StartByte = nullByteToInt(startByte)
	rec.EndByte = nullByteToInt(endByte)
	if rec.Ordinal <= 0 {
		rec.Ordinal = 1
	}
	return rec, nil
}

// GetSymbolByID looks up a symbol by its stable symbol_id string.
// Resolution cascade:
//  1. When a legacy #start_line hint is present: nearest (file_path, name) match
//  2. Exact match on (file_path, kind, scope, name, ordinal)
//  3. Scope-agnostic match on (file_path, kind, name) when unique in the file
func (s *Store) GetSymbolByID(id string) (SymbolRecord, error) {
	key, err := ParseSymbolID(id)
	if err != nil {
		return SymbolRecord{}, err
	}
	ordinal := key.Ordinal
	if ordinal <= 0 {
		ordinal = 1
	}

	// 1. Legacy start_line fuzzy match first so shifted lines recover after edits.
	if key.StartLine > 0 {
		rec, err := s.getSymbolLegacyLine(key.FilePath, key.Kind, key.Name, key.StartLine)
		if err == nil {
			return rec, nil
		}
		if !errors.Is(err, ErrSymbolNotFound) {
			return SymbolRecord{}, err
		}
	}

	// 2. Exact structural match.
	rec, err := s.getSymbolExact(key.FilePath, key.Kind, key.Scope, key.Name, ordinal)
	if err == nil {
		return rec, nil
	}
	if !errors.Is(err, ErrSymbolNotFound) {
		return SymbolRecord{}, err
	}

	// 3. Scope-agnostic unique match in file.
	rec, err = s.getSymbolScopeAgnostic(key.FilePath, key.Kind, key.Name)
	if err == nil {
		return rec, nil
	}
	if !errors.Is(err, ErrSymbolNotFound) {
		return SymbolRecord{}, err
	}

	return SymbolRecord{}, fmt.Errorf("%w: %s", ErrSymbolNotFound, id)
}

func (s *Store) getSymbolExact(filePath, kind, scope, name string, ordinal int) (SymbolRecord, error) {
	row := s.db.QueryRow(`
		SELECT `+symbolSelectCols+`
		FROM symbols
		WHERE file_path = ? AND kind = ? AND COALESCE(scope, '') = ? AND name = ? AND ordinal = ?
	`, filePath, kind, scope, name, ordinal)
	rec, err := scanSymbolRow(row)
	if err == sql.ErrNoRows {
		return SymbolRecord{}, ErrSymbolNotFound
	}
	if err != nil {
		return SymbolRecord{}, fmt.Errorf("get symbol exact: %w", err)
	}
	return rec, nil
}

func (s *Store) getSymbolScopeAgnostic(filePath, kind, name string) (SymbolRecord, error) {
	rows, err := s.db.Query(`
		SELECT `+symbolSelectCols+`
		FROM symbols
		WHERE file_path = ? AND kind = ? AND name = ?
		ORDER BY start_line
	`, filePath, kind, name)
	if err != nil {
		return SymbolRecord{}, fmt.Errorf("get symbol scope-agnostic: %w", err)
	}
	defer rows.Close()

	var matches []SymbolRecord
	for rows.Next() {
		rec, err := scanSymbolRow(rows)
		if err != nil {
			return SymbolRecord{}, fmt.Errorf("scan symbol: %w", err)
		}
		matches = append(matches, rec)
	}
	if err := rows.Err(); err != nil {
		return SymbolRecord{}, err
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	return SymbolRecord{}, ErrSymbolNotFound
}

func (s *Store) getSymbolLegacyLine(filePath, kind, name string, startLine int) (SymbolRecord, error) {
	rows, err := s.db.Query(`
		SELECT `+symbolSelectCols+`
		FROM symbols
		WHERE file_path = ? AND name = ?
		ORDER BY start_line
	`, filePath, name)
	if err != nil {
		return SymbolRecord{}, fmt.Errorf("get symbol legacy: %w", err)
	}
	defer rows.Close()

	var matches []SymbolRecord
	for rows.Next() {
		rec, err := scanSymbolRow(rows)
		if err != nil {
			return SymbolRecord{}, fmt.Errorf("scan symbol: %w", err)
		}
		matches = append(matches, rec)
	}
	if err := rows.Err(); err != nil {
		return SymbolRecord{}, err
	}
	if len(matches) == 0 {
		return SymbolRecord{}, ErrSymbolNotFound
	}
	if len(matches) == 1 {
		return matches[0], nil
	}

	// Prefer matching kind; tolerate function vs method across indexers.
	var preferred []SymbolRecord
	for _, m := range matches {
		if m.Kind == kind || kindsCompatible(m.Kind, kind) {
			preferred = append(preferred, m)
		}
	}
	if len(preferred) == 0 {
		preferred = matches
	}
	if len(preferred) == 1 {
		return preferred[0], nil
	}

	best := preferred[0]
	bestDist := absInt(best.StartLine - startLine)
	for _, m := range preferred[1:] {
		dist := absInt(m.StartLine - startLine)
		if dist < bestDist {
			best = m
			bestDist = dist
		}
	}
	return best, nil
}

func kindsCompatible(a, b string) bool {
	if a == b {
		return true
	}
	pair := a + "/" + b
	switch pair {
	case "function/method", "method/function", "func/function", "function/func",
		"method/func", "func/method":
		return true
	default:
		return false
	}
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// ListSymbolsByFile returns all symbols in filePath ordered by start_line.
func (s *Store) ListSymbolsByFile(filePath string) ([]SymbolRecord, error) {
	rows, err := s.db.Query(`
		SELECT `+symbolSelectCols+`
		FROM symbols
		WHERE file_path = ?
		ORDER BY start_line
	`, filePath)
	if err != nil {
		return nil, fmt.Errorf("list symbols for %s: %w", filePath, err)
	}
	defer rows.Close()

	var symbols []SymbolRecord
	for rows.Next() {
		rec, err := scanSymbolRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan symbol row: %w", err)
		}
		symbols = append(symbols, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate symbols for %s: %w", filePath, err)
	}
	return symbols, nil
}

// SanitizeFTSQuery wraps each whitespace-separated token in double quotes for FTS5 MATCH.
// Compound identifiers also get a sub-token OR boost via BuildFTSQuery.
// matchMode is "and" (implicit AND) or "or" (OR between tokens).
func SanitizeFTSQuery(query string, matchMode string) string {
	return BuildFTSQuery(query, matchMode)
}

func annotateMatchedIn(query string, hits []SearchHit) {
	tokens := queryTokens(query)
	for i := range hits {
		hits[i].MatchedIn = inferMatchedIn(tokens, hits[i])
	}
}

func queryTokens(query string) []string {
	return strings.Fields(strings.TrimSpace(query))
}

func inferMatchedIn(tokens []string, hit SearchHit) string {
	if len(tokens) == 0 {
		return "symbol"
	}
	checks := []struct {
		field string
		name  string
	}{
		{hit.Symbol, "symbol"},
		{hit.FilePath, "path"},
		{hit.Kind, "kind"},
		{hit.Scope, "scope"},
	}
	for _, check := range checks {
		fieldLower := strings.ToLower(check.field)
		for _, tok := range tokens {
			if strings.Contains(fieldLower, strings.ToLower(tok)) {
				return check.name
			}
		}
	}
	return "symbol"
}

func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

func intToNullByte(v int) sql.NullInt64 {
	if v < 0 {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: int64(v), Valid: true}
}

func nullByteToInt(v sql.NullInt64) int {
	if !v.Valid {
		return -1
	}
	return int(v.Int64)
}

func symbolByteColumns(sym SymbolRecord) (sql.NullInt64, sql.NullInt64) {
	if sym.StartByte < 0 || sym.EndByte <= sym.StartByte {
		return sql.NullInt64{}, sql.NullInt64{}
	}
	return intToNullByte(sym.StartByte), intToNullByte(sym.EndByte)
}
