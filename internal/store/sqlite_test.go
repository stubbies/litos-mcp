package store_test

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stubbies/litos-mcp/internal/store"

	_ "modernc.org/sqlite"
)

func TestProbeFTS5_InMemory(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := store.ProbeFTS5(db); err != nil {
		t.Fatalf("FTS5 probe failed: %v", err)
	}
}

func TestOpen_CreatesCacheDBWithFTS5(t *testing.T) {
	dir := t.TempDir()

	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	want := filepath.Join(dir, store.CacheDBName)
	if st.Path() != want {
		t.Fatalf("Path() = %q, want %q", st.Path(), want)
	}

	if err := store.ProbeFTS5(st.DB()); err != nil {
		t.Fatalf("FTS5 probe on opened store failed: %v", err)
	}

	var version int
	if err := st.DB().QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatalf("user_version: %v", err)
	}
	if version != store.SchemaVersion {
		t.Fatalf("user_version = %d, want %d", version, store.SchemaVersion)
	}
	if st.Rebuilt() {
		t.Fatal("Rebuilt() = true for brand-new database, want false")
	}
}

func TestOpen_RebuildsLegacyUserVersion(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, store.CacheDBName)

	legacy, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatal(err)
	}
	// Legacy v0 schema: symbols table missing end_byte (and no call_sites / FTS).
	if _, err := legacy.Exec(`
		CREATE TABLE files (path TEXT PRIMARY KEY, mtime_ns INTEGER NOT NULL, size INTEGER NOT NULL);
		CREATE TABLE symbols (
			id INTEGER PRIMARY KEY,
			name TEXT NOT NULL,
			file_path TEXT NOT NULL,
			kind TEXT NOT NULL,
			scope TEXT NOT NULL DEFAULT '',
			start_line INTEGER NOT NULL,
			end_line INTEGER NOT NULL
		);
		CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
		PRAGMA user_version = 0;
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`INSERT INTO files (path, mtime_ns, size) VALUES ('old.go', 1, 10)`); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	// Touch WAL sidecar so RemoveCache must clear it.
	walPath := dbPath + "-wal"
	if err := os.WriteFile(walPath, []byte("wal"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldInfo, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	if !st.Rebuilt() {
		t.Fatal("Rebuilt() = false, want true after legacy migration")
	}
	var version int
	if err := st.DB().QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatalf("user_version: %v", err)
	}
	if version != store.SchemaVersion {
		t.Fatalf("user_version = %d, want %d", version, store.SchemaVersion)
	}

	// Legacy files row must be gone after rebuild.
	n, err := st.FileCount()
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("FileCount = %d after rebuild, want 0", n)
	}

	newInfo, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if !newInfo.ModTime().After(oldInfo.ModTime()) && newInfo.Size() == oldInfo.Size() {
		// Best-effort: inode/size change is enough signal the file was replaced.
		t.Logf("cache file may have been rewritten in place; size old=%d new=%d", oldInfo.Size(), newInfo.Size())
	}

	// end_byte column must exist on the rebuilt schema.
	var endByte sql.NullInt64
	if err := st.DB().QueryRow(`SELECT end_byte FROM symbols LIMIT 1`).Scan(&endByte); err != nil && err != sql.ErrNoRows {
		t.Fatalf("rebuilt symbols.end_byte missing: %v", err)
	}
}

func TestFTS5_InsertAndSearch(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	meta := store.FileMeta{Path: "src/billing.go", MtimeNs: 1, Size: 100}
	symbols := []store.SymbolRecord{
		{Name: "ProcessPayment", Kind: "function", Scope: "BillingService", StartLine: 45, EndLine: 75},
		{Name: "RefundPayment", Kind: "function", Scope: "BillingService", StartLine: 80, EndLine: 95},
	}
	if err := st.UpsertFile(meta, symbols, nil, nil); err != nil {
		t.Fatalf("UpsertFile: %v", err)
	}

	hits, err := st.Search("ProcessPayment", 10)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("got %d hits, want 1", len(hits))
	}
	h := hits[0]
	if h.FilePath != "src/billing.go" || h.Symbol != "ProcessPayment" || h.Kind != "function" ||
		h.StartLine != 45 || h.EndLine != 75 || h.Scope != "BillingService" {
		t.Fatalf("unexpected hit: %+v", h)
	}
	wantID := "src/billing.go#function#BillingService.ProcessPayment"
	if h.SymbolID != wantID {
		t.Fatalf("symbol_id = %q, want %q", h.SymbolID, wantID)
	}
}

func TestFTS5_TriggersSyncOnUpdateAndDelete(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	meta := store.FileMeta{Path: "a.go", MtimeNs: 1, Size: 10}
	if err := st.UpsertFile(meta, []store.SymbolRecord{
		{Name: "Alpha", Kind: "function", StartLine: 1, EndLine: 5},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	hits, err := st.Search("Alpha", 10)
	if err != nil || len(hits) != 1 {
		t.Fatalf("search Alpha: hits=%v err=%v", hits, err)
	}

	// Re-upsert with renamed symbol to exercise UPDATE trigger path via delete+insert.
	if err := st.UpsertFile(store.FileMeta{Path: "a.go", MtimeNs: 2, Size: 10}, []store.SymbolRecord{
		{Name: "Beta", Kind: "function", StartLine: 1, EndLine: 5},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	hits, err = st.Search("Alpha", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("Alpha should be gone after reindex, got %d hits", len(hits))
	}

	hits, err = st.Search("Beta", 10)
	if err != nil || len(hits) != 1 {
		t.Fatalf("search Beta: hits=%v err=%v", hits, err)
	}

	if err := st.RemoveFile("a.go"); err != nil {
		t.Fatal(err)
	}
	hits, err = st.Search("Beta", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("Beta should be gone after RemoveFile, got %d hits", len(hits))
	}
}

func TestUpsertFile_PerFileAtomicity(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "x.go", MtimeNs: 100, Size: 50}, []store.SymbolRecord{
		{Name: "Foo", Kind: "function", StartLine: 1, EndLine: 3},
		{Name: "Bar", Kind: "type", StartLine: 10, EndLine: 20},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	n, err := st.SymbolCount()
	if err != nil || n != 2 {
		t.Fatalf("SymbolCount = %d, err = %v, want 2", n, err)
	}

	// Replace symbols entirely in one upsert.
	if err := st.UpsertFile(store.FileMeta{Path: "x.go", MtimeNs: 200, Size: 60}, []store.SymbolRecord{
		{Name: "Baz", Kind: "function", StartLine: 5, EndLine: 8},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	n, err = st.SymbolCount()
	if err != nil || n != 1 {
		t.Fatalf("SymbolCount after replace = %d, want 1", n)
	}

	meta, ok, err := st.GetFileMeta("x.go")
	if err != nil || !ok {
		t.Fatalf("GetFileMeta: meta=%+v ok=%v err=%v", meta, ok, err)
	}
	if meta.MtimeNs != 200 || meta.Size != 60 {
		t.Fatalf("file meta not updated: %+v", meta)
	}
}

func TestUpsertFile_CallSitesReplaceAndEnclosing(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	symbols := []store.SymbolRecord{
		{Name: "Handler", Kind: "type", StartLine: 1, EndLine: 20},
		{Name: "Run", Kind: "function", Scope: "Handler", StartLine: 5, EndLine: 15},
	}
	calls := []store.CallSiteRecord{
		{CalleeName: "ProcessPayment", FilePath: "svc.go", Line: 10, Col: 8},
	}

	if err := st.UpsertFile(store.FileMeta{Path: "svc.go", MtimeNs: 1, Size: 10}, symbols, calls, nil); err != nil {
		t.Fatal(err)
	}

	n, err := st.CallSiteCount()
	if err != nil || n != 1 {
		t.Fatalf("CallSiteCount = %d, err = %v, want 1", n, err)
	}

	hits, err := st.FindCallers("ProcessPayment", "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("FindCallers: got %d hits", len(hits))
	}
	if hits[0].EnclosingSymbol != "Run" || hits[0].EnclosingKind != "function" || hits[0].EnclosingScope != "Handler" {
		t.Fatalf("unexpected enclosing: %+v", hits[0])
	}

	if err := st.UpsertFile(store.FileMeta{Path: "svc.go", MtimeNs: 2, Size: 12}, symbols, []store.CallSiteRecord{
		{CalleeName: "RefundPayment", FilePath: "svc.go", Line: 12, Col: 4},
	}, nil); err != nil {
		t.Fatal(err)
	}

	n, err = st.CallSiteCount()
	if err != nil || n != 1 {
		t.Fatalf("CallSiteCount after replace = %d, want 1", n)
	}
	hits, err = st.FindCallers("ProcessPayment", "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("old call site still present: %+v", hits)
	}
	hits, err = st.FindCallers("RefundPayment", "", 20)
	if err != nil || len(hits) != 1 {
		t.Fatalf("RefundPayment callers: %+v err=%v", hits, err)
	}
}

func TestRemoveFile_DeletesCallSites(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "drop.go", MtimeNs: 1, Size: 1}, nil, []store.CallSiteRecord{
		{CalleeName: "Dropped", FilePath: "drop.go", Line: 1, Col: 1},
	}, nil); err != nil {
		t.Fatal(err)
	}

	if err := st.RemoveFile("drop.go"); err != nil {
		t.Fatal(err)
	}

	n, err := st.CallSiteCount()
	if err != nil || n != 0 {
		t.Fatalf("CallSiteCount after remove = %d, want 0", n)
	}
}

func TestIncremental_IsStale(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	stale, err := st.IsStale("main.go", 999, 42)
	if err != nil {
		t.Fatal(err)
	}
	if !stale {
		t.Fatal("unindexed file should be stale")
	}

	if err := st.UpsertFile(store.FileMeta{Path: "main.go", MtimeNs: 1000, Size: 42}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	stale, err = st.IsStale("main.go", 1000, 42)
	if err != nil || stale {
		t.Fatalf("matching mtime/size should not be stale: stale=%v err=%v", stale, err)
	}

	stale, err = st.IsStale("main.go", 1001, 42)
	if err != nil || !stale {
		t.Fatalf("changed mtime should be stale: stale=%v err=%v", stale, err)
	}

	stale, err = st.IsStale("main.go", 1000, 99)
	if err != nil || !stale {
		t.Fatalf("changed size should be stale: stale=%v err=%v", stale, err)
	}
}

func TestSearch_MultiToken(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "auth/jwt.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "VerifyToken", Kind: "function", Scope: "jwt verification", StartLine: 10, EndLine: 30},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	hits, err := st.Search("jwt verification", 10)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) < 1 {
		t.Fatalf("expected at least 1 hit for multi-token query, got %d", len(hits))
	}
}

func TestSearch_LimitRespected(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	symbols := make([]store.SymbolRecord, 0, 5)
	for i := range 5 {
		symbols = append(symbols, store.SymbolRecord{
			Name: "HelperFunc", Kind: "function", StartLine: i + 1, EndLine: i + 2,
		})
	}
	if err := st.UpsertFile(store.FileMeta{Path: "helpers.go", MtimeNs: 1, Size: 1}, symbols, nil, nil); err != nil {
		t.Fatal(err)
	}

	hits, err := st.Search("HelperFunc", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) > 3 {
		t.Fatalf("limit not respected: got %d hits", len(hits))
	}
}

func TestSearch_LikeFallback(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "weird.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "FuncWith*Star", Kind: "function", StartLine: 1, EndLine: 2},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	hits, err := st.Search("*Star", 10)
	if err != nil {
		t.Fatalf("Search with special chars: %v", err)
	}
	if len(hits) != 1 || hits[0].Symbol != "FuncWith*Star" {
		t.Fatalf("LIKE fallback failed: %+v", hits)
	}
}

func TestSearch_EmptyScopeUsesCOALESCE(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "plain.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "NoScopeFn", Kind: "function", Scope: "", StartLine: 1, EndLine: 1},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	hits, err := st.Search("NoScopeFn", 10)
	if err != nil || len(hits) != 1 {
		t.Fatalf("search empty scope symbol: hits=%v err=%v", hits, err)
	}
	if hits[0].Scope != "" {
		t.Fatalf("scope = %q, want empty string", hits[0].Scope)
	}
}

func TestWAL_ConcurrentReadDuringWrite(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var wg sync.WaitGroup
	errCh := make(chan error, 20)

	// Writer: continuously upsert files.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 50 {
			path := filepath.ToSlash(filepath.Join("pkg", "file.go"))
			meta := store.FileMeta{Path: path, MtimeNs: int64(i + 1), Size: int64(i)}
			syms := []store.SymbolRecord{
				{Name: "Worker", Kind: "function", StartLine: 1, EndLine: 2},
			}
			if err := st.UpsertFile(meta, syms, nil, nil); err != nil {
				errCh <- err
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()

	// Readers: search while writes happen.
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				if _, err := st.Search("Worker", 5); err != nil {
					errCh <- err
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("concurrent op failed: %v", err)
	}
}

func TestListFilesAndRemoveFile(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "a.go", MtimeNs: 1, Size: 1}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertFile(store.FileMeta{Path: "b.go", MtimeNs: 2, Size: 2}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	files, err := st.ListFiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("ListFiles = %d, want 2", len(files))
	}

	if err := st.RemoveFile("a.go"); err != nil {
		t.Fatal(err)
	}
	n, err := st.FileCount()
	if err != nil || n != 1 {
		t.Fatalf("FileCount after remove = %d, want 1", n)
	}
}

func TestSanitizeFTSQuery(t *testing.T) {
	tests := []struct {
		in, mode, want string
	}{
		{"", "and", `""`},
		{"  foo  ", "and", `"foo"`},
		{"jwt verification", "and", `"jwt" AND "verification"`},
		{"jwt verification", "or", `"jwt" OR "verification"`},
		{"ProcessPayment", "and", `("ProcessPayment" OR ("process" "payment"))`},
		{"HealthChecks Active healthy Available", "and",
			`("HealthChecks" OR ("health" "checks")) AND "Active" AND "healthy" AND "Available"`},
	}
	for _, tc := range tests {
		got := store.SanitizeFTSQuery(tc.in, tc.mode)
		if got != tc.want {
			t.Errorf("SanitizeFTSQuery(%q, %q) = %q, want %q", tc.in, tc.mode, got, tc.want)
		}
	}
}

func TestSearch_SubTokenFTSAndFileClassRanking(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "src/billing/middleware.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "ProcessPaymentMiddleware", Kind: "function", StartLine: 10, EndLine: 20},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertFile(store.FileMeta{Path: "src/billing/middleware_test.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "ProcessPaymentMiddleware", Kind: "function", StartLine: 5, EndLine: 8},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertFile(store.FileMeta{Path: "api/v1/billing.pb.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "ProcessPaymentMiddleware", Kind: "function", StartLine: 1, EndLine: 2},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	hits, err := st.SearchWithOptions("payment middleware", 10, store.SearchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("prod-only search hits = %d, want 1; got %+v", len(hits), hits)
	}
	if hits[0].FilePath != "src/billing/middleware.go" {
		t.Fatalf("top hit = %s, want src/billing/middleware.go", hits[0].FilePath)
	}

	hits, err = st.SearchWithOptions("payment middleware", 10, store.SearchOptions{IncludeTests: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) < 2 {
		t.Fatalf("include_tests hits = %d, want >=2", len(hits))
	}
	if hits[0].FilePath != "src/billing/middleware.go" {
		t.Fatalf("with tests, top hit = %s, want prod file first", hits[0].FilePath)
	}
}

func TestSearch_NoAutoFallbackToTests(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "pkg/passive_health_test.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "TestStaticUpstreamUnhealthyAtMaxFails", Kind: "function", StartLine: 181, EndLine: 198},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	hits, err := st.SearchWithOptions("unhealthy", 10, store.SearchOptions{Dir: "pkg"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("default search leaked tests: %+v", hits)
	}
	hits, err = st.SearchWithOptions("unhealthy", 10, store.SearchOptions{Dir: "pkg", IncludeTests: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 {
		t.Fatal("include_tests=true should find test symbol")
	}
}

func TestFindCallers_QualifierRanking(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	target := store.SymbolRecord{
		Name: "ProcessPayment", Kind: "function", FilePath: "src/billing/billing.go",
		StartLine: 56, EndLine: 82,
	}
	if err := st.UpsertFile(store.FileMeta{Path: target.FilePath, MtimeNs: 1, Size: 1}, []store.SymbolRecord{target}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertFile(store.FileMeta{Path: "src/handlers/payment.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "HandleCharge", Kind: "function", Scope: "PaymentHandler", StartLine: 21, EndLine: 33},
	}, []store.CallSiteRecord{
		{CalleeName: "ProcessPayment", Qualifier: "billing", FilePath: "src/handlers/payment.go", Line: 27, Col: 25},
	}, []store.FileImport{
		{LocalName: "billing", ImportPath: "example.com/app/src/billing"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertFile(store.FileMeta{Path: "internal/mocks/billing.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "Fake", Kind: "function", StartLine: 1, EndLine: 10},
	}, []store.CallSiteRecord{
		{CalleeName: "ProcessPayment", Qualifier: "mock", FilePath: "internal/mocks/billing.go", Line: 5, Col: 2},
	}, nil); err != nil {
		t.Fatal(err)
	}

	hits, err := st.FindCallersWithOptions(store.FindCallersOptions{
		Name:         "ProcessPayment",
		Limit:        10,
		IncludeTests: true,
		Target:       &target,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) < 2 {
		t.Fatalf("hits = %d, want >=2; got %+v", len(hits), hits)
	}
	if hits[0].FilePath != "src/handlers/payment.go" {
		t.Fatalf("top caller = %s, want src/handlers/payment.go (billing qualifier)", hits[0].FilePath)
	}
	if hits[0].Confidence < hits[1].Confidence {
		t.Fatalf("expected billing caller confidence >= mock; got %d < %d", hits[0].Confidence, hits[1].Confidence)
	}
	if hits[0].EnclosingSymbolID == "" {
		t.Fatal("expected enclosing_symbol_id stored at index time")
	}
}

func TestSearch_MatchModeOR(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "a.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "AlphaFunc", Kind: "function", StartLine: 1, EndLine: 5},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertFile(store.FileMeta{Path: "b.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "BetaFunc", Kind: "function", StartLine: 1, EndLine: 5},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	// AND with zero intersection auto-falls back to OR in the same call.
	hits, err := st.SearchWithOptions("Alpha Beta", 10, store.SearchOptions{MatchMode: "and"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("AND→OR fallback: got %d hits, want 2", len(hits))
	}

	// Explicit OR mode: each token matches a different symbol.
	hits, err = st.SearchWithOptions("Alpha Beta", 10, store.SearchOptions{MatchMode: "or"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("OR mode: got %d hits, want 2", len(hits))
	}
}

func TestSearch_EmptyResultFallback(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "src/billing.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "ProcessPayment", Kind: "function", StartLine: 10, EndLine: 20},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	// Partial prefix won't match FTS token but LIKE fallback should.
	hits, err := st.Search("Proc", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("got %d hits, want 1", len(hits))
	}
	if hits[0].Symbol != "ProcessPayment" {
		t.Fatalf("symbol = %q, want ProcessPayment", hits[0].Symbol)
	}
	if hits[0].MatchedIn != "symbol" {
		t.Fatalf("matched_in = %q, want symbol", hits[0].MatchedIn)
	}
}

func TestSearch_MatchedInPath(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "internal/auth/jwt.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "Verify", Kind: "function", StartLine: 5, EndLine: 15},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	hits, err := st.Search("jwt", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("got %d hits, want 1", len(hits))
	}
	if hits[0].MatchedIn != "path" {
		t.Fatalf("matched_in = %q, want path", hits[0].MatchedIn)
	}
}

func TestSearch_MatchedInKind(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "models.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "User", Kind: "interface", Scope: "models", StartLine: 1, EndLine: 10},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	hits, err := st.Search("interface", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("got %d hits, want 1", len(hits))
	}
	if hits[0].MatchedIn != "kind" {
		t.Fatalf("matched_in = %q, want kind", hits[0].MatchedIn)
	}
}

func TestFormatAndParseSymbolID(t *testing.T) {
	rec := store.SymbolRecord{
		FilePath: "src/billing/billing.go",
		Kind:     "function",
		Name:     "ProcessPayment",
	}
	id := store.FormatSymbolID(rec)
	want := "src/billing/billing.go#function#ProcessPayment"
	if id != want {
		t.Fatalf("FormatSymbolID = %q, want %q", id, want)
	}

	parsed, err := store.ParseSymbolID(id)
	if err != nil {
		t.Fatalf("ParseSymbolID: %v", err)
	}
	if parsed.FilePath != rec.FilePath || parsed.Kind != rec.Kind ||
		parsed.Name != rec.Name || parsed.Scope != "" || parsed.Ordinal != 1 {
		t.Fatalf("parsed = %+v, want %+v", parsed, rec)
	}
}

func TestParseSymbolID_StripsCopiedLineRange(t *testing.T) {
	cases := []string{
		"modules/caddyhttp/reverseproxy/healthchecks.go#function#Handler.doActiveHealthCheck L391-581",
		"modules/caddyhttp/reverseproxy/healthchecks.go#function#Handler.doActiveHealthCheck|L391-581",
		"modules/caddyhttp/reverseproxy/healthchecks.go#function#Handler.doActiveHealthCheck | L391-581 | func ...",
		"[modules/caddyhttp/reverseproxy/healthchecks.go#function#Handler.doActiveHealthCheck] L391-581: func ...",
		"id: modules/caddyhttp/reverseproxy/healthchecks.go#function#Handler.doActiveHealthCheck (L391-581)",
	}
	for _, raw := range cases {
		parsed, err := store.ParseSymbolID(raw)
		if err != nil {
			t.Fatalf("ParseSymbolID(%q): %v", raw, err)
		}
		if parsed.Name != "doActiveHealthCheck" || parsed.Scope != "Handler" {
			t.Fatalf("ParseSymbolID(%q) = %+v", raw, parsed)
		}
	}
	raw2 := "modules/caddyhttp/reverseproxy/hosts.go#type#Upstream | L35-74 | type Upstream struct"
	parsed2, err := store.ParseSymbolID(raw2)
	if err != nil {
		t.Fatal(err)
	}
	if parsed2.Name != "Upstream" || parsed2.Kind != "type" {
		t.Fatalf("parsed2 = %+v", parsed2)
	}
}

func TestSearch_CalleesFTSColumn(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "modules/caddyhttp/reverseproxy/reverseproxy.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "Provision", Kind: "function", Scope: "Handler", StartLine: 10, EndLine: 40, Signature: "func (h *Handler) Provision()"},
		{Name: "proxyLoopIteration", Kind: "function", Scope: "Handler", StartLine: 50, EndLine: 80, Signature: "func (h *Handler) proxyLoopIteration()"},
		{Name: "Unrelated", Kind: "function", StartLine: 90, EndLine: 95},
	}, []store.CallSiteRecord{
		{CalleeName: "activeHealthChecker", FilePath: "modules/caddyhttp/reverseproxy/reverseproxy.go", Line: 22},
		{CalleeName: "Select", FilePath: "modules/caddyhttp/reverseproxy/reverseproxy.go", Line: 60},
		{CalleeName: "Available", FilePath: "modules/caddyhttp/reverseproxy/reverseproxy.go", Line: 61},
	}, nil); err != nil {
		t.Fatal(err)
	}

	hits, err := st.SearchWithOptions("activeHealthChecker", 10, store.SearchOptions{
		Dir: "modules/caddyhttp/reverseproxy/reverseproxy.go",
	})
	if err != nil {
		t.Fatal(err)
	}
	foundProvision := false
	for _, h := range hits {
		if h.Symbol == "Provision" && h.Scope == "Handler" {
			foundProvision = true
			break
		}
	}
	if !foundProvision {
		t.Fatalf("expected Handler.Provision via callees FTS; hits=%+v", hits)
	}

	hits, err = st.SearchWithOptions("Available Select", 10, store.SearchOptions{
		Dir: "modules/caddyhttp/reverseproxy/reverseproxy.go",
	})
	if err != nil {
		t.Fatal(err)
	}
	foundProxy := false
	for _, h := range hits {
		if h.Symbol == "proxyLoopIteration" {
			foundProxy = true
			break
		}
	}
	if !foundProxy {
		t.Fatalf("expected Handler.proxyLoopIteration via callees FTS; hits=%+v", hits)
	}
}

func TestFormatAndParseSymbolID_WithScope(t *testing.T) {
	rec := store.SymbolRecord{
		FilePath: "src/handlers/payment.go",
		Kind:     "function",
		Name:     "HandleCharge",
		Scope:    "PaymentHandler",
	}
	id := store.FormatSymbolID(rec)
	want := "src/handlers/payment.go#function#PaymentHandler.HandleCharge"
	if id != want {
		t.Fatalf("FormatSymbolID = %q, want %q", id, want)
	}
	parsed, err := store.ParseSymbolID(id)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Scope != "PaymentHandler" || parsed.Name != "HandleCharge" {
		t.Fatalf("parsed = %+v", parsed)
	}
}

func TestFormatAndParseSymbolID_Ordinal(t *testing.T) {
	rec := store.SymbolRecord{
		FilePath: "a.go",
		Kind:     "function",
		Name:     "init",
		Ordinal:  2,
	}
	id := store.FormatSymbolID(rec)
	want := "a.go#function#init@2"
	if id != want {
		t.Fatalf("FormatSymbolID = %q, want %q", id, want)
	}
	parsed, err := store.ParseSymbolID(id)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Name != "init" || parsed.Ordinal != 2 {
		t.Fatalf("parsed = %+v", parsed)
	}
}

func TestParseSymbolID_HashInPath(t *testing.T) {
	id := "src/foo#bar/baz.go#function#Fn#10"
	parsed, err := store.ParseSymbolID(id)
	if err != nil {
		t.Fatalf("ParseSymbolID: %v", err)
	}
	if parsed.FilePath != "src/foo#bar/baz.go" || parsed.Name != "Fn" || parsed.StartLine != 10 {
		t.Fatalf("parsed = %+v", parsed)
	}

	canonical := "src/foo#bar/baz.go#function#Fn"
	parsed, err = store.ParseSymbolID(canonical)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.FilePath != "src/foo#bar/baz.go" || parsed.Name != "Fn" || parsed.StartLine != 0 {
		t.Fatalf("parsed = %+v", parsed)
	}
}

func TestParseSymbolID_HashInNameNotSupported(t *testing.T) {
	rec := store.SymbolRecord{
		FilePath: "a.go",
		Kind:     "function",
		Name:     "foo#bar",
	}
	id := store.FormatSymbolID(rec)
	parsed, err := store.ParseSymbolID(id)
	if err != nil {
		t.Fatalf("ParseSymbolID: %v", err)
	}
	if parsed.Name == rec.Name {
		t.Fatalf("names containing '#' must not round-trip; got %q", parsed.Name)
	}
}

func TestParseSymbolID_Invalid(t *testing.T) {
	cases := []string{"", "no-separators", "a#b"}
	for _, id := range cases {
		if _, err := store.ParseSymbolID(id); err == nil {
			t.Errorf("ParseSymbolID(%q) expected error", id)
		}
	}
}

func TestGetSymbolByID_LegacyLineFallback(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	meta := store.FileMeta{Path: "src/billing.go", MtimeNs: 1, Size: 100}
	symbols := []store.SymbolRecord{
		{Name: "ProcessPayment", Kind: "function", StartLine: 80, EndLine: 100},
	}
	if err := st.UpsertFile(meta, symbols, nil, nil); err != nil {
		t.Fatal(err)
	}

	// Legacy ID still points at old start_line 56; fuzzy resolve to line 80.
	rec, err := st.GetSymbolByID("src/billing.go#function#ProcessPayment#56")
	if err != nil {
		t.Fatalf("legacy fallback: %v", err)
	}
	if rec.StartLine != 80 || rec.Name != "ProcessPayment" {
		t.Fatalf("rec = %+v", rec)
	}

	// Canonical ID also resolves.
	rec, err = st.GetSymbolByID("src/billing.go#function#ProcessPayment")
	if err != nil {
		t.Fatalf("canonical: %v", err)
	}
	if rec.StartLine != 80 {
		t.Fatalf("start_line = %d", rec.StartLine)
	}
}

func TestGetSymbolByID_DuplicateInitOrdinal(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "a.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "init", Kind: "function", StartLine: 10, EndLine: 12},
		{Name: "init", Kind: "function", StartLine: 20, EndLine: 22},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	first, err := st.GetSymbolByID("a.go#function#init")
	if err != nil {
		t.Fatal(err)
	}
	if first.StartLine != 10 || first.Ordinal != 1 {
		t.Fatalf("first = %+v", first)
	}

	second, err := st.GetSymbolByID("a.go#function#init@2")
	if err != nil {
		t.Fatal(err)
	}
	if second.StartLine != 20 || second.Ordinal != 2 {
		t.Fatalf("second = %+v", second)
	}
}

func TestUpsertFile_ByteColumnsRoundTrip(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	meta := store.FileMeta{Path: "src/billing.go", MtimeNs: 1, Size: 100}
	symbols := []store.SymbolRecord{
		{
			Name: "ProcessPayment", Kind: "function", Scope: "BillingService",
			StartLine: 45, EndLine: 75, StartByte: 1200, EndByte: 3400,
		},
		{
			Name: "RefundPayment", Kind: "function",
			StartLine: 80, EndLine: 95,
		},
	}
	if err := st.UpsertFile(meta, symbols, nil, nil); err != nil {
		t.Fatalf("UpsertFile: %v", err)
	}

	rec, err := st.GetSymbolByID("src/billing.go#function#BillingService.ProcessPayment")
	if err != nil {
		t.Fatalf("GetSymbolByID: %v", err)
	}
	if rec.StartByte != 1200 || rec.EndByte != 3400 {
		t.Fatalf("bytes = (%d, %d), want (1200, 3400)", rec.StartByte, rec.EndByte)
	}

	rec, err = st.GetSymbolByID("src/billing.go#function#RefundPayment")
	if err != nil {
		t.Fatalf("GetSymbolByID refund: %v", err)
	}
	if rec.StartByte != -1 || rec.EndByte != -1 {
		t.Fatalf("unset bytes = (%d, %d), want (-1, -1)", rec.StartByte, rec.EndByte)
	}

	byFile, err := st.ListSymbolsByFile("src/billing.go")
	if err != nil {
		t.Fatal(err)
	}
	if len(byFile) != 2 {
		t.Fatalf("got %d symbols, want 2", len(byFile))
	}
	if byFile[0].StartByte != 1200 || byFile[1].StartByte != -1 {
		t.Fatalf("ListSymbolsByFile bytes: %+v", byFile)
	}
}

func TestGetSymbolByID(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	meta := store.FileMeta{Path: "src/billing.go", MtimeNs: 1, Size: 100}
	symbols := []store.SymbolRecord{
		{Name: "ProcessPayment", Kind: "function", Scope: "BillingService", StartLine: 45, EndLine: 75},
	}
	if err := st.UpsertFile(meta, symbols, nil, nil); err != nil {
		t.Fatal(err)
	}

	id := "src/billing.go#function#BillingService.ProcessPayment"
	rec, err := st.GetSymbolByID(id)
	if err != nil {
		t.Fatalf("GetSymbolByID: %v", err)
	}
	if rec.Name != "ProcessPayment" || rec.EndLine != 75 || rec.Scope != "BillingService" {
		t.Fatalf("unexpected record: %+v", rec)
	}

	// Scope-agnostic unique match.
	rec, err = st.GetSymbolByID("src/billing.go#function#ProcessPayment")
	if err != nil {
		t.Fatalf("scope-agnostic: %v", err)
	}
	if rec.Scope != "BillingService" {
		t.Fatalf("scope = %q", rec.Scope)
	}

	if _, err := st.GetSymbolByID("bad-id"); err == nil {
		t.Fatal("expected error for invalid id")
	}
	if _, err := st.GetSymbolByID("src/billing.go#function#Gone"); err == nil {
		t.Fatal("expected error for missing symbol")
	}
}

func TestListSymbolsByFile(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "x.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "Beta", Kind: "function", StartLine: 20, EndLine: 25},
		{Name: "Alpha", Kind: "type", StartLine: 5, EndLine: 10},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	symbols, err := st.ListSymbolsByFile("x.go")
	if err != nil {
		t.Fatal(err)
	}
	if len(symbols) != 2 {
		t.Fatalf("got %d symbols, want 2", len(symbols))
	}
	if symbols[0].Name != "Alpha" || symbols[1].Name != "Beta" {
		t.Fatalf("order by start_line failed: %+v", symbols)
	}

	empty, err := st.ListSymbolsByFile("missing.go")
	if err != nil {
		t.Fatal(err)
	}
	if len(empty) != 0 {
		t.Fatalf("unindexed file should return empty slice, got %d", len(empty))
	}
}

func TestSearch_NameMatchExact(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "a.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "ProcessPayment", Kind: "function", StartLine: 10, EndLine: 20},
		{Name: "ProcessPaymentHelper", Kind: "function", StartLine: 25, EndLine: 30},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertFile(store.FileMeta{Path: "b.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "processpayment", Kind: "function", StartLine: 5, EndLine: 8},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	hits, err := st.SearchWithOptions("ProcessPayment", 10, store.SearchOptions{NameMatch: "exact"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("exact match: got %d hits, want 1", len(hits))
	}
	if hits[0].Symbol != "ProcessPayment" || hits[0].FilePath != "a.go" {
		t.Fatalf("unexpected hit: %+v", hits[0])
	}
	if hits[0].MatchedIn != "symbol" {
		t.Fatalf("matched_in = %q, want symbol", hits[0].MatchedIn)
	}
	wantID := "a.go#function#ProcessPayment"
	if hits[0].SymbolID != wantID {
		t.Fatalf("symbol_id = %q, want %q", hits[0].SymbolID, wantID)
	}
}

func TestSearch_NameMatchExactCaseSensitive(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "a.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "processpayment", Kind: "function", StartLine: 1, EndLine: 2},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	hits, err := st.SearchWithOptions("ProcessPayment", 10, store.SearchOptions{NameMatch: "exact"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("case-sensitive exact: got %d hits, want 0", len(hits))
	}
}

func TestSearch_NameMatchContains(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "a.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "ProcessPayment", Kind: "function", StartLine: 10, EndLine: 20},
		{Name: "ProcessPaymentHelper", Kind: "function", StartLine: 25, EndLine: 30},
		{Name: "Refund", Kind: "function", StartLine: 40, EndLine: 45},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	hits, err := st.SearchWithOptions("Process", 10, store.SearchOptions{NameMatch: "contains"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("contains match: got %d hits, want 2", len(hits))
	}
	for _, h := range hits {
		if !strings.Contains(h.Symbol, "Process") {
			t.Fatalf("unexpected symbol %q", h.Symbol)
		}
		if h.SymbolID == "" {
			t.Fatalf("missing symbol_id on hit %+v", h)
		}
	}
}

func TestSearch_NameMatchContainsSpecialChars(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "weird.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "FuncWith*Star", Kind: "function", StartLine: 1, EndLine: 2},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	hits, err := st.SearchWithOptions("*Star", 10, store.SearchOptions{NameMatch: "contains"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Symbol != "FuncWith*Star" {
		t.Fatalf("contains with special chars failed: %+v", hits)
	}
}

func TestSearch_NameMatchRoundTrip(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "src/billing.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "ProcessPayment", Kind: "function", Scope: "BillingService", StartLine: 45, EndLine: 75},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	hits, err := st.SearchWithOptions("ProcessPayment", 10, store.SearchOptions{NameMatch: "exact"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("got %d hits, want 1", len(hits))
	}

	rec, err := st.GetSymbolByID(hits[0].SymbolID)
	if err != nil {
		t.Fatalf("GetSymbolByID: %v", err)
	}
	if rec.Name != "ProcessPayment" || rec.EndLine != 75 {
		t.Fatalf("unexpected record: %+v", rec)
	}
}

func TestSearch_InvalidNameMatch(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	_, err = st.SearchWithOptions("foo", 10, store.SearchOptions{NameMatch: "exactly"})
	if err == nil {
		t.Fatal("expected error for invalid name_match")
	}
	if !strings.Contains(err.Error(), "invalid name_match") {
		t.Fatalf("error = %q, want invalid name_match", err.Error())
	}
}

func insertCallSite(t *testing.T, st *store.Store, rec store.CallSiteRecord) {
	t.Helper()
	if err := st.InsertCallSite(rec); err != nil {
		t.Fatalf("insert call site: %v", err)
	}
}

func TestResolveEnclosingSymbol(t *testing.T) {
	symbols := []store.SymbolRecord{
		{Name: "PaymentHandler", Kind: "type", Scope: "", StartLine: 11, EndLine: 52},
		{Name: "HandleCharge", Kind: "function", Scope: "PaymentHandler", StartLine: 21, EndLine: 33},
		{Name: "inner", Kind: "block", Scope: "", StartLine: 27, EndLine: 27},
	}

	name, kind, scope := store.ResolveEnclosingSymbol(symbols, 27)
	if name != "inner" || kind != "block" || scope != "" {
		t.Fatalf("line 27: got (%q, %q, %q), want (inner, block, \"\")", name, kind, scope)
	}

	name, kind, scope = store.ResolveEnclosingSymbol(symbols, 28)
	if name != "HandleCharge" || kind != "function" || scope != "PaymentHandler" {
		t.Fatalf("line 28: got (%q, %q, %q), want (HandleCharge, function, PaymentHandler)", name, kind, scope)
	}

	name, kind, scope = store.ResolveEnclosingSymbol(symbols, 5)
	if name != "" || kind != "" || scope != "" {
		t.Fatalf("line 5: got (%q, %q, %q), want empty", name, kind, scope)
	}
}

func TestFindCallers_ProcessPayment(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	paymentPath := "src/handlers/payment.go"
	if err := st.UpsertFile(store.FileMeta{Path: paymentPath, MtimeNs: 1, Size: 100}, []store.SymbolRecord{
		{Name: "PaymentHandler", Kind: "type", StartLine: 11, EndLine: 52},
		{Name: "HandleCharge", Kind: "function", Scope: "PaymentHandler", StartLine: 21, EndLine: 33},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	insertCallSite(t, st, store.CallSiteRecord{
		CalleeName:     "ProcessPayment",
		FilePath:       paymentPath,
		Line:           27,
		Col:            18,
		EnclosingName:  "HandleCharge",
		EnclosingKind:  "function",
		EnclosingScope: "PaymentHandler",
	})

	hits, err := st.FindCallers("ProcessPayment", "", 20)
	if err != nil {
		t.Fatalf("FindCallers: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("got %d hits, want 1", len(hits))
	}
	h := hits[0]
	if h.FilePath != paymentPath || h.Line != 27 || h.Col != 18 {
		t.Fatalf("unexpected location: %+v", h)
	}
	if h.EnclosingSymbol != "HandleCharge" || h.EnclosingKind != "function" || h.EnclosingScope != "PaymentHandler" {
		t.Fatalf("unexpected enclosing: %+v", h)
	}
	wantID := "src/handlers/payment.go#function#PaymentHandler.HandleCharge"
	if h.EnclosingSymbolID != wantID {
		t.Fatalf("enclosing_symbol_id = %q, want %q", h.EnclosingSymbolID, wantID)
	}
}

func TestFindCallers_DirFilterAndLimit(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	for i, path := range []string{"src/a.go", "src/handlers/b.go", "other/c.go"} {
		insertCallSite(t, st, store.CallSiteRecord{
			CalleeName: "Target",
			FilePath:   path,
			Line:       i + 1,
		})
	}

	hits, err := st.FindCallers("Target", "src/handlers", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].FilePath != "src/handlers/b.go" {
		t.Fatalf("dir filter: %+v", hits)
	}

	hits, err = st.FindCallers("Target", "src", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("limit: got %d hits, want 1", len(hits))
	}

	hits, err = st.FindCallers("Target", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 3 {
		t.Fatalf("default limit: got %d hits, want 3", len(hits))
	}
}

func TestFindCallers_CaseSensitiveAndEmpty(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	insertCallSite(t, st, store.CallSiteRecord{
		CalleeName: "Foo",
		FilePath:   "a.go",
		Line:       1,
	})

	hits, err := st.FindCallers("foo", "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("case-sensitive: got %d hits, want 0", len(hits))
	}

	hits, err = st.FindCallers("  ", "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if hits != nil {
		t.Fatalf("empty name: got %v, want nil", hits)
	}
}

func TestOpen_CreatesCallSitesTable(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	n, err := st.CallSiteCount()
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("CallSiteCount = %d, want 0", n)
	}
}

func TestRemoveCache_DeletesDBAndWAL(t *testing.T) {
	dir := t.TempDir()

	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	for _, path := range store.CachePaths(dir)[1:] {
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatalf("WriteFile %s: %v", path, err)
		}
	}

	removed, err := store.RemoveCache(dir)
	if err != nil {
		t.Fatalf("RemoveCache: %v", err)
	}
	if len(removed) != 3 {
		t.Fatalf("removed %d paths, want 3: %v", len(removed), removed)
	}

	for _, path := range store.CachePaths(dir) {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be gone, stat err = %v", path, err)
		}
	}
}

func TestRemoveCache_MissingCacheNoError(t *testing.T) {
	dir := t.TempDir()

	removed, err := store.RemoveCache(dir)
	if err != nil {
		t.Fatalf("RemoveCache: %v", err)
	}
	if len(removed) != 0 {
		t.Fatalf("removed = %v, want empty", removed)
	}
}

func TestSearch_DirPrefixFilter(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "pkg/a/foo.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "SharedName", Kind: "function", StartLine: 1, EndLine: 2},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertFile(store.FileMeta{Path: "pkg/b/bar.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "SharedName", Kind: "function", StartLine: 1, EndLine: 2},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	hits, err := st.SearchWithOptions("SharedName", 10, store.SearchOptions{Dir: "pkg/a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].FilePath != "pkg/a/foo.go" {
		t.Fatalf("dir filter hits = %+v, want only pkg/a/foo.go", hits)
	}
}

func TestSearch_NameMatchMultiTermOR(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "h.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "ActiveHealthChecks", Kind: "type", StartLine: 1, EndLine: 5},
		{Name: "doActiveHealthCheck", Kind: "function", StartLine: 10, EndLine: 20},
		{Name: "Other", Kind: "function", StartLine: 30, EndLine: 40},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	hits, err := st.SearchWithOptions(
		"ActiveHealthChecks doActiveHealthCheck setAvailable",
		10,
		store.SearchOptions{NameMatch: "contains"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) < 2 {
		t.Fatalf("got %d hits, want >= 2: %+v", len(hits), hits)
	}
	names := map[string]bool{}
	for _, h := range hits {
		names[h.Symbol] = true
	}
	if !names["ActiveHealthChecks"] || !names["doActiveHealthCheck"] {
		t.Fatalf("missing expected names in %+v", hits)
	}
	if names["Other"] {
		t.Fatalf("unexpected Other hit: %+v", hits)
	}
}

func TestSearch_PunctuatedFTSQuery(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "hosts.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "Available", Kind: "method", Scope: "Upstream", StartLine: 80, EndLine: 90},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	hits, err := st.SearchWithOptions(".Available()", 10, store.SearchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Symbol != "Available" {
		t.Fatalf("punctuated FTS hits = %+v", hits)
	}
}

func TestMapDirectory_FairDefDistribution(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Early alphabet file with many defs would starve later files under old LIMIT.
	early := make([]store.SymbolRecord, 0, 20)
	for i := 0; i < 20; i++ {
		early = append(early, store.SymbolRecord{
			Name: fmt.Sprintf("Early%d", i), Kind: "function", StartLine: i + 1, EndLine: i + 1,
		})
	}
	if err := st.UpsertFile(store.FileMeta{Path: "dir/alpha.go", MtimeNs: 1, Size: 1}, early, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertFile(store.FileMeta{Path: "dir/selectionpolicies.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "Select", Kind: "method", Scope: "RoundRobin", StartLine: 1, EndLine: 5, Signature: "func Select()"},
		{Name: "Selector", Kind: "type", StartLine: 10, EndLine: 12},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertFile(store.FileMeta{Path: "dir/reverseproxy.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "LoadBalancing", Kind: "type", StartLine: 1, EndLine: 8},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	m, err := st.MapDirectory("dir", 6, 10)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]int{}
	for _, d := range m.Definitions {
		files[d.FilePath]++
	}
	if files["dir/selectionpolicies.go"] == 0 || files["dir/reverseproxy.go"] == 0 {
		t.Fatalf("later files starved: defs=%+v omitted=%v", m.Definitions, m.OmittedByFile)
	}
	if m.OmittedByFile["dir/alpha.go"] == 0 {
		t.Fatalf("expected alpha.go omissions, got %v", m.OmittedByFile)
	}
}

func TestMapDirectory_ExcludesTestsAndSummarizesCalls(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "pkg/hosts.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "Available", Kind: "function", Scope: "Upstream", StartLine: 10, EndLine: 20},
		{Name: "setHealthy", Kind: "function", Scope: "Upstream", StartLine: 30, EndLine: 40},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertFile(store.FileMeta{Path: "pkg/hosts_test.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "TestAvailable", Kind: "function", StartLine: 1, EndLine: 10},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, cs := range []store.CallSiteRecord{
		{CalleeName: "Available", FilePath: "pkg/hosts.go", Line: 50, Col: 1},
		{CalleeName: "Available", FilePath: "pkg/hosts.go", Line: 51, Col: 1},
		{CalleeName: "Available", FilePath: "pkg/hosts.go", Line: 52, Col: 1},
		{CalleeName: "setHealthy", FilePath: "pkg/hosts.go", Line: 60, Col: 1},
		{CalleeName: "Helper", FilePath: "pkg/hosts_test.go", Line: 5, Col: 1},
		{CalleeName: "Fatalf", FilePath: "pkg/hosts_test.go", Line: 6, Col: 1},
		{CalleeName: "WriteHeader", FilePath: "pkg/hosts_test.go", Line: 7, Col: 1},
	} {
		insertCallSite(t, st, cs)
	}

	m, err := st.MapDirectoryWithOptions(store.MapDirectoryOpts{Dir: "pkg", DefLimit: 20, CallLimit: 15})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range m.Definitions {
		if strings.Contains(d.FilePath, "_test.go") {
			t.Fatalf("test def leaked: %+v", d)
		}
	}
	if m.DefinitionCount != 2 {
		t.Fatalf("def count=%d want 2 (prod only)", m.DefinitionCount)
	}
	if len(m.OutgoingCalls) == 0 {
		t.Fatal("expected call summary")
	}
	for _, c := range m.OutgoingCalls {
		if c.FilePath != "" || c.Count <= 0 {
			t.Fatalf("expected summary rows with counts, got %+v", c)
		}
		switch c.CalleeName {
		case "Helper", "Fatalf", "WriteHeader":
			t.Fatalf("noise/test callee in summary: %+v", c)
		}
	}
	if m.OutgoingCalls[0].CalleeName != "Available" || m.OutgoingCalls[0].Count != 3 {
		t.Fatalf("top callee = %+v, want Available 3", m.OutgoingCalls[0])
	}

	withTests, err := st.MapDirectoryWithOptions(store.MapDirectoryOpts{
		Dir: "pkg", DefLimit: 20, CallLimit: 15, IncludeTests: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if withTests.DefinitionCount < 3 {
		t.Fatalf("include_tests def count=%d want >=3", withTests.DefinitionCount)
	}
}

func TestFindCallers_MethodSymbolIDUsesBareName(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertFile(store.FileMeta{Path: "hosts.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "Available", Kind: "method", Scope: "Upstream", StartLine: 80, EndLine: 90},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	insertCallSite(t, st, store.CallSiteRecord{
		CalleeName:    "Available",
		FilePath:      "selection.go",
		Line:          10,
		Col:           5,
		Qualifier:     "u",
		EnclosingName: "Select",
		EnclosingKind: "method",
	})

	id := "hosts.go#method#Upstream.Available"
	rec, err := st.GetSymbolByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Name != "Available" || rec.Scope != "Upstream" {
		t.Fatalf("parsed record = %+v, want Name=Available Scope=Upstream", rec)
	}

	hits, err := st.FindCallersWithOptions(store.FindCallersOptions{
		Name:   rec.Name,
		Target: &rec,
		Limit:  10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].CalleeName != "Available" {
		t.Fatalf("method callers = %+v", hits)
	}
}
