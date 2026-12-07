package index

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/stubbies/litos-mcp/internal/store"
)

var regexExtSet map[string]struct{}

var (
	// Named: func (r *T) M / Unnamed: func (T) M / func (*T) M
	goMethodRecvRe = regexp.MustCompile(`^\s*func\s+\(\s*(?:\w+\s+)?\*?([A-Za-z_]\w*)\s*\)\s+(\w+)`)
	goFuncRe       = regexp.MustCompile(`^\s*func\s+(\w+)`)
	// Package-level only (no indent). Function-local `var req` must not match.
	goConstRe = regexp.MustCompile(`^const\s+(\w+)\b`)
	goVarRe   = regexp.MustCompile(`^var\s+(\w+)\b`)
	tsClassRe      = regexp.MustCompile(`^\s*(?:export\s+)?(?:abstract\s+)?class\s+(\w+)`)
	pyClassRe      = regexp.MustCompile(`^\s*class\s+(\w+)`)
)

func init() {
	regexExtSet = make(map[string]struct{}, len(defaultLangPatterns()))
	for ext := range defaultLangPatterns() {
		regexExtSet[ext] = struct{}{}
	}
}

// RegexExtensions returns file extensions (including the dot) that the regex indexer can extract.
func RegexExtensions() []string {
	exts := make([]string, 0, len(regexExtSet))
	for ext := range regexExtSet {
		exts = append(exts, ext)
	}
	sort.Strings(exts)
	return exts
}

func regexSupportedPath(relPath string) bool {
	ext := strings.ToLower(filepath.Ext(relPath))
	_, ok := regexExtSet[ext]
	return ok
}

type langPattern struct {
	kind    string
	pattern *regexp.Regexp
}

// RegexExtractor uses language-aware regex heuristics when ctags is unavailable.
type RegexExtractor struct {
	byExt map[string][]langPattern
}

// NewRegexExtractor creates the regex fallback extractor.
func NewRegexExtractor() *RegexExtractor {
	return &RegexExtractor{byExt: defaultLangPatterns()}
}

func (e *RegexExtractor) Name() string {
	return "regex"
}

func (e *RegexExtractor) Extract(ctx context.Context, repoRoot string, paths []string) ([]store.SymbolRecord, error) {
	root, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("regex: abs root: %w", err)
	}

	var all []store.SymbolRecord
	lineCounts := make(map[string]int)

	for _, rel := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		rel = filepath.ToSlash(rel)
		patterns := e.patternsFor(rel)
		if len(patterns) == 0 {
			continue
		}

		absPath := filepath.Join(root, filepath.FromSlash(rel))
		symbols, lines, err := e.extractFile(absPath, rel, patterns)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("regex: %s: %w", rel, err)
		}
		if lines > 0 {
			lineCounts[rel] = lines
		}
		all = append(all, symbols...)
	}

	return deriveEndLines(all, lineCounts), nil
}

func (e *RegexExtractor) patternsFor(relPath string) []langPattern {
	ext := strings.ToLower(filepath.Ext(relPath))
	return e.byExt[ext]
}

func (e *RegexExtractor) extractFile(absPath, relPath string, patterns []langPattern) ([]store.SymbolRecord, int, error) {
	f, err := os.Open(absPath)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	ext := strings.ToLower(filepath.Ext(relPath))
	var symbols []store.SymbolRecord
	var prevComment string
	var classStack []classFrame
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)

		if comment, ok := lineDocComment(trimmed); ok {
			prevComment = comment
			continue
		}

		// Track class scope before matching symbols so class decls update the stack.
		switch ext {
		case ".py", ".pyw":
			classStack = updatePythonClassStack(classStack, line, trimmed)
		case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs":
			classStack = updateTSClassStack(classStack, line, trimmed)
		}

		for _, lp := range patterns {
			m := lp.pattern.FindStringSubmatch(line)
			if m == nil || len(m) < 2 {
				continue
			}
			name := m[1]
			if name == "" {
				continue
			}

			scope := ""
			kind := lp.kind
			if ext == ".go" {
				if recv, method, ok := goMethodParts(line); ok {
					scope = recv
					name = method
					kind = "function"
				}
			} else if len(classStack) > 0 && (kind == "function" || kind == "method") {
				// Method inside a class: use innermost class name as structural scope.
				if !isClassDeclLine(ext, trimmed, name) {
					scope = classStack[len(classStack)-1].name
				}
			}

			symbols = append(symbols, store.SymbolRecord{
				Name:       name,
				FilePath:   relPath,
				Kind:       kind,
				Scope:      scope,
				DocComment: prevComment,
				StartLine:  lineNum,
			})
			prevComment = ""
			break
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, 0, err
	}
	return symbols, lineNum, nil
}

type classFrame struct {
	name  string
	indent int
	depth int // brace depth at class open (TS/JS)
}

func lineDocComment(trimmed string) (string, bool) {
	switch {
	case strings.HasPrefix(trimmed, "//"):
		return strings.TrimSpace(strings.TrimPrefix(trimmed, "//")), true
	case strings.HasPrefix(trimmed, "#") && !strings.HasPrefix(trimmed, "#!"):
		return strings.TrimSpace(strings.TrimPrefix(trimmed, "#")), true
	default:
		return "", false
	}
}

func goMethodParts(line string) (recv, name string, ok bool) {
	m := goMethodRecvRe.FindStringSubmatch(line)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

func isClassDeclLine(ext, trimmed, name string) bool {
	switch ext {
	case ".py", ".pyw":
		m := pyClassRe.FindStringSubmatch(trimmed)
		return m != nil && m[1] == name
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs":
		m := tsClassRe.FindStringSubmatch(trimmed)
		return m != nil && m[1] == name
	default:
		return false
	}
}

func leadingIndent(line string) int {
	n := 0
	for _, r := range line {
		if r == '\t' {
			n += 4
			continue
		}
		if unicode.IsSpace(r) {
			n++
			continue
		}
		break
	}
	return n
}

func updatePythonClassStack(stack []classFrame, line, trimmed string) []classFrame {
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return stack
	}
	indent := leadingIndent(line)
	for len(stack) > 0 && indent <= stack[len(stack)-1].indent {
		stack = stack[:len(stack)-1]
	}
	if m := pyClassRe.FindStringSubmatch(trimmed); m != nil {
		stack = append(stack, classFrame{name: m[1], indent: indent})
	}
	return stack
}

func updateTSClassStack(stack []classFrame, line, trimmed string) []classFrame {
	// Pop closed classes based on net brace changes from prior frames.
	opens := strings.Count(line, "{")
	closes := strings.Count(line, "}")
	if m := tsClassRe.FindStringSubmatch(trimmed); m != nil {
		depth := 0
		if len(stack) > 0 {
			depth = stack[len(stack)-1].depth
		}
		stack = append(stack, classFrame{name: m[1], depth: depth + opens - closes})
		if opens == 0 {
			// Class header without '{' yet — keep frame; next lines may open body.
			stack[len(stack)-1].depth = depth
		}
		return stack
	}
	if len(stack) == 0 {
		return stack
	}
	// Adjust innermost depth.
	stack[len(stack)-1].depth += opens - closes
	for len(stack) > 0 && stack[len(stack)-1].depth < 0 {
		// Propagate remaining closes upward.
		overflow := stack[len(stack)-1].depth
		stack = stack[:len(stack)-1]
		if len(stack) > 0 {
			stack[len(stack)-1].depth += overflow
		}
	}
	// When a class body closes back to its entry depth of 0 after having opened, pop.
	for len(stack) > 0 && stack[len(stack)-1].depth <= 0 && closes > 0 {
		// Only pop if we actually closed braces on a non-class-header line.
		if opens == 0 && closes > 0 {
			stack = stack[:len(stack)-1]
			continue
		}
		break
	}
	return stack
}

func defaultLangPatterns() map[string][]langPattern {
	goPatterns := []langPattern{
		{kind: "function", pattern: goMethodRecvRe},
		{kind: "function", pattern: goFuncRe},
		{kind: "type", pattern: regexp.MustCompile(`^\s*type\s+(\w+)\s+struct\b`)},
		{kind: "interface", pattern: regexp.MustCompile(`^\s*type\s+(\w+)\s+interface\b`)},
		{kind: "type", pattern: regexp.MustCompile(`^\s*type\s+(\w+)\s+[^(]`)},
		{kind: "constant", pattern: goConstRe},
		{kind: "variable", pattern: goVarRe},
	}

	tsPatterns := []langPattern{
		{kind: "function", pattern: regexp.MustCompile(`^\s*(?:export\s+)?(?:async\s+)?function\s+(\w+)`)},
		{kind: "class", pattern: tsClassRe},
		{kind: "interface", pattern: regexp.MustCompile(`^\s*(?:export\s+)?interface\s+(\w+)`)},
		{kind: "type", pattern: regexp.MustCompile(`^\s*(?:export\s+)?type\s+(\w+)`)},
		{kind: "const", pattern: regexp.MustCompile(`^\s*export\s+const\s+(\w+)`)},
	}

	pyPatterns := []langPattern{
		{kind: "function", pattern: regexp.MustCompile(`^\s*(?:async\s+)?def\s+(\w+)`)},
		{kind: "class", pattern: pyClassRe},
	}

	return map[string][]langPattern{
		".go":  goPatterns,
		".ts":  tsPatterns,
		".tsx": tsPatterns,
		".js":  tsPatterns,
		".jsx": tsPatterns,
		".mjs": tsPatterns,
		".cjs": tsPatterns,
		".py":  pyPatterns,
		".pyw": pyPatterns,
	}
}
