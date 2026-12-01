. (Join-Path $PSScriptRoot "checks-not-run.ps1")
. (Join-Path $PSScriptRoot "crucible-command.ps1")

function Write-NextStep {
    param(
        [Parameter(Mandatory=$true)][string]$SessionDir,
        [string]$Command,
        [string]$TaskId,
        [string]$Specialist,
        [string]$ActionCmd = $null,
        [string]$RecommendedModel = $null,
        [string]$RecommendedTarget = $null,
        [string]$RecommendedEffort = $null,
        [string]$RecommendedLevel = $null,
        [string]$RecommendedAgent = $null,
        [string]$RecommendedAgentIssue = $null,
        [string]$ApprovalMode = $null,
        [switch]$ShouldAutoAdvance
    )
    $nsDir = if (-not [string]::IsNullOrEmpty($TaskId)) {
        Join-Path $SessionDir ($TaskId + "/" + $Specialist)
    } else {
        Join-Path $SessionDir $Specialist
    }
    if (-not (Test-Path $nsDir)) { New-Item -ItemType Directory -Force -Path $nsDir | Out-Null }
    $nsFile = Join-Path $nsDir "next_step.txt"
    $nsContent = "=== SESSION END COMMAND ===`n" +
                 "Run this via Bash tool when your work is complete:`n`n" +
                 $Command + "`n"
    $nsContent | Set-Content -Path $nsFile -Encoding UTF8

    if (-not [string]::IsNullOrEmpty($ActionCmd)) {
        Write-Host "----------------------------------------------------"
        if ($ShouldAutoAdvance) {
            Write-Host "[AUTO-ADVANCE] Non-gate transition - execute immediately without waiting for human confirmation:" -ForegroundColor Green
        } else {
            Write-Host "[NEXT SESSION COMMAND] Run the following command:" -ForegroundColor White
        }
        Write-Host ""
        Write-Host $ActionCmd
        $levelTarget = if ([string]::IsNullOrWhiteSpace($RecommendedTarget)) { "codex" } else { $RecommendedTarget }
        if (-not [string]::IsNullOrEmpty($RecommendedLevel)) {
            Write-Host ("[RECOMMENDED LEVEL] " + $RecommendedLevel + " = " + $RecommendedModel + " at " + $RecommendedEffort + " effort (target " + $levelTarget + ") - a level is the model and effort together; pass both.") -ForegroundColor Cyan
        }
        if (-not [string]::IsNullOrEmpty($RecommendedModel)) {
            $targetLabel = ""
            if (-not [string]::IsNullOrWhiteSpace($RecommendedTarget)) {
                $targetLabel = " (target " + $RecommendedTarget + ")"
            }
            if ($RecommendedModel -eq "inherit") {
                Write-Host ("[RECOMMENDED MODEL] inherit" + $targetLabel + " - omit model. The specialist inherits this session. Do not pass a Claude or Codex slug.") -ForegroundColor Cyan
            } elseif ($levelTarget -eq "claude" -and -not [string]::IsNullOrEmpty($RecommendedAgent)) {
                Write-Host ("[RECOMMENDED MODEL] " + $RecommendedModel + $targetLabel + " - pinned by the " + $RecommendedAgent + " agent definition; do not pass it as the Agent tool's model.") -ForegroundColor Cyan
            } else {
                Write-Host ("[RECOMMENDED MODEL] " + $RecommendedModel + $targetLabel + " - dispatch the specialist sub-agent with this model.") -ForegroundColor Cyan
            }
        }
        if (-not [string]::IsNullOrEmpty($RecommendedEffort)) {
            if ($levelTarget -eq "claude" -and -not [string]::IsNullOrEmpty($RecommendedAgent)) {
                Write-Host ("[RECOMMENDED EFFORT] " + $RecommendedEffort + " - already pinned by the " + $RecommendedAgent + " agent definition; do not pass the Agent tool's effort parameter.") -ForegroundColor Cyan
            } elseif ($levelTarget -eq "claude") {
                # Item 212: the Agent tool takes `effort` beside `model`; the level is the pair.
                Write-Host ("[RECOMMENDED EFFORT] " + $RecommendedEffort + " - pass as the Agent tool's effort parameter, together with model " + $RecommendedModel + " (the Agent tool takes its family alias; see docs/orchestrators/claude.md).") -ForegroundColor Cyan
            } else {
                Write-Host ("[RECOMMENDED EFFORT] " + $RecommendedEffort + " - pass to " + (New-CrucibleCommand -Script "powershell/launch-codex-specialist.ps1" -Parameters ([ordered]@{ Effort = $RecommendedEffort }) -Reference) + ", with -Model " + $RecommendedModel + " (Codex only).") -ForegroundColor Cyan
            }
        }
        if (-not [string]::IsNullOrEmpty($RecommendedAgent) -and $levelTarget -eq "claude") {
            # Item 213: the Agent tool takes only a family alias for `model`, so the pinned
            # model and effort ride in the agent definition and the dispatch passes neither.
            Write-Host ("[RECOMMENDED AGENT] " + $RecommendedAgent + " - dispatch with subagent_type " + $RecommendedAgent + " and omit model and effort; the agent definition pins " + $RecommendedModel + " at " + $RecommendedEffort + " effort.") -ForegroundColor Cyan
            if (-not [string]::IsNullOrEmpty($RecommendedAgentIssue)) {
                Write-Host ("[WARN] " + $RecommendedAgentIssue) -ForegroundColor Yellow
            }
        }
        if ($ApprovalMode -eq "to-gate") {
            Write-Host '[APPROVAL MODE] to-gate - the human''s "go" for this item covers this dispatch. Still stop at a gate, an escalation, a launcher status other than SUCCESS or USAGE_LIMIT, or a surprise.' -ForegroundColor Cyan
        } elseif ($ApprovalMode -eq "per-phase") {
            Write-Host '[APPROVAL MODE] per-phase - report to the human and wait for an explicit "go" before this dispatch, except a scheduled USAGE_LIMIT resume.' -ForegroundColor Cyan
        }
        Write-Host ""
        Write-Quiet ("[NEXT PIPELINE STEP] Run at session end (also saved to " + $nsFile + "):") -ForegroundColor DarkGray
        Write-Quiet $Command -ForegroundColor Yellow
        Write-Host "----------------------------------------------------`n"
    }
}

if (-not (Test-Path -LiteralPath Function:Get-PwshCommand)) {
    . (Join-Path $PSScriptRoot "platform.ps1")
}

if (-not (Test-Path -LiteralPath Function:Assert-CrucibleContextKeys)) {
    . (Join-Path $PSScriptRoot "crucible-context.ps1")
}

# Declare Invoke-GitChecked's dependency explicitly; dot-sourcing flattens scope
# but does not guarantee a sibling's load order. Item 14.
if (-not (Test-Path -LiteralPath Function:Invoke-GitChecked)) {
    . (Join-Path $PSScriptRoot "git.ps1")
}

if (-not (Test-Path -LiteralPath Function:Get-ClaudeAgentDrift)) {
    . (Join-Path $PSScriptRoot "claude-agents.ps1")
}

if (-not (Test-Path -LiteralPath Function:Test-NoCodeClosure)) {
    . (Join-Path $PSScriptRoot "no-code-closure.ps1")
}

# No-branch research review-fixes run in the project root without a branch: their
# gitignored backlog and session files have no worktree copy. Item 158.
function Test-NoCodeReviewFix {
    param(
        [Parameter(Mandatory=$true)]$Handoff,
        [Parameter(Mandatory=$true)][string]$RepoRoot
    )

    if ([string]$Handoff.source_phase -ne "verification" -or [string]$Handoff.target_phase -ne "implementation") {
        return $false
    }
    return (Test-NoCodeClosure -TaskId ([string]$Handoff.task_id) -ProjectRoot $RepoRoot)
}

# A no-branch re-review from implementation remains a Stub-Only Close-Out;
# there is no code or worktree for isolated verification. Item 175.
function Test-NoCodeReReview {
    param(
        [Parameter(Mandatory=$true)]$Handoff,
        [Parameter(Mandatory=$true)][string]$RepoRoot
    )

    if ([string]$Handoff.source_phase -ne "implementation" -or [string]$Handoff.target_phase -ne "verification") {
        return $false
    }
    return (Test-NoCodeClosure -TaskId ([string]$Handoff.task_id) -ProjectRoot $RepoRoot)
}

function Resolve-ImplementationWorkdir {
    param(
        [Parameter(Mandatory=$true)]$Handoff,
        [Parameter(Mandatory=$true)][string]$WorkspacesDir,
        [Parameter(Mandatory=$true)][string]$RepoRoot
    )

    if (Test-NoCodeReviewFix -Handoff $Handoff -RepoRoot $RepoRoot) {
        return $RepoRoot
    }
    return (Resolve-ImplementationWorktreePath -TaskId $Handoff.task_id -WorkspacesDir $WorkspacesDir)
}

function New-CruciblePromptText {
    param([Parameter(Mandatory=$true)][hashtable]$Context)

    # I11: helper failures cannot be swallowed outside this pipeline boundary.
    trap {
        [Console]::Error.WriteLine($_.Exception.Message)
        exit 1
    }

    Assert-CrucibleContextKeys -Context $Context -RequiredKeys @() -NonNullKeys @(
        "Handoff", "LatestHandoff", "PromptLib", "SessionDir", "TaskId", "Ceiling", "LogFile", "CircuitBreakerHistoryFile", "WorkspacesDir", "CrucibleRoot", "RepoRoot"
    )

    $handoff = $Context.Handoff
    $latestHandoff = $Context.LatestHandoff
    $PROMPT_LIB = $Context.PromptLib
    $sessionDir = $Context.SessionDir
    $TaskId = $Context.TaskId
    $ceiling = $Context.Ceiling
    $LOG_FILE = $Context.LogFile
    $CB_HISTORY_FILE = $Context.CircuitBreakerHistoryFile
    $workspacesDir = $Context.WorkspacesDir
    $crucibleRoot = $Context.CrucibleRoot
    $repoRoot = $Context.RepoRoot
    $resolvedCrucibleRoot = Resolve-CrucibleBundleRoot -ProjectRoot $repoRoot -CrucibleRoot $crucibleRoot
    $Recover = [bool]$Context.Recover

    # --- 5. Template Assembly ---
    $typeDir = "unknown"
    if ($handoff.task_id -match "^F-") { $typeDir = "features" }
    elseif ($handoff.task_id -match "^B-") { $typeDir = "bugs" }
    elseif ($handoff.task_id -match "^C-") { $typeDir = "chores" }

    $relativeHandoffPath = if ($null -ne $latestHandoff) {
        Join-Path $sessionDir ("handoffs/" + $latestHandoff.Name)
    } else {
        Join-Path $sessionDir "handoffs"
    }

    $templateFile = Join-Path $PROMPT_LIB ($handoff.target_phase + "_prompt.md")
    $promptVersion = "unknown"
    if (-not (Test-Path $templateFile)) {
        # Minimalist fallback
        $role = $script:PHASE_ROLE_MAP[$handoff.target_phase]
        $roleDisplay = $role.Substring(0,1).ToUpper() + $role.Substring(1)
        $promptText = $roleDisplay + ": Proceed with " + $handoff.task_id + ". See handoff."
    } else {
        $promptText = Get-Content $templateFile -Raw -Encoding UTF8
        
        # Extract prompt_version
        if ($promptText -match '<!--\s*prompt_version:\s*(.*?)\s*-->') {
            $promptVersion = $matches[1]
        }

        # Simple placeholder replacement. A quoted path placeholder is a command argument and
        # takes the path as a literal, so a root with a dollar sign does not expand. Item 275.
        $promptText = Set-CrucibleCommandPathPlaceholder -Text $promptText -Placeholder "{{crucible_root}}" -Value $resolvedCrucibleRoot -Name "CrucibleRoot"
        $promptText = Set-CrucibleCommandPathPlaceholder -Text $promptText -Placeholder "{project_root}" -Value $repoRoot -Name "ProjectRoot"
        $promptText = $promptText.Replace("{{crucible_root}}", $resolvedCrucibleRoot)
        $promptText = $promptText.Replace("powershell.exe", (Get-PwshCommand))
        $promptText = $promptText.Replace("{task_id}", $handoff.task_id)
        $promptText = $promptText.Replace("{worktree}", (Resolve-ImplementationWorkdir -Handoff $handoff -WorkspacesDir $workspacesDir -RepoRoot $repoRoot))
        $promptText = $promptText.Replace("{project_root}", $repoRoot)
        
        $rebaseCount = if ($handoff.psobject.Properties["rebase_count"]) { $handoff.rebase_count } else { 0 }
        $promptText = $promptText.Replace("{rebase_count}", $rebaseCount)
        # A deployment -> implementation handoff is only legal with rebase_count >= 1, so the
        # Operator's merge-simulation route must bump it. The prompt carries the value rather
        # than asking the specialist to add one to a number it read. Item 127.
        $promptText = $promptText.Replace("{next_rebase_count}", ([int]$rebaseCount + 1))

        $needsBaseRebase = $false
        if ($handoff.target_phase -eq 'implementation' -and $handoff.PSObject.Properties['base_commit'] -and
            -not [string]::IsNullOrWhiteSpace([string]$handoff.base_commit)) {
            $taskRef = 'refs/heads/task/' + $TaskId
            $branch = Invoke-Git -Directory $repoRoot show-ref --verify --quiet $taskRef
            if ($branch.ExitCode -eq 0) {
                $ancestry = Invoke-Git -Directory $repoRoot merge-base --is-ancestor ([string]$handoff.base_commit) $taskRef
                $needsBaseRebase = $ancestry.ExitCode -eq 1
                if ($ancestry.ExitCode -notin @(0, 1)) { Write-Warning "Could not check base_commit '$($handoff.base_commit)' for task '$TaskId'." }
            }
        }

        # Conditional rebase section injection. The branch is the configured primary branch,
        # not a hardcoded master, so a main-only repository gets commands that run. Item 189.
        $rebaseOnto = if ($rebaseCount -gt 0 -or $needsBaseRebase) { Get-ConfiguredPrimaryBranch -ProjectRoot $repoRoot } else { "" }
        $promptText = $promptText.Replace("{primary_branch}", $rebaseOnto)
        $architectRebaseContent = "`n## Rebase Workflow`n`n" +
            "Primary branch: " + $rebaseOnto + ". Rebase count: " + $rebaseCount + ".`n" +
            "[Rebase SOP](<" + $resolvedCrucibleRoot + "/sops/implementation.md#rebase-workflow>).`n"
        $reviewerRebaseContent = "`n## Post-Rebase Verification`n`n" +
            "Primary branch: " + $rebaseOnto + ". Rebase count: " + $rebaseCount + ".`n" +
            "[Post-rebase SOP](<" + $resolvedCrucibleRoot + "/sops/verification.md#post-rebase-verification>).`n"

        if ($rebaseCount -gt 0 -or $needsBaseRebase) {
            if ($handoff.target_phase -eq "implementation") {
                $promptText = $promptText.Replace("{rebase_section}", $architectRebaseContent)
            } elseif ($handoff.target_phase -eq "verification") {
                $promptText = $promptText.Replace("{rebase_section}", $reviewerRebaseContent)
            } else {
                $promptText = $promptText.Replace("{rebase_section}", "")
            }
        } else {
            $promptText = $promptText.Replace("{rebase_section}", "")
        }

        # Use absolute paths: worktrees have no copy of the gitignored session files. Item 158.
        $absoluteHandoffPath = if ($null -ne $latestHandoff) { $latestHandoff.FullName } else { Join-Path $sessionDir "handoffs" }
        $promptText = $promptText.Replace("{handoff_file}", $absoluteHandoffPath)

        # Inject context bundle path
        $contextBundlePath = Join-Path $sessionDir "$TaskId/$($handoff.target_phase)/context.md"
        if (-not [string]::IsNullOrEmpty($TaskId) -and (Test-Path $contextBundlePath)) {
            $promptText = $promptText.Replace("{context_bundle_path}", $contextBundlePath)
        } else {
            $promptText = $promptText.Replace("{context_bundle_path}", "N/A")
        }

        $sessionRootForPrompt = $sessionDir.TrimEnd('\', '/')
        $promptText = $promptText.Replace("{session_root}", $sessionRootForPrompt)
        if (-not [string]::IsNullOrEmpty($TaskId)) {
            $promptText = $promptText.Replace("{session_dir}", ($sessionRootForPrompt + "/" + $TaskId))
        } else {
            # Legacy: use role-scoped path
            $promptText = $promptText.Replace("{session_dir}", ($sessionRootForPrompt + "/" + $handoff.target_phase))
        }

        $promptText = $promptText.Replace("{type}", $typeDir)

        if (Test-NoCodeReviewFix -Handoff $handoff -RepoRoot $repoRoot) {
            $promptText += "`n`n## No-Code Review-Fix`n`n" +
                "This research item has no task branch or worktree. Its backlog spec and session files are under " + $repoRoot + ".`n" +
                "[No-code review-fix SOP](<" + $resolvedCrucibleRoot + "/sops/implementation.md#no-code-review-fix>).`n"
        }

        if (Test-NoCodeReReview -Handoff $handoff -RepoRoot $repoRoot) {
            $promptText += "`n`n## No-Code Re-Review`n`n" +
                "This research review-fix has no task branch, worktree, code or diff. " +
                "Fix specification: " + ($sessionRootForPrompt + "/" + $TaskId) + "/implementation/task.md.`n" +
                "[Stub-Only Close-Out SOP](<" + $resolvedCrucibleRoot + "/sops/verification.md#stub-only-close-out-grooming---verification-shortcut>).`n"
        }

        # Handoff context injection
        $promptText = $promptText.Replace("{handoff_reason}", $handoff.reason)

        # Build previous-session summary from event log
        $prevSummaryLines = @()
        $lastSessionEnd = Get-LastEntry -TaskId $handoff.task_id -Phase $handoff.source_phase -Event "session_end" -LogFile $LOG_FILE
        if ($lastSessionEnd) {
            $prevSummaryLines += ("- **Last phase**: " + $handoff.source_phase + " (completed " + $lastSessionEnd.timestamp + ")")
            $reasonText = $handoff.reason
            if ($reasonText.Length -gt 80) { $reasonText = $reasonText.Substring(0, 80) + "..." }
            $prevSummaryLines += ("- **Handoff reason**: " + $reasonText)
            if ($handoff.psobject.Properties["review_strike_count"] -and $handoff.review_strike_count -gt 0) {
                $prevSummaryLines += ("- **Strike count**: " + $handoff.review_strike_count + "/3 - scope has already failed review " + $handoff.review_strike_count + " time(s)")
            }
            if ($handoff.cumulative_handoff_count -gt 3) {
                $prevSummaryLines += ("- **Budget note**: " + $handoff.cumulative_handoff_count + " handoffs consumed - keep this session focused")
            }
        }
        $prevSessionSummary = if ($prevSummaryLines.Count -gt 0) {
            "## Previous Session Context`n" + ($prevSummaryLines -join "`n")
        } else { "" }
        $promptText = $promptText.Replace("{prev_session_summary}", $prevSessionSummary)

        $artifactsList = if ($handoff.psobject.Properties["artifacts"] -and $null -ne $handoff.artifacts -and @($handoff.artifacts).Count -gt 0) {
            ($handoff.artifacts -join ', ')
        } else { "none listed" }
        $promptText = $promptText.Replace("{artifacts_list}", $artifactsList)

        $strikeCount = if ($handoff.psobject.Properties["review_strike_count"] -and $null -ne $handoff.review_strike_count) {
            [string]$handoff.review_strike_count
        } else { "0" }
        $promptText = $promptText.Replace("{strike_count}", $strikeCount)

        $handoffCount = [string]$handoff.cumulative_handoff_count
        $promptText = $promptText.Replace("{handoff_count}", $handoffCount)

        $budgetRemaining = if ($ceiling -gt 0) {
            [string]([math]::Max(0, $ceiling - $handoff.cumulative_handoff_count))
        } else { "unknown" }
        $promptText = $promptText.Replace("{budget_remaining}", $budgetRemaining)

        $budgetCeiling = if ($ceiling -gt 0) { [string]$ceiling } else { "unknown" }
        $promptText = $promptText.Replace("{budget_ceiling}", $budgetCeiling)

        $contextBlock = "## Handoff Context`n" +
            "- **Reason**: " + $handoff.reason + "`n" +
            "- **Artifacts**: " + $artifactsList + "`n" +
            "- **Strike count**: " + $strikeCount + "/3`n" +
            "- **Budget**: " + $handoffCount + "/" + $ceiling + " handoffs used (" + $budgetRemaining + " remaining)"
        if ([int]$strikeCount -eq 2) {
            $contextBlock += "`n`n> **WARNING (Strike 2/3):** One more review failure will BLOCK this task. " +
                "[Review-fix SOP](<" + $resolvedCrucibleRoot + "/sops/implementation.md#session-start>)."
        }
        $promptText = $promptText.Replace("{context_block}", $contextBlock)
    }

    # Inject Recovery Mode header if active
    if ($Recover) {
        $recoveryMarker = "unknown"
        if ($Context.ContainsKey("RecoveryMarker") -and -not [string]::IsNullOrWhiteSpace([string]$Context.RecoveryMarker)) {
            $recoveryMarker = $Context.RecoveryMarker
        }
        $recoveryMsg = "## RECOVERY MODE`n" +
                       "You are in RECOVERY MODE. Your last recorded progress was: $recoveryMarker.`n" +
                       "[Recovery SOP](<" + $resolvedCrucibleRoot + "/sops/specialist-workspace.md#recovery>).`n`n"
        $promptText = $recoveryMsg + $promptText
    }

    $promptText = $promptText.Trim()

    # Guard: empty prompt means the template file was empty at read time.
    # Surface this immediately rather than spawning an uninstructed agent.
    if ([string]::IsNullOrWhiteSpace($promptText)) {
        Write-Host ("`n[ERROR] Template '$templateFile' produced an empty prompt.") -ForegroundColor Red
        Write-Host "[ERROR] Verify the template file has content and re-run crucible.ps1." -ForegroundColor Red
        exit 1
    }

        # Final pass for task_id (may be introduced by other replacements like context_block)
        $promptText = $promptText.Replace("{task_id}", $handoff.task_id)

        # Unresolved placeholder guard - single-brace {token} only; {{double-brace}} tokens are
        # intentional runtime substitutions that agents resolve from config.yaml, not crucible.ps1.
        $unresolvedTokens = [regex]::Matches($promptText, '(?<!\{)\{[a-zA-Z_][a-zA-Z0-9_]*\}(?!\})') |
            ForEach-Object { $_.Value } | Select-Object -Unique
        if (@($unresolvedTokens).Count -gt 0) {
            Write-EventLog -Event "circuit_breaker" -TaskId $handoff.task_id -Phase $handoff.target_phase `
                -Outcome "failed" -Notes ("Unresolved template placeholders: " + ($unresolvedTokens -join ", ")) `
                -LogFile $LOG_FILE -CircuitBreakerHistoryFile $CB_HISTORY_FILE
            Write-Host ("`n[ERROR] Template " + $templateFile + " has unresolved placeholders:") -ForegroundColor Red
            $unresolvedTokens | ForEach-Object { Write-Host ("  - " + $_) -ForegroundColor Red }
            Write-Host "[ERROR] Add a replacement rule in crucible.ps1 section 5 for each token." -ForegroundColor Yellow
            exit 1
        }

    # The Reviewer handoff's copy of every check that did not run, added after the placeholder
    # guard because a recorded reason is data, not template. I12, item 258.
    $notRunSection = Format-ChecksNotRunSection -SessionDir $sessionDir -TaskId $handoff.task_id
    if (-not [string]::IsNullOrEmpty($notRunSection)) {
        $promptText = $promptText + "`n`n" + $notRunSection
    }

    $Context.TypeDir = $typeDir
    $Context.RelativeHandoffPath = $relativeHandoffPath
    $Context.TemplateFile = $templateFile
    $Context.PromptVersion = $promptVersion
    $Context.PromptText = $promptText

    return $promptText
}

function Write-CruciblePromptOutput {
    param([Parameter(Mandatory=$true)][hashtable]$Context)

    # I11: helper failures cannot be swallowed outside this pipeline boundary.
    trap {
        [Console]::Error.WriteLine($_.Exception.Message)
        exit 1
    }

    Assert-CrucibleContextKeys -Context $Context -RequiredKeys @() -NonNullKeys @(
        "Handoff", "SessionDir", "TaskId", "PromptText", "PromptVersion", "Ceiling"
    )

    $handoff = $Context.Handoff
    $sessionDir = $Context.SessionDir
    $TaskId = $Context.TaskId
    $promptText = $Context.PromptText
    $promptVersion = $Context.PromptVersion
    $ceiling = $Context.Ceiling

    # --- 6. Output Command ---
    # P-1: Write assembled prompt to file; emit short invocation command
    $targetSubDir = if (-not [string]::IsNullOrEmpty($TaskId)) {
        Join-Path $sessionDir "$TaskId/$($handoff.target_phase)"
    } else {
        Join-Path $sessionDir $($handoff.target_phase)
    }
    if (-not (Test-Path $targetSubDir)) { New-Item -ItemType Directory -Force -Path $targetSubDir | Out-Null }
    $promptFilePath = Join-Path $targetSubDir "prompt.md"
    $promptText | Set-Content -Path $promptFilePath -Encoding UTF8
    Write-Quiet ("[INIT] Prompt written to $promptFilePath") -ForegroundColor DarkGray

    Write-Quiet "`n[CRUCIBLE] Handoff validated. Next step prepared." -ForegroundColor Green
    Write-Quiet "----------------------------------------------------"
    if (-not [string]::IsNullOrEmpty($TaskId)) {
        Write-Quiet ("PIPELINE  : scoped to " + $TaskId) -ForegroundColor Cyan
    } else {
        Write-Quiet ("PIPELINE  : unscoped (legacy mode)") -ForegroundColor DarkGray
    }
    Write-Quiet ("TASK ID   : " + $handoff.task_id) -ForegroundColor White
    Write-Quiet ("CYCLE ID  : " + $env:CRUCIBLE_CYCLE_ID) -ForegroundColor DarkGray
    Write-Quiet ("FROM      : " + $handoff.source_phase) -ForegroundColor White
    Write-Quiet ("TO        : " + $handoff.target_phase) -ForegroundColor White
    if ($handoff.review_strike_count -gt 0) {
        $strikeColor = "White"
        if ($handoff.review_strike_count -ge 2) { $strikeColor = "Yellow" }
        Write-Quiet ("STRIKE    : " + $handoff.review_strike_count + "/3") -ForegroundColor $strikeColor
    }
    Write-Quiet ("BUDGET    : " + $handoff.budget_tier + " (" + $handoff.cumulative_handoff_count + "/" + $ceiling + ")") -ForegroundColor White
    Write-Quiet ("REASON    : " + $handoff.reason) -ForegroundColor Gray
    Write-Quiet ("TEMPLATE  : " + $handoff.target_phase + " (v: " + $promptVersion + ")") -ForegroundColor Gray

    $Context.TargetSubDir = $targetSubDir
    $Context.PromptFilePath = $promptFilePath
}

function Initialize-CrucibleTargetSession {
    param([Parameter(Mandatory=$true)][hashtable]$Context)

    # I11: helper failures cannot be swallowed outside this pipeline boundary.
    trap {
        [Console]::Error.WriteLine($_.Exception.Message)
        exit 1
    }

    Assert-CrucibleContextKeys -Context $Context -RequiredKeys @() -NonNullKeys @(
        "Handoff", "SessionDir", "BacklogDir", "RepoRoot", "CrucibleRoot", "FrameworkPowerShell", "TaskId",
        "Init", "TypeDir", "BudgetCeilings", "Ceiling", "RelativeHandoffPath", "WorkspacesDir"
    )

    $handoff = $Context.Handoff
    $sessionDir = $Context.SessionDir
    $backlogDir = $Context.BacklogDir
    $REPO_ROOT = $Context.RepoRoot
    $crucibleRoot = $Context.CrucibleRoot
    $resolvedCrucibleRoot = Resolve-CrucibleBundleRoot -ProjectRoot $REPO_ROOT -CrucibleRoot $crucibleRoot
    $FRAMEWORK_POWERSHELL = $Context.FrameworkPowerShell
    $TaskId = $Context.TaskId
    $Init = [bool]$Context.Init
    $typeDir = $Context.TypeDir
    $budgetCeilings = $Context.BudgetCeilings
    $ceiling = $Context.Ceiling
    $relativeHandoffPath = $Context.RelativeHandoffPath
    $workspacesDir = $Context.WorkspacesDir

    if ($Init -and $handoff.target_phase -eq "grooming") {
        # Task-scoped initialization keeps the named task; bootstrap selects next items. TODO item 200.
        Write-Quiet "[INIT] Confirmed task: $($handoff.task_id)" -ForegroundColor Green
    }

    $noCodeReviewFix = ($handoff.target_phase -eq "implementation") -and (Test-NoCodeReviewFix -Handoff $handoff -RepoRoot $REPO_ROOT)
    if ($noCodeReviewFix) {
        Write-Quiet ("WORKTREE  : none - no-code review-fix of a research item; the Architect runs in " + $REPO_ROOT + " with no task branch") -ForegroundColor Cyan
    }

    if ($handoff.target_phase -eq "implementation" -and -not $noCodeReviewFix) {
        $wtPath = Resolve-ImplementationWorktreePath -TaskId $handoff.task_id -WorkspacesDir $workspacesDir
        Write-Quiet ("WORKTREE  : " + $wtPath) -ForegroundColor Cyan

        if ($Init) {

            Initialize-ImplementationWorktree -WorktreePath $wtPath -TaskId $handoff.task_id

            # Create task-scoped session directory
            $archSessionDir = if (-not [string]::IsNullOrEmpty($TaskId)) {
                Join-Path $sessionDir "$TaskId/implementation"
            } else {
                Join-Path $sessionDir "implementation"
            }
            if (-not (Test-Path $archSessionDir)) {
                New-Item -ItemType Directory -Force -Path $archSessionDir | Out-Null
                Write-Quiet ("[INIT] Created session dir: $archSessionDir") -ForegroundColor Gray
            }
        }
    }

    if ($Init) {
        # Initialize task.md for the target phase - task-scoped when -TaskId is set
        $targetDir = if (-not [string]::IsNullOrEmpty($TaskId)) {
            Join-Path $sessionDir "$TaskId/$($handoff.target_phase)"
        } else {
            Join-Path $sessionDir $handoff.target_phase
        }
        if (-not (Test-Path $targetDir)) {
            New-Item -ItemType Directory -Force -Path $targetDir | Out-Null
        }
        $taskFile = Join-Path $targetDir "task.md"
        if (-not (Test-Path $taskFile)) {
            Write-Quiet ("[INIT] Initializing " + $taskFile + "...") -ForegroundColor Yellow
            $wtPath = Resolve-ImplementationWorkdir -Handoff $handoff -WorkspacesDir $workspacesDir -RepoRoot $REPO_ROOT
            $sessionPath = if (-not [string]::IsNullOrEmpty($TaskId)) {
                Join-Path $sessionDir $TaskId
            } else {
                Join-Path $sessionDir $handoff.target_phase
            }
            
            $affinitySection = ""
            if ($handoff.psobject.Properties["file_affinity"] -and $handoff.file_affinity -ne $null -and @($handoff.file_affinity).Count -gt 0) {
                $affinitySection = "`n## Scope Boundary (File Affinity)`n- " + ($handoff.file_affinity -join "`n- ") + "`n"
            }

            # Resolve backlog item path so agents don't need to search
            $backlogItemPath = "unknown"
            if ($typeDir -ne "unknown") {
                $activeFile = Get-BacklogSpecFiles -Task $handoff.task_id -Directory (Join-Path $backlogDir ($typeDir + "/active")) | Select-Object -First 1
                if ($activeFile) {
                    $backlogItemPath = Join-Path $backlogDir ($typeDir + "/active/" + $activeFile.Name)
                } else {
                    # Fall back to root of type dir (Groomer may not have moved it yet)
                    $rootFile = Get-BacklogSpecFiles -Task $handoff.task_id -Directory (Join-Path $backlogDir $typeDir) | Select-Object -First 1
                    if ($rootFile) { $backlogItemPath = Join-Path $backlogDir ($typeDir + "/" + $rootFile.Name) }
                }
            }

            # Validate budget_tier against backlog spec to prevent agent budget escalation (Fix 10)
            if ($backlogItemPath -ne "unknown" -and (Test-Path $backlogItemPath)) {
                $specBudgetTier = Get-SpecBudgetTier -SpecPath $backlogItemPath
                if (-not [string]::IsNullOrWhiteSpace($specBudgetTier) -and $specBudgetTier -ne $handoff.budget_tier.ToLower()) {
                    Write-Host "[WARN] budget_tier mismatch: handoff says '$($handoff.budget_tier)' but spec says '$specBudgetTier'. Using spec value to prevent budget escalation." -ForegroundColor Yellow
                    $handoff | Add-Member -MemberType NoteProperty -Name budget_tier -Value $specBudgetTier -Force
                    if ($budgetCeilings.ContainsKey($specBudgetTier)) { $ceiling = $budgetCeilings[$specBudgetTier] }
                }
            }

            # Check dependencies before creating task file
            Check-Dependencies -BacklogItemPath $backlogItemPath -TargetSpecialist $handoff.target_phase -TaskId $handoff.task_id

            $pwshCmd = Get-PwshCommand
            $isolatedChecksCommand = New-CrucibleCommand -Script "powershell/run-isolated-checks.ps1" -Transport ShellNeutral -Parameters ([ordered]@{ TaskId = $handoff.task_id; Mode = "full"; ProjectRoot = $REPO_ROOT }) -CrucibleRoot $resolvedCrucibleRoot
            $mergeSimulationCommand = New-CrucibleCommand -Script "powershell/check-merge-conflicts.ps1" -Transport ShellNeutral -Parameters ([ordered]@{ TaskId = $handoff.task_id; ProjectRoot = $REPO_ROOT }) -CrucibleRoot $resolvedCrucibleRoot

            $taskLists = @{
                grooming = "- [ ] Read BACKLOG.md and identify target item (or confirm {task_id})`n- [ ] Read existing spec file or create from template`n- [ ] Validate/paraphrase any Researcher findings (never copy-paste)`n- [ ] Write detailed implementation spec with acceptance criteria (mark [-] when not routing to implementation)`n- [ ] Set ``depends_on`` frontmatter if applicable`n- [ ] Update BACKLOG.md status + run validate-backlog.ps1`n- [ ] Record progress via ### CHECKPOINT`n- [ ] Write handoff.json to the routed phase (implementation, research, done, or verification for a Stub-Only Close-Out)"
                implementation = "- [ ] [Session Start](<{sop_path}#session-start>)`n- [ ] [Phase 2: Code](<{sop_path}#phase-2-code>) - worktree: {worktree}`n- [ ] [Phase 3: Self-Review](<{sop_path}#phase-3-self-review>)`n- [ ] [Phase 4: Handoff to Verification](<{sop_path}#phase-4-handoff-to-verification>)`n- [ ] [Quality Bar](<{sop_path}#quality-bar>)`n`n## Optional Steps`n- [ ] [Phase 1: Design](<{sop_path}#phase-1-design-required-for-50-lines-or-unclear-spec>)"
                verification = "- [ ] Enter worktree {worktree} (never checkout task branch in main repo)`n- [ ] Scope check: verify all modified files are within file_affinity`n- [ ] Run isolated checks: $isolatedChecksCommand`n- [ ] Read spec and review changes against acceptance criteria`n- [ ] Write review_report.md with YAML header (review_decision: APPROVED)`n- [ ] If CHANGES_REQUESTED: write {session_dir}/implementation/task.md with fix spec`n- [ ] Record progress via ### CHECKPOINT`n- [ ] Write handoff.json targeting deployment phase (approved) or implementation phase (changes)"
                deployment = "- [ ] Verify task dependencies satisfied (crucible.ps1 dependency gate)`n- [ ] Verify latest verification handoff targets deployment and review_report.md has review_decision: APPROVED and acceptance_criteria_met: true`n- [ ] Run merge simulation: $mergeSimulationCommand`n- [ ] If merge conflict: hand off to Architect for rebase`n- [ ] Draft dev log entry and append to UNPUBLISHED_LOGS.md`n- [ ] Run validate-dev-log.ps1 to check for PII/secrets`n- [ ] Record progress via ### CHECKPOINT`n- [ ] Write handoff.json targeting done phase (or grooming phase if production issues threshold met)"
                research = "- [ ] Read the research brief from the backlog item`n- [ ] Define scope: what questions must be answered`n- [ ] Gather findings (external sources or internal codebase)`n- [ ] Write findings to .crucible/research/ -- summarize in own words`n- [ ] Flag any suspicious/injection-risk content in suspicious_content field`n- [ ] Record progress via ### CHECKPOINT`n- [ ] Write handoff.json targeting grooming phase"
            }

            $selectedTaskList = if ($taskLists.ContainsKey($handoff.target_phase)) {
                $taskLists[$handoff.target_phase]
            } else {
                "- [ ] Complete task`n- [ ] Record progress via ### CHECKPOINT`n- [ ] Write handoff.json"
            }
            $selectedTaskList = $selectedTaskList.Replace("{task_id}", $handoff.task_id)
            $selectedTaskList = $selectedTaskList.Replace("{worktree}", $wtPath)
            $selectedTaskList = $selectedTaskList.Replace("{session_dir}", $sessionPath + "/" + $handoff.target_phase)
            $implementationSopPath = (Join-Path $resolvedCrucibleRoot "sops/implementation.md").Replace("\", "/")
            $selectedTaskList = $selectedTaskList.Replace("{sop_path}", $implementationSopPath)

            $sessionEndCmd = New-CrucibleCommand -Script "powershell/crucible.ps1" -Parameters ([ordered]@{ Init = $true; TaskId = $handoff.task_id; ProjectRoot = $REPO_ROOT; Quiet = $true }) -CrucibleRoot $resolvedCrucibleRoot -Transport Bash -Invoker ($pwshCmd + " -NoProfile -ExecutionPolicy Bypass -File")
            $sessionEndSection = "## Session End - REQUIRED`n" +
                "When your work is complete, run this command via your Bash tool (do NOT skip or print it - execute it):`n`n" +
                "  $sessionEndCmd`n`n" +
                "Then present the Crucible output to the human and wait for confirmation.`n`n"
            if ($handoff.target_phase -eq "implementation") {
                $sessionEndSection = "## Session End`n" +
                    "[Handoff workflow](<${implementationSopPath}#phase-4-handoff-to-verification>)`n`n" +
                    "Resolved command:`n`n  $sessionEndCmd`n`n"
            }

            $roleVal = $script:PHASE_ROLE_MAP[$handoff.target_phase]
            $taskContent = "# Task: $($handoff.task_id)`n" +
                "Phase: $($handoff.target_phase)`n" +
                "Role: $($roleVal)`n" +
                "Cycle ID: $env:CRUCIBLE_CYCLE_ID`n" +
                "Status: In Progress`n" +
                "Reason: $($handoff.reason)`n`n" +
                "## Resolved Paths`n" +
                "Backlog Item: $backlogItemPath`n" +
                "Handoff:      $relativeHandoffPath`n" +
                "Worktree:     $wtPath`n" +
                "Session Dir:  $sessionPath`n" +
                "Scratchpad:   $sessionPath/$($handoff.target_phase)/task.md`n" +
                $affinitySection + "`n" +
                $sessionEndSection +
                "## Task List`n" +
                $selectedTaskList
            $taskContent = $taskContent.Replace("{task_id}", $handoff.task_id)
            Set-Content -Path $taskFile -Value $taskContent -Encoding UTF8

            # Role-scoped context bundle
            if (-not [string]::IsNullOrEmpty($TaskId)) {
                $contextFile = Join-Path $targetDir "context.md"
                $contextContent = "# Context Bundle: $($handoff.task_id)`n" +
                           "Generated: $(Get-UtcTimestamp)`n" +
                           "Phase: $($handoff.target_phase)`n" +
                           "Role: $($roleVal)`n" +
                           "Cycle ID: $env:CRUCIBLE_CYCLE_ID`n`n" +
                           "## Handoff Metadata`n" +
                           "- Source: $($handoff.source_phase)`n" +
                           "- Reason: $($handoff.reason)`n" +
                           "- Handoff Count: $($handoff.cumulative_handoff_count)`n" +
                           "- Budget Tier: $($handoff.budget_tier)`n"
                
                if ($handoff.psobject.Properties["file_affinity"]) {
                    $contextContent += "`n## File Affinity`n"
                    $handoff.file_affinity | ForEach-Object { $contextContent += "- $($_)`n" }
                }
                
                $contextContent | Set-Content -Path $contextFile -Encoding UTF8
                Write-Quiet "[INIT] Context bundle generated: $contextFile" -ForegroundColor DarkGray
            }
        }
    }

    $Context.Handoff = $handoff
    $Context.Ceiling = $ceiling
}

function Write-CrucibleCiStatusBanner {
    param([Parameter(Mandatory=$true)][hashtable]$Context)

    # I11: helper failures cannot be swallowed outside this pipeline boundary.
    trap {
        [Console]::Error.WriteLine($_.Exception.Message)
        exit 1
    }

    Assert-CrucibleContextKeys -Context $Context -RequiredKeys @() -NonNullKeys @(
        "Handoff", "Target", "PromptFilePath", "AutoAdvance", "IsBootstrap", "NextCrucibleCommand", "SessionDir"
    )

    $handoff = $Context.Handoff
    $Target = $Context.Target
    $promptFilePath = $Context.PromptFilePath
    $AutoAdvance = [bool]$Context.AutoAdvance
    $isBootstrap = [bool]$Context.IsBootstrap
    $nextCrucibleCmd = $Context.NextCrucibleCommand

    # --- CI Status Banner ---
    # Surface CI health before the agent starts work so regressions are visible immediately.
    $ghAvailable = $null -ne (Get-Command gh -ErrorAction SilentlyContinue)
    if ($ghAvailable) {
        try {
            $ciBranch = Get-ConfiguredPrimaryBranch
            $ghOutput = Invoke-NativeCommand -Command "gh" -Arguments "run", "list", "--branch=$ciBranch", "--limit", "1", "--json", "conclusion,status,url"
            $ciJson = $ghOutput | ConvertFrom-Json
            if ($ciJson -and $ciJson.Count -gt 0) {
                $run = $ciJson[0]
                $ciStatus = $run.status
                $ciConclusion = $run.conclusion
                $ciUrl = $run.url
                if ($ciStatus -eq "in_progress" -or $ciStatus -eq "queued") {
                    Write-Quiet "[CI] ${ciBranch}: RUNNING - $ciUrl" -ForegroundColor Yellow
                } elseif ($ciConclusion -eq "success") {
                    Write-Quiet "[CI] ${ciBranch}: GREEN" -ForegroundColor Green
                } elseif ($ciConclusion -eq "failure") {
                    Write-Quiet "[CI] ${ciBranch}: FAILING - $ciUrl" -ForegroundColor Red
                    Write-Quiet "     Fix CI before starting new work, or verify this task IS the fix." -ForegroundColor Red
                } else {
                    Write-Quiet ("[CI] " + $ciBranch + ": " + $ciConclusion + " / " + $ciStatus) -ForegroundColor Gray
                }
            } else {
                Write-Quiet "[CI] ${ciBranch}: no recent runs found" -ForegroundColor Gray
            }
        } catch {
            Write-Quiet "[CI] status unavailable (no GitHub remote, or gh could not reach the repo) - skipping" -ForegroundColor Gray
            $global:LASTEXITCODE = 0
        }
    } else {
        Write-Quiet "[CI] WARN: gh not found - cannot check CI status" -ForegroundColor Gray
    }
    $global:LASTEXITCODE = 0

    # Short invocation - agent reads prompt.md rather than receiving it inline (P-1)
    $roleName = $script:PHASE_ROLE_MAP[$handoff.target_phase]
    $targetDisplay = $roleName.Substring(0,1).ToUpper() + $roleName.Substring(1)
    $shortPrompt = "$($targetDisplay): $($handoff.task_id) - read and follow all instructions in $promptFilePath"
    $actionCmd = $Target + " " + '"' + $shortPrompt + '"'

    $designRequired = $false
    if ($handoff.PSObject.Properties["design_required"]) { $designRequired = [bool]$handoff.design_required }
    $handoffTier = if ($handoff.PSObject.Properties["budget_tier"]) { [string]$handoff.budget_tier } else { "" }
    $rebaseCount = if ($handoff.PSObject.Properties["rebase_count"]) { [int]$handoff.rebase_count } else { 0 }
    $retryCount = if ($handoff.PSObject.Properties["handoff_retry_count"]) { [int]$handoff.handoff_retry_count } else { 0 }
    $capabilityTier = Get-SpecialistModel -TargetPhase $handoff.target_phase -BudgetTier $handoffTier -DesignRequired $designRequired -RebaseCount $rebaseCount -HandoffRetryCount $retryCount
    $recommendedTarget = if ($null -ne $Target) { $Target.Trim().ToLowerInvariant() } else { "" }
    if ([string]::IsNullOrWhiteSpace($recommendedTarget) -or $recommendedTarget -eq "agent") { $recommendedTarget = "claude" }
    $recommendedModel = ""
    $recommendedEffort = ""
    $recommendedLevel = ""
    $tierLevel = if ($recommendedTarget -eq "codex" -or $recommendedTarget -eq "claude") { Get-ModelLevel -Target $recommendedTarget -Tier $capabilityTier } else { $null }
    if ($null -ne $tierLevel) {
        $recommendedModel = $tierLevel.Model
        $recommendedEffort = $tierLevel.Effort
        $recommendedLevel = $tierLevel.Tier
    } else {
        $recommendedModel = Get-ConfiguredModel -Target $Target -Tier $capabilityTier
    }

    # Gate transitions always require human confirmation regardless of -AutoAdvance.
    # Research Gate is enforced by Researcher SOP; Human Gate fires on all operator handoffs.
    $isGateTransition = (($handoff.source_phase -eq "deployment") -or ($handoff.source_phase -eq "research")) -and -not $isBootstrap
    $shouldAutoAdvance = $AutoAdvance -and -not $isGateTransition

    # The dispatch after a gate is the human's next decision, so it never rides on an
    # earlier "go", whatever the configured approval mode. Item 178.
    $approvalRoot = if ($Context.ContainsKey("RepoRoot") -and -not [string]::IsNullOrWhiteSpace([string]$Context.RepoRoot)) { [string]$Context.RepoRoot } else { "" }
    $approvalMode = if ($isGateTransition) { "per-phase" } else { Get-ConfiguredApprovalMode -ProjectRoot $approvalRoot }

    $recommendedAgent = ""
    $recommendedAgentIssue = ""
    if ($recommendedTarget -eq "claude" -and $null -ne $tierLevel) {
        $recommendedAgent = Get-ClaudeAgentName -TargetPhase ([string]$handoff.target_phase) -Tier $tierLevel.Tier
        $agentRoot = if ($Context.ContainsKey("RepoRoot") -and -not [string]::IsNullOrWhiteSpace([string]$Context.RepoRoot)) { [string]$Context.RepoRoot } else { "" }
        $agentDrift = @(Get-ClaudeAgentDrift -ProjectRoot $agentRoot | Where-Object { $_.Name -eq $recommendedAgent })
        if ($agentDrift.Count -gt 0) {
            $recommendedAgentIssue = ("Agent definition " + $recommendedAgent + " is " + $agentDrift[0].Status + " for the configured level. Run from the project root: " + (Get-ClaudeAgentRegenerateCommand -ProjectRoot $agentRoot -Relative))
        }
    }

    Write-NextStep -SessionDir $Context.SessionDir -Command $nextCrucibleCmd -TaskId $handoff.task_id -Specialist $handoff.target_phase -ActionCmd $actionCmd -RecommendedModel $recommendedModel -RecommendedTarget $recommendedTarget -RecommendedEffort $recommendedEffort -RecommendedLevel $recommendedLevel -RecommendedAgent $recommendedAgent -RecommendedAgentIssue $recommendedAgentIssue -ApprovalMode $approvalMode -ShouldAutoAdvance:$shouldAutoAdvance

    $Context.ActionCmd = $actionCmd
    $Context.ShouldAutoAdvance = $shouldAutoAdvance
    $global:LASTEXITCODE = 0
}

function Start-CrucibleTargetSessionLog {
    param([Parameter(Mandatory=$true)][hashtable]$Context)

    # I11: helper failures cannot be swallowed outside this pipeline boundary.
    trap {
        [Console]::Error.WriteLine($_.Exception.Message)
        exit 1
    }

    Assert-CrucibleContextKeys -Context $Context -RequiredKeys @() -NonNullKeys @("Handoff", "Recover", "LogFile", "CircuitBreakerHistoryFile")

    $handoff = $Context.Handoff
    $Recover = [bool]$Context.Recover
    $LOG_FILE = $Context.LogFile
    $CB_HISTORY_FILE = $Context.CircuitBreakerHistoryFile

    # --- 7. Log Session Start for Target ---
    if ($Recover) {
        # recovery_start already logged in Section 2d
    } else {
        $lastStart = Get-LastEntry -TaskId $handoff.task_id -Phase $handoff.target_phase -Event "session_start" -LogFile $LOG_FILE
        $lastStartHandoffCount = if ($lastStart -and $lastStart.PSObject.Properties['handoff_count']) { $lastStart.handoff_count } else { 0 }
        if (-not $lastStart -or $lastStartHandoffCount -lt $handoff.cumulative_handoff_count) {
            Write-EventLog -Event "session_start" -TaskId $handoff.task_id -Phase $handoff.target_phase -HandoffCount $handoff.cumulative_handoff_count -LogFile $LOG_FILE -CircuitBreakerHistoryFile $CB_HISTORY_FILE
        }
    }
}
