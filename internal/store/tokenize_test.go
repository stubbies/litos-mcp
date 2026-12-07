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
		{"jwt verification", "and", `"jwt" AND "verification"`},
		{"jwt verification", "or", `"jwt" OR "verification"`},
		{"ProcessPayment", "and", `("ProcessPayment" OR ("process" "payment"))`},
		{"ProcessPaymentMiddleware", "and", `("ProcessPaymentMiddleware" OR ("process" "payment" "middleware"))`},
		{"payment middleware", "and", `"payment" AND "middleware"`},
		{".Available()", "and", `"Available"`},
		{"Foo|Bar", "or", `"Foo" OR "Bar"`},
		// Live-trace repro: camelCase clause + following terms must use explicit AND.
		{"HealthChecks Active healthy Available", "and",
			`("HealthChecks" OR ("health" "checks")) AND "Active" AND "healthy" AND "Available"`},
	}
	for _, tc := range tests {
		got := store.BuildFTSQuery(tc.in, tc.mode)
		if got != tc.want {
			t.Errorf("BuildFTSQuery(%q, %q) = %q, want %q", tc.in, tc.mode, got, tc.want)
		}
	}
}

func TestBuildFTSQuery_NoFTS5SyntaxError(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.UpsertFile(store.FileMeta{Path: "pkg/health.go", MtimeNs: 1, Size: 1}, []store.SymbolRecord{
		{Name: "HealthChecks", Kind: "type", StartLine: 1, EndLine: 5},
		{Name: "Active", Kind: "function", Scope: "HealthChecks", StartLine: 10, EndLine: 20},
		{Name: "Available", Kind: "function", Scope: "Upstream", StartLine: 30, EndLine: 40},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	queries := []string{
		"HealthChecks Active healthy Available",
		"ProcessPayment Available",
		`("broken`,
		".Available() Select",
		"LoadBalancing SelectionPolicy Select",
	}
	for _, q := range queries {
		fts := store.BuildFTSQuery(q, "and")
		if strings.Contains(fts, `""`) && fts != `""` {
			// empty query yields ""; otherwise doubled quotes only appear as escapes inside tokens
		}
		_, err := st.SearchWithOptions(q, 10, store.SearchOptions{MatchMode: "and"})
		if err != nil {
			t.Fatalf("Search(%q) FTS=%q err=%v", q, fts, err)
		}
	}
}

func TestSplitSearchTerms(t *testing.T) {
	got := store.SplitSearchTerms("ActiveHealthChecks doActiveHealthCheck, setAvailable | .Available()")
	want := []string{"ActiveHealthChecks", "doActiveHealthCheck", "setAvailable", "Available"}
	if len(got) != len(want) {
		t.Fatalf("SplitSearchTerms = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("SplitSearchTerms[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestStripIdentPunctuation(t *testing.T) {
	tests := map[string]string{
		".Available()": "Available",
		"`Select`":     "Select",
		"foo[]":        "foo",
		"  bar  ":      "bar",
	}
	for in, want := range tests {
		if got := store.StripIdentPunctuation(in); got != want {
			t.Errorf("StripIdentPunctuation(%q) = %q, want %q", in, got, want)
		}
	}
}
