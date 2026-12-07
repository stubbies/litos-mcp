//go:build !treesitter

package treesitter

import "github.com/stubbies/litos-mcp/internal/store"

// ImportsEnabled reports whether tree-sitter import extraction is compiled in.
func ImportsEnabled() bool { return false }

// ExtractImports is unavailable without the treesitter build tag.
func ExtractImports(_ string, _ []string) ([]store.FileImport, error) {
	return nil, nil
}
