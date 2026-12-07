package index

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stubbies/litos-mcp/internal/store"
)

func TestExtractSignatureFromLines_GoMultiLine(t *testing.T) {
	lines := strings.Split(`package p

func ProcessPayment(
	svc *BillingService,
	req PaymentRequest,
) (*PaymentResult, error) {
	return nil, nil
}
`, "\n")
	sig := ExtractSignatureFromLines(lines, 3)
	if !strings.Contains(sig, "func ProcessPayment") {
		t.Fatalf("signature missing header: %q", sig)
	}
	if !strings.Contains(sig, "PaymentRequest") {
		t.Fatalf("signature missing params: %q", sig)
	}
	if strings.Contains(sig, "return") || strings.Contains(sig, "{") {
		t.Fatalf("signature leaked body: %q", sig)
	}
	if len([]rune(sig)) > MaxSignatureLen {
		t.Fatalf("signature exceeds max len: %d", len([]rune(sig)))
	}
}

func TestExtractSignatureFromLines_TSArrow(t *testing.T) {
	lines := []string{
		`export const processItems = (items: string[]) => {`,
		`  return items.map(x => x.trim());`,
		`};`,
	}
	sig := ExtractSignatureFromLines(lines, 1)
	if !strings.Contains(sig, "processItems") {
		t.Fatalf("signature = %q", sig)
	}
	if strings.Contains(sig, "=>") || strings.Contains(sig, "return") || strings.Contains(sig, "{") {
		t.Fatalf("signature leaked body: %q", sig)
	}
}

func TestExtractSignatureFromLines_Python(t *testing.T) {
	lines := []string{
		`def process_payment(amount, currency="USD"):`,
		`    return amount`,
	}
	sig := ExtractSignatureFromLines(lines, 1)
	want := `def process_payment(amount, currency="USD")`
	if sig != want {
		t.Fatalf("signature = %q, want %q", sig, want)
	}
}

func TestExtractSignatureFromLines_Struct(t *testing.T) {
	lines := []string{
		`type BillingService struct {`,
		`	ledger Ledger`,
		`}`,
	}
	sig := ExtractSignatureFromLines(lines, 1)
	if sig != "type BillingService struct" {
		t.Fatalf("signature = %q", sig)
	}
}

func TestPrecedingDocComment(t *testing.T) {
	lines := []string{
		`// ProcessPayment validates a charge.`,
		`func ProcessPayment() {}`,
	}
	got := PrecedingDocComment(lines, 2)
	if got != "ProcessPayment validates a charge." {
		t.Fatalf("doc = %q", got)
	}
}

func TestFillSignatures(t *testing.T) {
	root := t.TempDir()
	rel := "pay.go"
	src := `package pay

// HandleCharge processes a charge.
func (h *Handler) HandleCharge(w http.ResponseWriter) {
	_ = w
}
`
	if err := os.WriteFile(filepath.Join(root, rel), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	symbols := []store.SymbolRecord{
		{Name: "HandleCharge", FilePath: rel, Kind: "function", Scope: "Handler", StartLine: 4, EndLine: 6},
	}
	out, err := FillSignatures(root, symbols)
	if err != nil {
		t.Fatal(err)
	}
	if out[0].Signature == "" || !strings.Contains(out[0].Signature, "HandleCharge") {
		t.Fatalf("signature = %q", out[0].Signature)
	}
	if strings.Contains(out[0].Signature, "_ = w") {
		t.Fatalf("signature leaked body: %q", out[0].Signature)
	}
	if out[0].DocComment != "HandleCharge processes a charge." {
		t.Fatalf("doc_comment = %q", out[0].DocComment)
	}
}

func TestNormalizeSignature_Cap(t *testing.T) {
	long := "func " + strings.Repeat("X", MaxSignatureLen)
	got := NormalizeSignature(long)
	if len([]rune(got)) != MaxSignatureLen {
		t.Fatalf("len = %d, want %d", len([]rune(got)), MaxSignatureLen)
	}
}
