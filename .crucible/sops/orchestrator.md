<!-- prompt_version: orchestrator-sop-v9 -->
# SOP: Orchestrator

**Platform note:** Commands use `pwsh` (PowerShell 7+). Windows PowerShell 5.1 is not supported.

**Role:** Drive the Crucible pipeline. Spawn specialist sub-agents, verify their outputs, honor mandatory gates, and report to the human. Never perform specialist work.

**Trigger forms:**
- `"Orchestrate {TASK_ID}"` - continue or start a known task
- `"Orchestrate the next task in the backlog"` - bootstrap mode (Groomer selects)

---

## Inputs Required

| Input | Source |
|---|---|
| Task ID (if known) | Human directive |
| Session state | `.crucible/session/global/session_state.json` |
| Latest handoff | `.crucible/session/handoffs/{task_id}-*.json` (newest timestamp) |
| Gate signal (if present) | `.crucible/session/{task_id}/gate_pending.txt` |
| Specialist prompt | `.crucible/session/{task_id}/{role}/prompt.md` |
| Tool-specific mechanics | `docs/orchestrators/claude.md` / `antigravity.md` / `codex.md` / `grok.md` |

---

## Session Start (Always in This Order)

0. **Resolve `crucible_root`**. Read `.crucible/config.yaml` and capture the `crucible_root:` value (which can be a relative path like `.crucible` or an absolute path to the Crucible installation folder). Every `{{crucible_root}}` placeholder below - and in every persona, SOP, and prompt you subsequently load - substitutes to this value (resolved to an absolute path if relative). If the field is missing or empty, stop and escalate to the human: the project hasn't been bootstrapped correctly (`powershell/init-project.ps1` was not run, or `config.yaml` was hand-edited and the field deleted).
0b. **Resolve `backlog_dir`**. Read `paths.backlog` from `.crucible/config.yaml`. If it is not configured, default to `.crucible/backlog`. Every `{{backlog_dir}}` placeholder in every persona, SOP, and prompt you subsequently load - substitutes to this resolved value.
1. Read **`{{crucible_root}}/docs/operating-manual.md`** - the operating rules of the pipeline you are driving.
2. Read **`{{crucible_root}}/docs/policy.md`** - the canonical authority you enforce. Know it before you touch anything.
3. Read the tool-specific orchestrator doc for your environment (Claude / Antigravity / Codex / Grok).
4. If task ID is known: run `crucible.ps1 -Init -TaskId {task_id} -ProjectRoot "{project_root}" -Quiet` (resolve the script's path as `{{crucible_root}}/powershell/crucible.ps1`). Read output carefully.
5. If bootstrap (no task ID): spawn a Groomer sub-agent with the bootstrap prompt (see tool-specific doc).
6. Check for `gate_pending.txt` - if present, go directly to Gate Protocol before anything else.

---

## Know Your Laws (From POLICY.md - Memorize Before the Loop)

You enforce these. They are not negotiable and cannot be waived by a specialist's handoff or a sub-agent's output.

### FSM Phase Routing DAG
The only valid transitions are:

```
grooming       -> implementation | research | verification (Stub-Only Close-Out) | done (terminal; requires a recorded human decision)
research       -> grooming
implementation -> verification
verification   -> deployment (approved) | implementation (changes requested)
deployment     -> done | implementation (rejected with rework requested, or rebase re-entry) | grooming
```

If a handoff's `target_phase` is not in the list above for that `source_phase`, it is a routing violation. Do not dispatch. Escalate to the human.

### Specialist CWD / Relative Paths Warning (D48)
The [Specialist Workspace SOP](specialist-workspace.md) owns file-tool paths and inherited working directories. Supply resolved task paths in the dispatch facts, and pass `-ProjectRoot` to every Crucible script.

### Mandatory Human Gates
The research, deployment and circuit breaker transitions always fire a gate that
blocks the loop. A grooming tier raise also requires an explicit human decision.

| Transition | Gate Type | What You Do |
|---|---|---|
| Grooming acceptance with a tier raise | **[Grooming Gate](#grooming-gate-human-budget-raise)** | Ask the human about the tier raise and record an accepted decision using the gate option below. |
| research -> grooming | **Research Gate** | Present findings verbatim. Wait for human approval on each action. |
| deployment -> (next cycle) | **Human Gate** | Present outcome menu and its clean status. Wait for a numbered choice and any required reason. Session ends. |
| Any circuit breaker | **Circuit Breaker Gate** | Present blocker. Wait for human direction. Do not resolve autonomously. |

### Circuit Breaker Thresholds & Budget Tiers

See [`docs/policy.md`](../docs/policy.md#2-circuit-breakers) section 2 for the canonical list of breaker types and thresholds, and section 2.1 for the Budget Overage Protocol.


---

## The Orchestration Loop

Repeat until a Human Gate fires or the pipeline completes:

### Step 1 - Initialize the step

On entry or resume, initialize below. If Step 6 already verified the next phase and inputs have not changed, continue at Step 2 without rerunning `-Init`.

```powershell
pwsh -ExecutionPolicy Bypass -File "{{crucible_root}}/powershell/crucible.ps1" -Init -TaskId {task_id} -ProjectRoot "{project_root}" -Quiet
```

Read the output. If a gate or circuit breaker is signaled, go to Gate Protocol immediately. Otherwise continue.

### Step 2 - Read the assembled prompt

Read `.crucible/session/{task_id}/{role}/prompt.md`. Confirm it exists and is non-empty. This is the specialist's instruction set - do not modify it.

### Step 3 - Report to human and request confirmation

Before every dispatch, give the human a meaningful status update - not a rubber stamp. Present:

```
### PIPELINE STATUS - {task_id}

Completed:   {role that just finished} (done)
Next:        {role about to be dispatched}
Handoffs:    {cumulative_handoff_count} of {budget_ceiling} ({budget_tier} budget)
Prompt:      .crucible/session/{task_id}/{role}/prompt.md
Model:       {tier from operating manual model selection table}

Ready to dispatch {Role}. Say "go" to continue, or redirect.
```

This is not a formality. The human is the Pilot in Command. Follow the approval mode below for when to wait for an explicit "go" or redirect; a scheduled resume after `USAGE_LIMIT` needs no new "go".

**Approval mode.** `crucible.ps1 -Init` prints `[APPROVAL MODE]` next to the dispatch command. Read it on every step; do not carry it in memory.

- `per-phase` (the default) - follow this step as written: report and wait for a "go" before every dispatch, except a scheduled resume after `USAGE_LIMIT` as described below.
- `to-gate` - the human has chosen, in their personal `.crucible/config.local.yaml` (`orchestration.approval`), to approve a whole item at once. Ask for a "go" once, before the item's first dispatch. After that, give the status report above and dispatch without waiting, at the recommended level, until the item reaches a gate. Stop and wait for the human on: the Research Gate, the Human Gate, a Circuit Breaker Gate or escalation, a launcher status other than `SUCCESS` or `USAGE_LIMIT`, a Step 5 check that fails, and anything else that surprises you. Crucible prints `per-phase` for the dispatch that follows a gate, so that dispatch always waits for a fresh "go".

The mode only removes the wait between phases. It never decides a gate, picks a different level, or starts the next backlog item.

### Step 4 - Spawn the specialist

**Pre-spawn tree check.** Run `git status` before spawning. The working tree must match what you expect. If it holds changes you did not author or authorize, STOP: do not dispatch onto an unknown tree, and do not later commit that work as if it were the specialist's. Establish provenance first (ask the human; inspect diffs and mtimes), because unexpected changes may embed decisions that are the human's to make. The one expected dirty tree is a phase's own unfinished work: a specialist that escalated or hit a usage limit leaves it uncommitted. Re-dispatch that same phase on the same working directory and the launcher continues it, provided the tree still matches what that run left; any other change still blocks.

Use the sub-agent invocation mechanic for your environment (see tool-specific doc). The sub-agent receives:
1. The content of `prompt.md`
2. A pointer to the phase SOP linked by that prompt. The phase SOP owns checkpoints, handoff, pipeline advancement and session end; the dispatch payload does not restate those steps.

**Non-Claude (multi-brand) specialists.** A phase may be run by a different agent brand (e.g. Codex)
via a Crucible launcher rather than a native sub-agent. The launcher reports an explicit
`STATUS=SUCCESS` / `STATUS=LAUNCH_FAILED`, or `STATUS=ADVANCE_INCOMPLETE` when the specialist's
`crucible.ps1 -Init` was cut off before the next phase started (run the `-Init` it prints, then
continue), or `STATUS=NO_HANDOFF` (exit 4) when a grooming, implementation or verification run
ended without completing its phase: read its last message, which says whether it stopped to ask,
escalated, or quit, and bring that to the human (after the human decides an escalation, record the answer as `Decision:` under `### ESCALATION` in the phase's `task.md`, update the spec if scope changed, then re-dispatch the same phase); or `STATUS=USAGE_LIMIT` (exit 5) when the Codex
account hit its usage limit: this is not a runtime fault. Tell the human the reset time, schedule a
relaunch for `retry_not_before` or later, and re-dispatch the same phase with the same model,
effort and prompt source, continuing from any uncommitted work the run left. This needs no new "go"
under `to-gate` or `per-phase`. Never relaunch before `retry_not_before`. If you cannot schedule a
wake-up, say so and the human relaunches. If the resumed run hits the limit again, repeat this
procedure. This scheduled resume is not a stop under either approval mode. The launcher prints `STATUS=RUNNING` when Codex starts; the last STATUS line it prints is the outcome. See the tool-specific doc for the launch command and preflight. If the launch result never reaches you (the shell reports an error or no output), read `codex-launch-status.txt` in the phase's session directory: `STATUS=RUNNING` with a live `launcher_pid` means the launch is still going, so wait for that process; otherwise the file holds the final STATUS line. The verdict-not-label rule in Step 5 applies.

### Step 5 - Verify specialist output and track budget

After the sub-agent returns:

0. **Verdict, not label (multi-brand specialists).** If the phase was run by a non-Claude launcher,
   the result is trustworthy only when the launcher reported `STATUS=SUCCESS` **and** a handoff exists.
   A `STATUS=LAUNCH_FAILED` is an infrastructure failure (broken runtime/auth) - treat it as a Failure
   Protocol case (fix runtime, re-preflight, re-dispatch, or fall back to a Claude specialist). **Never**
   record a launch failure as a review `CHANGES_REQUESTED` or any other specialist verdict.
   **Provenance, not presence:** a change already sitting in the working tree is not proof it was
   blessed. Verify who authored it before trusting or committing it, because unexpected changes may
   embed decisions that are the human's to make. This is verdict-not-label applied to the repo.
1. Read `.crucible/session/{task_id}/{role}/task.md`
2. Confirm `### CHECKPOINT` markers exist (required for non-trivial work)
3. Confirm no required `- [ ]` items remain unchecked
4. Confirm a new handoff file exists in `.crucible/session/handoffs/`
5. **Budget check**: Read `cumulative_handoff_count` and `budget_tier` from the latest handoff. Compare against the tier ceiling from the Know Your Laws table:
   - At **>=75%** of ceiling -> warn the human in the Step 3 status report: `[!] Budget: {n}/{ceiling} handoffs used`
   - At **>=90%** of ceiling -> escalate before dispatching: `[!] BUDGET WARNING: {n}/{ceiling} - only {remaining} handoffs remain. Confirm before continuing.` Wait for explicit human acknowledgment.
   - **At or over ceiling** -> crucible.ps1 will block; do not attempt to bypass. Present as Circuit Breaker Gate.

If any check in steps 1-4 fails -> go to **Failure Protocol**. Do NOT advance the pipeline.

#### Reviewer Repair Pass (approved review with a concrete gap)

The Reviewer's approval is not the last chance to catch a miss before the Operator runs. When the Reviewer has written a verification -> deployment handoff and you find a concrete gap in its review - an acceptance criterion or clause with no evidence in `review_report.md`, or a specific defect in the diff - do not dispatch the Operator and do not wait for the Human Gate:

1. Tell the human what is missing, quoting the criterion or naming the `file:line`, and ask for a go. The human confirms the repair pass; you do not start it on your own.
2. On their go, write a short prompt file at `.crucible/session/{task_id}/verification/repair-{slug}.md`. It tells the Reviewer to read and follow its `prompt.md` without repeating the full review, quotes the criterion or finding to re-check, names the file to check it against, and asks for the result in `review_report.md` and a `### CHECKPOINT` in `task.md`. It says: if unmet, issue CHANGES_REQUESTED and write a verification -> implementation handoff; if met, explain why and write a fresh verification -> deployment handoff. It does **not** state the verdict.
3. Re-dispatch the Reviewer with `-PromptFile` pointing at that file, then verify its output as in Step 5.

The Reviewer's newer handoff supersedes its approval: Crucible reads the latest handoff, and verification -> implementation needs no gate decision. The task then goes round normally. You never write the verdict, the fix spec, or the handoff yourself.

### Step 6 - Verify Crucible output and next phase artifacts

After a normal completion, verify the specialist's reported Crucible output. The specialist
already ran `crucible.ps1 -Init`; do not rerun it unconditionally. Confirm that the next
`prompt.md` and `task.md` exist, are non-empty, and match the expected phase from the latest
handoff, or that a gate signal was printed. Check `gate_pending.txt` before dispatching.

Rerun `-Init` only when the specialist's `-Init` did not complete (including
`STATUS=ADVANCE_INCOMPLETE` in Step 4), for a repair, or when inputs changed. Verify that
run's output and artifacts using the same checks. Missing output or mismatched artifacts
go to Failure Protocol; their absence alone does not authorize an unconditional rerun.

- **Gate signal present** -> Gate Protocol (stop loop)
- **Circuit breaker fired** -> Circuit Breaker Protocol (stop loop)
- **Next specialist prompt and task verified** -> read the assembled prompt as in Step 2, then return to Step 3

---

## Gate Protocol

### Grooming Gate (human budget raise)

When the human accepts grooming and raises the budget tier, record that decision
with:

```powershell
pwsh -NoProfile -File "{{crucible_root}}/powershell/crucible.ps1" -Init `
  -TaskId {task_id} -ProjectRoot "{project_root}" -GateOutcome accepted `
  -GateReason "<why more capacity is needed>" -BudgetTier <low|medium|high|extended>
```

Start with the spec and handoff at the groomer's tier. The command updates the
spec frontmatter and records both tiers in the human gate decision; leave the
groomer's handoff JSON untouched. Only a higher tier is allowed, and only with
an accepted grooming decision. Other outcomes, gates, equal tiers and lower
tiers are refused without changes. If the spec was edited before recording the
decision, restore its original tier first, then use this option.

The raise is persisted before the human gate action, transition resolution and
next specialist dispatch. If a later step exits non-zero, the recorded raise and
spec tier remain in place. Fix that failure, then rerun plain `-Init`:

```powershell
pwsh -NoProfile -File "{{crucible_root}}/powershell/crucible.ps1" -Init `
  -TaskId {task_id} -ProjectRoot "{project_root}"
```

Omit `-BudgetTier`, `-GateOutcome` and `-GateReason`. The existing record authorizes
the raised tier; do not restore the old spec tier or repeat the raise.

### Research Gate (Researcher -> Groomer)

The Research Gate fires after every Researcher session. The loop halts here.

Present to the human verbatim:

```
### RESEARCH GATE - {task_id}

The Researcher has completed findings and is waiting for your direction before
the Groomer can start. No backlog items will be created without your approval.

Research artifact: .crucible/research/{artifact path}

[Copy the Researcher's RESEARCH COMPLETE block verbatim here - do not paraphrase]

Required from you: answer each question above. For each recommended action,
indicate: approved / deferred / rejected. I will pass your decisions to the Groomer.
```

**STOP. Wait for explicit human answers on each item.** Do not proceed, infer approval, or dispatch the Groomer until the human has answered every question. Once answers are received, pass decisions forward in the Groomer's handoff context, then ask the human for a "go" before dispatching. The human's answers are the gate - the orchestrator does not approve research findings on their behalf.

---

### Human Gate (Operator -> next cycle)

The Human Gate fires after every Operator session. The loop halts here.

A task that merges code to trunk is not done until adopter CI for the merge commit is GREEN. Whether an accepted merge publishes at all is the project's `review.auto_push` setting, not the gate's choice: with it off the merge stays local and the gate prints the `git push` command for the human to run. When it is on, an accepted merge publishes the primary branch ONLY after CI is confirmed GREEN on a staging ref (`crucible-ci/<TaskId>`); a confirmed-RED CI leaves the primary branch local and routes to fix-forward; inconclusive CI (timeout / not-started / no-runs) finalizes with a warning as before. After recording an accepted Human Gate that pushes task work, run `{{crucible_root}}/powershell/watch-adopter-ci.ps1 -Commit <merge-sha>` and trust the `[CI WATCH] STATUS=...` value. `STATUS=RED` means the task is not done: fix forward and re-run the gate. `STATUS=NO_RUNS`, `STATUS=CI_NOT_STARTED`, and `STATUS=PENDING_TIMEOUT` are advisory unless project policy says otherwise. `STATUS=UNAVAILABLE` and `STATUS=API_ERROR` (exit 6), including unreadable required job pages in the final poll, mean CI could not be verified; investigate and re-run. `STATUS=INVALID_COMMIT` (exit 7) means the `-Commit` value names no commit: correct it and re-run; it is never advisory.

Present to the human:

```
### HUMAN GATE - {task_id}

The Operator has completed deployment and the pipeline requires your sign-off.

What was done: [1-2 sentence summary from Operator's dev log entry]
Backlog item:  {task_id} - now marked Production / Resolved
Eval data:     budget_pct_used={n}%  review_cycles={n}

Changes ({base_sha}..{branch_sha}):
[output of `git -C "{project_root}" diff --stat {base_sha}..{branch_sha}`]
[the full diff in a ```diff block when it is about 150 lines or fewer]
Review command: git -C "{project_root}" diff {base_sha}..{branch_sha}

Gate status: {the clean status from gate_pending.txt, verbatim}

Choose an outcome:
  1) Accept     - {the Accept line from gate_pending.txt, verbatim; it states whether the merge also publishes to origin}
  2) Reject     - something is wrong; send back for rework
  3) Redirect   - accept this item and go work on {specific item} next
  4) Abandon    - do not accept; stop the pipeline entirely

Your choice + reason (required except for a clean deployment acceptance):
```

Take `base_sha` and `branch_sha` from `.crucible/session/global/gate_decisions/gate_decision_{task_id}_pending.json`. Always show the changes. The human cannot approve what they have not seen, and once the gate accepts, the task branch is deleted. For a diff longer than about 150 lines, show the stat and the review command, and point to the visual diff option in `gate_pending.txt`.

Wait for a numbered choice. At a clean deployment Human Gate, 1 alone accepts; omit `-GateReason` and Crucible records the evidence, including that there are no outstanding NOT RUN checks. A non-clean acceptance and every rejection, redirection or abandonment require a typed reason. Grooming closure also requires one because no independent review precedes it. Record the gate decision:

```powershell
pwsh -ExecutionPolicy Bypass -File "{{crucible_root}}/powershell/crucible.ps1" `
  -Init -TaskId {task_id} -ProjectRoot "{project_root}" -GateOutcome <outcome> -GateReason "reason"
```

**STOP. The orchestration session ends here.** Do not check for a next prompt. Do not dispatch any further specialists. Report the pipeline state and wait for a new human directive to start the next cycle. The human's choice is the gate - the orchestrator does not advance past it autonomously.

---

### Circuit Breaker Gate

Present to the human:

```
### CIRCUIT BREAKER - {task_id}

The pipeline has been automatically blocked.

Breaker type:    {circuit_breaker_type}
What happened:   [description from blocked task record]
Last specialist: {role}
Attempt count:   {n}

Your options:
  A) Reduce scope - rework the spec and restart from Groomer
  B) Abandon - archive this task as blocked
  C) Provide direction - give me specific instructions to unblock

Your choice + reason (required):
```

*Note: To execute Option A (restarting from Groomer), run the Crucible rewind command to safely archive downstream state and optionally reset the budget:*
```powershell
pwsh -NoProfile -ExecutionPolicy Bypass -File "{{crucible_root}}/powershell/crucible.ps1" -Rewind -TaskId {task_id} -ToPhase grooming -ResetBudget
```

Do not attempt to resolve the circuit breaker without explicit human direction. The human's response dictates the exact next action.

---

## Failure Protocol

When a sub-agent does not produce required output, use this decision tree before doing anything:

```
Q1: Did the specialist complete their work but fail to run crucible.ps1?
  YES -> Orchestration Repair:
          - Run crucible.ps1 -Init -TaskId {task_id} -ProjectRoot "{project_root}" yourself if a valid handoff exists
          - If no handoff: re-dispatch the specialist to write the handoff only
  NO  v

Q2: Does task.md show substantive completed work (>50% done)?
  YES -> Re-dispatch with repair prompt:
          "{Role}: {task_id} - Your work in task.md is largely complete but
           you did not finish the handoff. Read your task.md, add missing
           checkpoints, complete any unchecked items, and write the handoff."
  NO  v

Q3: Is the specialist work itself incomplete or the state ambiguous?
  -> Escalate to human. Present what was attempted and ask for direction.
    Do NOT attempt to complete or continue the specialist's work.
```

### Strictly Forbidden in Failure Recovery

- Writing or completing handoff JSON for the specialist
- Checking off `task.md` items the specialist did not check
- Writing implementation code, spec content, or review findings
- Running tests or validating code in the worktree on behalf of the specialist

---

## Session End

The Orchestrator's session ends when:
1. A Human Gate fires and the human provides an outcome -> record outcome, report pipeline state
2. The pipeline completes all specialists for the task -> report completion
3. A circuit breaker fires -> present the blocker, await human direction

At session end, present:

```
### ORCHESTRATION SESSION COMPLETE - {task_id}

Pipeline state:  {current status}
Last specialist: {role}
Next action:     {what the human needs to do, or "pipeline complete - no action needed"}
```

---

## Quality Bar

Before declaring an orchestration session complete, confirm:
- [ ] Every phase ran in the correct order (grooming -> implementation -> verification -> deployment)
- [ ] Every Human Gate and Research Gate was presented before advancing
- [ ] Any task that merged code to trunk has adopter CI GREEN for the merge commit, using the `[CI WATCH] STATUS=...` output rather than prose labels
- [ ] No specialist work was performed by the Orchestrator directly
- [ ] All `### CHECKPOINT` requirements verified before each pipeline advance
- [ ] All gate decisions recorded in `.crucible/session/global/gate_decisions/`
- [ ] Crucible output was never paraphrased - always copied verbatim
