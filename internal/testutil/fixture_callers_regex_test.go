//go:build !treesitter

package testutil_test

import (
	"testing"

	"github.com/stubbies/litos-mcp/internal/store"
)

// Regex call extraction filters func/def/function declaration lines, so
// `func ProcessPayment(` is no longer indexed as a call site.
func TestFixtureFindCallers_RegexSkipsDeclaration(t *testing.T) {
	_, st, _ := freshFixture(t)
	hits, err := st.FindCallers("ProcessPayment", "", 20)
	if err != nil {
		t.Fatal(err)
	}

	for i := range hits {
		h := &hits[i]
		if h.FilePath == "src/billing/billing.go" && h.Line == 56 {
			t.Fatalf("unexpected regex false positive on func ProcessPayment declaration; hit=%+v", h)
		}
	}

	var realCall *store.CallerHit
	for i := range hits {
		h := &hits[i]
		if h.FilePath == "src/handlers/payment.go" {
			realCall = h
			break
		}
	}
	if realCall == nil {
		t.Fatalf("expected real caller in src/handlers/payment.go; got %+v", hits)
	}
	if realCall.Qualifier != "billing" {
		t.Fatalf("qualifier = %q, want billing", realCall.Qualifier)
	}
}
