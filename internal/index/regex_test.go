package index

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestRegexExtractor_go(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "billing.go")
	content := `package billing

type BillingService struct{}

func (s *BillingService) ProcessPayment() error {
	return nil
}

type Ledger interface {
	Post()
}
`
	if err := os.WriteFile(src, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	ext := NewRegexExtractor()
	symbols, err := ext.Extract(context.Background(), root, []string{"billing.go"})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}

	names := map[string]int{}
	scopes := map[string]string{}
	for _, sym := range symbols {
		names[sym.Name] = sym.EndLine
		scopes[sym.Name] = sym.Scope
		if sym.EndLine < sym.StartLine {
			t.Fatalf("%s: end_line %d < start_line %d", sym.Name, sym.EndLine, sym.StartLine)
		}
	}

	for _, want := range []string{"BillingService", "ProcessPayment", "Ledger"} {
		if _, ok := names[want]; !ok {
			t.Fatalf("missing symbol %q; got %+v", want, symbols)
		}
	}

	if end := names["BillingService"]; end != 4 {
		t.Fatalf("BillingService end_line=%d want 4", end)
	}
	if end := names["ProcessPayment"]; end != 8 {
		t.Fatalf("ProcessPayment end_line=%d want 8", end)
	}
	if scopes["ProcessPayment"] != "BillingService" {
		t.Fatalf("ProcessPayment scope = %q, want BillingService", scopes["ProcessPayment"])
	}
}

func TestRegexExtractor_goConstVar(t *testing.T) {
	root := t.TempDir()
	content := `package hosts

const dialInfoCtxKey = "reverse_proxy.dial_info"

var maxRetries = 3

func load() {
	var req string
	_ = req
}
`
	if err := os.WriteFile(filepath.Join(root, "hosts.go"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	symbols, err := NewRegexExtractor().Extract(context.Background(), root, []string{"hosts.go"})
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, sym := range symbols {
		kinds[sym.Name] = sym.Kind
	}
	if kinds["dialInfoCtxKey"] != "constant" {
		t.Fatalf("dialInfoCtxKey kind=%q symbols=%+v", kinds["dialInfoCtxKey"], symbols)
	}
	if kinds["maxRetries"] != "variable" {
		t.Fatalf("maxRetries kind=%q symbols=%+v", kinds["maxRetries"], symbols)
	}
	if _, ok := kinds["req"]; ok {
		t.Fatalf("function-local var req should not be indexed: %+v", symbols)
	}
}

func TestRegexExtractor_goUnnamedReceivers(t *testing.T) {
	root := t.TempDir()
	content := `package sel

type FirstSelection struct{}

func (FirstSelection) Select() {}
func (*FirstSelection) Other() {}
func (r FirstSelection) Named() {}
`
	if err := os.WriteFile(filepath.Join(root, "sel.go"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	symbols, err := NewRegexExtractor().Extract(context.Background(), root, []string{"sel.go"})
	if err != nil {
		t.Fatal(err)
	}
	scopes := map[string]string{}
	for _, sym := range symbols {
		scopes[sym.Name] = sym.Scope
	}
	for _, name := range []string{"Select", "Other", "Named"} {
		if scopes[name] != "FirstSelection" {
			t.Fatalf("%s scope=%q want FirstSelection; symbols=%+v", name, scopes[name], symbols)
		}
	}
}

func TestRegexExtractor_typescript(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "auth.ts")
	content := `export interface TokenClaims {
  sub: string;
}

export class AuthService {
  verify(): boolean {
    return true;
  }
}

export function parseToken(input: string): TokenClaims {
  return { sub: "" };
}

export const JWT_ALG = "HS256";
`
	if err := os.WriteFile(src, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	ext := NewRegexExtractor()
	symbols, err := ext.Extract(context.Background(), root, []string{"auth.ts"})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}

	names := map[string]bool{}
	for _, sym := range symbols {
		names[sym.Name] = true
	}
	for _, want := range []string{"TokenClaims", "AuthService", "parseToken", "JWT_ALG"} {
		if !names[want] {
			t.Fatalf("missing symbol %q", want)
		}
	}
}

func TestRegexExtractor_python(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "service.py")
	content := `class PaymentService:
    def process(self):
        pass

def helper():
    return 1
`
	if err := os.WriteFile(src, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	ext := NewRegexExtractor()
	symbols, err := ext.Extract(context.Background(), root, []string{"service.py"})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}

	names := map[string]bool{}
	scopes := map[string]string{}
	for _, sym := range symbols {
		names[sym.Name] = true
		scopes[sym.Name] = sym.Scope
	}
	for _, want := range []string{"PaymentService", "process", "helper"} {
		if !names[want] {
			t.Fatalf("missing symbol %q", want)
		}
	}
	if scopes["process"] != "PaymentService" {
		t.Fatalf("process scope = %q, want PaymentService", scopes["process"])
	}
	if scopes["helper"] != "" {
		t.Fatalf("helper scope = %q, want empty", scopes["helper"])
	}
}

func TestRegexExtractor_skipsUnknownExtension(t *testing.T) {
	root := t.TempDir()
	ext := NewRegexExtractor()
	symbols, err := ext.Extract(context.Background(), root, []string{"readme.md"})
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if len(symbols) != 0 {
		t.Fatalf("expected no symbols for .md, got %d", len(symbols))
	}
}
