package store

import (
	"path/filepath"
	"strings"
)

// File classification values stored in symbols.file_class and call_sites.file_class.
const (
	FileClassProd      = 0
	FileClassTest      = 1 // test, mock, or fixture paths
	FileClassGenerated = 2 // protobuf / generated sources
)

// ClassifyFilePath tags a repo-relative path as production, test/mock, or generated.
func ClassifyFilePath(relPath string) int {
	p := filepath.ToSlash(strings.TrimSpace(relPath))
	if p == "" {
		return FileClassProd
	}
	base := filepath.Base(p)

	if isGeneratedBase(base) {
		return FileClassGenerated
	}
	if isTestBase(base) || hasTestDirComponent(p) {
		return FileClassTest
	}
	return FileClassProd
}

// IsTestDirectory reports whether a repo-relative directory prefix is a test/mock/fixture tree.
func IsTestDirectory(dir string) bool {
	dir = filepath.ToSlash(strings.Trim(strings.TrimSpace(dir), "/"))
	if dir == "" {
		return false
	}
	return hasTestDirComponent(dir) || isTestBase(filepath.Base(dir))
}

func isGeneratedBase(base string) bool {
	switch {
	case strings.HasSuffix(base, ".pb.go"),
		strings.HasSuffix(base, "_pb2.py"),
		strings.Contains(base, ".gen."),
		strings.Contains(base, ".generated."):
		return true
	default:
		return false
	}
}

func isTestBase(base string) bool {
	switch {
	case strings.HasSuffix(base, "_test.go"),
		strings.Contains(base, ".test."),
		strings.Contains(base, ".spec."),
		strings.HasSuffix(base, "_test.py"),
		strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py"):
		return true
	default:
		return false
	}
}

func hasTestDirComponent(p string) bool {
	for _, part := range strings.Split(p, "/") {
		switch part {
		case "__tests__", "mocks", "__mocks__", "testdata":
			return true
		}
	}
	return false
}
