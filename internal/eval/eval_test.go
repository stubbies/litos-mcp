package eval_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stubbies/litos-mcp/internal/index"
	litosmcp "github.com/stubbies/litos-mcp/internal/mcp"
	"github.com/stubbies/litos-mcp/internal/query"
	"github.com/stubbies/litos-mcp/internal/read"
	"github.com/stubbies/litos-mcp/internal/store"
	"github.com/stubbies/litos-mcp/internal/testutil"
)

const grepVsLitosRatioMaxFallback = 0.5

// EvalTask is a fixture task loaded from testdata/eval/tasks.json.
type EvalTask struct {
	ID                     string   `json:"id"`
	Kind                   string   `json:"kind"`
	Query                  string   `json:"query"`
	ExpectSymbol           string   `json:"expect_symbol"`
	ExpectFile             string   `json:"expect_file"`
	Callee                 string   `json:"callee"`
	ExpectEnclosing        string   `json:"expect_enclosing"`
	Dir                    string   `json:"dir"`
	ExpectDefsMin          int      `json:"expect_defs_min"`
	ExpectOutgoingContains string   `json:"expect_outgoing_contains"`
	SymbolIDs              []string `json:"symbol_ids"`
	ExpectCallersMin       int      `json:"expect_callers_min"`
}

func loadEvalTasks(tb testing.TB) []EvalTask {
	tb.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		tb.Fatal("runtime.Caller failed")
	}
	path := filepath.Join(filepath.Dir(file), "..", "..", "testdata", "eval", "tasks.json")
	data, err := os.ReadFile(path)
	if err != nil {
		tb.Fatalf("read tasks.json: %v", err)
	}
	var tasks []EvalTask
	if err := json.Unmarshal(data, &tasks); err != nil {
		tb.Fatalf("parse tasks.json: %v", err)
	}
	if len(tasks) == 0 {
		tb.Fatal("tasks.json is empty")
	}
	return tasks
}

func setupEvalFixture(tb testing.TB) (context.Context, string, *store.Store, *index.SyncCoordinator, func()) {
	tb.Helper()
	root := testutil.CopyFixtureRepo(tb)
	st, err := store.Open(root)
	if err != nil {
		tb.Fatal(err)
	}
	if _, err := index.Reindex(context.Background(), root, st, index.NewRegexExtractor()); err != nil {
		tb.Fatal(err)
	}
	coord := index.NewSyncCoordinator(root, st, index.NewRegexExtractor())
	cleanup := func() { st.Close() }
	return context.Background(), root, st, coord, cleanup
}

func TestEvalTasks(t *testing.T) {
	tasks := loadEvalTasks(t)
	metrics := testutil.LoadGoldenMetrics(t)
	ctx, root, st, coord, cleanup := setupEvalFixture(t)
	defer cleanup()

	reader, err := read.New(root)
	if err != nil {
		t.Fatal(err)
	}

	for _, task := range tasks {
		task := task
		t.Run(task.ID, func(t *testing.T) {
			switch {
			case task.Kind == "subtoken_fts":
				runSubtokenTask(t, ctx, st, coord, metrics, task)
			case task.Kind == "batch_read":
				runBatchReadTask(t, ctx, st, coord, reader, metrics, task)
			case task.Kind == "compact_wire":
				runCompactWireTask(t, ctx, st, coord, metrics)
			case task.Kind == "turn1_schema":
				runTurn1SchemaTask(t, ctx, root, st, coord, reader, metrics)
			case task.Kind == "stale_id":
				runStaleIDTask(t, ctx, root, st, coord, reader, task)
			case task.Query != "":
				runLocateTask(t, ctx, root, st, coord, metrics, task)
			case task.Callee != "":
				runTraceTask(t, ctx, st, coord, metrics, task)
			case task.Dir != "":
				runMapTask(t, ctx, st, coord, metrics, task)
			default:
				t.Fatalf("task %q has no recognized fields", task.ID)
			}
		})
	}
}

func runLocateTask(
	t *testing.T,
	ctx context.Context,
	repoRoot string,
	st *store.Store,
	coord *index.SyncCoordinator,
	metrics testutil.GoldenMetrics,
	task EvalTask,
) {
	hits, err := query.Search(ctx, st, coord, query.SearchOpts{
		Query: task.Query,
		Limit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}

	var found bool
	for _, hit := range hits {
		if hit.Symbol == task.ExpectSymbol && hit.FilePath == task.ExpectFile {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected %q in %q among hits: %+v", task.ExpectSymbol, task.ExpectFile, hits)
	}

	data, err := json.Marshal(hits)
	if err != nil {
		t.Fatal(err)
	}
	litosTokens := testutil.EstimateTokens(string(data))
	testutil.AssertMaxInt(t, "search_token_budget", metrics.Thresholds.SearchTokenBudget, litosTokens)

	grepOutput := simulateGrep(repoRoot, task.Query)
	grepTokens := testutil.EstimateTokens(grepOutput)
	if grepTokens == 0 {
		t.Fatal("grep simulation produced zero tokens")
	}
	ratio := float64(litosTokens) / float64(grepTokens)
	ratioMax := metrics.Thresholds.GrepVsLitosRatioMax
	if ratioMax <= 0 {
		ratioMax = grepVsLitosRatioMaxFallback
	}
	testutil.AssertMaxFloat(t, "grep_vs_litos_ratio_max", ratioMax, ratio)
}

func runSubtokenTask(
	t *testing.T,
	ctx context.Context,
	st *store.Store,
	coord *index.SyncCoordinator,
	metrics testutil.GoldenMetrics,
	task EvalTask,
) {
	assertSubtokenRecall(t, ctx, st, coord, task.Query, task.ExpectSymbol, task.ExpectFile)

	// Empty-doc_comment camelCase / ACRONYM recall under regex (+ ctags when available).
	if task.ID == "locate_subtoken_process_payment" {
		assertEmptyDocSubtokenRecall(t)
	}

	hits, err := query.Search(ctx, st, coord, query.SearchOpts{Query: task.Query, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(hits)
	if err != nil {
		t.Fatal(err)
	}
	testutil.AssertMaxInt(t, "search_token_budget", metrics.Thresholds.SearchTokenBudget, testutil.EstimateTokens(string(payload)))
}

func assertSubtokenRecall(
	t *testing.T,
	ctx context.Context,
	st *store.Store,
	coord *index.SyncCoordinator,
	q, expectSymbol, expectFile string,
) {
	t.Helper()
	hits, err := query.Search(ctx, st, coord, query.SearchOpts{Query: q, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var found *store.SearchHit
	for i := range hits {
		if hits[i].Symbol == expectSymbol && hits[i].FilePath == expectFile {
			found = &hits[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("subtoken search %q: expected %q in %q among %+v", q, expectSymbol, expectFile, hits)
	}
	if _, err := st.GetSymbolByID(found.SymbolID); err != nil {
		t.Fatalf("GetSymbolByID(%s): %v", found.SymbolID, err)
	}
}

func assertEmptyDocSubtokenRecall(t *testing.T) {
	t.Helper()
	extractors := []index.Extractor{index.NewRegexExtractor()}
	if cmd := index.CtagsCommand(); cmd != "" {
		extractors = append(extractors, index.NewCtagsExtractor(cmd))
	}

	src := `package billing

func ProcessPaymentMiddleware() error {
	return nil
}

func JWTTokenParser() error {
	return nil
}
`
	cases := []struct {
		query  string
		symbol string
	}{
		{"payment middleware", "ProcessPaymentMiddleware"},
		{"jwt token parser", "JWTTokenParser"},
	}

	for _, ext := range extractors {
		ext := ext
		t.Run("extractor_"+ext.Name(), func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "src", "billing", "middleware.go")
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}

			st, err := store.Open(root)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if _, err := index.Reindex(context.Background(), root, st, ext); err != nil {
				t.Fatal(err)
			}
			coord := index.NewSyncCoordinator(root, st, ext)
			ctx := context.Background()

			for _, tc := range cases {
				hits, err := query.Search(ctx, st, coord, query.SearchOpts{Query: tc.query, Limit: 10})
				if err != nil {
					t.Fatalf("%s: %v", tc.query, err)
				}
				var hit *store.SearchHit
				for i := range hits {
					if hits[i].Symbol == tc.symbol {
						hit = &hits[i]
						break
					}
				}
				if hit == nil {
					t.Fatalf("%s/%s: expected %q among %+v", ext.Name(), tc.query, tc.symbol, hits)
				}
				rec, err := st.GetSymbolByID(hit.SymbolID)
				if err != nil {
					t.Fatal(err)
				}
				if rec.DocComment != "" {
					t.Fatalf("%s/%s: DocComment = %q, want empty (name_tokens-only recall)", ext.Name(), tc.symbol, rec.DocComment)
				}
				if rec.Scope != "" {
					t.Fatalf("%s/%s: Scope = %q, want empty", ext.Name(), tc.symbol, rec.Scope)
				}
			}
		})
	}
}

func runBatchReadTask(
	t *testing.T,
	ctx context.Context,
	st *store.Store,
	coord *index.SyncCoordinator,
	reader *read.Reader,
	metrics testutil.GoldenMetrics,
	task EvalTask,
) {
	slices, err := query.ReadSymbols(ctx, st, coord, reader, query.ReadSymbolsOpts{
		SymbolIDs:      task.SymbolIDs,
		IncludeCallers: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(slices) != len(task.SymbolIDs) {
		t.Fatalf("len(slices) = %d, want %d", len(slices), len(task.SymbolIDs))
	}
	var payment *query.SymbolSlice
	for i := range slices {
		if slices[i].Error != "" {
			t.Fatalf("slice error for %s: %s", slices[i].SymbolID, slices[i].Error)
		}
		if strings.Contains(slices[i].SymbolID, "ProcessPayment") {
			payment = &slices[i]
		}
	}
	if payment == nil || payment.Source == "" {
		t.Fatalf("missing ProcessPayment body: %+v", slices)
	}
	if len(payment.Callers) < task.ExpectCallersMin {
		t.Fatalf("ProcessPayment callers = %d, want >= %d", len(payment.Callers), task.ExpectCallersMin)
	}

	compact := litosmcp.FormatSymbolSlices(slices)
	budget := metrics.Thresholds.BatchReadTokenBudget
	if budget <= 0 {
		budget = 800
	}
	testutil.AssertMaxInt(t, "batch_read_token_budget", budget, testutil.EstimateTokens(compact))
}

func runCompactWireTask(
	t *testing.T,
	ctx context.Context,
	st *store.Store,
	coord *index.SyncCoordinator,
	metrics testutil.GoldenMetrics,
) {
	ratioMax := metrics.Thresholds.MCPCompactRatioMax
	if ratioMax <= 0 {
		ratioMax = 0.6
	}

	hits, err := query.Search(ctx, st, coord, query.SearchOpts{Query: "payment processing", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	assertCompactRatio(t, "search", ratioMax, litosmcp.FormatSearchHits(hits), hits)

	outline, err := query.Outline(ctx, st, coord, "src/billing/billing.go")
	if err != nil {
		t.Fatal(err)
	}
	assertCompactRatio(t, "outline", ratioMax, litosmcp.FormatOutlineEntries(outline), outline)

	callers, err := query.FindCallers(ctx, st, coord, query.FindCallersOpts{Name: "ProcessPayment", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	assertCompactRatio(t, "callers", ratioMax, litosmcp.FormatCallers("ProcessPayment", callers.Hits), callers.Hits)

	dirMap, err := query.MapDirectory(ctx, st, coord, query.MapDirectoryOpts{Dir: "src/handlers"})
	if err != nil {
		t.Fatal(err)
	}
	assertCompactRatio(t, "map", ratioMax, litosmcp.FormatDirectoryMap(dirMap), dirMap)
}

func assertCompactRatio(t *testing.T, name string, maxRatio float64, compact string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	compactTokens := testutil.EstimateTokens(compact)
	jsonTokens := testutil.EstimateTokens(string(data))
	if jsonTokens == 0 {
		t.Fatalf("%s: json tokens is 0", name)
	}
	ratio := float64(compactTokens) / float64(jsonTokens)
	if ratio > maxRatio {
		t.Fatalf("%s: compact/json token ratio = %.2f (compact=%d json=%d), want <= %.2f",
			name, ratio, compactTokens, jsonTokens, maxRatio)
	}
}

func runTurn1SchemaTask(
	t *testing.T,
	ctx context.Context,
	root string,
	st *store.Store,
	coord *index.SyncCoordinator,
	reader *read.Reader,
	metrics testutil.GoldenMetrics,
) {
	budget := metrics.Thresholds.Turn1SchemaTokenBudget
	if budget <= 0 {
		budget = 800
	}

	clientTransport, serverTransport := mcpsdk.NewInMemoryTransports()
	server := litosmcp.NewServer(litosmcp.Config{
		RepoRoot:    root,
		Store:       st,
		Reader:      reader,
		Version:     "eval",
		Coordinator: coord,
	})
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()

	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "eval-client"}, nil)
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clientSession.Close()

	res, err := clientSession.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(res.Tools)
	if err != nil {
		t.Fatal(err)
	}
	tokens := testutil.EstimateTokens(string(data))
	if tokens >= budget {
		t.Fatalf("turn1_schema_token_budget: got %d, want < %d (bytes=%d)", tokens, budget, len(data))
	}
}

func runStaleIDTask(
	t *testing.T,
	ctx context.Context,
	root string,
	st *store.Store,
	coord *index.SyncCoordinator,
	reader *read.Reader,
	task EvalTask,
) {
	hits, err := query.Search(ctx, st, coord, query.SearchOpts{
		Query:     task.ExpectSymbol,
		NameMatch: "exact",
		Limit:     5,
	})
	if err != nil {
		t.Fatal(err)
	}
	var hit *store.SearchHit
	for i := range hits {
		if hits[i].Symbol == task.ExpectSymbol && hits[i].FilePath == task.ExpectFile {
			hit = &hits[i]
			break
		}
	}
	if hit == nil {
		t.Fatalf("expected %s before shift", task.ExpectSymbol)
	}
	canonical := hit.SymbolID
	legacy := canonical + "#" + strconv.Itoa(hit.StartLine)
	oldStart := hit.StartLine

	abs := filepath.Join(root, filepath.FromSlash(task.ExpectFile))
	raw, err := os.ReadFile(abs)
	if err != nil {
		t.Fatal(err)
	}
	shifted := append([]byte("// shifted for stale-id eval\n\n\n\n"), raw...)
	if err := os.WriteFile(abs, shifted, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := coord.SyncFile(ctx, task.ExpectFile); err != nil {
		t.Fatal(err)
	}

	rec, err := st.GetSymbolByID(canonical)
	if err != nil {
		t.Fatalf("canonical ID after shift: %v", err)
	}
	if rec.StartLine <= oldStart {
		t.Fatalf("expected start_line to shift past %d, got %d", oldStart, rec.StartLine)
	}

	slices, err := query.ReadSymbols(ctx, st, coord, reader, query.ReadSymbolsOpts{
		SymbolIDs: []string{canonical, legacy},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(slices) != 2 {
		t.Fatalf("len(slices) = %d, want 2", len(slices))
	}
	for _, s := range slices {
		if s.Error != "" {
			t.Fatalf("ReadSymbols(%s) error after shift: %s", s.SymbolID, s.Error)
		}
		if s.Source == "" {
			t.Fatalf("ReadSymbols(%s) empty source", s.SymbolID)
		}
		if !strings.Contains(s.SymbolID, task.ExpectSymbol) {
			t.Fatalf("resolved id %q missing %q", s.SymbolID, task.ExpectSymbol)
		}
	}
}

func runTraceTask(
	t *testing.T,
	ctx context.Context,
	st *store.Store,
	coord *index.SyncCoordinator,
	metrics testutil.GoldenMetrics,
	task EvalTask,
) {
	result, err := query.FindCallers(ctx, st, coord, query.FindCallersOpts{
		Name:  task.Callee,
		Limit: 20,
	})
	if err != nil {
		t.Fatal(err)
	}

	var found bool
	for _, hit := range result.Hits {
		if hit.EnclosingSymbol == task.ExpectEnclosing {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected enclosing %q among caller hits: %+v", task.ExpectEnclosing, result.Hits)
	}

	data, err := json.Marshal(result.Hits)
	if err != nil {
		t.Fatal(err)
	}
	tokens := testutil.EstimateTokens(string(data))
	testutil.AssertMaxInt(t, "callers_token_budget", metrics.Thresholds.CallersTokenBudget, tokens)
}

func runMapTask(
	t *testing.T,
	ctx context.Context,
	st *store.Store,
	coord *index.SyncCoordinator,
	metrics testutil.GoldenMetrics,
	task EvalTask,
) {
	result, err := query.MapDirectory(ctx, st, coord, query.MapDirectoryOpts{
		Dir: task.Dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.DefinitionCount < task.ExpectDefsMin {
		t.Fatalf("definition_count = %d, want >= %d", result.DefinitionCount, task.ExpectDefsMin)
	}

	var foundOutgoing bool
	for _, call := range result.OutgoingCalls {
		if call.CalleeName == task.ExpectOutgoingContains {
			foundOutgoing = true
			break
		}
	}
	if !foundOutgoing {
		t.Fatalf("expected outgoing call %q; got %+v", task.ExpectOutgoingContains, result.OutgoingCalls)
	}

	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	tokens := testutil.EstimateTokens(string(data))
	testutil.AssertMaxInt(t, "map_token_budget", metrics.Thresholds.MapTokenBudget, tokens)
}

// simulateGrep walks repoRoot and returns ripgrep-style lines for query tokens.
func simulateGrep(repoRoot, query string) string {
	tokens := strings.Fields(strings.ToLower(query))
	if len(tokens) == 0 {
		return ""
	}

	var b strings.Builder
	_ = filepath.WalkDir(repoRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".litos" {
				return filepath.SkipDir
			}
			return nil
		}

		rel, err := filepath.Rel(repoRoot, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)

		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		lines := strings.Split(string(data), "\n")
		for i, line := range lines {
			lower := strings.ToLower(line)
			matchesAll := true
			for _, tok := range tokens {
				if !strings.Contains(lower, tok) {
					matchesAll = false
					break
				}
			}
			if matchesAll {
				b.WriteString(rel)
				b.WriteByte(':')
				b.WriteString(strconv.Itoa(i + 1))
				b.WriteByte(':')
				b.WriteString(strings.TrimSpace(line))
				b.WriteByte('\n')
			}
		}
		return nil
	})
	return b.String()
}
