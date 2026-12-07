package store_test

import (
	"testing"

	"github.com/stubbies/litos-mcp/internal/store"
)

func TestClassifyFilePath(t *testing.T) {
	tests := []struct {
		path string
		want int
	}{
		{"src/billing/billing.go", store.FileClassProd},
		{"src/billing/billing_test.go", store.FileClassTest},
		{"web/api/client.test.ts", store.FileClassTest},
		{"web/api/client.spec.ts", store.FileClassTest},
		{"scripts/test_migrate.py", store.FileClassTest},
		{"scripts/migrate_test.py", store.FileClassTest},
		{"pkg/foo/__tests__/bar.ts", store.FileClassTest},
		{"internal/mocks/billing.go", store.FileClassTest},
		{"pkg/__mocks__/client.ts", store.FileClassTest},
		{"testdata/fixture.go", store.FileClassTest},
		{"api/v1/service.pb.go", store.FileClassGenerated},
		{"proto/service_pb2.py", store.FileClassGenerated},
		{"gen/types.gen.go", store.FileClassGenerated},
		{"gen/types.generated.ts", store.FileClassGenerated},
		{"", store.FileClassProd},
	}
	for _, tc := range tests {
		got := store.ClassifyFilePath(tc.path)
		if got != tc.want {
			t.Errorf("ClassifyFilePath(%q) = %d, want %d", tc.path, got, tc.want)
		}
	}
}

func TestIsTestDirectory(t *testing.T) {
	tests := []struct {
		dir  string
		want bool
	}{
		{"src/handlers", false},
		{"testdata", true},
		{"internal/mocks", true},
		{"pkg/foo/__tests__", true},
		{"", false},
	}
	for _, tc := range tests {
		got := store.IsTestDirectory(tc.dir)
		if got != tc.want {
			t.Errorf("IsTestDirectory(%q) = %v, want %v", tc.dir, got, tc.want)
		}
	}
}
