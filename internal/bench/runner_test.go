package bench_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stubbies/litos-mcp/internal/bench"
)

func TestLoadManifest(t *testing.T) {
	path := filepath.Join(repoRoot(t), "bench", "tasks.json")
	m, err := bench.LoadManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Repos) < 3 {
		t.Fatalf("repos = %d, want >= 3", len(m.Repos))
	}
	if len(m.Tasks) < 3 {
		t.Fatalf("tasks = %d, want >= 3", len(m.Tasks))
	}
	types := map[string]bool{}
	for _, task := range m.Tasks {
		types[task.Type] = true
	}
	for _, want := range []string{"caller_impact", "subsystem_onboarding", "seeded_bugfix"} {
		if !types[want] {
			t.Fatalf("missing task type %q", want)
		}
	}
}

func TestRunSuite_DryRun(t *testing.T) {
	root := repoRoot(t)
	outDir := t.TempDir()
	suite, err := bench.RunSuite(context.Background(), bench.Options{
		ManifestPath: filepath.Join(root, "bench", "tasks.json"),
		OutDir:       outDir,
		CacheDir:     filepath.Join(outDir, "cache"),
		Agent:        "claude",
		DryRun:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(suite.Results) != 6 {
		t.Fatalf("results = %d, want 6 (3 tasks × 2 arms)", len(suite.Results))
	}
	if _, err := os.Stat(filepath.Join(outDir, "latest.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "SUMMARY.md")); err != nil {
		t.Fatal(err)
	}
	summary := bench.RenderSummaryMarkdown(suite)
	if !strings.Contains(summary, "baseline") || !strings.Contains(summary, "treatment") {
		t.Fatalf("unexpected summary:\n%s", summary)
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}
