//go:build treesitter

package treesitter

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	sitter "github.com/smacker/go-tree-sitter"
	golang "github.com/smacker/go-tree-sitter/golang"
	python "github.com/smacker/go-tree-sitter/python"
	typescript "github.com/smacker/go-tree-sitter/typescript/typescript"
	"github.com/stubbies/litos-mcp/internal/store"
)

// ImportsEnabled reports whether tree-sitter import extraction is available.
func ImportsEnabled() bool { return true }

// ExtractImports walks import AST nodes for supported languages.
func ExtractImports(repoRoot string, paths []string) ([]store.FileImport, error) {
	root, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("treesitter imports: abs root: %w", err)
	}

	var all []store.FileImport
	for _, rel := range paths {
		rel = filepath.ToSlash(rel)
		lang := languageForExt(rel)
		if lang == langUnknown {
			continue
		}

		source, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("treesitter imports: read %s: %w", rel, err)
		}

		imps, err := parseImports(source, rel, lang)
		if err != nil {
			return nil, fmt.Errorf("treesitter imports: parse %s: %w", rel, err)
		}
		all = append(all, imps...)
	}
	return all, nil
}

func parseImports(source []byte, relPath string, lang langKind) ([]store.FileImport, error) {
	parser := sitter.NewParser()
	defer parser.Close()

	switch lang {
	case langGo:
		parser.SetLanguage(golang.GetLanguage())
	case langTS:
		parser.SetLanguage(typescript.GetLanguage())
	case langPy:
		parser.SetLanguage(python.GetLanguage())
	default:
		return nil, nil
	}

	tree, err := parser.ParseCtx(context.Background(), nil, source)
	if err != nil {
		return nil, err
	}
	defer tree.Close()

	var imports []store.FileImport
	collectImports(tree.RootNode(), source, lang, relPath, &imports)
	return imports, nil
}

func collectImports(node *sitter.Node, source []byte, lang langKind, relPath string, out *[]store.FileImport) {
	if node == nil {
		return
	}

	switch lang {
	case langGo:
		if node.Type() == "import_declaration" {
			collectGoImports(node, source, relPath, out)
			return
		}
	case langTS:
		if node.Type() == "import_statement" {
			collectTSImports(node, source, relPath, out)
			return
		}
	case langPy:
		if node.Type() == "import_statement" || node.Type() == "import_from_statement" {
			collectPyImports(node, source, relPath, out)
			return
		}
	}

	for i := 0; i < int(node.ChildCount()); i++ {
		collectImports(node.Child(i), source, lang, relPath, out)
	}
}

func collectGoImports(node *sitter.Node, source []byte, relPath string, out *[]store.FileImport) {
	var walk func(*sitter.Node)
	walk = func(n *sitter.Node) {
		if n == nil {
			return
		}
		if n.Type() == "import_spec" {
			var name, path string
			if nameNode := n.ChildByFieldName("name"); nameNode != nil {
				name = nameNode.Content(source)
			}
			if pathNode := n.ChildByFieldName("path"); pathNode != nil {
				path = strings.Trim(pathNode.Content(source), `"`)
			}
			if path == "" {
				return
			}
			if name == "" || name == "_" || name == "." {
				name = filepath.Base(path)
			}
			*out = append(*out, store.FileImport{FilePath: relPath, LocalName: name, ImportPath: path})
			return
		}
		for i := 0; i < int(n.ChildCount()); i++ {
			walk(n.Child(i))
		}
	}
	walk(node)
}

func collectTSImports(node *sitter.Node, source []byte, relPath string, out *[]store.FileImport) {
	var path string
	if src := node.ChildByFieldName("source"); src != nil {
		path = strings.Trim(src.Content(source), `"'`)
	}
	if path == "" {
		return
	}
	for i := 0; i < int(node.NamedChildCount()); i++ {
		child := node.NamedChild(i)
		switch child.Type() {
		case "import_clause":
			collectTSImportClause(child, source, relPath, path, out)
		case "string":
			// source already handled
		}
	}
}

func collectTSImportClause(node *sitter.Node, source []byte, relPath, path string, out *[]store.FileImport) {
	for i := 0; i < int(node.NamedChildCount()); i++ {
		child := node.NamedChild(i)
		switch child.Type() {
		case "identifier":
			*out = append(*out, store.FileImport{FilePath: relPath, LocalName: child.Content(source), ImportPath: path})
		case "namespace_import":
			for j := 0; j < int(child.NamedChildCount()); j++ {
				n := child.NamedChild(j)
				if n.Type() == "identifier" {
					*out = append(*out, store.FileImport{FilePath: relPath, LocalName: n.Content(source), ImportPath: path})
				}
			}
		case "named_imports":
			for j := 0; j < int(child.NamedChildCount()); j++ {
				spec := child.NamedChild(j)
				if spec.Type() != "import_specifier" {
					continue
				}
				local := ""
				if alias := spec.ChildByFieldName("alias"); alias != nil {
					local = alias.Content(source)
				} else if name := spec.ChildByFieldName("name"); name != nil {
					local = name.Content(source)
				} else if spec.NamedChildCount() > 0 {
					local = spec.NamedChild(0).Content(source)
				}
				if local != "" {
					*out = append(*out, store.FileImport{FilePath: relPath, LocalName: local, ImportPath: path})
				}
			}
		}
	}
}

func collectPyImports(node *sitter.Node, source []byte, relPath string, out *[]store.FileImport) {
	switch node.Type() {
	case "import_statement":
		for i := 0; i < int(node.NamedChildCount()); i++ {
			child := node.NamedChild(i)
			if child.Type() != "dotted_name" && child.Type() != "aliased_import" {
				continue
			}
			if child.Type() == "aliased_import" {
				nameNode := child.ChildByFieldName("name")
				aliasNode := child.ChildByFieldName("alias")
				if nameNode == nil || aliasNode == nil {
					continue
				}
				*out = append(*out, store.FileImport{
					FilePath:   relPath,
					LocalName:  aliasNode.Content(source),
					ImportPath: nameNode.Content(source),
				})
				continue
			}
			mod := child.Content(source)
			local := strings.Split(mod, ".")[0]
			*out = append(*out, store.FileImport{FilePath: relPath, LocalName: local, ImportPath: mod})
		}
	case "import_from_statement":
		mod := ""
		if m := node.ChildByFieldName("module_name"); m != nil {
			mod = m.Content(source)
		}
		for i := 0; i < int(node.NamedChildCount()); i++ {
			child := node.NamedChild(i)
			switch child.Type() {
			case "dotted_name":
				if mod == "" {
					mod = child.Content(source)
				}
			case "aliased_import":
				alias := child.ChildByFieldName("alias")
				if alias != nil {
					*out = append(*out, store.FileImport{
						FilePath:   relPath,
						LocalName:  alias.Content(source),
						ImportPath: mod,
					})
				}
			case "identifier":
				name := child.Content(source)
				if name == "import" || name == mod {
					continue
				}
				*out = append(*out, store.FileImport{FilePath: relPath, LocalName: name, ImportPath: mod})
			}
		}
	}
}
