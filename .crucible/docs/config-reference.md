# Config Reference - `.crucible/config.yaml`

This is the authoritative reference for every key in `.crucible/config.yaml`. The machine-readable schema is at [`schemas/config.schema.json`](../schemas/config.schema.json). Validation is run by `powershell/validate-config.ps1`.

For a step-by-step setup guide see [get-started.md](get-started.md). For a worked example see [`examples/gobot/.crucible/config.yaml`](../examples/gobot/.crucible/config.yaml).

---

## Full annotated example

```yaml
# Installed Crucible root for this project. Must point inside this project.
# The orchestrator invokes <crucible_root>/powershell/crucible.ps1.
crucible_root: ".crucible"

project:
  name: My API                            # required
  description: A Node/TypeScript REST API # required
  default_branch: main                    # required

paths:                                    # optional; if specified, all keys are required. session, workspaces, prompts, personas, and sops must start with .crucible/
  backlog:    .crucible/backlog
  session:    .crucible/session
  workspaces: .crucible/.agent-workspaces
  prompts:    .crucible/prompts
  personas:   .crucible/personas
  sops:       .crucible/sops

roles:                                    # all five roles required
  researcher:  { model_tier: fast }
  groomer:     { model_tier: fast }
  architect:   { model_tier: high-capability }
  reviewer:    { model_tier: high-capability }
  operator:    { model_tier: fast }

verification:
  quick:                                  # run after every Architect commit
    - name: test
      command: npm test
  full:                                   # run by Reviewer before approval
    - name: lint
      command: npm run lint
    - name: typecheck
      command: npx tsc --noEmit
    - name: full test
      command: npm test

project_mandates:                         # required; at least one rule
  - No direct database access outside the repository layer.
  - All public functions must have JSDoc.
  - No console.log in production code; use the logger module.

file_affinity_examples:                   # optional; illustrative only
  - src/api/
  - src/services/

review:                                   # optional
  diff_tool: zed                          # optional
  editor: code                            # optional
  auto_push: false                        # optional; defaults to false
  require_green_ci: false                 # optional; defaults to false
  ci_timeout_minutes: 20                  # optional; defaults to 20
  ci_queued_grace_minutes: 15             # optional; defaults to 15
  ci_no_runs_grace_minutes: 2             # optional; defaults to 2
  ci_poll_seconds: 10                     # optional; defaults to 10
  ci_staging_branch_prefix: crucible-ci/  # optional; defaults to crucible-ci/
  ci_required_checks: ""                  # optional; comma-separated required job names
  ci_post_push_watch: false               # optional; defaults to false

hooks:                                    # optional
  project_dir: scripts/hooks              # optional; the project's own git hooks
```

---

## Key reference

### `crucible_root` (required)

Path to the installed Crucible bundle for this project. In a normal install this is `.crucible`, but custom relative paths (e.g. `.crucible-bundle`, `tools/crucible`) are supported.

This value must point to a relative path inside the project. Applications that use Crucible must use their own installed framework folder, rather than referencing absolute or external directories, and the path must not escape the project root (no `..` segments).

`validate-config.ps1` refuses an absolute value here. The scripts themselves resolve a bundle root the same way wherever it comes from: an absolute value is used as is, and a relative one is joined to the project root. A bundle root handed to a script directly, such as the `-CrucibleRoot` parameter or a test's context, can therefore be absolute, and a config that has not been validated still has its research artifacts scanned. One function does this resolution (`Resolve-CrucibleBundleRoot` in `powershell/lib/config-helpers.ps1`, item 301). `launch-codex-specialist.ps1` is stricter: it refuses an absolute `-CrucibleRoot` outside the project.

| Key | Type | Required | Description |
|-----|------|----------|-------------|
| `crucible_root` | string | yes | Path to this project's installed Crucible bundle. Must be relative, safe, and contain a complete bundle structure. The orchestrator invokes `<crucible_root>/powershell/crucible.ps1` from the project directory to run the pipeline. |

**Examples**:

```yaml
# Standard install
crucible_root: ".crucible"

# Custom bundle directory
crucible_root: ".crucible-bundle"

# Nested custom bundle directory
crucible_root: "tools/crucible"
```

---

### `project` (required)

Identity and metadata for the target project.

| Key | Type | Required | Description |
|-----|------|----------|-------------|
| `name` | string | yes | Short display name. Appears in Crucible output and agent prompts. |
| `description` | string | yes | One sentence describing what the project does. |
| `default_branch` | string | yes | Branch tasks are cut from, rebased onto and merged into. `init-project.ps1` writes the branch the project is on unless `-DefaultBranch` is passed. Crucible stops, naming the setting, when it names a branch that does not exist. |

---

### `paths` (optional)

If omitted, default paths are automatically resolved by the framework. If specified, all paths must be relative to the project root. While session and framework assets (prompts, personas, sops, workspaces) must be rooted under `.crucible/` to prevent repository pollution, the `backlog` directory may be placed anywhere in the repository (e.g. at the root level as `backlog/`).

| Key | Default | Description |
|-----|---------|-------------|
| `backlog` | `.crucible/backlog` | Contains `BACKLOG.md`, `features/`, `bugs/`, `chores/`, `blocked/`. |
| `session` | `.crucible/session` | Runtime state: handoffs, scratchpads, event logs, global session state. Gitignored. |
| `workspaces` | `.crucible/.agent-workspaces` | Root for Architect git worktrees - one per in-flight task. Gitignored. |
| `prompts` | `.crucible/prompts` | Installed prompt templates for this project. Edit deliberately when the project needs customized behavior. |
| `personas` | `.crucible/personas` | Installed specialist persona definitions for this project. Edit deliberately when the project needs customized behavior. |
| `sops` | `.crucible/sops` | Installed standard operating procedures for this project. Edit deliberately when the project needs customized behavior. |

The installed files are the active runtime files.

---

### `roles` (required)

Assigns a model tier to each specialist. All five roles are required.

| Role | Recommended tier | Rationale |
|------|-----------------|-----------|
| `researcher` | `fast` | Broad coverage over deep reasoning; cost-sensitive. |
| `groomer` | `fast` | Structured output from clear instructions. |
| `architect` | `high-capability` | Multi-file reasoning, architectural decisions. |
| `reviewer` | `high-capability` | Deep code review, spec validation, regression detection. |
| `operator` | `fast` | Deterministic deployment steps; low ambiguity. |

**`model_tier` values:**

| Value | Maps to |
|-------|---------|
| `fast` | Cost-effective models (e.g. Haiku, Gemini Flash) |
| `high-capability` | High-reasoning models (e.g. Opus, Gemini Pro) |

> **Note:** `roles.*.model_tier` is legacy and superseded by the `models:` block below, which Crucible's `[RECOMMENDED MODEL]` computation actually reads. `validate-config.ps1` still warns if a tier value is unused, so the block is retained for now.

---

### `models` (optional)

Concrete models per CLI target and capability tier. Crucible computes an abstract tier (`strong` / `default` / `light`) from the phase, `budget_tier`, and `design_required` (see `docs/policy.md` section 2.3), then resolves it **here** for the active `-Target`. This block is the single source of truth the `[RECOMMENDED MODEL]` line reads, and is the place to edit as providers release new models.

```yaml
models:
  default_target: claude
  targets:
    claude:
      strong:
        model: claude-opus-5-5
        effort: medium
      default:
        model: claude-sonnet-5-5
        effort: high
      light:
        model: claude-haiku-5-5
        effort: high
      researcher:
        model: claude-opus-5-5
        effort: high
    codex:
      strong:
        model: gpt-6.2-sol
        effort: high
      default:
        model: gpt-6.1-terra
        effort: high
      light:
        model: gpt-6-luna
        effort: high
    antigravity:
      strong: "Gemini 4 Carbon (High)"
      default: "Gemini 4 Neon (High)"
      light: "Gemini 4 Hydrogen (High)"
    grok:
      strong: inherit
      default: inherit
      light: inherit
```

- **Targets**: `claude` | `codex` | `antigravity` | `grok`. The default `-Target agent` uses the `claude` row. `inherit` is not a model slug. The printed line says to omit `model` so the specialist inherits the session. A value in this block can replace `inherit` with a real slug.
- **The printed line names its target.** `[RECOMMENDED MODEL] claude-sonnet-5-5 (target claude)` is a Claude dispatch. A Grok orchestrator does not pass that slug. It passes `-Target grok` once; the sticky target keeps it, and the line for that target says `inherit`.
- **Resolution order**: a value in this block wins; if absent, the framework default map (same values shown above) applies; an unknown target/tier degrades to the tier token rather than throwing. The block is optional - omit it and the defaults apply.
- **Quoting**: quote any value containing spaces (e.g. the Antigravity labels).
- **Codex model availability (ChatGPT login)**: measured with `powershell/launch-codex-specialist.ps1 -Preflight -Model <slug>`. On 2026-11-27, `gpt-6.2-sol` -> PASS. On 2026-11-13, `gpt-6.1-terra` -> PASS. On 2026-10-02, `gpt-6.1-sol` -> PASS. On 2026-09-28, `gpt-6-astra`, `gpt-6-sol`, `gpt-6-luna`, and `gpt-5.6-terra` -> PASS. The default levels use `gpt-6.2-sol` (strong), `gpt-6.1-terra` (default) and `gpt-6-luna` (light). `gpt-6-astra` and `gpt-6.2-astra`, like Claude Fable, are not tier defaults: it is for evaluation work, not routine pipeline phases. On 2026-09-02, `gpt-5.6-terra` -> PASS and `gpt-5.6-sol` -> PASS, while plain `gpt-5.6` -> FAIL, `gpt-5.6-codex` -> FAIL, and `gpt-5.6-mini` -> FAIL. Earlier families are retired or retiring and are not recommended. Do not generalize a result across slugs: preflight the exact slug on the account that will run it.
- **A Codex tier is a level.** A level is a model and a reasoning effort taken together, and Crucible never sets one half without the other. The built-in levels are `strong` = `gpt-6.2-sol` at `high`, `default` = `gpt-6.1-terra` at `high`, and `light` = `gpt-6-luna` at `high`. Luna is most effective at `high`, so the cheapest level is Luna at high rather than a stronger model at a lower effort. To change a level, write its pair under `targets.codex.<tier>` as `model:` and `effort:`, as above. Both halves are required: a level with only one, or an effort outside `none`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max` (the set the API accepted on 2026-09-28), is an unreadable config and stops `-Init`. For a Codex target Crucible prints `[RECOMMENDED LEVEL] <tier> = <model> at <effort> effort`, then `[RECOMMENDED MODEL]` and `[RECOMMENDED EFFORT]`; the orchestrator passes both halves to `launch-codex-specialist.ps1` as `-Model` and `-Effort`. Other targets have no effort setting, so their tiers stay a model alone (except Claude, below).
- **A Claude tier is a level too.** The built-in levels are `strong` = `claude-opus-5-5` at `medium`, `default` = `claude-sonnet-5-5` at `high`, and `light` = `claude-haiku-5-5` at `high`, plus a `researcher` level for the read-only `crucible-researcher` agent, `claude-opus-5-5` at `high`, set apart from `strong` under `targets.claude.researcher`. Write a level as `model:` and `effort:` under `targets.claude.<tier>`; both halves are required, and the effort must be one of `low`, `medium`, `high`, `xhigh`, `max`, or `-Init` stops on an unreadable config. For a Claude target Crucible prints `[RECOMMENDED LEVEL] <tier> = <model> at <effort> effort (target claude)`, then `[RECOMMENDED MODEL]` and `[RECOMMENDED EFFORT]`; the Agent tool's `model` parameter takes only a family alias, so a Claude level is pinned in a generated agent definition instead (Item 213). `sync-claude-agents.ps1` writes `.claude/agents/crucible-strong.md`, `.claude/agents/crucible-default.md` and `.claude/agents/crucible-light.md` (one per level, each with the level's full model ID and effort in its frontmatter) plus a read-only `.claude/agents/crucible-researcher.md` at the strong level. `init-project.ps1` and `update-bundle.ps1` run it; re-run it after editing `models.targets.claude`, and use `-Check` to list files that are missing or stale without writing. Only `crucible-*.md` files are written, and `crucible-doctor.ps1` reports drift. `-Init` prints `[RECOMMENDED AGENT] crucible-<tier>` (`crucible-researcher` for the research phase), and the orchestrator dispatches with that `subagent_type` and passes neither `model` nor `effort` (see `docs/orchestrators/claude.md`). The older bare form (`strong: opus`) still reads, at the built-in effort, and warns when it changes the model without the effort. There is no separate `models.effort.claude` form.
- **Older Codex form.** Through 0.5.0, a Codex tier was a bare model (`codex: strong: gpt-6.1-sol`) with an optional separate `models.effort.codex.<tier>`. That still reads, with a warning wherever it splits a level: a separate `effort.codex` value, or a bare model that differs from the built-in level's model with no effort beside it (it would run at the built-in effort). A bare model that matches the built-in is silent. To migrate, write each level as its pair and delete `models.effort`.
- **Dispatching Codex as a specialist**: when a phase is run by Codex (not the parent orchestrator), the parent launches it with `powershell/launch-codex-specialist.ps1`, which wraps `codex exec -s danger-full-access` and reports an explicit `STATUS=SUCCESS`/`STATUS=LAUNCH_FAILED` (so a broken runtime is never mistaken for a verdict). Run `launch-codex-specialist.ps1 -Preflight -Model <codex-model>` first. See `docs/orchestrators/claude.md`, `docs/orchestrators/grok.md`, and `docs/orchestrators/codex.md`.

---

### `verification` (required)

Shell commands the Reviewer runs to verify Architect work. These must match your project's language and toolchain exactly. Crucible does not supply defaults - every project configures its own commands.

Check names must be unique across `quick`, `full`, and `config_check`, ignoring
case and surrounding whitespace. Names also cannot match the built-in encoding
guards, project pre-push hook, or mode availability checks. Both config validation
and isolated execution refuse collisions and name both commands. Give the same
command distinct names in different modes so each owns its not-run evidence.

#### `verification.quick`

Run after every Architect commit. Kept fast - typically just the test suite.

```yaml
verification:
  quick:
    - name: test
      command: npm test
```

#### `verification.full`

Run by the Reviewer before approval. Should mirror your CI pipeline exactly. A change that passes `full` locally should also pass CI.

```yaml
verification:
  full:
    - name: lint
      command: npm run lint
    - name: typecheck
      command: npx tsc --noEmit
    - name: full test
      command: npm test
```

#### `verification.config_check`

Optional. Custom command to check/validate project configurations, e.g. checking config file canonical formatting. If configured, this runs as part of the `full` verification mode.

```yaml
verification:
  config_check:
    name: config check
    command: go run -mod=readonly ./cmd/gobot config reformat --check config.sample.json
```

Each step:

| Key | Type | Required | Description |
|-----|------|----------|-------------|
| `name` | string | yes | Unique label shown in Crucible output and Reviewer reports; owns the check's not-run record. |
| `command` | string | yes | Shell command to run. Must not contain scaffold placeholder values (`replace-with-...`). |

**Language examples:**

```yaml
# Go
verification:
  quick:
    - { name: test, command: "go test ./..." }
  full:
    - { name: vet,  command: "go vet ./..." }
    - { name: lint, command: "golangci-lint run ./..." }
    - { name: full-test, command: "go test ./..." }
    - { name: mod-tidy, command: "go mod tidy -diff" }

# Python
verification:
  quick:
    - { name: test, command: pytest }
  full:
    - { name: lint,     command: "ruff check ." }
    - { name: typecheck, command: "mypy ." }
    - { name: full-test, command: pytest }

# Rust
verification:
  quick:
    - { name: test, command: "cargo test" }
  full:
    - { name: fmt,    command: "cargo fmt --check" }
    - { name: clippy, command: "cargo clippy --all-targets" }
    - { name: full-test, command: "cargo test" }

# TypeScript / Node
verification:
  quick:
    - { name: test, command: "npm test" }
  full:
    - { name: lint,      command: "npm run lint" }
    - { name: typecheck, command: "npx tsc --noEmit" }
    - { name: full-test, command: "npm test" }
```

---

### `project_mandates` (required)

A list of project-specific engineering rules that every specialist must respect. The Reviewer checks these during scope validation (checklist step 6). At least one entry is required.

```yaml
project_mandates:
  - No direct database access outside the repository layer.
  - All public functions must have JSDoc.
  - No console.log in production code; use the logger module.
```

Write mandates as declarative constraints, not instructions. The Architect reads them to understand what is forbidden; the Reviewer reads them to verify nothing was violated.

---

### `file_affinity_examples` (optional)

Illustrative examples of package paths or glob patterns used in `file_affinity` declarations. These are documentation for the Groomer, not enforcement - they show what path scopes look like in this project.

```yaml
file_affinity_examples:
  - src/api/
  - src/services/
  - tests/integration/
```

The Groomer declares actual `file_affinity` per task in the spec frontmatter. This field just provides examples to make those declarations consistent.

---

### `review` (optional)

Settings related to human review workflows.

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `diff_tool` | string | (empty) | Visual diff tool command prefix (e.g. `zed`, `code`). |
| `editor` | string | (empty) | Code editor command prefix for opening worktrees. |
| `auto_push` | boolean | `false` | Whether to automatically push merged changes to `origin` remote upon acceptance. |
| `require_green_ci` | boolean | `false` | Watch adopter CI for the merge SHA before publishing it. |
| `ci_post_push_watch` | boolean | `false` | After staging CI is green and the merge commit is pushed, watch for push-event runs on the primary branch for the merge SHA. |
| `ci_timeout_minutes` | integer | `20` | Maximum minutes to wait for a *running* adopter CI build before treating unfinished runs as advisory timeout (`PENDING_TIMEOUT`, exit 2). If required job pages remain unreadable in the final poll, the watcher reports `API_ERROR` (exit 6) and the gate blocks publication. Time a run spends queued waiting for a runner is not charged against this budget. |
| `ci_queued_grace_minutes` | integer | `15` | Maximum minutes to tolerate CI sitting entirely in GitHub's queue with no runner assigned before reporting a distinct `CI_NOT_STARTED` (likely runner-availability outage, not a slow build). |
| `ci_no_runs_grace_minutes` | integer | `2` | Minutes to wait for CI runs to appear before reporting `NO_RUNS`; minimum 0. Keep the default in real use: `NO_RUNS` is advisory, and with 0 the first poll can run before GitHub registers the push, so a gate can publish before CI starts. 0 is for tests with a fake `gh`. |
| `ci_poll_seconds` | integer | `10` | Seconds between CI polls; minimum 1. |
| `ci_staging_branch_prefix` | string | `crucible-ci/` | Staging branch prefix pushed to `origin` when watching CI before fast-forwarding the primary branch. |

With `require_green_ci`, green and required jobs must come from the staging branch. A completed
`failure`, `timed_out`, or `startup_failure` run for the merge SHA on any branch or event blocks
staging. Cancelled and other inconclusive runs elsewhere are listed but do not block. If staging has
no runs and there are no completed red runs elsewhere, the existing advisory path publishes the merge
SHA. Later local commits remain unpublished.

---

### `hooks` (optional)

Installing Crucible sets `core.hooksPath` to `.crucible/scripts/hooks`. Git then runs only Crucible's hooks, so any hooks the project keeps elsewhere stop running. Name the project's hooks directory here, and Crucible's `pre-commit`, `commit-msg`, and `pre-push` hooks each run the project's hook of the same name after their own checks.

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `project_dir` | string | (unset) | The project's hooks directory, relative to the project root, for example `scripts/hooks`. It must exist and must not be under `.crucible/`. Unset means Crucible runs no project hooks. |

The project hook gets the same arguments git passed to Crucible's hook and, for `pre-push`, the same refs on stdin. It runs from the project root, through the interpreter on its `#!` line, so it runs even if the file is not marked executable. A failing project hook fails the commit or push with its exit code. A missing hook file of a given name is skipped. Other hook names, such as `post-checkout`, are not chained.

`run-isolated-checks.ps1 -Mode full` also runs the project's `pre-push` hook, the task branch's copy, in the implementation worktree, and fails as a named check when the hook fails. Crucible runs full mode itself before it accepts a verification approval, so a check the hook makes fails before the Human Gate instead of at the push after it. That run passes the arguments `origin` and the origin URL, gives no refs on stdin, and sets `CRUCIBLE_PRE_PUSH_PREFLIGHT=1`. A hook can test that variable to skip a step that only makes sense at a real push. When the interpreter is Git for Windows' own `sh`, the run puts Git's `usr/bin`, `mingw64/bin` and `bin` first on PATH, as Git does when it runs a hook, so tools such as `sed` are found.

Each `verification.quick` or `verification.full` check may optionally set `host_gate` to one condition: `cgo`, `os=windows|linux|macos`, `command=<name>` (a command on `PATH`), or `env=<NAME>` (a non-empty environment variable). When that condition is unmet, the check is reported as `NOT RUN` with its reason. An optional `alternative_runner` command runs the check on another host or container; its exit status determines the check result. These are the only host-gate fields. Example:

```yaml
verification:
  full:
    - name: race tests
      host_gate: cgo
      alternative_runner: wsl go test -race ./...
      command: go test -race ./...
```

`validate-config.ps1` rejects unsupported or empty host conditions and empty alternative commands. Checks not run are written to `.crucible/session/{task_id}/verification/checks-not-run.txt` for the Reviewer handoff and Human Gate. The same record holds pipeline checks the gates skipped, such as the scope check for a task with no `file_affinity`; a line is removed only when its check runs again, or when a human retires a renamed or removed check with `retire-check-not-run.ps1`, which keeps the line, the reason and any replacement in `checks-not-run-retired.txt` (see the Human Gate section of `docs/operating-manual.md`).

Crucible sets `CRUCIBLE_SCRATCH_DIR` to the absolute path of `.crucible-scratch` inside the task worktree for configured checks, the pre-push preflight hook, and specialists. Put disposable caches and generated check output there. It belongs to Crucible, is per task, and is removed with the worktree; do not store work that needs to be kept there. The repository's common Git `info/exclude` ignores this name in every checkout.

Go's VCS stamping does not recognise a linked worktree: Go treats only a `.git` directory as a repository root and skips a worktree's `.git` file. A Go binary built inside a Crucible task worktree therefore records the adopter checkout's revision and dirtiness in `vcs.revision` and `vcs.modified`, or no VCS data at all when the worktree sits outside the checkout. Moving the task workspaces does not change this. Go adopters that need a build identity should stamp it with `-ldflags` (for example `-X main.commitHash=<rev>`) and build with `-buildvcs=false`.

A task with no implementation worktree, such as research, runs the configured checks with `run-isolated-checks.ps1 -Commit <rev>`. The commands run in a temporary detached worktree at that commit under `.crucible/.agent-workspaces/`, which is removed afterwards whether the checks pass or fail, so files they write never reach the main checkout. Each command's exit code is printed. The pre-push hook does not run in this mode.

`install-hooks.ps1` warns when the project tracks a directory holding a `pre-commit`, `commit-msg`, or `pre-push` file that `project_dir` does not name.

---

### `orchestration` (optional)

How the orchestrator asks the human before it dispatches a specialist. This is usually a personal preference, so set it in `.crucible/config.local.yaml`, a gitignored file beside `config.yaml`. A value there wins over one in `config.yaml`. Crucible reads only this key from the local file.

```yaml
# .crucible/config.local.yaml
orchestration:
  approval: to-gate
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `approval` | `per-phase` or `to-gate` | `per-phase` | `per-phase`: the orchestrator waits for a "go" before every dispatch except a scheduled `USAGE_LIMIT` resume. `to-gate`: one "go" starts an item, and the orchestrator then runs each phase at the recommended level until a gate, an escalation, a launcher status other than `SUCCESS` or `USAGE_LIMIT`, or a surprise. |

`crucible.ps1 -Init` prints the mode in effect as an `[APPROVAL MODE]` line, and prints `per-phase` for the dispatch that follows a gate whatever the setting. Gate decisions are never automatic. Any other value is an error, at `-Init` and in `validate-config.ps1`. See "Approval mode" in `sops/orchestrator.md` Step 3.

---

## Validation

Run before starting any pipeline work:

```powershell
./powershell/validate-config.ps1 -ConfigPath .crucible/config.yaml
```

**Errors** (exit 2 - pipeline will not start):
- Any required section or field is missing
- `crucible_root` is absolute, contains `..` path traversal segments, or does not point to a complete installed Crucible bundle (missing `docs`, `prompts`, `personas`, `schemas`, `sops`, or `powershell` directories)
- Any path under `paths` (except `backlog`) does not start with `.crucible/`
- `paths.backlog` is absolute or contains `..` path traversal segments
- `hooks.project_dir` is absolute, contains `..`, is under `.crucible/`, or does not exist
- `orchestration.approval`, in `config.yaml` or the `config.local.yaml` beside it, is not `per-phase` or `to-gate`
- Any `verification` command still contains a scaffold placeholder (`replace-with-...`)

**Warnings** (exit 0 - pipeline starts, but check these):
- Neither `fast` nor `high-capability` is used by any role
- `project_mandates` still contains the scaffold placeholder text

---

## What to commit vs. ignore

The project-local `.crucible/.gitignore` (created by `init-project.ps1`) handles this automatically. See [git-policy.md](git-policy.md) for the full rationale.

**Principle**: configuration in, data out. Treat `.crucible/` like an app directory - commit how the system is set up, ignore its operational data.

| Path | Commit | Why |
|------|--------|-----|
| `.crucible/config.yaml` | Yes | Configuration |
| `.crucible/config.local.yaml` | No | One person's settings, such as `orchestration.approval` |
| `.crucible/.gitignore` | Yes | The policy file itself |
| `.crucible/.gitattributes` | Yes | Line-ending policy for the bundle |
| `.crucible/README.md` | Yes | What the bundle is and how to work with it |
| `.crucible/docs/` | Yes | Installed manuals, policies, and runbooks |
| `.crucible/personas/` | Yes | Installed specialist behavior |
| `.crucible/sops/` | Yes | Installed specialist workflows |
| `.crucible/prompts/` | Yes | Installed prompt templates |
| `.crucible/schemas/` | Yes | Installed validation schemas |
| `.crucible/powershell/` | Yes | Installed runtime scripts |
| `.crucible/standards/` | Yes | Audit scorecards the project authors |
| `.crucible/agent-instructions/` | Yes | Copy-ready root instruction snippets |
| `.crucible/backlog/` | No | Backlog items are data (tickets), not structure |
| `.crucible/session/` | No | Runtime state; regenerated each session |
| `.crucible/.agent-workspaces/` | No | Git worktrees; created and deleted by Crucible |
| `.crucible/locks/` | No | Ephemeral file locks |
| `.crucible/research/` | No | Generated artifacts |
| `.crucible/dev-logs/` | No | Generated artifacts |
