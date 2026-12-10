# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/), and this project adheres to [Semantic Versioning](https://semver.org/).

---

## [Unreleased]

### Added

- Comma-separated multi-level filtering for the `gobot logs --filter` command.

### Changed

- `config.json` is now written atomically to avoid partial writes on crash.
- The default chat model is `gemini-3.8-flash` (was `gemini-3-flash-preview`),
  used when `agents.defaults.model` is unset. The provider model lists name
  current models: `gemini-3.8-flash`, `gemini-3.1-pro-preview`,
  `gemini-3.5-flash-lite`; `claude-fable-5-1`, `claude-opus-5-5`,
  `claude-sonnet-5-5`, `claude-haiku-4-5`; `gpt-6-astra`, `gpt-6-sol`,
  `gpt-6-luna`. Retired and shut-down entries (Gemini 1.5/2.0, Claude 3.x,
  GPT-4/3.5, o1) are gone.

### Removed

- Workflow state and the `gobot state` CLI commands; they were unreachable at runtime (C-413; R-051 finding D superseded). Existing data is left in place. The owner may delete `<storage root>/state/workflows/`, `<storage root>/state/locks/` and `<storage root>/state/archived/` by hand. Keep `<storage root>/state/page_constraints/`, which is still in use.

### Fixed

- **`gobot doctor` Gemini probe called a shut-down model.** The live probe sent
  its ping to `gemini-2.0-flash`, which Google shut down on 2026-06-01, so it
  could not pass. It now pings the default chat model.

- **govulncheck finding GO-2026-6348 (`google.golang.org/grpc` v1.82.1).** An
  unauthenticated peer can fragment a gRPC payload into tiny HTTP/2 DATA frames
  and exhaust heap even inside flow-control windows (CVE-2026-84304). Bumped the
  indirect module to v1.83.2, which also includes GO-2026-6443 (server panic on
  missing `:authority`/`Host`, CVE-2026-84445). `go get` pulled the companion
  otel 1.43.0 -> 1.44.0 and x/net 0.56.0 -> 0.58.0 that v1.83.2 requires.

---

## [0.2.1] - 2026-04-19

### Added
- **Chrome Browser Tool (F-110)**: Implements native, pure-Go headless browser automation via `chromedp`. Includes tools for navigation, taking screenshots, getting text, clicking, and typing via CSS selectors.
- **Semantic Memory Deduplication (F-112)**: Implements logic to prevent identical or semantically duplicate memories from filling up the context window.
- **Memory Importance Scoring (F-114)**: Adds importance scoring to semantic memory consolidation to prioritize high-signal context retrieval.
- **Log Rotation (C-152)**: Adds built-in log rotation with `lumberjack` to prevent unbounded log file growth.

### Fixed
- **Panic Handlers (C-151)**: Adds stack traces and removes `os.Exit(1)` from background goroutine panics, improving resilience for Telegram, Heartbeat, and Cron background tasks.

---

## [0.2.0] - 2026-04-18

### Added
- **F-113 Consolidate Dropped Messages**: Updates the context pruner to return dropped messages and asynchronously sends meaningful dropped messages to the semantic memory consolidator.
- **F-111 Web Dashboard**: Implements a real-time web dashboard and SSE server for telemetry monitoring.
- **Default Config Generation**: `gobot init` now automatically creates a default `config.json` file.
- **Cross-Session Shared Memory Namespace** (F-071): Implements a namespaced memory model for long-term storage.
  - Adds `session:{key}` and `global` namespaces to the memory store.
  - Implements schema migration to transition from legacy session-only model to namespaced model.
  - Updates memory search to query both current session and global facts.
  - Integrates pattern-based routing in the consolidator to promote specific facts to global memory.
  - Adds `globalTTL` and `globalNamespacePatterns` configuration for semantic routing control.
- **Vector/Semantic Memory Layer** (F-030): Implements a semantic similarity layer for long-term memory using `chromem-go`.
  - Adds hybrid retrieval (FTS5 keyword + Vector semantic) with Reciprocal Rank Fusion (RRF) re-ranking.
  - Integrates Gemini `text-embedding-004` generation into the memory consolidation pipeline.
  - Adds `vector_search_enabled` configuration flag for opt-in hybrid search.
  - Updates `search_memory` tool and RAG context injection to support semantic retrieval.
- **Advanced Context Pruning & Compaction Policies** (F-047): Sophisticated context management for long-running sessions.
  - Implements TTL-based pruning (e.g., "6h" window) for history retention.
  - Adds `KeepLastAssistants` safety net to preserve critical assistant turns.
  - Integrates `memoryFlush` strategy with asynchronous fact extraction into long-term memory.
  - Adds `created_at` message timestamps to conversation history.
- **Rubric-Driven Reflection Loop** (F-049): Implement a multi-phase agent loop with explicit planning and reflection.
  - Generates a measurable validation rubric before task execution.
  - Performs a "Critic" turn to audit model output against the rubric.
  - Triggers a backtrack and correction if the reflection score is below threshold.
- **OpenRouter Provider Support** (F-109): Native integration for OpenRouter-compatible endpoints.
  - Adds automatic routing for `openrouter/` prefixed models.
  - Implements header injection for application identification (HTTP-Referer, X-Title).
  - Integrates OpenRouter configuration into the global provider factory.
- Support for additional MCP server integrations
- Enhanced telemetry for distributed tracing
- Support for per-specialist model routing in sub-agents

### Changed
- Improved context pruning strategies for long-running sessions
- Enhanced error reporting with structured logging

### Fixed
- **GoLang CI Lint Configuration** (B-012): Updated `golangci-lint-action` to a stable version (v1.64.5) and added the mandatory `version: 1` field to `.golangci.yml` to resolve configuration loading errors.
- **Cross-Platform Path Redirection** (B-013): Enhanced `RedirectCDrive` to normalize Windows-style backslashes to forward slashes before joining, fixing test failures on Linux CI and improving robustness for mixed separators.
- **Bot Package Stale Comment** (B-010): Updated `internal/bot/bot.go` package comment to reference `telego` instead of deprecated `go-telegram-bot-api`.

---

## [0.1.0] — 2026-04-03

### Added
- **Concurrency Safety Metrics** (F-056): Lock metrics, deadlock detection, and race condition detection in production
- **Native Log Command** (F-059): Cross-platform `gobot logs` with filtering and follow mode
  - `--filter` flag for pattern matching
  - `--follow` flag for tail-like behavior
  - `--lines` flag for limiting output
- **Bounds Validation and Context Cancellation** (C-007): Polish improvements to `gobot logs` command
  - Validates `--lines` must be > 0
  - Context cancellation respects SIGTERM
- **Fault Injection Testing** (F-055): Comprehensive network resilience testing with configurable failure modes
- **Configuration Validation** (F-053): Fail-fast startup with comprehensive config validation
- **Multi-Provider LLM Support** (F-051): Native support for Gemini, Anthropic, and OpenAI-compatible providers
- **Callback Query Reliability** (B-029): Fixed silent dropping of Telegram callback queries
- **Resource Cleanup Pattern** (C-004): Systematic resource lifecycle management with RAII pattern
- **Error Handling Standardization** (C-005): High-fidelity error wrapping, returns, and panic policies
- **Storage Root Consistency** (B-026): Fixed config drift between C: and D: drives
- **Human-in-the-Loop Framework** (F-048): Configuration toggle for human-in-the-loop approvals
- **HTTP Gateway and Control Flags** (F-046): Gateway enabled/disabled configuration flags
- **Core Agent Loop**: Full feature parity with the original Python reference implementation
  - Built through a recursive development framework with five specialist roles (Researcher, Groomer, Architect, Reviewer, Operator)
  - Modular cron system with markdown-based job definitions
  - Session checkpointing and recovery
  - Durable state management via SQLite
  - Zero-trust security with hard whitelisting
  - Strategic Hook system (F-012) for custom logic injection

### Fixed
- **Doctor Probe Telego Bot Leak** (B-011): Context timeout prevents resource leak during health checks
- **Tool Failure Log Missing Session Key** (B-013): Added session context to runner tool execution errors
- **Telegram Poller Log Flooding** (B-030): Reduced log verbosity on open circuit breaker
- **CGO Flag Leaks** (F-056): Removed unintended CGO compilation flags from build
- **Lock Metrics Memory Allocations** (F-056): Optimized concurrent lock tracking for memory efficiency

### Removed
- Dead code and unused configuration fields (B-006)

### Security
- **Zero-Trust Security**: Hard whitelist enforcement for all inbound Telegram messages
- **PII & Secret Masking** (F-019): Automatic detection and redaction of sensitive information in logs
- **Secure Secrets Manager** (F-021): DPAPI-based credential storage for OAuth tokens and API keys

### Deprecated
- The original Python implementation is now in maintenance mode only (historical reference)

---

## Technical Stack

- **Language**: Pure Go (no CGO)
- **Database**: SQLite with WAL mode and FTS5
- **Concurrency**: `sync.Mutex`, `sync.RWMutex`, `context.Context`
- **Logging**: Structured logging with `log/slog`
- **Testing**: Table-driven tests with `go test`
- **API Clients**: Google Genai SDK, Telegram Bot API (via tgbotapi v5)

---

## Contributing

This project uses the Crucible multi-specialist agentic framework for planning, implementation, and review. See `.crucible/config.yaml` for the integration and `{{crucible_root}}/docs/operating-manual.md` for the full workflow.

---

## License

Internal Use Only
