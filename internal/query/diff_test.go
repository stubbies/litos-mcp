package query_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stubbies/litos-mcp/internal/index"
	"github.com/stubbies/litos-mcp/internal/query"
	"github.com/stubbies/litos-mcp/internal/store"
	"github.com/stubbies/litos-mcp/internal/testutil"
)

func TestDiffImpact_ProcessPaymentAndCaller(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	root := testutil.CopyFixtureRepo(t)
	gitInitCommit(t, root)

	st, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if _, err := index.Reindex(context.Background(), root, st, index.NewRegexExtractor()); err != nil {
		t.Fatal(err)
	}
	coord := index.NewSyncCoordinator(root, st, index.NewRegexExtractor())

	billingPath := filepath.Join(root, "src", "billing", "billing.go")
	data, err := os.ReadFile(billingPath)
	if err != nil {
		t.Fatal(err)
	}
	modified := strings.Replace(string(data),
		`return nil, errors.New("amount must be positive")`,
		`return nil, errors.New("amount must be positive") // impact-test`,
		1)
	if modified == string(data) {
		t.Fatal("failed to mutate ProcessPayment body")
	}
	if err := os.WriteFile(billingPath, []byte(modified), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := query.DiffImpact(context.Background(), st, coord, root, query.DiffImpactOpts{
		IncludeCallers: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	wantSym := "src/billing/billing.go#function#ProcessPayment"
	var found *query.ImpactedSymbol
	for i := range result.ModifiedSymbols {
		if result.ModifiedSymbols[i].SymbolID == wantSym {
			found = &result.ModifiedSymbols[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("expected %s in modified symbols, got %+v", wantSym, result.ModifiedSymbols)
	}

	wantCaller := "src/handlers/payment.go#function#PaymentHandler.HandleCharge"
	var callerOK bool
	for _, h := range found.Callers {
		if h.EnclosingSymbolID == wantCaller || h.EnclosingSymbol == "HandleCharge" {
			callerOK = true
			break
		}
	}
	if !callerOK {
		t.Fatalf("expected caller %s, got %+v", wantCaller, found.Callers)
	}
}

func gitInitCommit(t *testing.T, root string) {
	t.Helper()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=litos-test",
			"GIT_AUTHOR_EMAIL=litos@example.com",
			"GIT_COMMITTER_NAME=litos-test",
			"GIT_COMMITTER_EMAIL=litos@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	// Empty template avoids writing hooks (sandbox may deny .git/hooks).
	run("-c", "init.templateDir=", "init")
	run("config", "user.email", "litos@example.com")
	run("config", "user.name", "litos-test")
	run("add", ".")
	run("commit", "-m", "initial")
}
