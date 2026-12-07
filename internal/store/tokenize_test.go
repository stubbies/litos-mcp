package store_test

import (
	"strings"
	"testing"

	"github.com/stubbies/litos-mcp/internal/store"
)

func TestSplitIdentifierTokens(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"ProcessPaymentMiddleware", "process payment middleware"},
		{"JWTVerification", "jwt verification"},
		{"parse_v2_url", "parse v2 url"},
		{"HTML5Parser", "html5 parser"},
		{"parseURLPath", "parse url path"},
		{"ProcessPayment", "process payment"},
		{"simple", "simple"},
		{"snake_case_name", "snake case name"},
		{"kebab-case-name", "kebab case name"},
		{"", ""},
		{"  ", ""},
		{"Already_Split", "already split"},
		{"getHTTPResponseCode", "get http response code"},
		{"XMLParser", "xml parser"},
		{"parseJSON", "parse json"},
	}
	for _, tc := range tests {
		got := strings.Join(store.SplitIdentifierTokens(tc.in), " ")
		if got != tc.want {
			t.Errorf("SplitIdentifierTokens(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestNameTokensFor(t *testing.T) {
	got := store.NameTokensFor("HandleCharge", "PaymentHandler")
	want := "handle charge payment handler"
	if got != want {
		t.Fatalf("NameTokensFor = %q, want %q", got, want)
	}
}

func TestBuildFTSQuery(t *testing.T) {
	tests := []struct {
		in, mode, want string
	}{
		{"", "and", `""`},
		{"  foo  ", "and", `"foo"`},
		{"jwt verification", "and", `"jwt" "verification"`},
		{"jwt verification", "or", `"jwt" OR "verification"`},
		{"ProcessPayment", "and", `("ProcessPayment" OR ("process" "payment"))`},
		{"ProcessPaymentMiddleware", "and", `("ProcessPaymentMiddleware" OR ("process" "payment" "middleware"))`},
		{"payment middleware", "and", `"payment" "middleware"`},
	}
	for _, tc := range tests {
		got := store.BuildFTSQuery(tc.in, tc.mode)
		if got != tc.want {
			t.Errorf("BuildFTSQuery(%q, %q) = %q, want %q", tc.in, tc.mode, got, tc.want)
		}
	}
}
