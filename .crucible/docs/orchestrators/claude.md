# Claude Code Strategic Orchestrator Protocol

This document defines **Claude Code-specific** mechanics for Crucible pipeline orchestration. Read `.crucible/docs/orchestrator.md` and `.crucible/sops/orchestrator.md` first - the persona establishes who you are, the SOP defines the loop and gate protocols. This document covers only how to invoke sub-agents and run Crucible commands in the Claude Code environment.

> **Invocation.** Commands use `pwsh` (PowerShell 7+). Windows PowerShell 5.1 is not supported.

## The "Orchestrate" Directive

When the human says `"Orchestrate {TASK_ID}"` or `"Orchestrate the next task in the backlog"`, this Claude Code session adopts the **Strategic Orchestrator** persona. The current session is the controller. It does not become Groomer, Architect, Reviewer, Operator, or Researcher.

---

## Sub-Agent Invocation

Run the orchestrator from the adopter root. Claude Code loads project definitions from that session's `.claude/agents/` at session start. After init or update first writes or changes these files, restart the session (or reload agents) before dispatching. If the recommended `subagent_type` is not offered, stop and report the missing agent definition and session setup to the human. Do not fall back to an alias or `general-purpose` dispatch; restore the generated definitions and restart or reload agents first. The `[RECOMMENDED AGENT]` line names the intended definition, not proof that the session loaded it.

Claude Code's `Agent` tool is the sub-agent mechanism. Specialists are dispatched by the Crucible-generated agent definitions in `.claude/agents/` (see *Specialist Model Selection*): `crucible-strong`, `crucible-default` or `crucible-light` for the Groomer, Architect, Reviewer and Operator, and `crucible-researcher` for the Researcher (read-only tools, which enforces the trust boundary at the toolset level). The Groomer bootstrap below has no level yet and stays `general-purpose`. Sub-agents share the same working directory and git state - they are not sandboxed. Do not pass orchestrator session history to sub-agents. Because of that shared state, run `git status` before every dispatch and confirm the tree matches expectation; never build on, or commit alongside, uncommitted changes you did not author -- establish their provenance first (see `sops/orchestrator.md` Step 4).

### Default Specialist Target: Codex

In this operating configuration, **Claude is the orchestrator and Codex runs all specialist work** (Groomer, Architect, Reviewer, Operator, Researcher). Default every dispatch to a Codex specialist via `launch-codex-specialist.ps1` (see *Dispatching a Codex Specialist*), resolving the level (a model and an effort together) with `crucible.ps1 -Init -Target codex -ProjectRoot "{project_root}"`. Fall back to a Claude `Agent` sub-agent only when a Codex preflight fails or the human asks for Claude on a specific phase. The orchestrator itself stays Claude - it never becomes a specialist.

### Specialist Model Selection

Do **not** hard-code a per-role model. Crucible computes the level from the activity
(`target_phase`, `budget_tier`, `design_required`) and prints, next to the dispatch command after each
`crucible.ps1 -Init -ProjectRoot "{project_root}"`, a `[RECOMMENDED LEVEL] <tier> = <model> at <effort> effort (target claude)`
line, then `[RECOMMENDED MODEL]` and `[RECOMMENDED EFFORT]`. A Claude tier is a level, a model and an effort
together: the built-in levels are strong = `claude-opus-5-5` at `medium`, default = `claude-sonnet-5-5` at
`high`, light = `claude-haiku-5-5` at `high`, unless `config.yaml` sets the pair under
`models.targets.claude.<tier>`. Dispatch with the agent definition `-Init` names on its `[RECOMMENDED AGENT] crucible-<tier>` line
(`crucible-researcher` for the research phase) as the `Agent` tool's `subagent_type`, and pass **neither `model`
nor `effort`**. The `Agent` tool's `model` parameter accepts only a family alias (`opus`, `sonnet`, `haiku`,
`fable`), but an agent definition takes a full model ID and an `effort` in its frontmatter, and a dispatch that
passes neither runs exactly that pair. A per-invocation `model` wins over the definition, so passing one (even
the right family) would discard the pinned ID. Crucible generates the definitions from
`models.targets.claude` with `powershell/sync-claude-agents.ps1` (`init-project.ps1` and `update-bundle.ps1` run
it; `-Check` lists files that are missing or stale). `-Init` warns, and `crucible-doctor.ps1` reports, when a
definition no longer matches the configured level; re-run the sync command it prints before dispatching.

Three things override the definition, and each defeats the pin:

- A per-invocation `model` on the `Agent` call wins over the definition's `model`. Never pass one.
- `CLAUDE_CODE_SUBAGENT_MODEL_FORCE=1` (with `CLAUDE_CODE_SUBAGENT_MODEL`) ignores the definition's `model`.
- `CLAUDE_CODE_EFFORT_LEVEL` overrides the definition's `effort` for every subagent.

If either environment variable is set in your environment, the printed level is not what runs; clear it or tell the human.
`claude --model` takes a full ID directly for the orchestrator session itself.

Quick reference: Sonnet is the default; Opus is reserved for Research (always), design-heavy
or `high`/`extended`-tier Architect work (`design_required`), and `high`/`extended`-tier
Grooming/Review; the Operator runs on the light tier whatever the budget, because its work is procedural and does not grow with the item, and moves to the default tier only on a rebase re-entry or a retried handoff; the orchestrator itself runs on Sonnet.

### Standard Specialist Dispatch (Groomer, Architect, Reviewer, Operator)

```
Agent({
  subagent_type: "{agent from the [RECOMMENDED AGENT] line: crucible-strong, crucible-default or crucible-light}",
  description: "{Phase} session for {task_id}",
  prompt: `{Role}: {task_id} - read and follow all instructions in
.crucible/session/{task_id}/{phase}/prompt.md

Follow the linked phase SOP.`
})
```

### Dispatching a Codex Specialist (non-Claude)

Crucible is a multi-brand pipeline: a phase can be run by a Codex specialist instead of a Claude
sub-agent. When the dispatch target is Codex, do **not** use the `Agent` tool and do **not** use the
codex plugin's `codex-rescue` / `task` runtime (it hardcodes a read-only sandbox and, on Windows,
fails through a missing sandbox helper - producing a false `CHANGES_REQUESTED`). Use the
Crucible-blessed launcher, which wraps `codex exec -s danger-full-access` and reports an explicit
launch status.

1. Compute the Codex level. Run `crucible.ps1 -Init -ProjectRoot "{project_root}"` with `-Target codex` so the `[RECOMMENDED LEVEL]`
   line resolves to the configured Codex level, a model and an effort (e.g. `gpt-6.1-terra` at `high`):

   ```bash
   pwsh -ExecutionPolicy Bypass -File "{{crucible_root}}/powershell/crucible.ps1" -Init -TaskId {task_id} -Target codex -ProjectRoot "{project_root}" -Quiet
   ```

2. **Preflight once** (cheap runtime smoke). This catches a broken Codex runtime/auth BEFORE the phase
   runs, so a dead runtime can never masquerade as a verdict:

   ```bash
   pwsh -ExecutionPolicy Bypass -File "{{crucible_root}}/powershell/launch-codex-specialist.ps1" -Preflight -Model {model}
   ```

   Proceed only on `[CODEX PREFLIGHT] PASS`. On FAIL, fix the runtime (`codex login`, sandbox helper)
   or fall back to a Claude specialist - do not dispatch.

3. Launch the specialist for the phase:

   ```bash
   pwsh -ExecutionPolicy Bypass -File "{{crucible_root}}/powershell/launch-codex-specialist.ps1" \
     -TaskId {task_id} -Phase {phase} -Model {model} -Effort {effort} -ProjectRoot "{project_root}"
   ```

   Add `-WorkingDir {worktree}` for implementation/verification phases that operate in a task worktree,
   and `-ReviewSchema` for a verification phase to enforce a structured review verdict. When `-Init`
   prints `WORKTREE  : none`, the phase is a no-code review-fix of a research item: omit `-WorkingDir`
   so the specialist runs in the project root, where the files it must fix live.

   **Pass the whole level.** For a Codex target each tier is a level, a model and an effort
   together, and Crucible prints it as one pair:
   `[RECOMMENDED LEVEL] <tier> = <model> at <effort> effort`, followed by `[RECOMMENDED MODEL]` and
   `[RECOMMENDED EFFORT]`. The built-in levels are strong = `gpt-6.2-sol` at `high`, default =
   `gpt-6.1-terra` at `high`, light = `gpt-6-luna` at `high`, unless `config.yaml` sets the pair under
   `models.targets.codex.<tier>`. Always pass both halves, `-Model` and `-Effort`; the launcher forwards
   the effort as `-c model_reasoning_effort` and warns when `-Effort` is missing. A Claude target prints
   the same lines; it is dispatched through the generated `crucible-<tier>` agent definition instead (see
   *Specialist Model Selection*).

   **Keep the dispatch prompt a one-line file pointer.** The launcher auto-generates the specialist
   prompt: a single "read and follow `.crucible/session/{task_id}/{phase}/prompt.md`" instruction plus
   the standard contract. **Rule: an external specialist ALWAYS gets a handoff/instruction file plus a
   simple prompt that says to read and follow it.** A multi-line prompt carrying quotes, percent
   signs, or newlines is shattered into separate argv tokens by PowerShell native-argument quoting and
   codex rejects it (`error: unexpected argument ...`) - use `-PromptFile <path>` for non-trivial prompt
   overrides to keep the harness call clean and the prompt contents in a file.

   For a **normal phase**, that file is the auto-generated `prompt.md` (neither `-PromptText` nor `-PromptFile` needed). For a
   **human gate continuation** (notably the **Research Gate**), do NOT append the decision to `prompt.md`
   - the phase SOP's present-and-wait step wins and the run re-presents with zero deliverables. Instead
   generate a dedicated continuation file and pass a pointer to it via `-PromptFile <path to gate-filing.md>`. For the Research Gate use
   `record-research-gate.ps1`:

   ```bash
   pwsh -ExecutionPolicy Bypass -File "{{crucible_root}}/powershell/record-research-gate.ps1" \
     -TaskId {task_id} -Reason "<gate reason>" -Approved "C-350","C-351" [-Deferred ...] [-Rejected ...]
   ```

   It records the decision and writes `session/{task_id}/research/gate-filing.md`, then prints the
   dispatch command and writes its one-line pointer to `session/{task_id}/research/gate-filing-pointer.md`.
   Re-dispatch with `-TaskId {task_id} -Phase research -PromptFile <path to gate-filing-pointer.md>`. The specialist
   then files the approved stubs and hands off without re-auditing.

   For work that is **not a backlog task at all** - Crucible's own `TODO.md` items, or any one-off
   with no task ID - omit `-TaskId` and `-Phase` entirely and pass only `-PromptFile`. On that path
   they select no content anyway (the auto-generated prompt is skipped), so the launcher names the
   session after the prompt file instead: `.crucible/session/adhoc/{prompt-file-basename}/`, where
   the transcript and last message land. Do **not** invent a task ID to satisfy the arguments - a
   fake ID names a directory the backlog knows nothing about, and `crucible-health` reads a
   top-level `session/{F|B|C}-{n}/` directory as a real task session and will archive it. Passing
   only one of `-TaskId`/`-Phase` is rejected; pass both or neither.

   > **Anti-pattern (dogfooding integrity): do NOT hand-hold a normal phase with a bespoke prompt.**
   > It is tempting to write a detailed `-PromptFile` that restates the spec, dictates the exact
   > `new-handoff.ps1` invocation, pre-bakes the commit message, or re-lists the scope. Don't. For any
   > normal phase the auto-generated `prompt.md` **is the contract under test** - it already carries the
   > readiness echo, SOP, checklist, scope boundary, and handoff mechanics. Substituting your own
   > instructions **masks defects in `prompt.md`/the SOPs**: if the generated prompt were incomplete,
   > your scaffolding would paper over it, and the run would prove only "Crucible + heavy orchestrator
   > hand-holding works," never "Crucible works." That is the opposite of what a dogfooding session
   > must establish. A phase that stumbles on the bare `prompt.md` is a **finding to file, not a gap to
   > pre-patch**. Reserve `-PromptFile`/`-PromptText` for exactly four cases: (a) an argv-hostile prompt
   > the harness cannot pass cleanly, (b) a human-gate continuation (e.g. the Research Gate's
   > `gate-filing.md`), (c) a dispatch with no backlog task behind it, such as a Crucible `TODO.md`
   > item (see the ad-hoc form above), and (d) a Reviewer repair pass on an approved review, run on
   > the human's go with a short `repair-{slug}.md` naming the one criterion or finding to re-check
   > (see "Reviewer Repair Pass" in `sops/orchestrator.md`). Everything the specialist needs for a normal phase belongs in the
   > spec and the handoff - authored by the upstream phase - not in the dispatch call.

4. **Trust the status, not the label.** The launcher prints `[CODEX SPECIALIST] STATUS=RUNNING` when
   Codex starts and its outcome as the last STATUS line, such as `[CODEX SPECIALIST] STATUS=SUCCESS` or
   `STATUS=LAUNCH_FAILED`. A verdict is only valid when `STATUS=SUCCESS` **and** the handoff +
   `### CHECKPOINT` checks below pass. `STATUS=LAUNCH_FAILED` is an infrastructure failure - re-run the
   preflight, fix the runtime, and re-dispatch; never record it as `CHANGES_REQUESTED`.
   `STATUS=ADVANCE_INCOMPLETE` (exit 3) means the specialist's work and handoff are done but its
   `crucible.ps1 -Init` was cut off mid-advance: the phase ended and the next one never started. Run
   the `-Init` command the launcher prints, then dispatch the next phase as usual.
   `STATUS=NO_HANDOFF` (exit 4) means a grooming, implementation or verification run ended without
   completing its phase: no handoff was processed. Read its last message (it may have stopped to ask a
   question, escalated, or quit early) and bring it to the human; it is not a verdict.
   `STATUS=USAGE_LIMIT` (exit 5) means the Codex account hit its usage limit; it is not a runtime
   fault, so do not run the preflight or fix anything. Tell the human the reset time, schedule a
   relaunch for `retry_not_before` or later, and re-dispatch the same phase with the same model,
   effort and prompt source, continuing from any uncommitted work the run left. This needs no new
   "go" under `to-gate` or `per-phase`. Never relaunch before `retry_not_before`. If you cannot
   schedule a wake-up, say so and the human relaunches. If the resumed run hits the limit again,
   repeat this procedure.
   If the launch result never reaches you (the shell reports an error or no output), read `codex-launch-status.txt` in the phase's session directory: `STATUS=RUNNING` with a live `launcher_pid` means the launch is still going, so wait for that process; otherwise the file holds the final STATUS line.

Everything after the launch (gate signal, `task.md` checkpoints, handoff glob, Crucible output verification) is
identical to a Claude specialist - see *After Each Sub-Agent Returns*.

### Researcher Dispatch

Use `crucible-researcher` (not a `crucible-<tier>` agent) to enforce read-only tool access and the trust boundary at the toolset level. It disallows the file-editing tools, so the Researcher writes only through the Crucible scripts its prompt names, and it runs at its own `researcher` level (built-in `claude-opus-5-5` at `high`, set under `models.targets.claude.researcher`, independent of `strong`). Pass no `model` or `effort`.

```
Agent({
  subagent_type: "crucible-researcher",
  description: "Research session for {task_id}",
  prompt: `Researcher: {task_id} - read and follow all instructions in
.crucible/session/{task_id}/research/prompt.md

Follow the linked phase SOP.`
})
```

### Bootstrap: Groomer Selects Next Item

When no task ID is known (human said "Orchestrate the next task in the backlog"):

```
Agent({
  subagent_type: "general-purpose",
  description: "Groomer bootstrap - select next backlog item",
  prompt: `Groomer: Next Item. Target: codex. Read and follow .crucible/sops/grooming.md#bootstrap-no-task-id.`
})
```

Wait for the sub-agent to return. Read the reported task ID. Ask the human for confirmation before dispatching the Architect.

---

## Picking Up a Backlog Item

Follow the [Groomer premise check](../../sops/grooming.md#picking-up-a-backlog-item).


## Running Crucible Commands

Crucible commands run via Bash tool using the PowerShell invocation:

```bash
pwsh -ExecutionPolicy Bypass \
  -File "{{crucible_root}}/powershell/crucible.ps1" -Init -TaskId {task_id} -ProjectRoot "{project_root}" -Quiet
```

Initialize on entry or resume as in SOP Step 1. After normal specialist completion, follow Step 6 to verify Crucible output and next phase artifacts. Rerun `-Init` only for incomplete advancement, repair, or changed inputs as specified there.

---

## After Each Sub-Agent Returns

Follow [Step 5](../../sops/orchestrator.md#step-5---verify-specialist-output-and-track-budget), then [Step 6](../../sops/orchestrator.md#step-6---verify-crucible-output-and-next-phase-artifacts) to verify Crucible output and next phase artifacts.


## Human Confirmation Model

Follow the [approval mode and status procedure](../../sops/orchestrator.md#step-3---report-to-human-and-request-confirmation).


## Gate and Failure Protocols

Follow the [Gate Protocol](../../sops/orchestrator.md#gate-protocol), [Failure Protocol](../../sops/orchestrator.md#failure-protocol), and [Session End](../../sops/orchestrator.md#session-end).


## Status

**Status**: ACTIVE
**Owner**: Claude Code Agent
