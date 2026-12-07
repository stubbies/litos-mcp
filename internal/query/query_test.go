package query_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stubbies/litos-mcp/internal/index"
	"github.com/stubbies/litos-mcp/internal/query"
	"github.com/stubbies/litos-mcp/internal/read"
	"github.com/stubbies/litos-mcp/internal/store"
	"github.com/stubbies/litos-mcp/internal/testutil"
)

func setupQueryFixture(t *testing.T) (context.Context, *store.Store, *read.Reader, *index.SyncCoordinator, func()) {
	t.Helper()

	root := testutil.CopyFixtureRepo(t)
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

	cleanup := func() {
		st.Close()
	}
	return context.Background(), st, reader, coord, cleanup
}

func TestSearch_ProcessPayment(t *testing.T) {
	ctx, st, _, coord, cleanup := setupQueryFixture(t)
	defer cleanup()

	hits, err := query.Search(ctx, st, coord, query.SearchOpts{
		Query: "ProcessPayment",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) < 1 {
		t.Fatalf("len(hits) = %d, want >= 1", len(hits))
	}
	// Definition ranks above symbols that merely call ProcessPayment (callees FTS).
	if hits[0].Symbol != "ProcessPayment" {
		t.Fatalf("top symbol = %q, want ProcessPayment; hits=%+v", hits[0].Symbol, hits)
	}
}

func TestSearch_EmptyQuery(t *testing.T) {
	ctx, st, _, coord, cleanup := setupQueryFixture(t)
	defer cleanup()

	hits, err := query.Search(ctx, st, coord, query.SearchOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("len(hits) = %d, want 0", len(hits))
	}
}

func TestOutline_BillingFile(t *testing.T) {
	ctx, st, _, coord, cleanup := setupQueryFixture(t)
	defer cleanup()

	entries, err := query.Outline(ctx, st, coord, "src/billing/billing.go")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) < 1 {
		t.Fatalf("len(entries) = %d, want >= 1", len(entries))
	}

	var found bool
	for _, e := range entries {
		if e.Symbol == "ProcessPayment" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("ProcessPayment not in outline")
	}
}

func TestReadSymbol_RoundTrip(t *testing.T) {
	ctx, st, reader, coord, cleanup := setupQueryFixture(t)
	defer cleanup()

	hits, err := query.Search(ctx, st, coord, query.SearchOpts{
		Query:     "ProcessPayment",
		NameMatch: "exact",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatal("expected 1 search hit")
	}

	text, err := query.ReadSymbol(ctx, st, coord, reader, hits[0].SymbolID)
	if err != nil {
		t.Fatal(err)
	}
	if text == "" {
		t.Fatal("expected non-empty symbol text")
	}
}

func TestReadSymbols_BatchPartialFailureAndHop(t *testing.T) {
	ctx, st, reader, coord, cleanup := setupQueryFixture(t)
	defer cleanup()

	slices, err := query.ReadSymbols(ctx, st, coord, reader, query.ReadSymbolsOpts{
		SymbolIDs: []string{
			"src/billing/billing.go#function#ProcessPayment",
			"src/billing/billing.go#function#DoesNotExist",
			"src/handlers/payment.go#function#PaymentHandler.HandleCharge",
		},
		IncludeCallers: true,
		IncludeCallees: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(slices) != 3 {
		t.Fatalf("len(slices) = %d, want 3", len(slices))
	}

	var payment, missing, handle *query.SymbolSlice
	for i := range slices {
		switch {
		case slices[i].Error != "" && strings.Contains(slices[i].SymbolID, "DoesNotExist"):
			missing = &slices[i]
		case strings.Contains(slices[i].SymbolID, "ProcessPayment"):
			payment = &slices[i]
		case strings.Contains(slices[i].SymbolID, "HandleCharge"):
			handle = &slices[i]
		}
	}
	if payment == nil || payment.Source == "" || payment.Error != "" {
		t.Fatalf("ProcessPayment slice = %+v", payment)
	}
	if missing == nil || missing.Error == "" {
		t.Fatalf("expected missing symbol error, got %+v", missing)
	}
	if handle == nil || handle.Source == "" {
		t.Fatalf("HandleCharge slice = %+v", handle)
	}
	if payment.Callers == nil || len(payment.Callers) < 1 {
		t.Fatalf("expected callers on ProcessPayment, got %+v", payment.Callers)
	}
	if handle.Callees == nil {
		t.Fatal("expected callees slice on HandleCharge")
	}
	var sawProcessPayment bool
	for _, c := range handle.Callees {
		if c.CalleeName == "ProcessPayment" {
			sawProcessPayment = true
			break
		}
	}
	if !sawProcessPayment {
		t.Fatalf("HandleCharge callees missing ProcessPayment: %+v", handle.Callees)
	}
}

func TestReadSymbols_MaxCap(t *testing.T) {
	ctx, st, reader, coord, cleanup := setupQueryFixture(t)
	defer cleanup()

	ids := make([]string, query.MaxReadSymbols+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("src/billing/billing.go#function#Sym%d", i)
	}
	_, err := query.ReadSymbols(ctx, st, coord, reader, query.ReadSymbolsOpts{SymbolIDs: ids})
	if err == nil {
		t.Fatal("expected error when exceeding MaxReadSymbols")
	}
}

func TestFindCallers_ProcessPayment(t *testing.T) {
	ctx, st, _, coord, cleanup := setupQueryFixture(t)
	defer cleanup()

	result, err := query.FindCallers(ctx, st, coord, query.FindCallersOpts{
		Name: "ProcessPayment",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Hits) < 1 {
		t.Fatalf("len(hits) = %d, want >= 1", len(result.Hits))
	}

	var found bool
	for _, hit := range result.Hits {
		if hit.EnclosingSymbol == "HandleCharge" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("expected HandleCharge as enclosing symbol")
	}
}

func TestFindCallers_NoHits(t *testing.T) {
	ctx, st, _, coord, cleanup := setupQueryFixture(t)
	defer cleanup()

	_, err := query.FindCallers(ctx, st, coord, query.FindCallersOpts{
		Name: "NobodyCallsThis",
	})
	if !errors.Is(err, query.ErrNoCallers) {
		t.Fatalf("err = %v, want ErrNoCallers", err)
	}
}

func TestFindCallers_MissingInput(t *testing.T) {
	ctx, st, _, coord, cleanup := setupQueryFixture(t)
	defer cleanup()

	_, err := query.FindCallers(ctx, st, coord, query.FindCallersOpts{})
	if err == nil {
		t.Fatal("expected error for missing name and symbol_id")
	}
}

func TestMapDirectory_Handlers(t *testing.T) {
	ctx, st, _, coord, cleanup := setupQueryFixture(t)
	defer cleanup()

	result, err := query.MapDirectory(ctx, st, coord, query.MapDirectoryOpts{
		Dir: "src/handlers",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Dir != "src/handlers" {
		t.Fatalf("dir = %q, want src/handlers", result.Dir)
	}
	if result.DefinitionCount < 3 {
		t.Fatalf("definition_count = %d, want >= 3", result.DefinitionCount)
	}

	var handleCharge bool
	for _, def := range result.Definitions {
		if def.Symbol == "HandleCharge" {
			handleCharge = true
			break
		}
	}
	if !handleCharge {
		t.Fatalf("HandleCharge not in definitions: %+v", result.Definitions)
	}

	callees := make(map[string]bool)
	for _, call := range result.OutgoingCalls {
		callees[call.CalleeName] = true
	}
	if !callees["ProcessPayment"] {
		t.Fatalf("ProcessPayment not in outgoing calls: %+v", result.OutgoingCalls)
	}
	if !callees["RefundPayment"] {
		t.Fatalf("RefundPayment not in outgoing calls: %+v", result.OutgoingCalls)
	}
}

func TestMapDirectory_MissingDir(t *testing.T) {
	ctx, st, _, coord, cleanup := setupQueryFixture(t)
	defer cleanup()

	_, err := query.MapDirectory(ctx, st, coord, query.MapDirectoryOpts{})
	if err == nil {
		t.Fatal("expected error for missing dir")
	}
}

func TestFindCallers_BatchAndScopedName(t *testing.T) {
	ctx, st, _, coord, cleanup := setupQueryFixture(t)
	defer cleanup()

	batch, err := query.FindCallersBatch(ctx, st, coord, query.FindCallersOpts{
		Names: []string{"ProcessPayment", "NobodyCallsThis"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Results) != 2 {
		t.Fatalf("results = %d, want 2", len(batch.Results))
	}
	if len(batch.Results[0].Hits) < 1 {
		t.Fatalf("ProcessPayment should have callers")
	}

	// Scoped display name should reduce to bare method/func identifier.
	result, err := query.FindCallers(ctx, st, coord, query.FindCallersOpts{
		Name: "Billing.ProcessPayment",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.CalleeName != "ProcessPayment" {
		t.Fatalf("callee = %q, want ProcessPayment", result.CalleeName)
	}

	// names + symbol_ids for the same bare callee must not duplicate results.
	id := "src/billing/billing.go#function#ProcessPayment"
	deduped, err := query.FindCallersBatch(ctx, st, coord, query.FindCallersOpts{
		Names:     []string{"ProcessPayment", "RefundPayment"},
		SymbolIDs: []string{id},
	})
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]int{}
	for _, r := range deduped.Results {
		names[r.CalleeName]++
	}
	if names["ProcessPayment"] != 1 {
		t.Fatalf("ProcessPayment duplicated: %+v", names)
	}
	if names["RefundPayment"] != 1 {
		t.Fatalf("RefundPayment missing/duplicated: %+v", names)
	}
}
