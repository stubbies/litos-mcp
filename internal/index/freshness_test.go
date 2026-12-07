package index_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stubbies/litos-mcp/internal/index"
	"github.com/stubbies/litos-mcp/internal/query"
	"github.com/stubbies/litos-mcp/internal/read"
	"github.com/stubbies/litos-mcp/internal/store"
)

func setupFreshnessRepo(t *testing.T) (context.Context, string, *store.Store, *index.SyncCoordinator, *read.Reader) {
	t.Helper()
	root := t.TempDir()
	writeGoFile(t, root, "billing.go", `package main

func ProcessPayment() {
}

func Caller() {
	ProcessPayment()
}
`)
	st, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	ext := index.NewRegexExtractor()
	coord := index.NewSyncCoordinator(root, st, ext)
	ctx := context.Background()
	if _, err := index.Reindex(ctx, root, st, ext); err != nil {
		t.Fatal(err)
	}
	reader, err := read.New(root)
	if err != nil {
		t.Fatal(err)
	}
	return ctx, root, st, coord, reader
}

func TestFreshness_WriteThenQueryZeroDelay(t *testing.T) {
	ctx, root, st, coord, reader := setupFreshnessRepo(t)

	abs := filepath.Join(root, "billing.go")
	raw, err := os.ReadFile(abs)
	if err != nil {
		t.Fatal(err)
	}
	var prepend strings.Builder
	for i := 0; i < 25; i++ {
		prepend.WriteString(fmt.Sprintf("// pad %d\n", i))
	}
	prepend.WriteString("\nfunc NewHelper() {}\n\n")
	updated := prepend.String() + string(raw) + "\nfunc ExtraCaller() { ProcessPayment() }\n"
	if err := os.WriteFile(abs, []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}
	coord.SchedulePathSyncForTest("billing.go")

	// Immediate query — no sleep — must see fresh lines/symbols.
	if err := coord.PrepareQuery(ctx); err != nil {
		t.Fatalf("PrepareQuery: %v", err)
	}

	hits, err := query.Search(ctx, st, coord, query.SearchOpts{Query: "ProcessPayment", NameMatch: "exact"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("search ProcessPayment: %+v", hits)
	}
	if hits[0].StartLine < 26 {
		t.Fatalf("ProcessPayment start_line=%d, want shifted past padding", hits[0].StartLine)
	}

	outline, err := query.Outline(ctx, st, coord, "billing.go")
	if err != nil {
		t.Fatal(err)
	}
	foundNew := false
	for _, e := range outline {
		if e.Symbol == "NewHelper" {
			foundNew = true
		}
	}
	if !foundNew {
		t.Fatalf("outline missing NewHelper: %+v", outline)
	}

	slices, err := query.ReadSymbols(ctx, st, coord, reader, query.ReadSymbolsOpts{
		SymbolIDs: []string{hits[0].SymbolID},
	})
	if err != nil || len(slices) != 1 || slices[0].Error != "" {
		t.Fatalf("read_symbol: slices=%+v err=%v", slices, err)
	}
	if !strings.Contains(slices[0].Source, "ProcessPayment") {
		t.Fatalf("read_symbol source missing ProcessPayment: %q", slices[0].Source)
	}
	if slices[0].StartLine != hits[0].StartLine {
		t.Fatalf("read start_line=%d search=%d", slices[0].StartLine, hits[0].StartLine)
	}

	callers, err := query.FindCallers(ctx, st, coord, query.FindCallersOpts{Name: "ProcessPayment"})
	if err != nil {
		t.Fatal(err)
	}
	if len(callers.Hits) < 2 {
		t.Fatalf("expected >=2 callers after ExtraCaller, got %+v", callers.Hits)
	}
}

func TestFreshness_AtomicRenameSave(t *testing.T) {
	ctx, root, st, coord, reader := setupFreshnessRepo(t)

	tmp := filepath.Join(root, "billing.go.tmp")
	content := `package main

func ProcessPayment() {
}

func AfterAtomic() {
	ProcessPayment()
}
`
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(root, "billing.go")); err != nil {
		t.Fatal(err)
	}
	coord.SchedulePathSyncForTest("billing.go")

	if err := coord.FlushPending(ctx); err != nil {
		t.Fatal(err)
	}

	hits, err := query.Search(ctx, st, coord, query.SearchOpts{Query: "AfterAtomic", NameMatch: "exact"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("atomic rename not indexed: %+v", hits)
	}

	// Subsequent edit still tracked via pending flush.
	writeGoFile(t, root, "billing.go", content+"\nfunc SecondEdit() {}\n")
	coord.SchedulePathSyncForTest("billing.go")
	if err := coord.PrepareQuery(ctx); err != nil {
		t.Fatal(err)
	}
	hits, err = query.Search(ctx, st, coord, query.SearchOpts{Query: "SecondEdit", NameMatch: "exact"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("second edit not indexed: %+v", hits)
	}

	slices, err := query.ReadSymbols(ctx, st, coord, reader, query.ReadSymbolsOpts{
		SymbolIDs: []string{hits[0].SymbolID},
	})
	if err != nil || len(slices) != 1 || slices[0].Error != "" {
		t.Fatalf("read after second edit: %+v err=%v", slices, err)
	}
}

func TestFreshness_BlindWatcher(t *testing.T) {
	ctx, root, st, coord, reader := setupFreshnessRepo(t)
	// No StartWatcher — JIT + git fingerprint + candidate verify only.

	writeGoFile(t, root, "billing.go", `package main

func ProcessPayment() {}

func BlindUpdated() {}
`)
	writeGoFile(t, root, "gone.go", "package main\n\nfunc ToDelete() {}\n")
	if err := coord.SyncFile(ctx, "gone.go"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "gone.go")); err != nil {
		t.Fatal(err)
	}
	writeGoFile(t, root, "brand_new.go", "package main\n\nfunc BrandNew() {}\n")

	// Simulate git index touch when .git exists.
	gitDir := filepath.Join(root, ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(gitDir, "refs", "heads"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "refs", "heads", "main"), []byte("0123456789abcdef0123456789abcdef01234567\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "index"), []byte("DIRCfake"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Prime fingerprint then mutate index.
	if err := coord.PrepareQuery(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "index"), []byte("DIRCfake-mutated"), 0o644); err != nil {
		t.Fatal(err)
	}

	hits, err := query.Search(ctx, st, coord, query.SearchOpts{Query: "BlindUpdated", NameMatch: "exact"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("blind edit not visible: %+v", hits)
	}

	outline, err := query.Outline(ctx, st, coord, "gone.go")
	if err != nil {
		t.Fatal(err)
	}
	if len(outline) != 0 {
		t.Fatalf("deleted file still outlined: %+v", outline)
	}

	hits, err = query.Search(ctx, st, coord, query.SearchOpts{Query: "BrandNew", NameMatch: "exact"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("new file after git mutate not indexed: %+v", hits)
	}

	_, err = query.ReadSymbols(ctx, st, coord, reader, query.ReadSymbolsOpts{
		SymbolIDs: []string{"gone.go#function#ToDelete"},
	})
	if err == nil {
		t.Fatal("expected error reading deleted file symbol")
	}
}

func TestFreshness_ShiftedSymbolIDRecovery(t *testing.T) {
	ctx, root, st, coord, reader := setupFreshnessRepo(t)

	hits, err := query.Search(ctx, st, coord, query.SearchOpts{Query: "ProcessPayment", NameMatch: "exact"})
	if err != nil || len(hits) != 1 {
		t.Fatalf("setup search: %+v err=%v", hits, err)
	}
	canonical := hits[0].SymbolID
	legacy := fmt.Sprintf("%s#%d", canonical, hits[0].StartLine)
	oldStart := hits[0].StartLine

	abs := filepath.Join(root, "billing.go")
	raw, err := os.ReadFile(abs)
	if err != nil {
		t.Fatal(err)
	}
	var pad strings.Builder
	for i := 0; i < 20; i++ {
		pad.WriteString(fmt.Sprintf("// shift %d\n", i))
	}
	if err := os.WriteFile(abs, append([]byte(pad.String()), raw...), 0o644); err != nil {
		t.Fatal(err)
	}
	// Do not SyncFile — JIT via read_symbol / PrepareQuery must recover.

	slices, err := query.ReadSymbols(ctx, st, coord, reader, query.ReadSymbolsOpts{
		SymbolIDs: []string{legacy},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(slices) != 1 || slices[0].Error != "" {
		t.Fatalf("legacy recovery failed: %+v", slices)
	}
	if slices[0].StartLine < oldStart+20 {
		t.Fatalf("expected shifted start_line >= %d, got %d", oldStart+20, slices[0].StartLine)
	}
	if !strings.Contains(slices[0].Source, "ProcessPayment") {
		t.Fatalf("recovered source wrong: %q", slices[0].Source)
	}
	if !slices[0].Recovered {
		t.Fatal("expected Recovered=true for legacy shifted id")
	}

	slices, err = query.ReadSymbols(ctx, st, coord, reader, query.ReadSymbolsOpts{
		SymbolIDs: []string{canonical},
	})
	if err != nil || len(slices) != 1 || slices[0].Error != "" {
		t.Fatalf("canonical after shift: %+v err=%v", slices, err)
	}
	if slices[0].StartLine != oldStart+20 && slices[0].StartLine < oldStart+20 {
		t.Fatalf("canonical start_line=%d", slices[0].StartLine)
	}
}

func TestFreshness_ConcurrentCLIAndServe(t *testing.T) {
	ctx, root, st, coord, _ := setupFreshnessRepo(t)

	st2, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	coord2 := index.NewSyncCoordinator(root, st2, index.NewRegexExtractor())

	// Pre-write files off the hot concurrent path (testing.T is not goroutine-safe).
	for i := 0; i < 8; i++ {
		name := fmt.Sprintf("Concurrent%d", i)
		writeGoFile(t, root, fmt.Sprintf("c%d.go", i), fmt.Sprintf("package main\n\nfunc %s() {}\n", name))
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 32)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("Concurrent%d", i)
			if err := coord.SyncFile(ctx, fmt.Sprintf("c%d.go", i)); err != nil {
				errCh <- err
				return
			}
			if _, err := query.Search(ctx, st2, coord2, query.SearchOpts{Query: name, NameMatch: "exact"}); err != nil {
				errCh <- err
			}
		}(i)
	}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := query.Search(ctx, st, coord, query.SearchOpts{Query: "ProcessPayment"}); err != nil {
				errCh <- err
			}
			if err := coord.PrepareQuery(ctx); err != nil {
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if store.IsBusy(err) {
			t.Fatalf("unexpected SQLITE_BUSY: %v", err)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestGitFingerprint_WorktreeFile(t *testing.T) {
	root := t.TempDir()
	realGit := filepath.Join(root, "real.git")
	if err := os.MkdirAll(filepath.Join(realGit, "refs", "heads"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realGit, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realGit, "refs", "heads", "main"), []byte("abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realGit, "index"), []byte("idx"), 0o644); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(root, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, ".git"), []byte("gitdir: "+realGit+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fp, err := index.ComputeGitFingerprintForTest(work)
	if err != nil {
		t.Fatal(err)
	}
	if fp == "" {
		t.Fatal("expected non-empty fingerprint for worktree")
	}
}
