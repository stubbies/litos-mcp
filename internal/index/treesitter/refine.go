//go:build treesitter

package treesitter

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	sitter "github.com/smacker/go-tree-sitter"
	golang "github.com/smacker/go-tree-sitter/golang"
	python "github.com/smacker/go-tree-sitter/python"
	typescript "github.com/smacker/go-tree-sitter/typescript/typescript"
	"github.com/stubbies/litos-mcp/internal/store"
)

// MaxSignatureLen mirrors index.MaxSignatureLen for tree-sitter signature caps.
const MaxSignatureLen = 160

// Enabled reports whether tree-sitter boundary refinement is compiled in.
func Enabled() bool { return true }

type langKind int

const (
	langUnknown langKind = iota
	langGo
	langTS
	langPy
)

type defCandidate struct {
	name      string
	scope     string
	kind      string // function / type / ...
	signature string
	matchLine int
	startLine int
	endLine   int
	startByte int
	endByte   int
}

// RefineBoundaries adjusts symbol line/byte ranges, structural scope, and
// declaration signatures using tree-sitter AST nodes.
func RefineBoundaries(repoRoot string, symbols []store.SymbolRecord) ([]store.SymbolRecord, error) {
	if len(symbols) == 0 {
		return symbols, nil
	}

	root, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("treesitter: abs root: %w", err)
	}

	byFile := make(map[string][]int)
	for i, sym := range symbols {
		byFile[sym.FilePath] = append(byFile[sym.FilePath], i)
	}

	out := make([]store.SymbolRecord, len(symbols))
	copy(out, symbols)

	for relPath, indices := range byFile {
		lang := languageForExt(relPath)
		if lang == langUnknown {
			continue
		}

		source, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(relPath)))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("treesitter: read %s: %w", relPath, err)
		}

		candidates, err := parseDefinitions(source, lang)
		if err != nil {
			return nil, fmt.Errorf("treesitter: parse %s: %w", relPath, err)
		}
		if len(candidates) == 0 {
			continue
		}

		matchedCand := make([]bool, len(candidates))
		for _, idx := range indices {
			if matchIdx, match, ok := bestMatchIndex(out[idx], candidates); ok {
				matchedCand[matchIdx] = true
				out[idx].StartLine = match.startLine
				out[idx].EndLine = match.endLine
				out[idx].StartByte = match.startByte
				out[idx].EndByte = match.endByte
				if match.scope != "" {
					out[idx].Scope = match.scope
				}
				if match.signature != "" {
					out[idx].Signature = match.signature
				}
			}
		}

		// Treesitter is authoritative for Go methods: add AST methods the primary
		// extractor missed (notably unnamed receivers: func (T) M / func (*T) M).
		if lang == langGo {
			for i, cand := range candidates {
				if matchedCand[i] || cand.name == "" {
					continue
				}
				kind := cand.kind
				if kind == "" {
					kind = "function"
				}
				out = append(out, store.SymbolRecord{
					Name:      cand.name,
					FilePath:  relPath,
					Kind:      kind,
					Scope:     cand.scope,
					Signature: cand.signature,
					StartLine: cand.startLine,
					EndLine:   cand.endLine,
					StartByte: cand.startByte,
					EndByte:   cand.endByte,
				})
			}
		}
	}

	return out, nil
}

func languageForExt(relPath string) langKind {
	switch strings.ToLower(filepath.Ext(relPath)) {
	case ".go":
		return langGo
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs":
		return langTS
	case ".py", ".pyw":
		return langPy
	default:
		return langUnknown
	}
}

func parseDefinitions(source []byte, lang langKind) ([]defCandidate, error) {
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

	var candidates []defCandidate
	collectDefinitions(tree.RootNode(), nil, source, lang, "", &candidates)
	return candidates, nil
}

func collectDefinitions(node, parent *sitter.Node, source []byte, lang langKind, classScope string, out *[]defCandidate) {
	if node == nil {
		return
	}

	nodeType := node.Type()
	nextClassScope := classScope

	if nodeType == "decorated_definition" && lang == langPy {
		if cand, ok := decoratedDefCandidate(node, source, classScope); ok {
			*out = append(*out, cand)
		}
	} else if nodeType == "type_declaration" && lang == langGo {
		collectGoTypeSpecs(node, source, out)
	} else if lang == langGo && (nodeType == "const_declaration" || nodeType == "var_declaration") {
		// Package-level const/var only (skip function-local declarations).
		if parent != nil && parent.Type() == "source_file" {
			kind := "constant"
			if nodeType == "var_declaration" {
				kind = "variable"
			}
			collectGoConstVarSpecs(node, source, kind, out)
		}
	} else if isDefinitionNode(nodeType, lang) {
		if parent != nil && parent.Type() == "decorated_definition" {
			// Inner definition is represented by the decorated_definition candidate.
		} else if name := extractName(node, source); name != "" {
			scope := classScope
			kind := "function"
			if lang == langGo && nodeType == "method_declaration" {
				if recv := goReceiverType(node, source); recv != "" {
					scope = recv
				}
			}
			if isClassNode(nodeType, lang) {
				kind = "class"
				nextClassScope = name
			}
			appendCandidate(out, node, source, name, scope, kind)
		}
	} else if isClassNode(nodeType, lang) {
		if name := extractName(node, source); name != "" {
			nextClassScope = name
		}
	}

	for i := 0; i < int(node.ChildCount()); i++ {
		collectDefinitions(node.Child(i), node, source, lang, nextClassScope, out)
	}
}

func isClassNode(nodeType string, lang langKind) bool {
	switch lang {
	case langTS:
		return nodeType == "class_declaration"
	case langPy:
		return nodeType == "class_definition"
	default:
		return false
	}
}

func decoratedDefCandidate(node *sitter.Node, source []byte, classScope string) (defCandidate, bool) {
	def := node.ChildByFieldName("definition")
	if def == nil {
		return defCandidate{}, false
	}
	name := extractName(def, source)
	if name == "" {
		return defCandidate{}, false
	}
	startByte := int(node.StartByte())
	endByte := int(node.EndByte())
	matchLine, _ := linesForRange(source, int(def.StartByte()), int(def.StartByte())+1)
	startLine, endLine := linesForRange(source, startByte, endByte)
	sig := signatureFromNode(def, source)
	return defCandidate{
		name:      name,
		scope:     classScope,
		kind:      "function",
		signature: sig,
		matchLine: matchLine,
		startLine: startLine,
		endLine:   endLine,
		startByte: startByte,
		endByte:   endByte,
	}, true
}

func collectGoTypeSpecs(node *sitter.Node, source []byte, out *[]defCandidate) {
	for i := 0; i < int(node.NamedChildCount()); i++ {
		child := node.NamedChild(i)
		if child.Type() != "type_spec" {
			continue
		}
		nameNode := child.ChildByFieldName("name")
		if nameNode == nil {
			continue
		}
		appendCandidate(out, child, source, nameNode.Content(source), "", "type")
	}
}

func collectGoConstVarSpecs(node *sitter.Node, source []byte, kind string, out *[]defCandidate) {
	var walk func(*sitter.Node)
	walk = func(n *sitter.Node) {
		if n == nil {
			return
		}
		switch n.Type() {
		case "const_spec", "var_spec":
			for _, name := range goSpecNames(n, source) {
				appendCandidate(out, n, source, name, "", kind)
			}
		default:
			for i := 0; i < int(n.NamedChildCount()); i++ {
				walk(n.NamedChild(i))
			}
		}
	}
	walk(node)
}

func goSpecNames(spec *sitter.Node, source []byte) []string {
	typeNode := spec.ChildByFieldName("type")
	valueNode := spec.ChildByFieldName("value")
	var names []string
	for i := 0; i < int(spec.NamedChildCount()); i++ {
		ch := spec.NamedChild(i)
		if ch == nil {
			continue
		}
		if ch == typeNode || ch == valueNode {
			break
		}
		if ch.Type() == "identifier" {
			names = append(names, ch.Content(source))
		}
	}
	return names
}

func appendCandidate(out *[]defCandidate, node *sitter.Node, source []byte, name, scope, kind string) {
	startByte := int(node.StartByte())
	endByte := int(node.EndByte())
	startLine, endLine := linesForRange(source, startByte, endByte)
	if kind == "" {
		kind = "function"
	}
	*out = append(*out, defCandidate{
		name:      name,
		scope:     scope,
		kind:      kind,
		signature: signatureFromNode(node, source),
		matchLine: startLine,
		startLine: startLine,
		endLine:   endLine,
		startByte: startByte,
		endByte:   endByte,
	})
}

func goReceiverType(node *sitter.Node, source []byte) string {
	recv := node.ChildByFieldName("receiver")
	if recv == nil {
		return ""
	}
	// receiver parameter_list → parameter_declaration → type
	// Works for named (r *T) and unnamed (T) / (*T) receivers.
	for i := 0; i < int(recv.NamedChildCount()); i++ {
		param := recv.NamedChild(i)
		if param == nil {
			continue
		}
		typeNode := param.ChildByFieldName("type")
		if typeNode == nil {
			// Fallback: last type-like named child.
			for j := int(param.NamedChildCount()) - 1; j >= 0; j-- {
				ch := param.NamedChild(j)
				if ch == nil {
					continue
				}
				switch ch.Type() {
				case "type_identifier", "pointer_type", "qualified_type", "generic_type":
					typeNode = ch
				}
				if typeNode != nil {
					break
				}
			}
		}
		if typeNode == nil {
			continue
		}
		return stripPointerType(typeNode.Content(source))
	}
	return ""
}

func stripPointerType(typ string) string {
	typ = strings.TrimSpace(typ)
	return strings.TrimPrefix(typ, "*")
}

func signatureFromNode(node *sitter.Node, source []byte) string {
	start := int(node.StartByte())
	end := signatureEndByte(node, source)
	if end <= start || start < 0 || start >= len(source) {
		return ""
	}
	if end > len(source) {
		end = len(source)
	}
	return normalizeSignature(string(source[start:end]))
}

func signatureEndByte(node *sitter.Node, source []byte) int {
	// Prefer body/field start so the signature excludes the declaration body.
	for _, field := range []string{"body", "value"} {
		if body := node.ChildByFieldName(field); body != nil {
			return int(body.StartByte())
		}
	}
	for i := 0; i < int(node.NamedChildCount()); i++ {
		child := node.NamedChild(i)
		if child == nil {
			continue
		}
		switch child.Type() {
		case "block", "statement_block", "class_body", "interface_body",
			"struct_type", "interface_type", "field_declaration_list",
			"suite", "compound_statement":
			return int(child.StartByte())
		}
	}
	// Fallback: stop at first '{' or trailing ':' on the header span.
	end := int(node.EndByte())
	frag := source[int(node.StartByte()):end]
	if idx := bytes.IndexByte(frag, '{'); idx >= 0 {
		return int(node.StartByte()) + idx
	}
	return end
}

func normalizeSignature(sig string) string {
	sig = collapseWhitespace(sig)
	sig = strings.TrimRightFunc(sig, func(r rune) bool {
		return r == '{' || r == ':' || unicode.IsSpace(r)
	})
	sig = strings.TrimSpace(sig)
	if utf8.RuneCountInString(sig) <= MaxSignatureLen {
		return sig
	}
	return string([]rune(sig)[:MaxSignatureLen])
}

func collapseWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !prevSpace && b.Len() > 0 {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		prevSpace = false
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func isDefinitionNode(nodeType string, lang langKind) bool {
	switch lang {
	case langGo:
		switch nodeType {
		case "function_declaration", "method_declaration":
			return true
		}
	case langTS:
		switch nodeType {
		case "function_declaration", "class_declaration", "interface_declaration", "variable_declarator":
			return true
		}
	case langPy:
		switch nodeType {
		case "function_definition", "class_definition":
			return true
		}
	}
	return false
}

func extractName(node *sitter.Node, source []byte) string {
	switch node.Type() {
	case "function_declaration", "method_declaration", "class_declaration", "interface_declaration",
		"function_definition", "class_definition":
		if nameNode := node.ChildByFieldName("name"); nameNode != nil {
			return nameNode.Content(source)
		}
	case "variable_declarator":
		if nameNode := node.ChildByFieldName("name"); nameNode != nil {
			return nameNode.Content(source)
		}
	}
	return ""
}

func linesForRange(source []byte, startByte, endByte int) (int, int) {
	if startByte < 0 {
		startByte = 0
	}
	if endByte > len(source) {
		endByte = len(source)
	}
	if startByte > len(source) {
		startByte = len(source)
	}
	startLine := 1 + bytes.Count(source[:startByte], []byte{'\n'})
	endLine := startLine + bytes.Count(source[startByte:endByte], []byte{'\n'})
	return startLine, endLine
}

func bestMatch(sym store.SymbolRecord, candidates []defCandidate) (defCandidate, bool) {
	idx, c, ok := bestMatchIndex(sym, candidates)
	_ = idx
	return c, ok
}

func bestMatchIndex(sym store.SymbolRecord, candidates []defCandidate) (int, defCandidate, bool) {
	bestIdx := -1
	bestDist := 2

	for i := range candidates {
		c := &candidates[i]
		if c.name != sym.Name {
			continue
		}
		dist := abs(c.matchLine - sym.StartLine)
		if dist > 1 {
			continue
		}
		if bestIdx < 0 || dist < bestDist || (dist == bestDist && c.matchLine == sym.StartLine) {
			bestIdx = i
			bestDist = dist
		}
	}

	if bestIdx < 0 {
		return -1, defCandidate{}, false
	}
	return bestIdx, candidates[bestIdx], true
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
