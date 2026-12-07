package index

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stubbies/litos-mcp/internal/crawl"
	"github.com/stubbies/litos-mcp/internal/store"
)

const (
	metaKeyLastSyncAt       = "last_sync_at"
	metaKeyIndexer          = "indexer"
	metaKeyLastHydrationMs  = "last_hydration_ms"
	metaKeyBoundaryIndexer  = "boundary_indexer"
	metaKeyCallersIndexer   = "callers_indexer"
	metaKeyGitFingerprint   = "git_fingerprint"
	defaultDebounce         = 300 * time.Millisecond
	crawlCooldownInterval     = 30 * time.Second
)

// ErrIndexedFileMissing indicates a targeted file path no longer exists on disk.
var ErrIndexedFileMissing = errors.New("indexed file missing on disk")

// SyncStatus summarizes coordinator state for observability.
type SyncStatus struct {
	ReconcileNeeded  bool   `json:"reconcile_needed"`
	Files            int    `json:"files"`
	Symbols          int    `json:"symbols"`
	CallSites        int    `json:"call_sites"`
	LastSyncAt       string `json:"last_sync_at,omitempty"`
	Indexer          string `json:"indexer,omitempty"`
	BoundaryIndexer  string `json:"boundary_indexer,omitempty"`
	CallersIndexer   string `json:"callers_indexer,omitempty"`
	HydrationMs      int64  `json:"hydration_ms,omitempty"`
}

// SyncOption configures optional SyncCoordinator behavior.
type SyncOption func(*SyncCoordinator)

// WithDebounce sets the per-path fsnotify debounce interval (for tests).
func WithDebounce(d time.Duration) SyncOption {
	return func(c *SyncCoordinator) {
		c.debounceDur = d
	}
}

// SyncCoordinator serializes index sync operations shared by serve, fsnotify, and MCP tools.
type SyncCoordinator struct {
	mu              sync.Mutex
	repoRoot        string
	store           *store.Store
	ext             Extractor
	reconcileNeeded bool
	debounceDur     time.Duration

	watcherMu sync.Mutex
	pending   map[string]*pathPending

	gitFingerprint   string
	lastCrawlProbeAt time.Time
}

type pathPending struct {
	timer *time.Timer
}

// NewSyncCoordinator creates a coordinator for repoRoot backed by st and ext.
func NewSyncCoordinator(repoRoot string, st *store.Store, ext Extractor, opts ...SyncOption) *SyncCoordinator {
	c := &SyncCoordinator{
		repoRoot: repoRoot,
		store:    st,
		ext:      ext,
		pending:  make(map[string]*pathPending),
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

func (c *SyncCoordinator) debounceInterval() time.Duration {
	if c.debounceDur > 0 {
		return c.debounceDur
	}
	return defaultDebounce
}

// SyncPaths extracts and upserts symbols for paths using metadata from metaByPath.
func SyncPaths(ctx context.Context, repoRoot string, st *store.Store, ext Extractor, paths []string, metaByPath map[string]store.FileMeta) error {
	if len(paths) == 0 {
		return nil
	}
	sort.Strings(paths)

	extracted, err := ext.Extract(ctx, repoRoot, paths)
	if err != nil {
		return fmt.Errorf("extract: %w", err)
	}
	extracted, err = FillSignatures(repoRoot, extracted)
	if err != nil {
		return fmt.Errorf("signatures: %w", err)
	}
	calls, err := ExtractCallSites(ctx, repoRoot, paths)
	if err != nil {
		return fmt.Errorf("extract call sites: %w", err)
	}
	imports, err := ExtractImports(ctx, repoRoot, paths)
	if err != nil {
		return fmt.Errorf("extract imports: %w", err)
	}
	byFile := groupSymbolsByFile(extracted)
	callsByFile := groupCallSitesByFile(calls)
	importsByFile := groupImportsByFile(imports)
	for _, path := range paths {
		meta := metaByPath[path]
		if err := st.UpsertFile(meta, byFile[path], callsByFile[path], importsByFile[path]); err != nil {
			return fmt.Errorf("upsert %s: %w", path, err)
		}
	}
	return nil
}

// Hydrate performs a boot stat pass on indexed paths and a single crawl for new/deleted paths.
// When the store was rebuilt or indexer capabilities changed, Hydrate runs a full reindex.
func (c *SyncCoordinator) Hydrate(ctx context.Context) (time.Duration, error) {
	start := time.Now()

	c.mu.Lock()
	defer c.mu.Unlock()

	finish := func() (time.Duration, error) {
		elapsed := time.Since(start)
		c.lastCrawlProbeAt = time.Now()
		if fp, err := computeGitFingerprint(c.repoRoot); err == nil && fp != "" {
			c.gitFingerprint = fp
			if err := c.store.SetMeta(metaKeyGitFingerprint, fp); err != nil {
				return 0, err
			}
		}
		if err := c.persistSyncMeta(elapsed.Milliseconds()); err != nil {
			return 0, err
		}
		return elapsed, nil
	}

	// Capability upgrades (and empty post-migration DBs with missing meta) get a
	// full forced reindex so unchanged mtime/size files are re-extracted with the
	// active boundary/callers indexers.
	if c.capabilitiesMismatchLocked() {
		if _, err := c.reconcileForceLocked(ctx); err != nil {
			return 0, err
		}
		return finish()
	}

	if err := c.hydrateStatPass(ctx); err != nil {
		return 0, err
	}

	fileCount, err := c.store.FileCount()
	if err != nil {
		return 0, fmt.Errorf("count files after stat pass: %w", err)
	}
	if fileCount == 0 {
		if _, err := c.reconcileFullLocked(ctx); err != nil {
			return 0, err
		}
		return finish()
	}

	if err := c.hydrateBootCrawl(ctx); err != nil {
		return 0, err
	}
	return finish()
}

func (c *SyncCoordinator) capabilitiesMismatchLocked() bool {
	mismatch, err := CapabilitiesMismatch(c.store)
	if err != nil {
		fmt.Fprintf(os.Stderr, "litos-mcp: capability check: %v\n", err)
		return true
	}
	return mismatch
}

// CapabilitiesMismatch reports whether stored boundary/callers indexer meta
// differs from the capabilities of this binary.
func CapabilitiesMismatch(st *store.Store) (bool, error) {
	boundary, ok, err := st.GetMeta(metaKeyBoundaryIndexer)
	if err != nil {
		return false, err
	}
	if !ok || boundary != BoundaryIndexer() {
		return true, nil
	}
	callers, ok, err := st.GetMeta(metaKeyCallersIndexer)
	if err != nil {
		return false, err
	}
	if !ok || callers != CallersIndexer() {
		return true, nil
	}
	return false, nil
}

// PersistCapabilityMeta writes boundary_indexer and callers_indexer into meta.
func PersistCapabilityMeta(st *store.Store) error {
	if err := st.SetMeta(metaKeyBoundaryIndexer, BoundaryIndexer()); err != nil {
		return err
	}
	return st.SetMeta(metaKeyCallersIndexer, CallersIndexer())
}

func (c *SyncCoordinator) hydrateStatPass(ctx context.Context) error {
	indexed, err := c.store.ListFiles()
	if err != nil {
		return fmt.Errorf("list indexed files: %w", err)
	}

	var stalePaths []string
	staleMeta := make(map[string]store.FileMeta)
	for _, meta := range indexed {
		absPath := filepath.Join(c.repoRoot, filepath.FromSlash(meta.Path))
		info, err := os.Stat(absPath)
		if err != nil {
			if os.IsNotExist(err) {
				if err := c.store.RemoveFile(meta.Path); err != nil {
					return fmt.Errorf("remove missing file %s: %w", meta.Path, err)
				}
				continue
			}
			return fmt.Errorf("stat %s: %w", meta.Path, err)
		}
		mtimeNs := info.ModTime().UnixNano()
		size := info.Size()
		if meta.MtimeNs != mtimeNs || meta.Size != size {
			stalePaths = append(stalePaths, meta.Path)
			staleMeta[meta.Path] = store.FileMeta{
				Path:    meta.Path,
				MtimeNs: mtimeNs,
				Size:    size,
			}
		}
	}

	return SyncPaths(ctx, c.repoRoot, c.store, c.ext, stalePaths, staleMeta)
}

func (c *SyncCoordinator) hydrateBootCrawl(ctx context.Context) error {
	crawled, err := crawl.Crawl(ctx, c.repoRoot, crawl.Options{})
	if err != nil {
		return fmt.Errorf("boot crawl: %w", err)
	}
	crawled = filterCrawledForExtractor(crawled, c.ext)

	crawledByPath := make(map[string]crawl.File, len(crawled))
	for _, f := range crawled {
		crawledByPath[f.Path] = f
	}

	indexed, err := c.store.ListFiles()
	if err != nil {
		return fmt.Errorf("list indexed files: %w", err)
	}
	indexedByPath := make(map[string]store.FileMeta, len(indexed))
	for _, meta := range indexed {
		indexedByPath[meta.Path] = meta
	}

	for _, f := range crawled {
		if _, ok := indexedByPath[f.Path]; ok {
			continue
		}
		if err := c.syncFileLocked(ctx, f.Path); err != nil {
			return fmt.Errorf("sync new file %s: %w", f.Path, err)
		}
	}

	for _, meta := range indexed {
		if _, ok := crawledByPath[meta.Path]; !ok {
			if err := c.store.RemoveFile(meta.Path); err != nil {
				return fmt.Errorf("remove absent crawl path %s: %w", meta.Path, err)
			}
		}
	}
	return nil
}

// SyncFile stats path, extracts symbols, and upserts (or removes if the file is gone).
func (c *SyncCoordinator) SyncFile(ctx context.Context, relPath string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.syncFileLocked(ctx, relPath)
}

// RemoveFile drops path from the index without re-extracting.
func (c *SyncCoordinator) RemoveFile(ctx context.Context, relPath string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.removeFileLocked(relPath)
}

func (c *SyncCoordinator) removeFileLocked(relPath string) error {
	relPath = filepath.ToSlash(relPath)
	if err := c.store.RemoveFile(relPath); err != nil {
		return fmt.Errorf("remove %s: %w", relPath, err)
	}
	return c.persistSyncMeta(-1)
}

// StartWatcher watches repoRoot with fsnotify, debouncing per-path sync work.
// Write/create/rename schedule a Stat-based reconcile; remove schedules the same
// (missing paths are purged). Watcher errors flag reconcileNeeded for PrepareQuery.
func (c *SyncCoordinator) StartWatcher(ctx context.Context) error {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("fsnotify: %w", err)
	}

	rules, err := crawl.NewIgnoreRules(c.repoRoot)
	if err != nil {
		watcher.Close()
		return fmt.Errorf("ignore rules: %w", err)
	}

	if err := c.addWatchTree(watcher, rules, c.repoRoot); err != nil {
		watcher.Close()
		return err
	}

	go c.runWatcher(ctx, watcher, rules)
	return nil
}

func (c *SyncCoordinator) addWatchTree(watcher *fsnotify.Watcher, rules *crawl.IgnoreRules, absDir string) error {
	relDir, err := filepath.Rel(c.repoRoot, absDir)
	if err != nil {
		return fmt.Errorf("rel dir %s: %w", absDir, err)
	}
	relDir = filepath.ToSlash(relDir)

	if relDir != "." && rules.SkipDir(relDir, absDir) {
		return nil
	}

	if err := rules.EnterDir(absDir); err != nil {
		return err
	}
	defer rules.LeaveDir()

	if err := watcher.Add(absDir); err != nil {
		return fmt.Errorf("watch %s: %w", absDir, err)
	}

	entries, err := os.ReadDir(absDir)
	if err != nil {
		return fmt.Errorf("readdir %s: %w", absDir, err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if err := c.addWatchTree(watcher, rules, filepath.Join(absDir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func (c *SyncCoordinator) runWatcher(ctx context.Context, watcher *fsnotify.Watcher, rules *crawl.IgnoreRules) {
	defer watcher.Close()
	defer c.clearPendingTimers()

	for {
		select {
		case <-ctx.Done():
			return
		case err, ok := <-watcher.Errors:
			if !ok {
				return
			}
			if err != nil {
				fmt.Fprintf(os.Stderr, "litos-mcp: fsnotify error: %v\n", err)
				c.SetReconcileNeeded()
			}
		case event, ok := <-watcher.Events:
			if !ok {
				return
			}
			c.handleWatchEvent(ctx, watcher, rules, event)
		}
	}
}

func (c *SyncCoordinator) handleWatchEvent(_ context.Context, watcher *fsnotify.Watcher, rules *crawl.IgnoreRules, event fsnotify.Event) {
	relPath, err := filepath.Rel(c.repoRoot, event.Name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "litos-mcp: fsnotify rel path %s: %v\n", event.Name, err)
		c.SetReconcileNeeded()
		return
	}
	relPath = filepath.ToSlash(relPath)

	if event.Has(fsnotify.Create) {
		info, statErr := os.Stat(event.Name)
		if statErr == nil && info.IsDir() {
			if err := c.addWatchTree(watcher, rules, event.Name); err != nil {
				fmt.Fprintf(os.Stderr, "litos-mcp: fsnotify add watch %s: %v\n", event.Name, err)
				c.SetReconcileNeeded()
			}
			if rules.SkipDir(relPath, event.Name) {
				return
			}
		}
	}

	if event.Has(fsnotify.Chmod) {
		return
	}

	info, statErr := os.Stat(event.Name)
	isDir := statErr == nil && info.IsDir()
	if isDir {
		if rules.SkipDir(relPath, event.Name) {
			return
		}
	} else if rules.SkipFile(relPath, event.Name) {
		return
	}

	switch {
	case event.Has(fsnotify.Remove) || event.Has(fsnotify.Rename) ||
		event.Has(fsnotify.Write) || event.Has(fsnotify.Create):
		// Always Stat on flush: Rename may be an atomic editor save (file still exists).
		if isDir && (event.Has(fsnotify.Write) || event.Has(fsnotify.Create)) {
			return
		}
		c.schedulePathSync(relPath)
	}
}

// SchedulePathSyncForTest records a dirty path without waiting for fsnotify (tests only).
func (c *SyncCoordinator) SchedulePathSyncForTest(relPath string) {
	c.schedulePathSync(filepath.ToSlash(relPath))
}

func (c *SyncCoordinator) schedulePathSync(relPath string) {
	interval := c.debounceInterval()

	c.watcherMu.Lock()
	defer c.watcherMu.Unlock()

	p, ok := c.pending[relPath]
	if !ok {
		p = &pathPending{}
		c.pending[relPath] = p
	}
	if p.timer != nil {
		p.timer.Stop()
	}
	p.timer = time.AfterFunc(interval, func() {
		c.flushPathSync(relPath)
	})
}

func (c *SyncCoordinator) flushPathSync(relPath string) {
	c.watcherMu.Lock()
	_, ok := c.pending[relPath]
	if ok {
		delete(c.pending, relPath)
	}
	c.watcherMu.Unlock()
	if !ok {
		return
	}

	ctx := context.Background()
	if err := c.reconcilePendingPath(ctx, relPath); err != nil {
		fmt.Fprintf(os.Stderr, "litos-mcp: fsnotify sync %s: %v\n", relPath, err)
	}
}

// FlushPending synchronously drains the watcher dirty queue so queries see fresh state
// without waiting for the debounce timer.
func (c *SyncCoordinator) FlushPending(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	c.watcherMu.Lock()
	paths := make([]string, 0, len(c.pending))
	for path, p := range c.pending {
		if p.timer != nil {
			p.timer.Stop()
		}
		paths = append(paths, path)
		delete(c.pending, path)
	}
	c.watcherMu.Unlock()

	sort.Strings(paths)
	for _, relPath := range paths {
		if err := c.reconcilePendingPath(ctx, relPath); err != nil {
			return err
		}
	}
	return nil
}

func (c *SyncCoordinator) reconcilePendingPath(ctx context.Context, relPath string) error {
	relPath = filepath.ToSlash(relPath)
	absPath := filepath.Join(c.repoRoot, filepath.FromSlash(relPath))
	info, err := os.Stat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return c.removePathOrPrefix(ctx, relPath)
		}
		return fmt.Errorf("stat %s: %w", relPath, err)
	}
	if info.IsDir() {
		// Directory events are handled via watches; nothing to extract.
		return nil
	}
	return c.SyncFile(ctx, relPath)
}

func (c *SyncCoordinator) removePathOrPrefix(ctx context.Context, relPath string) error {
	relPath = filepath.ToSlash(relPath)
	if err := c.RemoveFile(ctx, relPath); err != nil {
		return err
	}
	// If a directory was removed, purge all indexed files under that prefix.
	prefix := relPath + "/"
	indexed, err := c.store.ListFiles()
	if err != nil {
		return fmt.Errorf("list files for prefix remove: %w", err)
	}
	for _, meta := range indexed {
		if strings.HasPrefix(meta.Path, prefix) {
			if err := c.RemoveFile(ctx, meta.Path); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *SyncCoordinator) clearPendingTimers() {
	c.watcherMu.Lock()
	defer c.watcherMu.Unlock()
	for path, p := range c.pending {
		if p.timer != nil {
			p.timer.Stop()
		}
		delete(c.pending, path)
	}
}

// ReconcileNeeded reports whether a full reconcile was flagged (e.g. fsnotify overflow).
func (c *SyncCoordinator) ReconcileNeeded() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reconcileNeeded
}

// IsWatcherOverflow reports whether err is fsnotify.ErrEventOverflow.
func IsWatcherOverflow(err error) bool {
	return errors.Is(err, fsnotify.ErrEventOverflow)
}

func (c *SyncCoordinator) syncFileLocked(ctx context.Context, relPath string) error {
	relPath = filepath.ToSlash(relPath)
	if c.ext.Name() == "regex" && !regexSupportedPath(relPath) {
		return nil
	}

	absPath := filepath.Join(c.repoRoot, filepath.FromSlash(relPath))
	info, err := os.Stat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return c.store.RemoveFile(relPath)
		}
		return fmt.Errorf("stat %s: %w", relPath, err)
	}

	meta := store.FileMeta{
		Path:    relPath,
		MtimeNs: info.ModTime().UnixNano(),
		Size:    info.Size(),
	}
	if err := SyncPaths(ctx, c.repoRoot, c.store, c.ext, []string{relPath}, map[string]store.FileMeta{relPath: meta}); err != nil {
		return err
	}
	return c.persistSyncMeta(-1)
}

// ReconcileFull runs a full crawl → extract → store pass and clears reconcileNeeded.
func (c *SyncCoordinator) ReconcileFull(ctx context.Context) (*ReindexResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reconcileFullLocked(ctx)
}

func (c *SyncCoordinator) reconcileFullLocked(ctx context.Context) (*ReindexResult, error) {
	result, err := Reindex(ctx, c.repoRoot, c.store, c.ext)
	if err != nil {
		return nil, err
	}
	c.reconcileNeeded = false
	if err := c.persistSyncMeta(-1); err != nil {
		return nil, err
	}
	return result, nil
}

func (c *SyncCoordinator) reconcileForceLocked(ctx context.Context) (*ReindexResult, error) {
	result, err := ReindexForce(ctx, c.repoRoot, c.store, c.ext)
	if err != nil {
		return nil, err
	}
	c.reconcileNeeded = false
	if err := c.persistSyncMeta(-1); err != nil {
		return nil, err
	}
	return result, nil
}

// SetReconcileNeeded flags the index for a full reconcile on the next PrepareQuery call.
func (c *SyncCoordinator) SetReconcileNeeded() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reconcileNeeded = true
}

// PrepareQuery synchronously drains pending watcher events, checks git mutation,
// and runs a full reconcile when reconcileNeeded is set. Query paths must call this
// before reading SQLite so agents observe read-your-own-writes consistency.
func (c *SyncCoordinator) PrepareQuery(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.FlushPending(ctx); err != nil {
		return err
	}

	c.mu.Lock()
	needFull := c.reconcileNeeded
	c.mu.Unlock()
	if needFull {
		if _, err := c.ReconcileFull(ctx); err != nil {
			return err
		}
	}

	if err := c.syncGitFingerprint(ctx); err != nil {
		return err
	}
	return c.maybeCrawlProbe(ctx)
}

// EnsureFresh is retained for callers/tests; it now blocks via PrepareQuery.
func (c *SyncCoordinator) EnsureFresh(ctx context.Context) {
	if err := c.PrepareQuery(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "litos-mcp: prepare query: %v\n", err)
	}
}

// EnsureFileFresh stats a single file and synchronously reindexes or purges it when stale.
func (c *SyncCoordinator) EnsureFileFresh(ctx context.Context, relPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	relPath = filepath.ToSlash(relPath)
	absPath := filepath.Join(c.repoRoot, filepath.FromSlash(relPath))
	info, err := os.Stat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			if rmErr := c.RemoveFile(ctx, relPath); rmErr != nil {
				return rmErr
			}
			return fmt.Errorf("%w: %s", ErrIndexedFileMissing, relPath)
		}
		return fmt.Errorf("stat %s: %w", relPath, err)
	}
	if info.IsDir() {
		return nil
	}
	mtimeNs := info.ModTime().UnixNano()
	size := info.Size()
	stale, err := c.store.IsStale(relPath, mtimeNs, size)
	if err != nil {
		return err
	}
	if !stale {
		return nil
	}
	return c.SyncFile(ctx, relPath)
}

// EnsureCandidatesFresh stats the given candidate file paths and syncs/purges any that
// differ from the index. refreshed is true when at least one path was rewritten.
func (c *SyncCoordinator) EnsureCandidatesFresh(ctx context.Context, paths []string) (refreshed bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	seen := make(map[string]struct{}, len(paths))
	for _, raw := range paths {
		relPath := filepath.ToSlash(strings.TrimSpace(raw))
		if relPath == "" {
			continue
		}
		if _, ok := seen[relPath]; ok {
			continue
		}
		seen[relPath] = struct{}{}

		absPath := filepath.Join(c.repoRoot, filepath.FromSlash(relPath))
		info, err := os.Stat(absPath)
		if err != nil {
			if os.IsNotExist(err) {
				meta, ok, metaErr := c.store.GetFileMeta(relPath)
				if metaErr != nil {
					return refreshed, metaErr
				}
				if ok {
					if err := c.RemoveFile(ctx, meta.Path); err != nil {
						return refreshed, err
					}
					refreshed = true
				}
				continue
			}
			return refreshed, fmt.Errorf("stat %s: %w", relPath, err)
		}
		if info.IsDir() {
			continue
		}
		mtimeNs := info.ModTime().UnixNano()
		size := info.Size()
		stale, err := c.store.IsStale(relPath, mtimeNs, size)
		if err != nil {
			return refreshed, err
		}
		if !stale {
			continue
		}
		if err := c.SyncFile(ctx, relPath); err != nil {
			return refreshed, err
		}
		refreshed = true
	}
	return refreshed, nil
}

func (c *SyncCoordinator) syncGitFingerprint(ctx context.Context) error {
	fp, err := computeGitFingerprint(c.repoRoot)
	if err != nil {
		return err
	}
	if fp == "" {
		return nil // not a git repo
	}

	c.mu.Lock()
	cached := c.gitFingerprint
	c.mu.Unlock()

	if cached == "" {
		if v, ok, err := c.store.GetMeta(metaKeyGitFingerprint); err != nil {
			return err
		} else if ok {
			cached = v
			c.mu.Lock()
			c.gitFingerprint = v
			c.mu.Unlock()
		}
	}

	if cached == fp {
		return nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.hydrateStatPass(ctx); err != nil {
		return err
	}
	if err := c.hydrateBootCrawl(ctx); err != nil {
		return err
	}
	c.gitFingerprint = fp
	c.lastCrawlProbeAt = time.Now()
	if err := c.store.SetMeta(metaKeyGitFingerprint, fp); err != nil {
		return err
	}
	return c.persistSyncMeta(-1)
}

func (c *SyncCoordinator) maybeCrawlProbe(ctx context.Context) error {
	c.mu.Lock()
	last := c.lastCrawlProbeAt
	c.mu.Unlock()
	if !last.IsZero() && time.Since(last) < crawlCooldownInterval {
		return nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.lastCrawlProbeAt.IsZero() && time.Since(c.lastCrawlProbeAt) < crawlCooldownInterval {
		return nil
	}
	if err := c.hydrateBootCrawl(ctx); err != nil {
		return err
	}
	c.lastCrawlProbeAt = time.Now()
	return c.persistSyncMeta(-1)
}

// Status returns current index sync observability fields.
func (c *SyncCoordinator) Status(ctx context.Context) (*SyncStatus, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	c.mu.Lock()
	reconcileNeeded := c.reconcileNeeded
	c.mu.Unlock()

	files, err := c.store.FileCount()
	if err != nil {
		return nil, fmt.Errorf("count files: %w", err)
	}
	symbols, err := c.store.SymbolCount()
	if err != nil {
		return nil, fmt.Errorf("count symbols: %w", err)
	}
	callSites, err := c.store.CallSiteCount()
	if err != nil {
		return nil, fmt.Errorf("count call sites: %w", err)
	}

	status := &SyncStatus{
		ReconcileNeeded: reconcileNeeded,
		Files:           files,
		Symbols:         symbols,
		CallSites:       callSites,
		Indexer:         c.ext.Name(),
		BoundaryIndexer: BoundaryIndexer(),
		CallersIndexer:  CallersIndexer(),
	}

	if v, ok, err := c.store.GetMeta(metaKeyLastSyncAt); err != nil {
		return nil, err
	} else if ok {
		status.LastSyncAt = v
	}
	if v, ok, err := c.store.GetMeta(metaKeyLastHydrationMs); err != nil {
		return nil, err
	} else if ok {
		ms, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("parse hydration_ms meta: %w", err)
		}
		status.HydrationMs = ms
	}
	return status, nil
}

func (c *SyncCoordinator) persistSyncMeta(hydrationMs int64) error {
	now := time.Now().UTC().Format(time.RFC3339)
	if err := c.store.SetMeta(metaKeyLastSyncAt, now); err != nil {
		return err
	}
	if err := c.store.SetMeta(metaKeyIndexer, c.ext.Name()); err != nil {
		return err
	}
	if err := PersistCapabilityMeta(c.store); err != nil {
		return err
	}
	if hydrationMs >= 0 {
		if err := c.store.SetMeta(metaKeyLastHydrationMs, strconv.FormatInt(hydrationMs, 10)); err != nil {
			return err
		}
	}
	return nil
}
