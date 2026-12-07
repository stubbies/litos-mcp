package bench_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stubbies/litos-mcp/internal/bench"
)

func TestParseStreamJSON_SampleFixture(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	path := filepath.Join(filepath.Dir(file), "testdata", "sample_run.jsonl")
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	m, err := bench.ParseStreamJSON(f)
	if err != nil {
		t.Fatal(err)
	}

	if m.InputTokens != 2100 {
		t.Fatalf("input_tokens = %d, want 2100 (from result.usage)", m.InputTokens)
	}
	if m.OutputTokens != 140 {
		t.Fatalf("output_tokens = %d, want 140", m.OutputTokens)
	}
	if m.CacheCreationInputTokens != 400 {
		t.Fatalf("cache_creation_input_tokens = %d, want 400", m.CacheCreationInputTokens)
	}
	if m.CacheReadInputTokens != 5500 {
		t.Fatalf("cache_read_input_tokens = %d, want 5500", m.CacheReadInputTokens)
	}
	if m.TotalCostUSD != 0.042 {
		t.Fatalf("total_cost_usd = %v, want 0.042", m.TotalCostUSD)
	}
	if m.WallClockMs != 4200 {
		t.Fatalf("wall_clock_ms = %d, want 4200", m.WallClockMs)
	}
	if m.NumTurns != 3 {
		t.Fatalf("num_turns = %d, want 3", m.NumTurns)
	}
	if m.IsError {
		t.Fatal("expected is_error=false")
	}
	if m.Subtype != "success" {
		t.Fatalf("subtype = %q, want success", m.Subtype)
	}

	// msg_02 is emitted twice (content split); tool blocks counted once.
	if m.AssistantTurns != 3 {
		t.Fatalf("assistant_turns = %d, want 3", m.AssistantTurns)
	}
	if m.ToolCalls != 3 {
		t.Fatalf("tool_calls = %d, want 3 (search, find_callers, Grep)", m.ToolCalls)
	}
	if m.GrepLikeToolCalls != 1 {
		t.Fatalf("grep_like_tool_calls = %d, want 1", m.GrepLikeToolCalls)
	}
	if m.LitosToolCalls != 2 {
		t.Fatalf("litos_tool_calls = %d, want 2", m.LitosToolCalls)
	}
	wantRate := 1.0 / 3.0
	if m.FallbackToGrepRate < wantRate-0.001 || m.FallbackToGrepRate > wantRate+0.001 {
		t.Fatalf("fallback_to_grep_rate = %v, want ~%v", m.FallbackToGrepRate, wantRate)
	}
	joined := strings.Join(m.ToolNames, ",")
	if !strings.Contains(joined, "Grep") || !strings.Contains(joined, "search_code_skeleton") {
		t.Fatalf("tool_names = %v", m.ToolNames)
	}
}

func TestParseStreamJSON_EmptyAndMalformed(t *testing.T) {
	m, err := bench.ParseStreamJSON(strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if m.ToolCalls != 0 || m.InputTokens != 0 {
		t.Fatalf("empty stream should yield zero metrics: %+v", m)
	}

	_, err = bench.ParseStreamJSON(strings.NewReader("{not-json\n"))
	if err == nil {
		t.Fatal("expected parse error for malformed line")
	}
}
