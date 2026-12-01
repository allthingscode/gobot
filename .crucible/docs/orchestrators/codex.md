# Codex Strategic Orchestrator Protocol

This document defines **Codex CLI-specific** mechanics for Crucible pipeline orchestration. Read `.crucible/docs/orchestrator.md` and `.crucible/sops/orchestrator.md` first - the persona establishes who you are, the SOP defines the loop, gate protocols, and failure taxonomy. This document covers only how to invoke sub-agents in the Codex CLI environment.

> **Invocation.** Commands use `pwsh` (PowerShell 7+). Windows PowerShell 5.1 is not supported.

## The "Orchestrate" Directive

When the human says `"Orchestrate {TASK_ID}"`, `"Orchestrate the next task in the backlog"`, or asks Codex to run the pipeline loop, the current Codex session adopts the **Strategic Orchestrator** persona.

The parent session is the controller. It does not become Groomer, Architect, Reviewer, Operator, or Researcher.

## Codex as a Specialist Under Another Orchestrator

This document covers Codex as the **parent** orchestrator. Codex can also run as a **single-phase
specialist** under a different parent (for example, a Claude Code orchestrator dispatching Codex for the
verification/review phase). That topology does **not** use `spawn_agent` or this document's parent
mechanics - the parent invokes the Crucible launcher:

```
pwsh -ExecutionPolicy Bypass -File "{{crucible_root}}/powershell/launch-codex-specialist.ps1" \
  -TaskId {task_id} -Phase {phase} -Model {model} -Effort {effort} -ProjectRoot "{project_root}"
```

The launcher wraps `codex exec -s danger-full-access --skip-git-repo-check`, captures the final message
and transcript, and reports `STATUS=SUCCESS` or `STATUS=LAUNCH_FAILED` so an infrastructure failure is
never mistaken for a review verdict. `STATUS=ADVANCE_INCOMPLETE` means the handoff was written but the
specialist's `crucible.ps1 -Init` was cut off before the next phase started; run the `-Init` command it
prints. `STATUS=NO_HANDOFF` (exit 4) means a grooming, implementation or verification run ended
without completing its phase; read its last message. `STATUS=USAGE_LIMIT` (exit 5) means the Codex
account hit its usage limit, not that the runtime is broken. Tell the human the reset time, schedule
a relaunch for `retry_not_before` or later, and re-dispatch the same phase with the same model,
effort and prompt source, continuing from any uncommitted work the run left. This needs no new "go"
under `to-gate` or `per-phase`. Never relaunch before `retry_not_before`. If you cannot schedule a
wake-up, say so and the human relaunches. If the resumed run hits the limit again, repeat this
procedure. The launcher prints
`STATUS=RUNNING` when Codex starts, and the last STATUS line it prints is the outcome. It writes the same
STATUS line and fields to `codex-launch-status.txt` in the session directory, with `STATUS=RUNNING` and its
process ID while the run is in progress, so a lost stdout does not lose the result. Run `launch-codex-specialist.ps1 -Preflight -Model {model}` first.

> **Why not the plugin `task` runtime / `codex-rescue` subagent for full-access specialist work?** That
> path hardcodes a `read-only`/`workspace-write` sandbox and routes through the app-server broker, which
> on Windows shells out to `codex-windows-sandbox-setup.exe` (often absent) and fails every command -
> yielding a false `CHANGES_REQUESTED` with no work done. `codex exec -s danger-full-access` via the
> Crucible launcher is the reliable full-access path. See the parent-side dispatch protocol in
> `docs/orchestrators/claude.md` ("Dispatching a Codex Specialist").

## Adapter Boundary

This file is the Codex adapter layer. `.crucible/sops/orchestrator.md` remains the canonical, platform-neutral SOP for all agent runtimes (Codex, Claude Code, Gemini CLI).

Boundary rules:

- Do not add Codex-specific tool semantics to `.crucible/sops/orchestrator.md`.
- Keep gates, failure taxonomy, and role workflow definitions in the SOP.
- Keep Codex execution mappings in this file only (for example `spawn_agent`, `multi_tool_use.parallel`, `update_plan`, `gh run view <id> --log`).
- If a rule applies to every runtime, update the SOP. If a rule only describes how Codex executes the SOP, update this file.

## Core Mandates (Codex-Specific)

1. **Zero-Implementation Policy**: Covered in `.crucible/docs/orchestrator.md`. Codex adds: never run `gemini`, `claude`, or another `agent` CLI process from inside Codex to create a specialist session - use Codex subagents exclusively.
2. **Delegation via Subagents**: Every specialist role is executed with `spawn_agent`.
3. **Context Isolation**: Spawn specialist subagents with `fork_context: false`. Pass only the generated specialist prompt or a short bootstrap prompt that tells the subagent which files to read.
4. **Parent-Owned Routing**: Subagents MUST NOT spawn successor agents. The parent session waits for completion, runs or verifies `crucible.ps1`, checks gates, asks the human for confirmation, and then spawns the next subagent.
5. **Human Gates Stay Blocking**: Research Gate, Operator Human Gate, circuit breakers, missing handoffs, and Crucible validation failures always stop the loop.
6. **Checkpoint Enforcement**: The parent session MUST verify required `### CHECKPOINT` markers in the specialist `task.md` before accepting a subagent's completion.
7. **Plan State Is Mandatory**: Parent session must keep `update_plan` current with a 4-6 step loop (`Research -> Spec -> Exec -> Validate -> Handoff`) and only one `in_progress` step.
8. **Parallelize Only Independent Work**: Use `multi_tool_use.parallel` for independent reads/searches and allow concurrent subagents only for non-overlapping, non-gated workstreams explicitly approved by the human.
9. **Retry Discipline**: Follow one retry per adjusted attempt, then alternate method, then stop and report; never loop identical failing calls.

## Codex Subagent Type Selection

Use Codex subagent types conservatively:

- `worker`: default for Groomer, Architect, Reviewer, and Operator because they may write files, run validation, or update handoffs.
- `explorer`: only for bounded read-only Researcher tasks where no files should be modified.
- `default`: acceptable fallback when the environment does not expose a more specific subagent type.

When using `worker`, the parent prompt must assign clear ownership and remind the subagent that it is not alone in the codebase and must not revert unrelated edits.

## Checkpoint Discipline

Use a pointer to the phase SOP in the dispatch payload. Follow [Step 5](../../sops/orchestrator.md#step-5---verify-specialist-output-and-track-budget) for parent verification.

## Bootstrap: Next Backlog Item

Spawn a Groomer with this payload, using the native type below:

```text
Groomer: Next Item. Target: codex. Read and follow .crucible/sops/grooming.md#bootstrap-no-task-id.
```

Follow [orchestrator Step 5](../../sops/orchestrator.md#step-5---verify-specialist-output-and-track-budget) after it returns.

## Continuation: Known Task ID

For an existing task, the parent runs:

```powershell
pwsh -ExecutionPolicy Bypass -File "{{crucible_root}}/powershell/crucible.ps1" -Init -TaskId {TASK_ID} -ProjectRoot "{project_root}" -Quiet
```

Then it reads:

- `.crucible/session/{TASK_ID}/{PHASE}/prompt.md`
- `.crucible/session/{TASK_ID}/{PHASE}/next_step.txt`
- `.crucible/session/{TASK_ID}/gate_pending.txt` if present

If no gate or circuit breaker is active, the parent spawns the next specialist subagent with:

```text
{Role}: {TASK_ID} - read and follow all instructions in .crucible/session/{TASK_ID}/{phase}/prompt.md

Follow the phase SOP linked by that prompt.
```

## Parent Session Responsibilities

The parent Codex session is responsible for:

- Keeping the visible task list for the orchestration loop.
- Maintaining `update_plan` state with one active step and explicit completion transitions.
- Spawning exactly one specialist subagent at a time unless the human explicitly authorizes parallel work.
- Waiting for specialist completion when on the critical path; if parallel specialists are running, continue non-overlapping parent checks/work.
- Reading the latest handoff for the task and validating that `crucible.ps1` produced the next session artifacts.
- Inspecting the completed specialist `task.md` for required checkpoints and unchecked required task-list items.
- Presenting the Step 3 status report (from `.crucible/sops/orchestrator.md`) before each specialist launch, including budget tracking, and waiting for explicit human confirmation (or, when `crucible.ps1 -Init` prints `[APPROVAL MODE] to-gate`, following "Approval mode" in that Step 3).
- Pulling CI diagnostics directly with `gh run view <id> --log` when CI status affects gates; do not ask humans to paste logs.
- Stopping on all gates, circuit breakers, missing artifacts, failed validation, or ambiguous task state.
- Logging or reporting enough detail for the human to understand the current task, role, and next action.

## Subagent Prompt Rules

Pass only the generated prompt pointer (or bootstrap SOP pointer), the target and ownership facts. The phase SOP owns workflow, checkpoints and session end.

## Parallelization Policy (Codex)

Use parallelism to reduce cycle time without weakening control:

- Use `multi_tool_use.parallel` for independent file reads, content searches, and metadata inspections.
- Do not parallelize dependent operations (for example, reading generated artifacts before `crucible.ps1` completes).
- Parallel specialist sessions are allowed only when all conditions are true:
  - Human explicitly approves parallel work.
  - Workstreams have disjoint ownership and no shared write paths.
  - Neither branch crosses a blocking gate before rejoin.
- Parent must define ownership boundaries in each parallel subagent prompt and integrate results before advancing to the next gated phase.

## Session Lifecycle Automation

Follow [Step 1](../../sops/orchestrator.md#step-1---initialize-the-step), then Step 5 and Step 6 to verify Crucible output and next phase artifacts. Follow [Session End](../../sops/orchestrator.md#session-end) when the loop ends.

## Gate and Failure Protocols

Follow the [Gate Protocol](../../sops/orchestrator.md#gate-protocol), [Failure Protocol](../../sops/orchestrator.md#failure-protocol), and [Session End](../../sops/orchestrator.md#session-end).


## Status

**Status**: ACTIVE
**Owner**: Codex CLI Agent
