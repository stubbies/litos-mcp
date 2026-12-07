package bench

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// TokenUsage captures Claude Code usage counters from a result (or assistant) event.
type TokenUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
}

// RunMetrics summarizes one headless Claude Code stream-json run.
type RunMetrics struct {
	InputTokens              int     `json:"input_tokens"`
	OutputTokens             int     `json:"output_tokens"`
	CacheCreationInputTokens int     `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int     `json:"cache_read_input_tokens"`
	TotalCostUSD             float64 `json:"total_cost_usd"`
	AssistantTurns           int     `json:"assistant_turns"`
	ToolCalls                int     `json:"tool_calls"`
	GrepLikeToolCalls        int     `json:"grep_like_tool_calls"`
	LitosToolCalls           int     `json:"litos_tool_calls"`
	FallbackToGrepRate       float64 `json:"fallback_to_grep_rate"`
	WallClockMs              int64   `json:"wall_clock_ms"`
	NumTurns                 int     `json:"num_turns"`
	Subtype                  string  `json:"subtype,omitempty"`
	IsError                  bool    `json:"is_error"`
	TaskPassed               bool    `json:"task_passed"`
	ToolNames                []string `json:"tool_names,omitempty"`
}

type streamEvent struct {
	Type     string          `json:"type"`
	Subtype  string          `json:"subtype"`
	IsError  bool            `json:"is_error"`
	Duration int64           `json:"duration_ms"`
	NumTurns int             `json:"num_turns"`
	CostUSD  float64         `json:"total_cost_usd"`
	Usage    *TokenUsage     `json:"usage"`
	Message  json.RawMessage `json:"message"`
	Result   string          `json:"result"`
}

type assistantMessage struct {
	ID      string `json:"id"`
	Content []struct {
		Type string `json:"type"`
		Name string `json:"name"`
	} `json:"content"`
	Usage *TokenUsage `json:"usage"`
}

// ParseStreamJSON reads Claude Code NDJSON stream-json events and aggregates metrics.
// Token totals prefer the terminal result.usage object (avoids duplicated per-block
// assistant usage). Assistant tool_use blocks still drive tool call counters.
func ParseStreamJSON(r io.Reader) (RunMetrics, error) {
	var m RunMetrics
	seenAssistantMsg := make(map[string]struct{})
	scanner := bufio.NewScanner(r)
	// Claude streams can include large tool payloads.
	buf := make([]byte, 0, 64*1024)
	scanner.Buffer(buf, 8*1024*1024)

	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev streamEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			return m, fmt.Errorf("stream-json line %d: %w", lineNo, err)
		}
		switch ev.Type {
		case "assistant":
			m.AssistantTurns++
			var msg assistantMessage
			if len(ev.Message) > 0 {
				if err := json.Unmarshal(ev.Message, &msg); err != nil {
					return m, fmt.Errorf("stream-json line %d message: %w", lineNo, err)
				}
			}
			// Deduplicate split content-block events that share the same message id.
			if msg.ID != "" {
				if _, ok := seenAssistantMsg[msg.ID]; ok {
					continue
				}
				seenAssistantMsg[msg.ID] = struct{}{}
			}
			for _, block := range msg.Content {
				if block.Type != "tool_use" || block.Name == "" {
					continue
				}
				m.ToolCalls++
				m.ToolNames = append(m.ToolNames, block.Name)
				if isGrepLikeTool(block.Name) {
					m.GrepLikeToolCalls++
				}
				if isLitosTool(block.Name) {
					m.LitosToolCalls++
				}
			}
		case "result":
			m.Subtype = ev.Subtype
			m.IsError = ev.IsError
			m.WallClockMs = ev.Duration
			m.NumTurns = ev.NumTurns
			m.TotalCostUSD = ev.CostUSD
			if ev.Usage != nil {
				m.InputTokens = ev.Usage.InputTokens
				m.OutputTokens = ev.Usage.OutputTokens
				m.CacheCreationInputTokens = ev.Usage.CacheCreationInputTokens
				m.CacheReadInputTokens = ev.Usage.CacheReadInputTokens
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return m, err
	}
	if m.ToolCalls > 0 {
		m.FallbackToGrepRate = float64(m.GrepLikeToolCalls) / float64(m.ToolCalls)
	}
	return m, nil
}

func isGrepLikeTool(name string) bool {
	switch name {
	case "Grep", "Glob", "grep", "glob":
		return true
	default:
		return false
	}
}

func isLitosTool(name string) bool {
	lower := strings.ToLower(name)
	if strings.Contains(lower, "litos") {
		return true
	}
	markers := []string{
		"search_code_skeleton",
		"read_symbol",
		"find_callers",
		"map_directory",
		"outline_file",
		"diff_impact",
		"check_file",
		"reindex_index",
	}
	for _, m := range markers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}
