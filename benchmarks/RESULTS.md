# Multi-harness A/B results

Local overwrite from `python3 benchmarks/run_ab.py`. Do not invent metrics for the committed template.

Generated: `2026-12-07T14:29:16Z`

## Methodology

Headless **stock** vs **+ Litos MCP** on real [caddyserver/caddy](https://github.com/caddyserver/caddy) commits (Claude Code · Cursor CLI · Google Antigravity). Medians over `--runs`; see [benchmarks/README.md](README.md).

Offline CI: `go test ./internal/eval/...`. Legacy Claude fixtures: `go test ./internal/bench/...` / `cmd/litos-bench`.

## Reproduce

```bash
CGO_ENABLED=1 go build -tags treesitter -o bin/litos-mcp ./cmd/litos-mcp
python3 benchmarks/run_ab.py --agents claude,cursor,agy --runs 3 \
  --litos-bin ./bin/litos-mcp --update-readme
```

## Repo / versions

- Repo: `https://github.com/caddyserver/caddy.git` (~122475 LOC)
- Release pin (caller/flow): `v2.11.9` (`0d98caea58f794f88e709b1bef2880996a471bca`)
- Litos: `litos-mcp 1.0.0` (`/Users/vili/dev/apps/litos-mcp/bin/litos-mcp`)
- Models: `{"claude": "", "cursor": "composer-2.5", "agy": ""}`
- CLI versions: `{"claude": "2.1.337 (Claude Code)"}`
- Runs per cell: `1` (medians reported)

## Aggregates

| Task | Agent | Mode | Pass rate | Median tools | Median peak ctx | Median wall ms | % saved | Speedup |
|---|---|---|---:|---:|---:|---:|---:|---:|
| caddy-bugfix-1 | claude | litos | 1.0 | 11 | 364535 | 76670 | 19.8 | 2.14 |
| caddy-bugfix-1 | claude | stock | 1.0 | 10 | 454390 | 163700 | — | — |
| caddy-caller-audit-1 | claude | litos | 1.0 | 3 | 54675 | 21551 | -32.4 | 0.66 |
| caddy-caller-audit-1 | claude | stock | 1.0 | 2 | 41292 | 14237 | — | — |
| caddy-refactor-1 | claude | litos | 1.0 | 6 | 480061 | 210928 | 40.2 | 1.04 |
| caddy-refactor-1 | claude | stock | 1.0 | 8 | 802190 | 219103 | — | — |

## README showcase (cross-agent)

| Agent Harness | Mode | Tool Calls | Peak Context Tokens | Wall Time | Verified Pass Rate |
|---|---|---:|---:|---:|---:|
| Claude Code | Stock | 8 | 454390 | 163.7s | 100% |
| Claude Code | + Litos MCP | 6 | 364535 (_19.8% saved_) | 76.7s (_2.14×_) | 100% |
| Cursor CLI | Stock | TBD | TBD | TBD | TBD |
| Cursor CLI | + Litos MCP | TBD | TBD | TBD | TBD |
| Google Antigravity | Stock | TBD | TBD | TBD | TBD |
| Google Antigravity | + Litos MCP | TBD | TBD | TBD | TBD |

