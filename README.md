# Litos MCP

> Local structural navigation for coding agents — search · read by ID · callers · map · diff impact · check

[![Downloads](https://img.shields.io/github/downloads/stubbies/litos-mcp/total)](https://github.com/stubbies/litos-mcp/releases)
[![Release](https://img.shields.io/github/v/release/stubbies/litos-mcp)](https://github.com/stubbies/litos-mcp/releases)
[![CI](https://github.com/stubbies/litos-mcp/actions/workflows/ci.yml/badge.svg)](https://github.com/stubbies/litos-mcp/actions/workflows/ci.yml)

**litos-mcp** is a single Go binary (MCP stdio + CLI) that indexes your repo into a local SQLite cache so agents find and read code structurally—without the grep → whole-file → grep loop. No cloud API, no embeddings, no telemetry.

## Claude Code A/B benchmark

Head-to-head on pinned open-source repos (`cobra`, `chi`, `litos-mcp`): stock Claude Code tools vs the same prompts with **litos-mcp** MCP + workflow hints.

| Metric | Stock harness | + litos-mcp |
|--------|--------------:|------------:|
| Assistant turns | _run bench_ | _run bench_ |
| Uncached input tokens | _run bench_ | _run bench_ |
| Cache-read input tokens | _run bench_ | _run bench_ |
| Wall-clock latency | _run bench_ | _run bench_ |
| Task pass rate | _run bench_ | _run bench_ |

Reproduce (requires Claude Code CLI + API access; treesitter build recommended for treatment):

```bash
CGO_ENABLED=1 go build -tags treesitter -o bin/litos-mcp ./cmd/litos-mcp
go run ./cmd/litos-bench --manifest bench/tasks.json --agent claude --out bench/results --litos-bin ./bin/litos-mcp
```

Writes `bench/results/latest.json` and a copy-pasteable `bench/results/SUMMARY.md`. Stream-json parsing is unit-tested offline in CI (`internal/bench`); live runs are opt-in.

Task types: **caller impact**, **subsystem onboarding**, **seeded bug fix** (patch + `go test` grade). See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md#benchmark-methodology).

## Quick install

### Release binary (recommended)

1. Download for your OS/arch from [GitHub Releases](https://github.com/stubbies/litos-mcp/releases)
2. Place `litos-mcp` on your `PATH`
3. `litos-mcp version` — expect tree-sitter boundaries on release builds

### go install (pure Go)

```bash
go install github.com/stubbies/litos-mcp/cmd/litos-mcp@latest
```

### From source

```bash
git clone https://github.com/stubbies/litos-mcp.git && cd litos-mcp
go build -o bin/litos-mcp ./cmd/litos-mcp
# Optional byte-precise boundaries + check_file:
CGO_ENABLED=1 go build -tags treesitter -o bin/litos-mcp ./cmd/litos-mcp
```

Caches auto-migrate on schema bumps; `.lcn_cache.db*` is appended to `.git/info/exclude` when not already ignored. Index freshness is synchronous on every query (watcher flush, per-file JIT, candidate verify, git HEAD/index fingerprint)—manual `reindex_index` / `clean --reindex` is an emergency override, not required after ordinary edits or `git pull`.

## 10-second MCP config

Index once (or let `serve` auto-init), then wire the host:

```bash
cd /path/to/your/project
litos-mcp init   # files=… symbols=… indexer=… elapsed_ms=… db_bytes=…
```

### Claude Code

Project `.mcp.json` (uses `CLAUDE_PROJECT_DIR`; `cwd` is ignored):

```json
{
  "mcpServers": {
    "litos-mcp": {
      "type": "stdio",
      "command": "litos-mcp",
      "args": ["serve"]
    }
  }
}
```

Or: `claude mcp add --scope project litos-mcp -- litos-mcp serve`

### Cursor

```json
{
  "mcpServers": {
    "litos-mcp": {
      "command": "/path/to/litos-mcp",
      "args": ["serve"],
      "cwd": "${workspaceFolder}"
    }
  }
}
```

### Antigravity / other MCP hosts

Same stdio pattern: command `litos-mcp`, args `["serve"]`, working directory = repo root.

## Tool showcase

Compact MCP text (CLI `--json` stays structured JSON):

**Search with signatures**

```text
# src/billing/billing.go
src/billing/billing.go#function#ProcessPayment L56-82 | func ProcessPayment(svc *BillingService, req PaymentRequest) (*PaymentResult, error)
```

**Batched read + 1-hop callers**

```text
=== src/billing/billing.go#function#ProcessPayment (L56-82) ===
56	func ProcessPayment(...) (*PaymentResult, error) {
...
callers (1): src/handlers/payment.go:27 <- src/handlers/payment.go#function#PaymentHandler.HandleCharge
```

**Diff impact (pre-commit / PR)**

```text
diff impact (base=HEAD, files=1):
changed symbols (1):
src/billing/billing.go#function#ProcessPayment L56-82 | func ProcessPayment(...)
  callers (1): src/handlers/payment.go:27 <- ...PaymentHandler.HandleCharge
```

| Tool | Role |
|------|------|
| `search_code_skeleton` | FTS / exact / contains; signatures; `include_tests` |
| `outline_file` | All `symbol_id`s in one file |
| `read_symbol` | `symbol_id` or `symbol_ids` (max 10); `include_callers` / `include_callees` |
| `find_callers` | Name or `symbol_id`; qualifier-ranked |
| `map_directory` | Defs + outgoing calls under a prefix |
| `diff_impact` | Git hunks → symbols + callers |
| `check_file` | Tree-sitter syntax (treesitter builds only) |
| `reindex_index` | Emergency full rebuild (normal edits / `git pull` / checkout are auto-synced) |
| `read_file_lines` | Fallback slice by path + lines |

Also: resource `litos://index/status`, prompt `code_discovery_workflow`.

## CLI

| Command | Description |
|---------|-------------|
| `litos-mcp init [--root PATH]` | Build / refresh `.lcn_cache.db` |
| `litos-mcp clean [--reindex]` | Delete cache (optional rebuild) |
| `litos-mcp serve` | MCP stdio + hydration + watcher |
| `litos-mcp search QUERY [--json]` | Keyword / name search |
| `litos-mcp outline FILE [--json]` | File symbols |
| `litos-mcp read-symbol ID [ID2…] [--callers] [--callees] [--json]` | Batch symbol reads |
| `litos-mcp find-callers NAME [--json]` | Caller lookup |
| `litos-mcp map-dir DIR [--json]` | Directory sketch |
| `litos-mcp diff [--base REF] [--json]` | Diff → symbol impact |
| `litos-mcp check FILE [--json]` | Syntax check (treesitter) |
| `litos-mcp version` | Build / indexer / boundary / callers |

Query commands accept `[--root PATH]`. Status on stderr; `--json` on stdout.

## Agent workflow

1. `map_directory` for a package sketch  
2. `search_code_skeleton` (filter by `signature`)  
3. `read_symbol` with `symbol_ids` + `include_callers`  
4. `diff_impact` before commit / on PR  
5. `check_file` after edits (treesitter)  
6. Grep only for literal / regex the index does not cover  

Cursor rule template: [`.cursor/rules/litos-code-discovery.mdc`](.cursor/rules/litos-code-discovery.mdc). Prefer a project `CLAUDE.md` with the same loop for Claude Code.

## Language coverage

| Mode | Extensions |
|------|------------|
| Regex fallback | `.go`, `.ts/.tsx`, `.js/.jsx/.mjs/.cjs`, `.py/.pyw` |
| Universal Ctags | Full crawl set (many languages) |
| Tree-sitter refine / check | Go, TS/JS, Python |

## Development

```bash
CGO_ENABLED=0 go test ./... -count=1
CGO_ENABLED=1 go test -tags=treesitter ./... -count=1
go test -bench=BenchmarkFixtureSearch -benchtime=100ms ./internal/testutil/...
go test ./internal/eval/...          # deterministic offline eval
go test ./internal/bench/...         # stream-json parser + dry-run suite
```

Fixture expectations: `testdata/metrics.json`. Eval tasks: `testdata/eval/tasks.json`.

Internals (FTS weights, caller scoring, schema migration, bench methodology): **[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)**.

## License

MIT — see [LICENSE](LICENSE).
