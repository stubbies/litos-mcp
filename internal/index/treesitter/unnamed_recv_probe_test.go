//go:build treesitter

package treesitter_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stubbies/litos-mcp/internal/index/treesitter"
	"github.com/stubbies/litos-mcp/internal/store"
)

func TestRefineBoundaries_GoConstVar(t *testing.T) {
	dir := t.TempDir()
	rel := "hosts.go"
	src := `package hosts

const dialInfoCtxKey caddy.CtxKey = "reverse_proxy.dial_info"

const (
	alpha = 1
	beta, gamma = 2, 3
)

var maxRetries int
`
	if err := os.WriteFile(filepath.Join(dir, rel), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	refined, err := treesitter.RefineBoundaries(dir, []store.SymbolRecord{
		{Name: "placeholder", FilePath: rel, Kind: "function", StartLine: 1, EndLine: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, s := range refined {
		kinds[s.Name] = s.Kind
	}
	for _, name := range []string{"dialInfoCtxKey", "alpha", "beta", "gamma", "maxRetries"} {
		want := "constant"
		if name == "maxRetries" {
			want = "variable"
		}
		if kinds[name] != want {
			t.Fatalf("%s kind=%q want %q; got %+v", name, kinds[name], want, refined)
		}
	}
}

func TestRefineBoundaries_GoUnnamedReceivers(t *testing.T) {
	dir := t.TempDir()
	rel := "sel.go"
	src := `package p

type FirstSelection struct{}

func (FirstSelection) Select() {
	_ = 1
}
func (*FirstSelection) Other() {}
func (r FirstSelection) Named() {}
`
	if err := os.WriteFile(filepath.Join(dir, rel), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	// Seed only the type — unnamed methods should be merged from the AST.
	refined, err := treesitter.RefineBoundaries(dir, []store.SymbolRecord{
		{Name: "FirstSelection", FilePath: rel, Kind: "type", StartLine: 3, EndLine: 3},
		{Name: "Named", FilePath: rel, Kind: "function", StartLine: 9, EndLine: 9},
	})
	if err != nil {
		t.Fatal(err)
	}

	scopes := map[string]string{}
	for _, s := range refined {
		scopes[s.Name] = s.Scope
	}
	for _, name := range []string{"Select", "Other", "Named"} {
		if scopes[name] != "FirstSelection" {
			t.Fatalf("%s scope=%q want FirstSelection; got %+v", name, scopes[name], refined)
		}
	}
}
