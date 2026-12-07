package index

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestExtractImportsRegex_Go(t *testing.T) {
	root := t.TempDir()
	rel := "handlers/payment.go"
	content := `package handlers

import (
	"example.com/app/src/billing"
	alias "example.com/app/src/other"
)

func Handle() {}
`
	abs := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	imps, err := extractImportsRegex(context.Background(), root, []string{rel})
	if err != nil {
		t.Fatalf("extractImportsRegex: %v", err)
	}

	byLocal := map[string]string{}
	for _, imp := range imps {
		byLocal[imp.LocalName] = imp.ImportPath
	}
	if byLocal["billing"] != "example.com/app/src/billing" {
		t.Fatalf("billing import = %q, want example.com/app/src/billing; got %+v", byLocal["billing"], imps)
	}
	if byLocal["alias"] != "example.com/app/src/other" {
		t.Fatalf("alias import = %q; got %+v", byLocal["alias"], imps)
	}
}
