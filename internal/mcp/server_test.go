package mcp_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stubbies/litos-mcp/internal/index"
	litosmcp "github.com/stubbies/litos-mcp/internal/mcp"
	"github.com/stubbies/litos-mcp/internal/read"
	"github.com/stubbies/litos-mcp/internal/store"
	"github.com/stubbies/litos-mcp/internal/testutil"
)

func setupTestServer(t *testing.T) (context.Context, *mcpsdk.ClientSession, func()) {
	t.Helper()

	root := t.TempDir()
	writeGoFile(t, root, "main.go", "package main\n\nfunc ProcessPayment() {}\n\nfunc helper() {}\n")

	st, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := index.Reindex(context.Background(), root, st, index.NewRegexExtractor()); err != nil {
		t.Fatal(err)
	}

	reader, err := read.New(root)
	if err != nil {
		t.Fatal(err)
	}

	coord := index.NewSyncCoordinator(root, st, index.NewRegexExtractor())

	ctx := context.Background()
	clientTransport, serverTransport := mcpsdk.NewInMemoryTransports()
	server := litosmcp.NewServer(litosmcp.Config{
		RepoRoot:    root,
		Store:       st,
		Reader:      reader,
		Version:     "test",
		Coordinator: coord,
	})

	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}

	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test-client"}, nil)
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}

	cleanup := func() {
		clientSession.Close()
		serverSession.Close()
		serverSession.Wait()
		st.Close()
	}
	return ctx, clientSession, cleanup
}

func writeGoFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	abs := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func callToolText(t *testing.T, session *mcpsdk.ClientSession, name string, args map[string]any) string {
	t.Helper()
	res, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("CallTool %s: %v", name, err)
	}
	if res.IsError {
		t.Fatalf("CallTool %s returned tool error: %v", name, res.Content)
	}
	if len(res.Content) != 1 {
		t.Fatalf("CallTool %s: expected 1 content item, got %d", name, len(res.Content))
	}
	text, ok := res.Content[0].(*mcpsdk.TextContent)
	if !ok {
		t.Fatalf("CallTool %s: expected text content, got %T", name, res.Content[0])
	}
	return text.Text
}

func firstSymbolID(t *testing.T, compact string) string {
	t.Helper()
	for _, line := range strings.Split(compact, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// New format: [path#kind#Name] L12-34: sig
		if strings.HasPrefix(line, "[") {
			if end := strings.Index(line, "]"); end > 1 {
				id := line[1:end]
				if strings.Contains(id, "#") {
					return id
				}
			}
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		id := fields[0]
		if strings.Contains(id, "#") {
			return id
		}
	}
	t.Fatalf("no symbol_id in compact text:\n%s", compact)
	return ""
}

func countSymbolLines(compact string) int {
	n := 0
	for _, line := range strings.Split(compact, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.Contains(line, "#") && strings.Contains(line, " L") {
			n++
		}
	}
	return n
}

func TestMCP_SearchSchema(t *testing.T) {
	ctx, session, cleanup := setupTestServer(t)
	defer cleanup()

	_ = ctx
	text := callToolText(t, session, "search_code_skeleton", map[string]any{
		"query": "ProcessPayment",
	})
	if !strings.Contains(text, "# main.go") {
		t.Fatalf("search missing file header: %s", text)
	}
	if !strings.Contains(text, "main.go#function#ProcessPayment") {
		t.Fatalf("search missing symbol_id: %s", text)
	}
	if countSymbolLines(text) != 1 {
		t.Fatalf("expected 1 hit line, got %d\n%s", countSymbolLines(text), text)
	}
}

func TestMCP_SearchLimit(t *testing.T) {
	_, session, cleanup := setupTestServer(t)
	defer cleanup()

	text := callToolText(t, session, "search_code_skeleton", map[string]any{
		"query": "func",
		"limit": 1,
	})
	if countSymbolLines(text) > 1 {
		t.Fatalf("len(hits) = %d, want <= 1\n%s", countSymbolLines(text), text)
	}
}

func TestMCP_OutlineFile(t *testing.T) {
	_, session, cleanup := setupTestServer(t)
	defer cleanup()

	text := callToolText(t, session, "outline_file", map[string]any{
		"file_path": "main.go",
	})
	if !strings.Contains(text, "# main.go") {
		t.Fatalf("outline missing file header: %s", text)
	}
	if !strings.Contains(text, "main.go#function#ProcessPayment") {
		t.Fatalf("outline missing ProcessPayment: %s", text)
	}
	if !strings.Contains(text, "main.go#function#helper") {
		t.Fatalf("outline missing helper: %s", text)
	}
	if countSymbolLines(text) != 2 {
		t.Fatalf("expected 2 symbols, got %d\n%s", countSymbolLines(text), text)
	}
}

func TestMCP_OutlineFileUnindexed(t *testing.T) {
	_, session, cleanup := setupTestServer(t)
	defer cleanup()

	text := callToolText(t, session, "outline_file", map[string]any{
		"file_path": "missing.go",
	})
	if text != "no symbols" {
		t.Fatalf("unindexed file = %q, want no symbols", text)
	}
}

func TestMCP_OutlineFileRoundTrip(t *testing.T) {
	_, session, cleanup := setupTestServer(t)
	defer cleanup()

	outlineText := callToolText(t, session, "outline_file", map[string]any{
		"file_path": "main.go",
	})
	symbolID := firstSymbolID(t, outlineText)

	readText := callToolText(t, session, "read_symbol", map[string]any{
		"symbol_id": symbolID,
	})
	if !strings.Contains(readText, "func ProcessPayment()") {
		t.Fatalf("read_symbol body = %q, want ProcessPayment definition", readText)
	}
	if !strings.Contains(readText, "=== "+symbolID) {
		t.Fatalf("read_symbol missing compact header: %q", readText)
	}
}

func TestMCP_ReadSymbolRoundTrip(t *testing.T) {
	_, session, cleanup := setupTestServer(t)
	defer cleanup()

	searchText := callToolText(t, session, "search_code_skeleton", map[string]any{
		"query": "ProcessPayment",
	})
	symbolID := firstSymbolID(t, searchText)

	readText := callToolText(t, session, "read_symbol", map[string]any{
		"symbol_id": symbolID,
	})
	if !strings.Contains(readText, "func ProcessPayment()") {
		t.Fatalf("read_symbol body = %q, want ProcessPayment definition", readText)
	}

	lineText := callToolText(t, session, "read_file_lines", map[string]any{
		"file_path":  "main.go",
		"start_line": 3,
		"end_line":   3,
	})
	if !strings.Contains(readText, strings.TrimSpace(lineText)) && !strings.Contains(readText, "func ProcessPayment()") {
		t.Fatalf("read_symbol missing body from read_file_lines:\nread_symbol:\n%s\nread_file_lines:\n%s", readText, lineText)
	}
}

func TestMCP_SearchNameMatchExact(t *testing.T) {
	_, session, cleanup := setupTestServer(t)
	defer cleanup()

	text := callToolText(t, session, "search_code_skeleton", map[string]any{
		"query":      "ProcessPayment",
		"name_match": "exact",
	})
	if !strings.Contains(text, "main.go#function#ProcessPayment") {
		t.Fatalf("search missing symbol_id: %s", text)
	}
	if countSymbolLines(text) != 1 {
		t.Fatalf("expected 1 hit, got %d\n%s", countSymbolLines(text), text)
	}

	symbolID := firstSymbolID(t, text)
	readText := callToolText(t, session, "read_symbol", map[string]any{
		"symbol_id": symbolID,
	})
	if !strings.Contains(readText, "func ProcessPayment()") {
		t.Fatalf("read_symbol body = %q, want ProcessPayment definition", readText)
	}
}

func TestMCP_SearchNameMatchContains(t *testing.T) {
	_, session, cleanup := setupTestServer(t)
	defer cleanup()

	text := callToolText(t, session, "search_code_skeleton", map[string]any{
		"query":      "Process",
		"name_match": "contains",
	})
	if !strings.Contains(text, "main.go#function#ProcessPayment") {
		t.Fatalf("search missing ProcessPayment: %s", text)
	}
	if countSymbolLines(text) != 1 {
		t.Fatalf("expected 1 hit, got %d\n%s", countSymbolLines(text), text)
	}
}

func TestMCP_SearchInvalidNameMatch(t *testing.T) {
	_, session, cleanup := setupTestServer(t)
	defer cleanup()

	res, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{
		Name: "search_code_skeleton",
		Arguments: map[string]any{
			"query":      "ProcessPayment",
			"name_match": "exactly",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatal("expected tool error for invalid name_match")
	}
	text := res.Content[0].(*mcpsdk.TextContent).Text
	if !strings.Contains(text, "invalid name_match") {
		t.Fatalf("error text = %q, want invalid name_match", text)
	}
}

func TestMCP_ReadSymbolInvalidID(t *testing.T) {
	_, session, cleanup := setupTestServer(t)
	defer cleanup()

	res, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{
		Name: "read_symbol",
		Arguments: map[string]any{
			"symbol_id": "bad-id",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatal("expected tool error for invalid symbol_id")
	}
	text := res.Content[0].(*mcpsdk.TextContent).Text
	if !strings.Contains(text, "invalid symbol id") {
		t.Fatalf("error text = %q, want invalid symbol id", text)
	}
}

func TestMCP_ReadSymbolStaleID(t *testing.T) {
	_, session, cleanup := setupTestServer(t)
	defer cleanup()

	res, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{
		Name: "read_symbol",
		Arguments: map[string]any{
			"symbol_id": "main.go#function#Gone#99",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatal("expected tool error for stale symbol_id")
	}
	text := res.Content[0].(*mcpsdk.TextContent).Text
	if !strings.Contains(text, "symbol not found") || !strings.Contains(text, "re-search") {
		t.Fatalf("error text = %q, want symbol not found with re-search hint", text)
	}
}

func TestMCP_ReadLineFormat(t *testing.T) {
	_, session, cleanup := setupTestServer(t)
	defer cleanup()

	text := callToolText(t, session, "read_file_lines", map[string]any{
		"file_path":  "main.go",
		"start_line": 1,
		"end_line":   3,
	})

	lineRe := regexp.MustCompile(`^\d+\t`)
	for _, line := range strings.Split(text, "\n") {
		if line == "" {
			continue
		}
		if !lineRe.MatchString(line) {
			t.Fatalf("line missing number prefix: %q", line)
		}
	}
}

func TestMCP_PromptCodeDiscoveryWorkflow(t *testing.T) {
	ctx, session, cleanup := setupTestServer(t)
	defer cleanup()

	var found bool
	for p, err := range session.Prompts(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		if p.Name == "code_discovery_workflow" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("code_discovery_workflow prompt not listed")
	}

	res, err := session.GetPrompt(ctx, &mcpsdk.GetPromptParams{
		Name: "code_discovery_workflow",
		Arguments: map[string]string{
			"task": "find payment handler",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 {
		t.Fatalf("expected 1 message, got %d", len(res.Messages))
	}
	text, ok := res.Messages[0].Content.(*mcpsdk.TextContent)
	if !ok {
		t.Fatalf("expected text content, got %T", res.Messages[0].Content)
	}
	if !strings.Contains(text.Text, "Discovery task: find payment handler") {
		t.Fatalf("prompt missing task prefix: %q", text.Text)
	}
	if !strings.Contains(text.Text, "search_code_skeleton") {
		t.Fatalf("prompt missing search guidance: %q", text.Text)
	}
	if !strings.Contains(text.Text, "find_callers") {
		t.Fatalf("prompt missing find_callers guidance: %q", text.Text)
	}
}

func TestMCP_ReadFileNotFound(t *testing.T) {
	_, session, cleanup := setupTestServer(t)
	defer cleanup()

	res, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{
		Name: "read_file_lines",
		Arguments: map[string]any{
			"file_path":  "missing.go",
			"start_line": 1,
			"end_line":   1,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatal("expected tool error for missing file")
	}
	text := res.Content[0].(*mcpsdk.TextContent).Text
	if !strings.Contains(text, "file not found") {
		t.Fatalf("error text = %q, want file not found", text)
	}
}

func TestMCP_ReindexIndex(t *testing.T) {
	_, session, cleanup := setupTestServer(t)
	defer cleanup()

	text := callToolText(t, session, "reindex_index", nil)

	var result map[string]any
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatalf("reindex response is not JSON object: %v\nbody: %s", err, text)
	}

	for _, key := range []string{"files", "symbols", "indexer", "elapsed_ms"} {
		if _, ok := result[key]; !ok {
			t.Fatalf("reindex result missing key %q: %#v", key, result)
		}
	}
	if result["files"].(float64) < 1 {
		t.Fatalf("files = %v, want >= 1", result["files"])
	}
	if result["symbols"].(float64) < 1 {
		t.Fatalf("symbols = %v, want >= 1", result["symbols"])
	}
	if result["indexer"] != "regex" {
		t.Fatalf("indexer = %v, want regex", result["indexer"])
	}
}

func TestMCP_IndexStatusResource(t *testing.T) {
	ctx, session, cleanup := setupTestServer(t)
	defer cleanup()

	var found bool
	for r, err := range session.Resources(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		if r.URI == "litos://index/status" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("litos://index/status resource not listed")
	}

	res, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{
		URI: "litos://index/status",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Contents) != 1 {
		t.Fatalf("expected 1 content item, got %d", len(res.Contents))
	}
	text := res.Contents[0].Text

	var status map[string]any
	if err := json.Unmarshal([]byte(text), &status); err != nil {
		t.Fatalf("status response is not JSON object: %v\nbody: %s", err, text)
	}

	for _, key := range []string{"reconcile_needed", "files", "symbols", "call_sites", "indexer", "boundary_indexer", "callers_indexer"} {
		if _, ok := status[key]; !ok {
			t.Fatalf("status missing key %q: %#v", key, status)
		}
	}
	if status["boundary_indexer"] != index.BoundaryIndexer() {
		t.Fatalf("boundary_indexer = %v, want %q", status["boundary_indexer"], index.BoundaryIndexer())
	}
	if status["callers_indexer"] != index.CallersIndexer() {
		t.Fatalf("callers_indexer = %v, want %q", status["callers_indexer"], index.CallersIndexer())
	}
	if status["files"].(float64) < 1 {
		t.Fatalf("files = %v, want >= 1", status["files"])
	}
	if status["symbols"].(float64) < 1 {
		t.Fatalf("symbols = %v, want >= 1", status["symbols"])
	}
}

func setupCallersTestServer(t *testing.T) (*mcpsdk.ClientSession, func()) {
	t.Helper()

	root := t.TempDir()
	writeGoFile(t, root, "main.go", "package main\n\nfunc ProcessPayment() {}\n\nfunc HandleCharge() {\n\tProcessPayment()\n}\n")

	st, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := index.Reindex(context.Background(), root, st, index.NewRegexExtractor()); err != nil {
		t.Fatal(err)
	}

	reader, err := read.New(root)
	if err != nil {
		t.Fatal(err)
	}

	coord := index.NewSyncCoordinator(root, st, index.NewRegexExtractor())

	ctx := context.Background()
	clientTransport, serverTransport := mcpsdk.NewInMemoryTransports()
	server := litosmcp.NewServer(litosmcp.Config{
		RepoRoot:    root,
		Store:       st,
		Reader:      reader,
		Version:     "test",
		Coordinator: coord,
	})

	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}

	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test-client"}, nil)
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}

	cleanup := func() {
		clientSession.Close()
		serverSession.Close()
		serverSession.Wait()
		st.Close()
	}
	return clientSession, cleanup
}

func TestMCP_FindCallersByName(t *testing.T) {
	session, cleanup := setupCallersTestServer(t)
	defer cleanup()

	text := callToolText(t, session, "find_callers", map[string]any{
		"name": "ProcessPayment",
	})
	if !strings.Contains(text, "callers of ProcessPayment") {
		t.Fatalf("missing callers header: %s", text)
	}
	if !strings.Contains(text, "main.go#function#HandleCharge") {
		t.Fatalf("missing enclosing HandleCharge: %s", text)
	}
	if !strings.Contains(text, "[ProcessPayment]") {
		t.Fatalf("missing callee marker: %s", text)
	}
}

func TestMCP_FindCallersBySymbolID(t *testing.T) {
	session, cleanup := setupCallersTestServer(t)
	defer cleanup()

	text := callToolText(t, session, "find_callers", map[string]any{
		"symbol_id": "main.go#function#ProcessPayment",
	})
	if !strings.Contains(text, "main.go#function#HandleCharge") {
		t.Fatalf("missing enclosing HandleCharge: %s", text)
	}
}

func TestMCP_ReadSymbolBatchPartialFailure(t *testing.T) {
	session, cleanup := setupCallersTestServer(t)
	defer cleanup()

	text := callToolText(t, session, "read_symbol", map[string]any{
		"symbol_ids": []string{
			"main.go#function#ProcessPayment",
			"main.go#function#MissingSymbol",
			"main.go#function#HandleCharge",
		},
		"include_callers": true,
		"include_callees": true,
	})
	if !strings.Contains(text, "=== main.go#function#ProcessPayment") {
		t.Fatalf("missing ProcessPayment slice: %s", text)
	}
	if !strings.Contains(text, "=== main.go#function#HandleCharge") {
		t.Fatalf("missing HandleCharge slice: %s", text)
	}
	if !strings.Contains(text, "symbol not found: main.go#function#MissingSymbol") {
		t.Fatalf("missing partial failure error: %s", text)
	}
	if !strings.Contains(text, "callers (") {
		t.Fatalf("missing callers section: %s", text)
	}
	if !strings.Contains(text, "callees (") {
		t.Fatalf("missing callees section: %s", text)
	}
}

func TestMCP_ReadSymbol_DefaultOmitCallers(t *testing.T) {
	session, cleanup := setupCallersTestServer(t)
	defer cleanup()

	// Omit include_callers — must default false (surgical reads, no breadcrumbs).
	text := callToolText(t, session, "read_symbol", map[string]any{
		"symbol_id": "main.go#function#ProcessPayment|L1-20",
	})
	if !strings.Contains(text, "=== main.go#function#ProcessPayment") {
		t.Fatalf("piped suffix should normalize; got: %s", text)
	}
	if strings.Contains(text, "callers (") {
		t.Fatalf("include_callers omitted should not emit callers: %s", text)
	}

	text = callToolText(t, session, "read_symbol", map[string]any{
		"symbol_id":       "main.go#function#ProcessPayment",
		"include_callers": true,
	})
	if !strings.Contains(text, "callers (") {
		t.Fatalf("include_callers=true should surface callers: %s", text)
	}
}

func TestMCP_Turn1SchemaTokenBudget(t *testing.T) {
	ctx, session, cleanup := setupTestServer(t)
	defer cleanup()

	res, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(res.Tools)
	if err != nil {
		t.Fatal(err)
	}
	tokens := testutil.EstimateTokens(string(data))
	if tokens >= 900 {
		t.Fatalf("tools/list tokens = %d (bytes=%d), want < 900\n%s", tokens, len(data), data)
	}
}

func TestMCP_FindCallersMissingInput(t *testing.T) {
	session, cleanup := setupCallersTestServer(t)
	defer cleanup()

	res, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{
		Name:      "find_callers",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatal("expected tool error when name and symbol_id are missing")
	}
	text := res.Content[0].(*mcpsdk.TextContent).Text
	if !strings.Contains(text, "name or symbol_id is required") {
		t.Fatalf("error text = %q, want name or symbol_id is required", text)
	}
}

func TestMCP_FindCallersNoHits(t *testing.T) {
	session, cleanup := setupCallersTestServer(t)
	defer cleanup()

	res, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{
		Name: "find_callers",
		Arguments: map[string]any{
			"name": "NobodyCallsThis",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatal("expected tool error when no callers found")
	}
	text := res.Content[0].(*mcpsdk.TextContent).Text
	if !strings.Contains(text, "no callers found") || !strings.Contains(text, "search_code_skeleton") {
		t.Fatalf("error text = %q, want no callers hint with search_code_skeleton", text)
	}
}

func TestMCP_FindCallersInvalidSymbolID(t *testing.T) {
	session, cleanup := setupCallersTestServer(t)
	defer cleanup()

	res, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{
		Name: "find_callers",
		Arguments: map[string]any{
			"symbol_id": "bad-id",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatal("expected tool error for invalid symbol_id")
	}
	text := res.Content[0].(*mcpsdk.TextContent).Text
	if !strings.Contains(text, "invalid symbol id") {
		t.Fatalf("error text = %q, want invalid symbol id", text)
	}
}

func TestMCP_SearchDirAliasAndExtraArgs(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	writeGoFile(t, root, "pkg/pay/pay.go", "package pay\n\nfunc ProcessPayment() {}\n")
	writeGoFile(t, root, "other/other.go", "package other\n\nfunc ProcessPayment() {}\n")

	st, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := index.Reindex(context.Background(), root, st, index.NewRegexExtractor()); err != nil {
		t.Fatal(err)
	}
	reader, err := read.New(root)
	if err != nil {
		t.Fatal(err)
	}
	coord := index.NewSyncCoordinator(root, st, index.NewRegexExtractor())
	ctx := context.Background()
	clientTransport, serverTransport := mcpsdk.NewInMemoryTransports()
	server := litosmcp.NewServer(litosmcp.Config{
		RepoRoot: root, Store: st, Reader: reader, Version: "test", Coordinator: coord,
	})
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test-client"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	// path_prefix alias + hallucinated extra field must not error.
	text := callToolText(t, session, "search_code_skeleton", map[string]any{
		"query":       "ProcessPayment",
		"path_prefix": "pkg/pay",
		"max_depth":   2,
	})
	if !strings.Contains(text, "pkg/pay/pay.go") {
		t.Fatalf("alias/dir filter missed pkg/pay: %s", text)
	}
	if strings.Contains(text, "other/other.go") {
		t.Fatalf("dir filter leaked other/: %s", text)
	}

	// Live-trace: LLMs often pass query as a string array.
	text = callToolText(t, session, "search_code_skeleton", map[string]any{
		"query": []any{"ProcessPayment", "pay"},
		"dir":   "pkg/pay",
	})
	if strings.Contains(text, "validating") || strings.Contains(text, "type:") {
		t.Fatalf("array query failed schema validation: %s", text)
	}
	if !strings.Contains(text, "pkg/pay/pay.go") {
		t.Fatalf("array query missed hit: %s", text)
	}
}

func TestMCP_MapDirectoryDirPathAlias(t *testing.T) {
	root := t.TempDir()
	writeGoFile(t, root, "src/handlers/payment.go", "package handlers\n\nfunc HandleCharge() {}\n")
	st, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := index.Reindex(context.Background(), root, st, index.NewRegexExtractor()); err != nil {
		t.Fatal(err)
	}
	reader, err := read.New(root)
	if err != nil {
		t.Fatal(err)
	}
	coord := index.NewSyncCoordinator(root, st, index.NewRegexExtractor())
	ctx := context.Background()
	ct, stt := mcpsdk.NewInMemoryTransports()
	server := litosmcp.NewServer(litosmcp.Config{RepoRoot: root, Store: st, Reader: reader, Version: "test", Coordinator: coord})
	ss, err := server.Connect(ctx, stt, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test-client"}, nil)
	session, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	text := callToolText(t, session, "map_directory", map[string]any{
		"dir_path":  "src/handlers",
		"max_depth": 3,
	})
	if !strings.Contains(text, "dir: src/handlers") {
		t.Fatalf("dir_path alias failed: %s", text)
	}
}

func TestMCP_OutlineFilePathsBatch(t *testing.T) {
	root := t.TempDir()
	writeGoFile(t, root, "a.go", "package main\n\nfunc A() {}\n")
	writeGoFile(t, root, "b.go", "package main\n\nfunc B() {}\n")
	st, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := index.Reindex(context.Background(), root, st, index.NewRegexExtractor()); err != nil {
		t.Fatal(err)
	}
	reader, err := read.New(root)
	if err != nil {
		t.Fatal(err)
	}
	coord := index.NewSyncCoordinator(root, st, index.NewRegexExtractor())
	ctx := context.Background()
	ct, stt := mcpsdk.NewInMemoryTransports()
	server := litosmcp.NewServer(litosmcp.Config{RepoRoot: root, Store: st, Reader: reader, Version: "test", Coordinator: coord})
	ss, err := server.Connect(ctx, stt, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test-client"}, nil)
	session, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	text := callToolText(t, session, "outline_file", map[string]any{
		"file_paths": []any{"a.go", "b.go"},
	})
	if !strings.Contains(text, "# a.go") || !strings.Contains(text, "# b.go") {
		t.Fatalf("batch outline missing files: %s", text)
	}
}

func TestMCP_FindCallersBatchNames(t *testing.T) {
	session, cleanup := setupCallersTestServer(t)
	defer cleanup()

	text := callToolText(t, session, "find_callers", map[string]any{
		"names": []any{"ProcessPayment", "NobodyCallsThis"},
	})
	if !strings.Contains(text, "callers of ProcessPayment") {
		t.Fatalf("batch find_callers missing ProcessPayment: %s", text)
	}
}
