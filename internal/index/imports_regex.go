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

var (
	goImportSingle = regexp.MustCompile(`^\s*import\s+(?:(\w+)\s+)?"([^"]+)"`)
	goImportAlias  = regexp.MustCompile(`^\s*(?:(\w+)\s+)?"([^"]+)"`)
	tsImportFrom   = regexp.MustCompile(`^\s*import\s+(?:(\w+)|(?:\*\s+as\s+(\w+))|(?:\{\s*([^}]+)\s*\}))\s+from\s+['"]([^'"]+)['"]`)
	pyImport       = regexp.MustCompile(`^\s*import\s+([A-Za-z_][\w.]*)(?:\s+as\s+(\w+))?`)
	pyFromImport   = regexp.MustCompile(`^\s*from\s+([A-Za-z_.][\w.]*)\s+import\s+(.+)$`)
)

func extractImportsRegex(ctx context.Context, repoRoot string, paths []string) ([]store.FileImport, error) {
	root, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("imports regex: abs root: %w", err)
	}

	var all []store.FileImport
	for _, rel := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rel = filepath.ToSlash(rel)
		if !regexSupportedPath(rel) {
			continue
		}
		absPath := filepath.Join(root, filepath.FromSlash(rel))
		imps, err := extractImportsFromFile(absPath, rel)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("imports regex: %s: %w", rel, err)
		}
		all = append(all, imps...)
	}
	return all, nil
}

func extractImportsFromFile(absPath, relPath string) ([]store.FileImport, error) {
	f, err := os.Open(absPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	ext := strings.ToLower(filepath.Ext(relPath))
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	var imports []store.FileImport
	inGoBlock := false
	for scanner.Scan() {
		line := scanner.Text()
		switch ext {
		case ".go":
			imports = append(imports, parseGoImportLine(relPath, line, &inGoBlock)...)
		case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs":
			imports = append(imports, parseTSImportLine(relPath, line)...)
		case ".py", ".pyw":
			imports = append(imports, parsePyImportLine(relPath, line)...)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return imports, nil
}

func parseGoImportLine(relPath, line string, inBlock *bool) []store.FileImport {
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "import (") || trimmed == "import(" {
		*inBlock = true
		return nil
	}
	if *inBlock {
		if trimmed == ")" {
			*inBlock = false
			return nil
		}
		if m := goImportAlias.FindStringSubmatch(trimmed); m != nil {
			alias, path := m[1], m[2]
			if alias == "" || alias == "_" || alias == "." {
				alias = filepath.Base(path)
			}
			return []store.FileImport{{FilePath: relPath, LocalName: alias, ImportPath: path}}
		}
		return nil
	}
	if m := goImportSingle.FindStringSubmatch(line); m != nil {
		alias, path := m[1], m[2]
		if alias == "" || alias == "_" || alias == "." {
			alias = filepath.Base(path)
		}
		return []store.FileImport{{FilePath: relPath, LocalName: alias, ImportPath: path}}
	}
	return nil
}

func parseTSImportLine(relPath, line string) []store.FileImport {
	m := tsImportFrom.FindStringSubmatch(line)
	if m == nil {
		return nil
	}
	path := m[4]
	var out []store.FileImport
	if m[1] != "" { // default import
		out = append(out, store.FileImport{FilePath: relPath, LocalName: m[1], ImportPath: path})
	}
	if m[2] != "" { // * as name
		out = append(out, store.FileImport{FilePath: relPath, LocalName: m[2], ImportPath: path})
	}
	if m[3] != "" { // named imports
		for _, part := range strings.Split(m[3], ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			local := part
			if strings.Contains(part, " as ") {
				bits := strings.Split(part, " as ")
				local = strings.TrimSpace(bits[len(bits)-1])
			}
			out = append(out, store.FileImport{FilePath: relPath, LocalName: local, ImportPath: path})
		}
	}
	return out
}

func parsePyImportLine(relPath, line string) []store.FileImport {
	if m := pyImport.FindStringSubmatch(line); m != nil {
		mod, alias := m[1], m[2]
		local := alias
		if local == "" {
			local = strings.Split(mod, ".")[0]
		}
		return []store.FileImport{{FilePath: relPath, LocalName: local, ImportPath: mod}}
	}
	if m := pyFromImport.FindStringSubmatch(line); m != nil {
		mod, names := m[1], m[2]
		var out []store.FileImport
		for _, part := range strings.Split(names, ",") {
			part = strings.TrimSpace(part)
			if part == "" || part == "(" || part == ")" {
				continue
			}
			part = strings.TrimSuffix(part, ")")
			local := part
			impPath := mod
			if strings.Contains(part, " as ") {
				bits := strings.Split(part, " as ")
				local = strings.TrimSpace(bits[len(bits)-1])
			} else {
				local = strings.TrimSpace(strings.Split(part, " ")[0])
			}
			if local == "*" {
				continue
			}
			out = append(out, store.FileImport{FilePath: relPath, LocalName: local, ImportPath: impPath})
		}
		return out
	}
	return nil
}

func groupImportsByFile(imports []store.FileImport) map[string][]store.FileImport {
	out := make(map[string][]store.FileImport)
	for _, imp := range imports {
		out[imp.FilePath] = append(out[imp.FilePath], store.FileImport{
			FilePath:   imp.FilePath,
			LocalName:  imp.LocalName,
			ImportPath: imp.ImportPath,
		})
	}
	return out
}
