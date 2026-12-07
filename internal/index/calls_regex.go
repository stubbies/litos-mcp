package index

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/stubbies/litos-mcp/internal/store"
)

// Optional qualifier before callee: billing.ProcessPayment(
var callSitePattern = regexp.MustCompile(`(?:([A-Za-z_]\w*)\.)?([A-Za-z_]\w*)\s*\(`)

var callDeclKeywords = map[string]struct{}{
	"func": {}, "def": {}, "function": {}, "class": {}, "interface": {},
	"struct": {}, "type": {}, "const": {}, "var": {}, "let": {}, "async": {},
}

var callControlKeywords = map[string]struct{}{
	"if": {}, "for": {}, "switch": {}, "while": {}, "catch": {}, "select": {},
	"range": {}, "return": {}, "go": {}, "defer": {}, "else": {}, "elif": {},
	"case": {}, "when": {}, "with": {}, "match": {},
}

func extractCallSitesRegex(ctx context.Context, repoRoot string, paths []string) ([]store.CallSiteRecord, error) {
	root, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("calls regex: abs root: %w", err)
	}

	var all []store.CallSiteRecord
	for _, rel := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		rel = filepath.ToSlash(rel)
		if !regexSupportedPath(rel) {
			continue
		}

		absPath := filepath.Join(root, filepath.FromSlash(rel))
		calls, err := extractCallSitesFromFile(absPath, rel)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("calls regex: %s: %w", rel, err)
		}
		all = append(all, calls...)
	}
	return all, nil
}

func extractCallSitesFromFile(absPath, relPath string) ([]store.CallSiteRecord, error) {
	f, err := os.Open(absPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	var calls []store.CallSiteRecord
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := scanner.Text()
		declared := declaredNameOnLine(line)
		for _, loc := range callSitePattern.FindAllStringSubmatchIndex(line, -1) {
			if len(loc) < 6 {
				continue
			}
			qualifier := ""
			if loc[2] >= 0 && loc[3] >= 0 {
				qualifier = line[loc[2]:loc[3]]
			}
			name := line[loc[4]:loc[5]]
			if name == "" {
				continue
			}
			if declared != "" && name == declared && qualifier == "" {
				continue
			}
			if _, skip := callControlKeywords[name]; skip {
				continue
			}
			if _, skip := callDeclKeywords[name]; skip {
				continue
			}
			calls = append(calls, store.CallSiteRecord{
				CalleeName: name,
				Qualifier:  qualifier,
				FilePath:   relPath,
				Line:       lineNum,
				Col:        loc[4] + 1, // 1-based column of callee name
			})
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return calls, nil
}

var (
	goFuncDecl = regexp.MustCompile(`^\s*func\s+(?:\([^)]*\)\s*)?([A-Za-z_]\w*)\s*\(`)
	pyDefDecl  = regexp.MustCompile(`^\s*(?:async\s+)?def\s+([A-Za-z_]\w*)\s*\(`)
	jsFuncDecl = regexp.MustCompile(`^\s*(?:export\s+)?(?:async\s+)?function\s+([A-Za-z_]\w*)\s*\(`)
)

// declaredNameOnLine returns the function/method name introduced on a declaration
// line so that `func Foo(` is not indexed as a call to Foo, while still allowing
// same-line calls like `func main() { foo() }`.
func declaredNameOnLine(line string) string {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return ""
	}
	for _, re := range []*regexp.Regexp{goFuncDecl, pyDefDecl, jsFuncDecl} {
		if m := re.FindStringSubmatch(trimmed); m != nil {
			return m[1]
		}
	}
	return ""
}

func groupCallSitesByFile(calls []store.CallSiteRecord) map[string][]store.CallSiteRecord {
	out := make(map[string][]store.CallSiteRecord)
	for _, call := range calls {
		out[call.FilePath] = append(out[call.FilePath], store.CallSiteRecord{
			CalleeName: call.CalleeName,
			Qualifier:  call.Qualifier,
			FilePath:   call.FilePath,
			Line:       call.Line,
			Col:        call.Col,
		})
	}
	return out
}
