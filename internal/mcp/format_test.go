package mcp

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stubbies/litos-mcp/internal/index/treesitter"
	"github.com/stubbies/litos-mcp/internal/query"
	"github.com/stubbies/litos-mcp/internal/store"
	"github.com/stubbies/litos-mcp/internal/testutil"
)

func TestFormatSearchHits_FileGrouped(t *testing.T) {
	hits := []store.SearchHit{
		{
			SymbolID:  "src/billing/billing.go#function#ProcessPayment",
			FilePath:  "src/billing/billing.go",
			StartLine: 56,
			EndLine:   82,
			Signature: "func ProcessPayment(svc *BillingService, req PaymentRequest) (*PaymentResult, error)",
		},
		{
			SymbolID:  "src/billing/billing.go#function#RefundPayment",
			FilePath:  "src/billing/billing.go",
			StartLine: 90,
			EndLine:   100,
			Signature: "func RefundPayment()",
		},
		{
			SymbolID:  "src/handlers/payment.go#function#PaymentHandler.HandleCharge",
			FilePath:  "src/handlers/payment.go",
			StartLine: 21,
			EndLine:   33,
		},
	}

	got := FormatSearchHits(hits)
	wantParts := []string{
		"# src/billing/billing.go",
		"src/billing/billing.go#function#ProcessPayment L56-82 | func ProcessPayment",
		"src/billing/billing.go#function#RefundPayment L90-100 | func RefundPayment()",
		"# src/handlers/payment.go",
		"src/handlers/payment.go#function#PaymentHandler.HandleCharge L21-33",
	}
	for _, part := range wantParts {
		if !strings.Contains(got, part) {
			t.Fatalf("format missing %q\n%s", part, got)
		}
	}
}

func TestFormatCallers_Compact(t *testing.T) {
	hits := []store.CallerHit{
		{
			CalleeName:        "ProcessPayment",
			Qualifier:         "billing",
			FilePath:          "src/handlers/payment.go",
			Line:              27,
			Col:               25,
			EnclosingSymbolID: "src/handlers/payment.go#function#PaymentHandler.HandleCharge",
		},
	}
	got := FormatCallers("ProcessPayment", hits)
	if !strings.Contains(got, "callers of ProcessPayment (1):") {
		t.Fatalf("missing header: %s", got)
	}
	want := "src/handlers/payment.go:27:25 <- src/handlers/payment.go#function#PaymentHandler.HandleCharge [billing.ProcessPayment]"
	if !strings.Contains(got, want) {
		t.Fatalf("missing caller line %q\n%s", want, got)
	}
}

func TestFormatDirectoryMap_Compact(t *testing.T) {
	result := store.DirectoryMap{
		Dir:               "src/handlers",
		DefinitionCount:   3,
		OutgoingCallCount: 2,
		Definitions: []store.OutlineEntry{
			{
				SymbolID:  "src/handlers/payment.go#function#PaymentHandler.HandleCharge",
				StartLine: 21,
				EndLine:   33,
				Signature: "func (h *PaymentHandler) HandleCharge(w http.ResponseWriter, r *http.Request)",
			},
		},
		OutgoingCalls: []store.OutgoingCallEntry{
			{
				CalleeName:        "ProcessPayment",
				FilePath:          "src/handlers/payment.go",
				Line:              27,
				EnclosingSymbolID: "src/handlers/payment.go#function#PaymentHandler.HandleCharge",
			},
		},
	}
	got := FormatDirectoryMap(result)
	if !strings.Contains(got, "dir: src/handlers (defs: 3, calls: 2)") {
		t.Fatalf("missing dir header: %s", got)
	}
	if !strings.Contains(got, "defs:") || !strings.Contains(got, "calls:") {
		t.Fatalf("missing defs/calls sections: %s", got)
	}
	if !strings.Contains(got, "src/handlers/payment.go:27 ProcessPayment <-") {
		t.Fatalf("missing call line: %s", got)
	}
}

func TestFormatSymbolSlices_CallersCallees(t *testing.T) {
	slices := []query.SymbolSlice{
		{
			SymbolID:  "src/billing/billing.go#function#ProcessPayment",
			StartLine: 56,
			EndLine:   82,
			Source:    "56\tfunc ProcessPayment() {\n82\t}\n",
			Callers: []store.CallerHit{
				{
					FilePath:          "src/handlers/payment.go",
					Line:              27,
					EnclosingSymbolID: "src/handlers/payment.go#function#PaymentHandler.HandleCharge",
				},
			},
			Callees: []store.OutgoingCallEntry{
				{CalleeName: "Now"},
				{CalleeName: "Record"},
				{CalleeName: "Now"},
			},
		},
	}
	got := FormatSymbolSlices(slices)
	if !strings.Contains(got, "=== src/billing/billing.go#function#ProcessPayment (L56-82) ===") {
		t.Fatalf("missing header: %s", got)
	}
	if !strings.Contains(got, "callers (1): src/handlers/payment.go:27 <-") {
		t.Fatalf("missing callers: %s", got)
	}
	if !strings.Contains(got, "callees (2): Now, Record") {
		t.Fatalf("missing callees: %s", got)
	}
}

func TestFormatDiffImpact_Compact(t *testing.T) {
	result := query.DiffImpactResult{
		Base:              "HEAD",
		ModifiedFileCount: 1,
		ModifiedSymbols: []query.ImpactedSymbol{
			{
				SymbolID:  "src/billing/billing.go#function#ProcessPayment",
				StartLine: 56,
				EndLine:   82,
				Signature: "func ProcessPayment()",
				Callers: []store.CallerHit{
					{
						FilePath:          "src/handlers/payment.go",
						Line:              27,
						EnclosingSymbolID: "src/handlers/payment.go#function#PaymentHandler.HandleCharge",
					},
				},
			},
		},
		UnscopedHunks: []query.UnscopedHunk{
			{FilePath: "go.mod", StartLine: 3, EndLine: 3},
		},
		DeletedFiles: []string{"old.go"},
	}
	got := FormatDiffImpact(result)
	for _, part := range []string{
		"diff impact (base=HEAD, files=1):",
		"changed symbols (1):",
		"src/billing/billing.go#function#ProcessPayment L56-82 | func ProcessPayment()",
		"callers (1): src/handlers/payment.go:27 <-",
		"unscoped hunks (1):",
		"go.mod L3-3",
		"deleted files (1):",
		"old.go",
	} {
		if !strings.Contains(got, part) {
			t.Fatalf("format missing %q\n%s", part, got)
		}
	}
}

func TestFormatCheckFile_OKAndErrors(t *testing.T) {
	ok := FormatCheckFile(query.CheckFileResult{FilePath: "main.go", OK: true})
	if ok != "ok main.go" {
		t.Fatalf("ok format = %q", ok)
	}

	got := FormatCheckFile(query.CheckFileResult{
		FilePath: "broken.go",
		OK:       false,
		Errors: []treesitter.ParseError{
			{Line: 4, Col: 5, Message: "expected expression"},
		},
	})
	if !strings.Contains(got, "errors broken.go (1):") {
		t.Fatalf("missing errors header: %s", got)
	}
	if !strings.Contains(got, "  L4:5 expected expression") {
		t.Fatalf("missing error line: %s", got)
	}
}

func TestFormatCompact_TokenSavingsVsJSON(t *testing.T) {
	hits := []store.SearchHit{
		{
			SymbolID:  "src/billing/billing.go#function#ProcessPayment",
			FilePath:  "src/billing/billing.go",
			Symbol:    "ProcessPayment",
			Kind:      "function",
			StartLine: 56,
			EndLine:   82,
			Scope:     "",
			Signature: "func ProcessPayment(svc *BillingService, req PaymentRequest) (*PaymentResult, error)",
			MatchedIn: "name",
		},
		{
			SymbolID:  "src/handlers/payment.go#function#PaymentHandler.HandleCharge",
			FilePath:  "src/handlers/payment.go",
			Symbol:    "HandleCharge",
			Kind:      "function",
			StartLine: 21,
			EndLine:   33,
			Scope:     "PaymentHandler",
			Signature: "func (h *PaymentHandler) HandleCharge(w http.ResponseWriter, r *http.Request)",
			MatchedIn: "name",
		},
		{
			SymbolID:  "src/billing/billing.go#function#RefundPayment",
			FilePath:  "src/billing/billing.go",
			Symbol:    "RefundPayment",
			Kind:      "function",
			StartLine: 90,
			EndLine:   110,
			MatchedIn: "name",
		},
	}
	assertSavings(t, "search", FormatSearchHits(hits), hits)

	entries := []store.OutlineEntry{
		{
			SymbolID:  "src/billing/billing.go#function#ProcessPayment",
			FilePath:  "src/billing/billing.go",
			Symbol:    "ProcessPayment",
			Kind:      "function",
			StartLine: 56,
			EndLine:   82,
			Signature: "func ProcessPayment()",
		},
		{
			SymbolID:  "src/billing/billing.go#function#RefundPayment",
			FilePath:  "src/billing/billing.go",
			Symbol:    "RefundPayment",
			Kind:      "function",
			StartLine: 90,
			EndLine:   110,
		},
	}
	assertSavings(t, "outline", FormatOutlineEntries(entries), entries)

	callers := []store.CallerHit{
		{
			CalleeName:        "ProcessPayment",
			FilePath:          "src/handlers/payment.go",
			Line:              27,
			Col:               25,
			EnclosingSymbol:   "HandleCharge",
			EnclosingKind:     "function",
			EnclosingScope:    "PaymentHandler",
			EnclosingSymbolID: "src/handlers/payment.go#function#PaymentHandler.HandleCharge",
		},
	}
	assertSavings(t, "callers", FormatCallers("ProcessPayment", callers), callers)

	dirMap := store.DirectoryMap{
		Dir:               "src/handlers",
		DefinitionCount:   3,
		OutgoingCallCount: 2,
		Definitions:       entries,
		OutgoingCalls: []store.OutgoingCallEntry{
			{
				CalleeName:        "ProcessPayment",
				FilePath:          "src/handlers/payment.go",
				Line:              27,
				EnclosingSymbolID: "src/handlers/payment.go#function#PaymentHandler.HandleCharge",
			},
			{
				CalleeName:        "RefundPayment",
				FilePath:          "src/handlers/payment.go",
				Line:              40,
				EnclosingSymbolID: "src/handlers/payment.go#function#PaymentHandler.HandleRefund",
			},
		},
	}
	assertSavings(t, "map", FormatDirectoryMap(dirMap), dirMap)
}

func assertSavings(t *testing.T, name string, compact string, v any) {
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
	if ratio > 0.60 {
		t.Fatalf("%s: compact/json token ratio = %.2f (compact=%d json=%d), want <= 0.60\ncompact:\n%s\njson:\n%s",
			name, ratio, compactTokens, jsonTokens, compact, data)
	}
}
