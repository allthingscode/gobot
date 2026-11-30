# Tests for Crucible gate orchestration helpers.

$ErrorActionPreference = "Stop"
$REPO_ROOT = (Resolve-Path -Path "$PSScriptRoot/../..").Path
. (Join-Path $PSScriptRoot '_harness.ps1')
. (Join-Path $REPO_ROOT "powershell/lib/platform.ps1")
$CRUCIBLE_LIB = Join-Path $REPO_ROOT "powershell/crucible-lib.ps1"
$Quiet = $true
. $CRUCIBLE_LIB
$pwshCmd = Get-PwshCommand

$results = @()

$results += Run-Test -Name "Item255 research filing predicate rejects non-markdown and prefix IDs" -Body {
    $scope = @{ BacklogPrefix = ".crucible/backlog/"; Ids = @("F-255") }
    Assert-Result "slug accepted" (Test-ResearchGateFilingPath -Scope $scope -RelativePath ".crucible/backlog/features/active/F-255_notes.md") "spec rejected"
    Assert-Result "non-spec refused" (-not (Test-ResearchGateFilingPath -Scope $scope -RelativePath ".crucible/backlog/features/active/F-255_notes.txt")) "non-markdown accepted as a filing"
    Assert-Result "prefix refused" (-not (Test-ResearchGateFilingPath -Scope $scope -RelativePath ".crucible/backlog/features/active/F-2550.md")) "prefix ID accepted"
}

function Write-TestHandoff {
    param(
        [Parameter(Mandatory=$true)][string]$Path,
        [Parameter(Mandatory=$true)][hashtable]$Values
    )

    if (-not $Values.ContainsKey("generated_by")) {
        $Values.generated_by = "new-handoff.ps1"
    }
    if (-not $Values.ContainsKey("tool_version")) {
        $Values.tool_version = "1.0.0"
    }

    $Values | ConvertTo-Json -Depth 12 | Set-Content -LiteralPath $Path -Encoding UTF8
}

function New-TestContext {
    param(
        [Parameter(Mandatory=$true)][string]$TempRoot,
        [string]$TaskId = "F-001"
    )

    $sessionDir = Join-Path $TempRoot "session"
    $handoffDir = Join-Path $sessionDir "handoffs"
    $backlogDir = Join-Path $TempRoot "backlog"
    $frameworkDir = Join-Path $TempRoot "powershell"
    New-Item -ItemType Directory -Path $handoffDir, $backlogDir, $frameworkDir -Force | Out-Null

    return @{
        RepoRoot = $TempRoot
        CrucibleRoot = ".crucible"
        FrameworkPowerShell = $frameworkDir
        SessionDir = $sessionDir
        BacklogDir = $backlogDir
        WorkspacesDir = Join-Path $TempRoot "workspaces"
        HandoffDir = $handoffDir
        PromptLib = Join-Path $TempRoot "prompts"
        LogFile = Join-Path $sessionDir "$TaskId/pipeline.log.jsonl"
        CircuitBreakerHistoryFile = Join-Path $sessionDir "global/circuit_breakers.jsonl"
        TaskId = $TaskId
        Target = "agent"
        Init = $true
        Recover = $false
        Quiet = $true
        AutoAdvance = $false
        GateOutcome = $null
        GateRedirectTarget = $null
        GateReason = $null
        BudgetCeilings = $null
        Ceiling = $null
        BudgetTierKey = ""
        InvalidBudgetTier = ""
        Handoff = $null
        LatestHandoff = $null
        RelativeHandoffPath = $null
        CumulativeHandoffCount = 0
        IsBootstrap = $false
        Transition = $null
        NextCrucibleCommand = $null
    }
}
$tempRoot = New-TestFixtureRoot -NameHint "crucible-gates-completion-test"
try {
    # TODO item 202: exercise the exit in a child process; item 190 permits both spec names.
    foreach ($specName in @("", "F-202_test.md", "F-202.md")) {
        $caseName = if ($specName) { $specName } else { "missing spec" }
        $results += Run-Test -Name "Test-CompletionArtifactGate grooming to implementation: $caseName" -Body {
            $caseRoot = Join-Path $tempRoot ("grooming-" + $caseName.Replace(" ", "-"))
            $ctx = New-TestContext -TempRoot $caseRoot -TaskId "F-202"
            $ctx.BacklogDir = Get-ConfiguredPath -Key "backlog" -ProjectRoot $ctx.RepoRoot
            if ($specName) {
                $activeDir = Join-Path $ctx.BacklogDir "features/active"
                New-Item -ItemType Directory -Path $activeDir -Force | Out-Null
                "Spec details" | Set-Content -LiteralPath (Join-Path $activeDir $specName) -Encoding UTF8
            }

            $libPath = $CRUCIBLE_LIB.Replace("'", "''")
            $outputLines = @(Invoke-ExternalCommand -AsLines { & $pwshCmd -NoProfile -Command @"
`$ErrorActionPreference = 'Stop'
`$Quiet = `$true
. '$libPath'
Set-Location '$($caseRoot.Replace("'", "''"))'
`$ctx = @{
    RepoRoot = '$($caseRoot.Replace("'", "''"))'
    BacklogDir = '$($ctx.BacklogDir.Replace("'", "''"))'
    SessionDir = '$($ctx.SessionDir.Replace("'", "''"))'
    WorkspacesDir = '$($ctx.WorkspacesDir.Replace("'", "''"))'
    FrameworkPowerShell = '$($ctx.FrameworkPowerShell.Replace("'", "''"))'
    LogFile = '$($ctx.LogFile.Replace("'", "''"))'
    CircuitBreakerHistoryFile = '$($ctx.CircuitBreakerHistoryFile.Replace("'", "''"))'
    Handoff = [PSCustomObject]@{
        task_id = 'F-202'
        source_phase = 'grooming'
        target_phase = 'implementation'
        cumulative_handoff_count = 1
    }
}
Test-CompletionArtifactGate -Context `$ctx
Write-Host 'HANDOFF_PASSED'
"@ 2>&1 })
            $exitCode = $LASTEXITCODE
            $output = $outputLines -join "`n"

            if ($specName) {
                Assert-Result -Name "present spec passes" -Condition ($exitCode -eq 0 -and $output.Contains("HANDOFF_PASSED")) -FailureMessage "expected exit 0, got $exitCode. Output: $output"
            } else {
                Assert-Result -Name "missing spec refuses handoff" -Condition ($exitCode -eq 1 -and -not $output.Contains("HANDOFF_PASSED")) -FailureMessage "expected exit 1, got $exitCode. Output: $output"
                Assert-Result -Name "missing spec reports artifact failure" -Condition ($output.Contains("Completion artifact verification failed for transition grooming -> implementation")) -FailureMessage $output
                $expectedDir = "$($ctx.BacklogDir)/{features,bugs,chores}/active"
                Assert-Result -Name "missing spec names slug path" -Condition ($output.Contains("$expectedDir/F-202_<slug>.md")) -FailureMessage $output
                Assert-Result -Name "missing spec names bare ID path" -Condition ($output.Contains("$expectedDir/F-202.md")) -FailureMessage $output
                Assert-Result -Name "missing spec explains remedy" -Condition ($output.Contains("create or rename the spec")) -FailureMessage $output
            }
        }
    }

    $results += Run-Test -Name "Test-CompletionArtifactGate validates transitions successfully" -Body {
        $ctx = New-TestContext -TempRoot (Join-Path $tempRoot "completion-gates") -TaskId "F-004"
        $ctx.BacklogDir = Get-ConfiguredPath -Key "backlog" -ProjectRoot $ctx.RepoRoot

        # 1. Grooming to Implementation
        $activeDir = Join-Path $ctx.BacklogDir "features/active"
        New-Item -ItemType Directory -Path $activeDir -Force | Out-Null
        $specPath = Join-Path $activeDir "F-004_test.md"
        "Spec details" | Set-Content -LiteralPath $specPath -Encoding UTF8

        $ctx.Handoff = [PSCustomObject]@{
            task_id = "F-004"
            source_phase = "grooming"
            target_phase = "implementation"
            cumulative_handoff_count = 1
            file_affinity = @()
            commit_hash = ""
        }

        # Test completion gate passes without throwing/exiting when spec exists
        Test-CompletionArtifactGate -Context $ctx

        # 2. Verification to Deployment
        $verifyDir = Join-Path $ctx.SessionDir "F-004/verification"
        New-Item -ItemType Directory -Path $verifyDir -Force | Out-Null
        $reportPath = Join-Path $verifyDir "review_report.md"
        @"
---
review_decision: "APPROVED"
acceptance_criteria_met: true
---
APPROVED. Looks great!
"@ | Set-Content -LiteralPath $reportPath -Encoding UTF8

        $ctx.Handoff = [PSCustomObject]@{
            task_id = "F-004"
            source_phase = "verification"
            target_phase = "deployment"
            cumulative_handoff_count = 1
            file_affinity = @()
            commit_hash = ""
        }

        # Test completion gate passes without throwing/exiting when valid report exists
        Test-CompletionArtifactGate -Context $ctx
    }

    $results += Run-Test -Name "Complete-CrucibleSourceSession separates phase wall time from duration_seconds" -Body {
        $ctx = New-TestContext -TempRoot (Join-Path $tempRoot "phase-wall") -TaskId "F-030"
        $taskDir = Join-Path $ctx.SessionDir "F-030/grooming"
        New-Item -ItemType Directory -Path $taskDir -Force | Out-Null
        @"
## Task List
- [x] Complete required work
"@ | Set-Content -LiteralPath (Join-Path $taskDir "task.md") -Encoding UTF8

        $ctx.Handoff = [PSCustomObject]@{
            task_id = "F-030"
            source_phase = "grooming"
            target_phase = "implementation"
            cumulative_handoff_count = 1
            budget_tier = "low"
        }
        $ctx.Ceiling = 6
        Write-EventLog -Event "session_start" -TaskId "F-030" -Phase "grooming" -HandoffCount 1 -LogFile $ctx.LogFile -CircuitBreakerHistoryFile $ctx.CircuitBreakerHistoryFile

        Complete-CrucibleSourceSession -Context $ctx

        $entries = @(Get-Content -LiteralPath $ctx.LogFile -Encoding UTF8 | ForEach-Object { $_ | ConvertFrom-Json })
        $sessionEnd = @($entries | Where-Object { $_.event -eq "session_end" })[-1]
        Assert-Result -Name "no top-level duration" -Condition (-not $sessionEnd.PSObject.Properties["duration_seconds"]) -FailureMessage ("duration_seconds should not be populated: " + ($sessionEnd | ConvertTo-Json -Compress))
        Assert-Result -Name "phase wall metric" -Condition ($null -ne $sessionEnd.metrics.PSObject.Properties["phase_wall_seconds"]) -FailureMessage ("phase_wall_seconds missing: " + ($sessionEnd | ConvertTo-Json -Compress))
    }

    # The end-to-end half of TODO item 63. The unit tests fix the rule; this one fixes the
    # wiring, because the defect that shipped was a correct rule never being consulted.
    $results += Run-Test -Name "Complete-CrucibleSourceSession does not report a resumed session as wall time" -Body {
        $ctx = New-TestContext -TempRoot (Join-Path $tempRoot "phase-wall-resumed") -TaskId "F-031"
        $taskDir = Join-Path $ctx.SessionDir "F-031/grooming"
        New-Item -ItemType Directory -Path $taskDir -Force | Out-Null
        @"
## Task List
- [x] Complete required work
"@ | Set-Content -LiteralPath (Join-Path $taskDir "task.md") -Encoding UTF8

        $ctx.Handoff = [PSCustomObject]@{
            task_id = "F-031"
            source_phase = "grooming"
            target_phase = "implementation"
            cumulative_handoff_count = 1
            budget_tier = "low"
        }
        $ctx.Ceiling = 6

        # Written by hand rather than through Write-EventLog, which stamps the current
        # time. A start 25 hours back is exactly the shape a session picked up the next
        # day leaves behind, and it is the only way to reach this branch in a test.
        New-Item -ItemType Directory -Path (Split-Path -Parent $ctx.LogFile) -Force | Out-Null
        $backdated = Get-IsoTimestamp ((Get-Date).ToUniversalTime().AddHours(-25))
        ('{"event":"session_start","task_id":"F-031","phase":"grooming","timestamp":"' + $backdated + '","handoff_count":1}') |
            Add-Content -LiteralPath $ctx.LogFile -Encoding UTF8

        Complete-CrucibleSourceSession -Context $ctx

        $entries = @(Get-Content -LiteralPath $ctx.LogFile -Encoding UTF8 | ForEach-Object { $_ | ConvertFrom-Json })
        $sessionEnd = @($entries | Where-Object { $_.event -eq "session_end" })[-1]
        Assert-Result -Name "no wall time for a 25-hour span" -Condition ($null -eq $sessionEnd.metrics.PSObject.Properties["phase_wall_seconds"]) -FailureMessage ("a 25-hour span was reported as phase_wall_seconds: " + ($sessionEnd | ConvertTo-Json -Compress))
        Assert-Result -Name "elapsed span still recorded" -Condition ($null -ne $sessionEnd.metrics.PSObject.Properties["phase_elapsed_seconds"] -and $sessionEnd.metrics.phase_elapsed_seconds -gt 86400) -FailureMessage ("expected the span to survive as phase_elapsed_seconds over 86400: " + ($sessionEnd | ConvertTo-Json -Compress))
    }

    # Item 216: prose approval must not substitute for the required YAML header.
    $results += Run-Test -Name "Test-CompletionArtifactGate refuses plain-text APPROVED" -Body {
        $caseRoot = Join-Path $tempRoot "plain-text-review"
        $ctx = New-TestContext -TempRoot $caseRoot -TaskId "F-216"
        $ctx.Handoff = [PSCustomObject]@{
            task_id = "F-216"
            source_phase = "verification"
            target_phase = "deployment"
            cumulative_handoff_count = 1
        }
        $verifyDir = Join-Path $ctx.SessionDir "F-216/verification"
        New-Item -ItemType Directory -Path $verifyDir -Force | Out-Null
        "APPROVED. All acceptance criteria met." | Set-Content -LiteralPath (Join-Path $verifyDir "review_report.md") -Encoding UTF8
        $contextPath = Join-Path $caseRoot "context.xml"
        $ctx | Export-Clixml -LiteralPath $contextPath
        $libPath = $CRUCIBLE_LIB.Replace("'", "''")
        $outputLines = @(Invoke-ExternalCommand -AsLines { & $pwshCmd -NoProfile -Command @"
`$ErrorActionPreference = 'Stop'
`$Quiet = `$true
. '$libPath'
`$ctx = Import-Clixml -LiteralPath '$($contextPath.Replace("'", "''"))'
Test-CompletionArtifactGate -Context `$ctx
Write-Host 'HANDOFF_PASSED'
"@ 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"
        Assert-Result -Name "plain-text approval refuses handoff" -Condition ($exitCode -eq 1 -and -not $output.Contains("HANDOFF_PASSED")) -FailureMessage "expected exit 1, got $exitCode. Output: $output"
        Assert-Result -Name "plain-text refusal names required header and remedy" -Condition ($output.Contains("review_decision: APPROVED") -and $output.Contains("acceptance_criteria_met: true") -and $output.Contains("Add YAML frontmatter delimited by '---'")) -FailureMessage $output
    }
    $results += Run-Test -Name "Item 423 conflicting acceptance criteria refuse deployment" -Body {
        $caseRoot = Join-Path $tempRoot "conflicting-criteria"
        $ctx = New-TestContext -TempRoot $caseRoot -TaskId "F-423"
        $ctx.Handoff = [PSCustomObject]@{ task_id = "F-423"; source_phase = "verification"; target_phase = "deployment"; cumulative_handoff_count = 1 }
        $verifyDir = Join-Path $ctx.SessionDir "F-423/verification"
        New-Item -ItemType Directory -Path $verifyDir -Force | Out-Null
        "---`nreview_decision: APPROVED`nacceptance_criteria_met: true`nacceptance_criteria_met: false`n---`n" | Set-Content -LiteralPath (Join-Path $verifyDir "review_report.md") -Encoding UTF8
        $contextPath = Join-Path $caseRoot "context.xml"
        $ctx | Export-Clixml -LiteralPath $contextPath
        $libPath = $CRUCIBLE_LIB.Replace("'", "''")
        $outputLines = @(Invoke-ExternalCommand -AsLines { & $pwshCmd -NoProfile -Command @"
`$ErrorActionPreference = 'Stop'
`$Quiet = `$true
. '$libPath'
`$ctx = Import-Clixml -LiteralPath '$($contextPath.Replace("'", "''"))'
Test-CompletionArtifactGate -Context `$ctx
Write-Host 'HANDOFF_PASSED'
"@ 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"
        Assert-Result -Name "conflicting criteria refuse handoff with original message" -Condition ($exitCode -eq 1 -and -not $output.Contains('HANDOFF_PASSED') -and $output.Contains("Review report YAML must have 'acceptance_criteria_met: true'.")) -FailureMessage $output
    }
    # Item 228: body examples cannot supply fields missing from the first header.
    foreach ($reviewCase in @(
        @{ Name = "body approval example"; Text = "Review prose with an example:`n---`nreview_decision: APPROVED`nacceptance_criteria_met: true`n---`n" },
        @{ Name = "fields after first closing delimiter"; Text = "---`nsummary: pending`n---`nExample:`n---`nreview_decision: APPROVED`nacceptance_criteria_met: true`n---`n" }
    )) {
        $results += Run-Test -Name "Test-CompletionArtifactGate refuses $($reviewCase.Name)" -Body {
            $caseRoot = Join-Path $tempRoot $reviewCase.Name.Replace(" ", "-")
            $ctx = New-TestContext -TempRoot $caseRoot -TaskId "F-228"
            $ctx.Handoff = [PSCustomObject]@{
                task_id = "F-228"
                source_phase = "verification"
                target_phase = "deployment"
                cumulative_handoff_count = 1
            }
            $verifyDir = Join-Path $ctx.SessionDir "F-228/verification"
            New-Item -ItemType Directory -Path $verifyDir -Force | Out-Null
            $reviewCase.Text | Set-Content -LiteralPath (Join-Path $verifyDir "review_report.md") -Encoding UTF8
            $contextPath = Join-Path $caseRoot "context.xml"
            $ctx | Export-Clixml -LiteralPath $contextPath
            $libPath = $CRUCIBLE_LIB.Replace("'", "''")
            $outputLines = @(Invoke-ExternalCommand -AsLines { & $pwshCmd -NoProfile -Command @"
`$ErrorActionPreference = 'Stop'
`$Quiet = `$true
. '$libPath'
`$ctx = Import-Clixml -LiteralPath '$($contextPath.Replace("'", "''"))'
Test-CompletionArtifactGate -Context `$ctx
Write-Host 'HANDOFF_PASSED'
"@ 2>&1 })
            $exitCode = $LASTEXITCODE
            $output = $outputLines -join "`n"
            Assert-Result -Name "body example refuses handoff" -Condition ($exitCode -eq 1 -and -not $output.Contains("HANDOFF_PASSED")) -FailureMessage "expected exit 1, got $exitCode. Output: $output"
        }
    }
    $results += Run-Test -Name "Test-CompletionArtifactGate D21 regression: YAML parsing and quote relaxation" -Body {
        $caseRoot = Join-Path $tempRoot "d21-regression"
        $scriptPath = Join-Path $caseRoot "run-d21.ps1"
        New-Item -ItemType Directory -Path $caseRoot -Force | Out-Null
        $libPath = $CRUCIBLE_LIB.Replace("'", "''")
        $frameworkPath = (Split-Path -Parent $CRUCIBLE_LIB).Replace("'", "''")
        @"
`$ErrorActionPreference = "Stop"
`$Quiet = `$true
. '$libPath'
`$sessionDir = Join-Path '$caseRoot' 'session'
`$verifyDir = Join-Path `$sessionDir 'F-004/verification'
New-Item -ItemType Directory -Path `$verifyDir -Force | Out-Null
`$reportPath = Join-Path `$verifyDir 'review_report.md'

`$ctx = @{
    BacklogDir = Join-Path '$caseRoot' 'backlog'
    SessionDir = `$sessionDir
    LogFile = Join-Path `$sessionDir 'F-004/pipeline.log.jsonl'
    CircuitBreakerHistoryFile = Join-Path `$sessionDir 'global/circuit_breakers.jsonl'
    RepoRoot = '$caseRoot'
    WorkspacesDir = Join-Path '$caseRoot' 'workspaces'
    FrameworkPowerShell = '$frameworkPath'
    Quiet = `$true
    Handoff = [PSCustomObject]@{
        task_id = 'F-004'
        source_phase = 'verification'
        target_phase = 'deployment'
        cumulative_handoff_count = 1
        file_affinity = @()
        commit_hash = 'dummy_hash'
    }
}

# Sub-test 1: unquoted APPROVED and true
`$yaml = "---`nreview_decision: APPROVED`nacceptance_criteria_met: true`n---`nAPPROVED. Unquoted values work!"
`$yaml | Set-Content -LiteralPath `$reportPath -Encoding UTF8

Test-CompletionArtifactGate -Context `$ctx
# Verify that no fallback degraded log is written
`$logContent = if (Test-Path `$ctx.LogFile) { Get-Content -LiteralPath `$ctx.LogFile -Raw -Encoding UTF8 } else { "" }
if (`$logContent -match "accepted plain-text APPROVED") {
    Write-Host "FAILED_FALLBACK"
} else {
    Write-Host "PASSED_UNQUOTED"
}

# Sub-test 2: YAML CHANGES_REQUESTED with APPROVED in prose - must block with exit 1 and a blocked record
`$yaml2 = "---`nreview_decision: CHANGES_REQUESTED`nacceptance_criteria_met: false`n---`nProse has APPROVED somewhere in it."
`$yaml2 | Set-Content -LiteralPath `$reportPath -Encoding UTF8

Test-CompletionArtifactGate -Context `$ctx
Write-Host "FAILED_SHOULD_HAVE_BLOCKED"
"@ | Set-Content -LiteralPath $scriptPath -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $scriptPath 2>&1 })
        $output = $outputLines -join "`n"
        Assert-Result -Name "D21: unquoted YAML parses without fallback warning" -Condition ($output -match "PASSED_UNQUOTED") -FailureMessage ("expected PASSED_UNQUOTED, got: " + $output)
        $exitCode = $LASTEXITCODE
        Assert-Result -Name "D21: CHANGES_REQUESTED YAML blocks even if APPROVED in prose" -Condition ($exitCode -eq 1 -and $output -notmatch "FAILED_SHOULD_HAVE_BLOCKED") -FailureMessage ("expected exit 1 without continuation, got exit " + $exitCode + ": " + $output)
        $blockedRecords = @(Get-ChildItem -LiteralPath (Join-Path $caseRoot "backlog/blocked") -File -ErrorAction SilentlyContinue)
        Assert-Result -Name "D21: blocked completion writes its blocked record" -Condition ($blockedRecords.Count -eq 1) -FailureMessage ("expected one blocked record, found " + $blockedRecords.Count + ": " + $output)
    }

    $results += Run-Test -Name "Invoke-CrucibleRuntimeValidation D20 regression: artifact resolution inside worktree" -Body {
        $caseRoot = Join-Path $tempRoot "d20-regression"
        New-Item -ItemType Directory -Path $caseRoot -Force | Out-Null

        $workspacesDir = Join-Path $caseRoot "workspaces"
        $wtPath = Join-Path $workspacesDir "implementation-F-009"
        $wtArtifactDir = Join-Path $wtPath "docs"
        New-Item -ItemType Directory -Path $wtArtifactDir -Force | Out-Null

        # Create artifact in worktree but NOT in repo root
        $artFile = Join-Path $wtArtifactDir "METRICS.md"
        "Metric details" | Set-Content -LiteralPath $artFile -Encoding UTF8

        $ctx = @{
            RepoRoot = $caseRoot
            WorkspacesDir = $workspacesDir
            LogFile = Join-Path $caseRoot "pipeline.log.jsonl"
            CircuitBreakerHistoryFile = Join-Path $caseRoot "circuit_breakers.jsonl"
            Handoff = [PSCustomObject]@{
                task_id = "F-009"
                source_phase = "implementation"
                target_phase = "verification"
                cumulative_handoff_count = 1
                file_affinity = @()
                artifacts = @("docs/METRICS.md")
            }
        }

        $scriptPath = Join-Path $caseRoot "run-d20.ps1"
        $libPath = $CRUCIBLE_LIB.Replace("'", "''")
        $frameworkPath = (Split-Path -Parent $CRUCIBLE_LIB).Replace("'", "''")
        @"
`$ErrorActionPreference = "Stop"
`$Quiet = `$true
. '$libPath'

`$ctx = @{
    RepoRoot = '$caseRoot'
    WorkspacesDir = '$workspacesDir'
    LogFile = Join-Path '$caseRoot' 'pipeline.log.jsonl'
    CircuitBreakerHistoryFile = Join-Path '$caseRoot' 'circuit_breakers.jsonl'
    Handoff = [PSCustomObject]@{
        task_id = 'F-009'
        source_phase = 'implementation'
        target_phase = 'verification'
        cumulative_handoff_count = 1
        file_affinity = @()
        artifacts = @('docs/METRICS.md')
    }
}

try {
    Invoke-CrucibleRuntimeValidation -Context `$ctx
    Write-Host "PASSED_RESOLVED"
} catch {
    Write-Host "FAILED_ERROR: `$(_)"
}
"@ | Set-Content -LiteralPath $scriptPath -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $scriptPath 2>&1 })
        $output = $outputLines -join "`n"
        Assert-Result -Name "D20: artifacts resolve relative to implementation worktree path" -Condition ($output -match "PASSED_RESOLVED") -FailureMessage ("expected PASSED_RESOLVED, got: " + $output)
    }

    $results += Run-Test -Name "Invoke-CrucibleRuntimeValidation D35 regression: artifact resolution checks both worktree and repo root" -Body {
        $caseRoot = Join-Path $tempRoot "d35-regression"
        New-Item -ItemType Directory -Path $caseRoot -Force | Out-Null

        $workspacesDir = Join-Path $caseRoot "workspaces"
        $wtPath = Join-Path $workspacesDir "implementation-F-009"
        $wtArtifactDir = Join-Path $wtPath "docs"
        New-Item -ItemType Directory -Path $wtArtifactDir -Force | Out-Null

        # Artifact A in worktree
        $artFileA = Join-Path $wtArtifactDir "METRICS.md"
        "Metric details" | Set-Content -LiteralPath $artFileA -Encoding UTF8

        # Artifact B in repo root
        $repoArtifactDir = Join-Path $caseRoot ".crucible/session/F-009/verification"
        New-Item -ItemType Directory -Path $repoArtifactDir -Force | Out-Null
        $artFileB = Join-Path $repoArtifactDir "review_report.md"
        "Review report content" | Set-Content -LiteralPath $artFileB -Encoding UTF8

        $scriptPath = Join-Path $caseRoot "run-d35.ps1"
        $libPath = $CRUCIBLE_LIB.Replace("'", "''")
        $frameworkPath = (Split-Path -Parent $CRUCIBLE_LIB).Replace("'", "''")
        @"
`$ErrorActionPreference = "Stop"
`$Quiet = `$true
. '$libPath'

`$ctx = @{
    RepoRoot = '$caseRoot'
    WorkspacesDir = '$workspacesDir'
    LogFile = Join-Path '$caseRoot' 'pipeline.log.jsonl'
    CircuitBreakerHistoryFile = Join-Path '$caseRoot' 'circuit_breakers.jsonl'
    Handoff = [PSCustomObject]@{
        task_id = 'F-009'
        source_phase = 'implementation'
        target_phase = 'verification'
        cumulative_handoff_count = 1
        file_affinity = @()
        artifacts = @('docs/METRICS.md', '.crucible/session/F-009/verification/review_report.md')
    }
}

try {
    Invoke-CrucibleRuntimeValidation -Context `$ctx
    Write-Host "PASSED_RESOLVED"
} catch {
    Write-Host "FAILED_ERROR: `$(_)"
}
"@ | Set-Content -LiteralPath $scriptPath -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $scriptPath 2>&1 })
        $output = $outputLines -join "`n"
        Assert-Result -Name "D35: artifacts resolve from both worktree and repo root" -Condition ($output -match "PASSED_RESOLVED") -FailureMessage ("expected PASSED_RESOLVED, got: " + $output)
    }

    $results += Run-Test -Name "Complete-CrucibleSourceSession duration anomaly logic" -Body {
        # Test 1: Excessive duration (5 hours ago) - should NOT generate excessive_duration anomaly
        $caseRoot = Join-Path $tempRoot "excessive-dur"
        New-Item -ItemType Directory -Path $caseRoot -Force | Out-Null
        $ctx = New-TestContext -TempRoot $caseRoot -TaskId "F-040"
        $taskDir = Join-Path $ctx.SessionDir "F-040/grooming"
        New-Item -ItemType Directory -Path $taskDir -Force | Out-Null
        "## Task List`n- [x] Done" | Set-Content -LiteralPath (Join-Path $taskDir "task.md") -Encoding UTF8

        $ctx.Handoff = [PSCustomObject]@{
            task_id = "F-040"
            source_phase = "grooming"
            target_phase = "implementation"
            cumulative_handoff_count = 1
            budget_tier = "low"
        }
        $ctx.Ceiling = 6

        # Write session_start with timestamp 5 hours in the past
        $pastTime = [DateTime]::UtcNow.AddHours(-5).ToString("o")
        $startEvent = @{
            event = "session_start"
            timestamp = $pastTime
            task_id = "F-040"
            phase = "grooming"
            handoff_count = 1
        } | ConvertTo-Json -Compress
        $startEvent | Set-Content -LiteralPath $ctx.LogFile -Encoding UTF8

        Complete-CrucibleSourceSession -Context $ctx

        $entries = @(Get-Content -LiteralPath $ctx.LogFile -Encoding UTF8 | ForEach-Object { $_ | ConvertFrom-Json })
        $sessionEnd = @($entries | Where-Object { $_.event -eq "session_end" })[-1]
        $anomalyVal1 = if ($sessionEnd.metrics.PSObject.Properties["duration_anomaly"]) { $sessionEnd.metrics.duration_anomaly } else { $null }
        Assert-Result -Name "no excessive_duration anomaly" -Condition ($null -eq $anomalyVal1) -FailureMessage ("expected no duration anomaly for >4h wall time, got: " + $anomalyVal1)

        # Test 2: Negative duration (start in future) - should generate negative_duration anomaly
        $caseRoot2 = Join-Path $tempRoot "negative-dur"
        New-Item -ItemType Directory -Path $caseRoot2 -Force | Out-Null
        $ctx2 = New-TestContext -TempRoot $caseRoot2 -TaskId "F-041"
        $taskDir2 = Join-Path $ctx2.SessionDir "F-041/grooming"
        New-Item -ItemType Directory -Path $taskDir2 -Force | Out-Null
        "## Task List`n- [x] Done" | Set-Content -LiteralPath (Join-Path $taskDir2 "task.md") -Encoding UTF8

        $ctx2.Handoff = [PSCustomObject]@{
            task_id = "F-041"
            source_phase = "grooming"
            target_phase = "implementation"
            cumulative_handoff_count = 1
            budget_tier = "low"
        }
        $ctx2.Ceiling = 6

        # Write session_start with timestamp 1 hour in the future
        $futureTime = [DateTime]::UtcNow.AddHours(1).ToString("o")
        $startEvent2 = @{
            event = "session_start"
            timestamp = $futureTime
            task_id = "F-041"
            phase = "grooming"
            handoff_count = 1
        } | ConvertTo-Json -Compress
        $startEvent2 | Set-Content -LiteralPath $ctx2.LogFile -Encoding UTF8

        Complete-CrucibleSourceSession -Context $ctx2

        $entries2 = @(Get-Content -LiteralPath $ctx2.LogFile -Encoding UTF8 | ForEach-Object { $_ | ConvertFrom-Json })
        $sessionEnd2 = @($entries2 | Where-Object { $_.event -eq "session_end" })[-1]
        $anomalyVal2 = if ($sessionEnd2.metrics.PSObject.Properties["duration_anomaly"]) { $sessionEnd2.metrics.duration_anomaly } else { $null }
        Assert-Result -Name "negative_duration anomaly detected" -Condition ($anomalyVal2 -eq "negative_duration") -FailureMessage ("expected negative_duration anomaly, got: " + $anomalyVal2)
    }

    $results += Run-Test -Name "D25: absolute worktree path normalized to repo-root-relative" -Body {
        $caseRoot = Join-Path $tempRoot "d25-test"
        New-Item -ItemType Directory -Path $caseRoot -Force | Out-Null
        $ctx = New-TestContext -TempRoot $caseRoot -TaskId "F-043"

        $workspacesDir = Join-Path $caseRoot "workspaces"
        $wtPath = Join-Path $workspacesDir "implementation-F-043"
        $wtArtifactDir = Join-Path $wtPath "docs"
        New-Item -ItemType Directory -Path $wtArtifactDir -Force | Out-Null
        $artFile = Join-Path $wtArtifactDir "METRICS.md"
        "Metric details" | Set-Content -LiteralPath $artFile -Encoding UTF8

        # Create dummy handoff file containing absolute worktree path
        $handoffDir = Join-Path $caseRoot "handoffs"
        New-Item -ItemType Directory -Path $handoffDir -Force | Out-Null
        $handoffPath = Join-Path $handoffDir "F-043-20260530T120000Z.json"

        $handoffObj = @{
            task_id = "F-043"
            source_phase = "implementation"
            target_phase = "verification"
            cumulative_handoff_count = 1
            reason = "test normalization"
            artifacts = @($artFile.Replace("\", "/"))
        }
        $handoffObj | ConvertTo-Json | Set-Content -LiteralPath $handoffPath -Encoding UTF8

        $ctx.LatestHandoff = Get-Item $handoffPath
        $ctx.Handoff = [PSCustomObject]$handoffObj
        $ctx.WorkspacesDir = $workspacesDir
        $ctx.RepoRoot = $caseRoot

        # Run normalization
        Normalize-CrucibleInputState -Context $ctx

        # Verify handoff file on disk is normalized to relative
        $savedHandoff = Get-Content $handoffPath -Raw -Encoding UTF8 | ConvertFrom-Json
        $savedArtifact = $savedHandoff.artifacts[0]
        Assert-Result -Name "D25 normalized to relative" -Condition ($savedArtifact -eq "docs/METRICS.md") -FailureMessage "expected docs/METRICS.md, got $savedArtifact"
    }

    $results += Run-Test -Name "I8: stale-lock cleanup for F-1 keeps F-10's lock and other phases" -Body {
        $caseRoot = Join-Path $tempRoot "i8-stale-lock-test"
        $ctx = New-TestContext -TempRoot $caseRoot -TaskId "F-1"
        $lockDir = Join-Path $caseRoot ".crucible/locks"
        New-Item -ItemType Directory -Path $lockDir -Force | Out-Null
        $own = Join-Path $lockDir "F-1_verification.lock"
        $other = Join-Path $lockDir "F-10_verification.lock"
        $otherPhase = Join-Path $lockDir "F-1_implementation.lock"
        $tail = Join-Path $lockDir "XF-1_verification.lock"
        "own" | Set-Content -LiteralPath $own -Encoding UTF8
        "other" | Set-Content -LiteralPath $other -Encoding UTF8
        "phase" | Set-Content -LiteralPath $otherPhase -Encoding UTF8
        "tail" | Set-Content -LiteralPath $tail -Encoding UTF8
        $otherBefore = (Get-FileHash -LiteralPath $other -Algorithm SHA256).Hash

        $handoffDir = Join-Path $caseRoot "handoffs"
        New-Item -ItemType Directory -Path $handoffDir -Force | Out-Null
        $handoffPath = Join-Path $handoffDir "F-1-20260530T120000Z.json"
        $handoffObj = @{ task_id = "F-1"; source_phase = "implementation"; target_phase = "verification"; cumulative_handoff_count = 1; reason = "lock test" }
        $handoffObj | ConvertTo-Json | Set-Content -LiteralPath $handoffPath -Encoding UTF8
        $ctx.LatestHandoff = Get-Item $handoffPath
        $ctx.Handoff = [PSCustomObject]$handoffObj
        $ctx.RepoRoot = $caseRoot

        Push-Location $caseRoot
        try { Normalize-CrucibleInputState -Context $ctx } finally { Pop-Location }

        Assert-Result -Name "own stale lock removed" -Condition (-not (Test-Path -LiteralPath $own)) -FailureMessage "F-1 verification lock should be removed"
        Assert-Result -Name "F-10 lock kept" -Condition ((Test-Path -LiteralPath $other) -and (Get-FileHash -LiteralPath $other -Algorithm SHA256).Hash -eq $otherBefore) -FailureMessage "F-10's lock was deleted or changed by a cleanup for F-1"
        Assert-Result -Name "other phase lock kept" -Condition (Test-Path -LiteralPath $otherPhase) -FailureMessage "F-1 implementation lock must survive a verification cleanup"
        Assert-Result -Name "suffix-colliding lock kept" -Condition (Test-Path -LiteralPath $tail) -FailureMessage "XF-1 lock must survive a cleanup for F-1"
    }

    $results += Run-Test -Name "Checklist gate STOP does not emit degraded event and is actionable" -Body {
        $caseRoot = Join-Path $tempRoot "checklist-actionable-test"
        New-Item -ItemType Directory -Path $caseRoot -Force | Out-Null
        $scriptPath = Join-Path $caseRoot "run-checklist-test.ps1"
        $libPath = $CRUCIBLE_LIB.Replace("'", "''")

        $handoffDir = Join-Path $caseRoot "session/handoffs"
        New-Item -ItemType Directory -Path $handoffDir -Force | Out-Null
        $logFile = Join-Path $caseRoot "session/F-099/pipeline.log.jsonl"
        $cbHistoryFile = Join-Path $caseRoot "session/global/circuit_breakers.jsonl"

        @"
`$ErrorActionPreference = "Stop"
`$Quiet = `$true
. '$libPath'
`$ctx = @{
    RepoRoot = '$caseRoot'
    SessionDir = Join-Path '$caseRoot' 'session'
    LogFile = '$logFile'
    CircuitBreakerHistoryFile = '$cbHistoryFile'
    TaskId = 'F-099'
    Quiet = `$true
    Handoff = [PSCustomObject]@{
        task_id = 'F-099'
        source_phase = 'grooming'
        target_phase = 'implementation'
        cumulative_handoff_count = 1
        budget_tier = 'low'
    }
    Ceiling = 6
}
`$taskDir = Join-Path `$ctx.SessionDir "F-099/grooming"
New-Item -ItemType Directory -Path `$taskDir -Force | Out-Null
'## Task List
- [ ] Required unchecked item 1
' | Set-Content -LiteralPath (Join-Path `$taskDir "task.md") -Encoding UTF8

Write-EventLog -Event "session_start" -TaskId "F-099" -Phase "grooming" -HandoffCount 1 -LogFile `$ctx.LogFile -CircuitBreakerHistoryFile `$ctx.CircuitBreakerHistoryFile

Complete-CrucibleSourceSession -Context `$ctx
"@ | Set-Content -LiteralPath $scriptPath -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $scriptPath 2>&1 })
        $output = $outputLines -join "`n"
        $exitCode = $LASTEXITCODE

        Assert-Result -Name "checklist gate exited with 2" -Condition ($exitCode -eq 2) -FailureMessage "expected exit code 2, got $exitCode. Output: $output"
        Assert-Result -Name "checklist STOP message is actionable" -Condition ($output -match "Tick the required ## Task List checkboxes") -FailureMessage "expected actionable message, got: $output"

        # Check log file
        $logExists = Test-Path $logFile
        Assert-Result -Name "log file exists" -Condition $logExists -FailureMessage "log file was not created"
        if ($logExists) {
            $entries = @(Get-Content -LiteralPath $logFile -Encoding UTF8 | ForEach-Object { $_ | ConvertFrom-Json })
            $degradedCount = @($entries | Where-Object { $_.event -eq "degraded" }).Count
            $retryCount = @($entries | Where-Object { $_.event -eq "quality_gate_retry" }).Count
            Assert-Result -Name "checklist retry event logged" -Condition ($retryCount -eq 1) -FailureMessage "expected 1 retry event, got $retryCount"
            Assert-Result -Name "no degraded event for pure checklist ordering slip" -Condition ($degradedCount -eq 0) -FailureMessage "expected 0 degraded events, got $degradedCount"
        }
    }

    $results += Run-Test -Name "D40: an unreadable gate decision does not skip merge verification" -Body {
        $caseRoot = Join-Path $tempRoot "d40-unreadable-gate-decision"
        New-Item -ItemType Directory -Path $caseRoot -Force | Out-Null
        $ctx = New-TestContext -TempRoot $caseRoot -TaskId "F-040G"

        $mainBranch = ""
        $sideHash = ""
        Push-Location $caseRoot
        try {
            git init --quiet
            git config user.name "Test"
            git config user.email "test@example.com"
            git config commit.gpgSign false
            Set-Content -LiteralPath "README.md" -Value "# d40" -Encoding UTF8
            git add README.md
            git commit -m "init" --quiet
            $mainBranch = (Invoke-ExternalCommand -AsLines { git rev-parse --abbrev-ref HEAD }).Trim()
            git checkout -b side-only --quiet
            Set-Content -LiteralPath "side.txt" -Value "side" -Encoding UTF8
            git add side.txt
            git commit -m "side" --quiet
            $sideHash = (Invoke-ExternalCommand -AsLines { git rev-parse HEAD }).Trim()
            git checkout $mainBranch --quiet
        } finally {
            Pop-Location
        }

        # The newest gate decision exists but will not parse. The flag it feeds guards the
        # whole merge verification, so reading the failure as "the gate did not pass" skipped
        # the check and reported an unmerged commit as verified.
        $gateDir = Join-Path $ctx.SessionDir "global/gate_decisions"
        New-Item -ItemType Directory -Path $gateDir -Force | Out-Null
        Set-Content -LiteralPath (Join-Path $gateDir "F-040G-20260604T120000Z.json") -Value '{"task_id":"F-040G","outcome":"accepted"' -Encoding UTF8
        New-Item -ItemType Directory -Path (Split-Path -Parent $ctx.LogFile) -Force | Out-Null

        $libPath = $CRUCIBLE_LIB.Replace("'", "''")
        $output = Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -Command @"
            `$Quiet = `$true
            `$backlogDir = '$($ctx.BacklogDir.Replace("'", "''"))'
            `$FRAMEWORK_POWERSHELL = '$(Split-Path -Parent $CRUCIBLE_LIB)'
            Set-Location '$($caseRoot.Replace("'", "''"))'
            . '$libPath'
            `$ctx = @{
                RepoRoot = '$($caseRoot.Replace("'", "''"))'
                BacklogDir = '$($ctx.BacklogDir.Replace("'", "''"))'
                SessionDir = '$($ctx.SessionDir.Replace("'", "''"))'
                WorkspacesDir = '$($ctx.WorkspacesDir.Replace("'", "''"))'
                FrameworkPowerShell = '$($ctx.FrameworkPowerShell.Replace("'", "''"))'
                LogFile = '$($ctx.LogFile.Replace("'", "''"))'
                CircuitBreakerHistoryFile = '$($ctx.CircuitBreakerHistoryFile.Replace("'", "''"))'
                Handoff = [PSCustomObject]@{
                    task_id = 'F-040G'
                    source_phase = 'deployment'
                    target_phase = 'done'
                    commit_hash = '$sideHash'
                    file_affinity = @()
                    cumulative_handoff_count = 2
                }
            }
            Test-CompletionArtifactGate -Context `$ctx
"@ 2>&1 }
        $exitCode = $LASTEXITCODE
        $outputText = $output -join "`n"
        $logContent = if (Test-Path -LiteralPath $ctx.LogFile) { Get-Content -LiteralPath $ctx.LogFile -Raw -Encoding UTF8 } else { "" }

        Assert-Result -Name "unreadable decision still runs merge verification" -Condition ($exitCode -ne 0) -FailureMessage ("an unmerged commit passed the completion gate. Exit " + $exitCode + ". Output: " + $outputText)
        Assert-Result -Name "unreadable decision names the unmerged commit" -Condition ($outputText -match "is not merged") -FailureMessage ("expected the not-merged reason. Output: " + $outputText)
        Assert-Result -Name "unreadable decision is reported as unverifiable" -Condition ($logContent -match '"kind":"unreadable_gate_decision"' -and $logContent -match '"outcome":"unverifiable"') -FailureMessage ("expected an unreadable_gate_decision degraded event. Log: " + $logContent)
    }

    $results += Run-Test -Name "D40: an unreadable gate decision does not skip backlog finalization" -Body {
        $caseRoot = Join-Path $tempRoot "d40-unreadable-finalization-decision"
        $taskId = "F-040F"
        $sessionDir = Join-Path $caseRoot ".crucible/session"
        $backlogDir = Join-Path $caseRoot ".crucible/backlog"
        $gateDir = Join-Path $sessionDir "global/gate_decisions"
        $logFile = Join-Path $sessionDir ($taskId + "/pipeline.log.jsonl")
        New-Item -ItemType Directory -Path $backlogDir, $gateDir, (Split-Path -Parent $logFile) -Force | Out-Null
        $backlogText = @"
# Backlog

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [F-040F](features/active/F-040F_test.md) | P2 | Ready for Deploy | Test | Operator |
"@
        [System.IO.File]::WriteAllText((Join-Path $backlogDir "BACKLOG.md"), $backlogText, (New-Object System.Text.UTF8Encoding $false))
        Set-Content -LiteralPath (Join-Path $gateDir "F-040F-20260902T120000Z.json") -Value '{"task_id":"F-040F","outcome":"accepted"' -Encoding UTF8

        $libPath = $CRUCIBLE_LIB.Replace("'", "''")
        $output = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -Command @"
            `$ErrorActionPreference = [System.Management.Automation.ActionPreference]::Stop
            `$Quiet = `$true
            Set-Location '$($caseRoot.Replace("'", "''"))'
            . '$libPath'
            `$ctx = @{
                RepoRoot = '$($caseRoot.Replace("'", "''"))'
                SessionDir = '$($sessionDir.Replace("'", "''"))'
                LogFile = '$($logFile.Replace("'", "''"))'
                CircuitBreakerHistoryFile = '$(Join-Path $sessionDir "global/circuit_breakers.jsonl")'
                Quiet = `$true
                Ceiling = 10
                Handoff = [PSCustomObject]@{
                    task_id = '$taskId'
                    source_phase = 'deployment'
                    target_phase = 'done'
                    cumulative_handoff_count = 2
                    budget_tier = 'low'
                }
            }
            Complete-CrucibleSourceSession -Context `$ctx
"@ })
        $exitCode = $LASTEXITCODE
        $outputText = $output -join "`n"
        $logContent = if (Test-Path -LiteralPath $logFile) { Get-Content -LiteralPath $logFile -Raw -Encoding UTF8 } else { "" }

        Assert-Result -Name "unreadable decision still enforces backlog finalization" -Condition ($exitCode -eq 2) -FailureMessage ("an unfinalized backlog passed the source-session finalization gate. Exit " + $exitCode + ". Output: " + $outputText)
        Assert-Result -Name "unreadable decision names the finalization failure" -Condition ($outputText -match "did not finalize the backlog") -FailureMessage ("expected the finalization reason. Output: " + $outputText)
        Assert-Result -Name "unreadable finalization decision is reported as unverifiable" -Condition ($logContent -match '"kind":"unreadable_gate_decision"' -and $logContent -match '"outcome":"unverifiable"') -FailureMessage ("expected an unreadable_gate_decision degraded event. Log: " + $logContent)
    }

    function Invoke-FinalizationGateCase {
        param([string]$CaseName, [string]$TaskId, [string]$BacklogRows, [bool]$ArchivedProduction = $false, [bool]$OmitBacklogFile = $false)
        $caseRoot = Join-Path $tempRoot $CaseName
        $sessionDir = Join-Path $caseRoot ".crucible/session"
        $backlogDir = Join-Path $caseRoot ".crucible/backlog"
        $gateDir = Join-Path $sessionDir "global/gate_decisions"
        $logFile = Join-Path $sessionDir ($TaskId + "/pipeline.log.jsonl")
        New-Item -ItemType Directory -Path $backlogDir, $gateDir, (Split-Path -Parent $logFile) -Force | Out-Null
        $header = "# Backlog`n`n## Active Items`n`n| ID | Priority | Status | Title | Target |`n|---|---|---|---|---|`n"
        if (-not $OmitBacklogFile) {
            [System.IO.File]::WriteAllText((Join-Path $backlogDir "BACKLOG.md"), ($header + $BacklogRows + "`n"), (New-Object System.Text.UTF8Encoding $false))
        }
        Set-Content -LiteralPath (Join-Path $gateDir ($TaskId + "-20260902T120000Z.json")) -Value ('{"task_id":"' + $TaskId + '","outcome":"accepted"}') -Encoding UTF8
        if ($ArchivedProduction) {
            $archDir = Join-Path $backlogDir "features/archived"
            New-Item -ItemType Directory -Path $archDir -Force | Out-Null
            Set-Content -LiteralPath (Join-Path $archDir ($TaskId + "_test.md")) -Value "---`nitem_id: `"$TaskId`"`nstatus: `"Production`"`n---`n# $TaskId" -Encoding UTF8
        }
        $libPath = $CRUCIBLE_LIB.Replace("'", "''")
        $output = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -Command @"
            `$ErrorActionPreference = [System.Management.Automation.ActionPreference]::Stop
            `$Quiet = `$true
            Set-Location '$($caseRoot.Replace("'", "''"))'
            . '$libPath'
            `$ctx = @{
                RepoRoot = '$($caseRoot.Replace("'", "''"))'
                SessionDir = '$($sessionDir.Replace("'", "''"))'
                LogFile = '$($logFile.Replace("'", "''"))'
                CircuitBreakerHistoryFile = '$(Join-Path $sessionDir "global/circuit_breakers.jsonl")'
                Quiet = `$true
                Ceiling = 10
                Handoff = [PSCustomObject]@{
                    task_id = '$TaskId'
                    source_phase = 'deployment'
                    target_phase = 'done'
                    cumulative_handoff_count = 2
                    budget_tier = 'low'
                }
            }
            Complete-CrucibleSourceSession -Context `$ctx
"@ 2>&1 })
        return [pscustomobject]@{ ExitCode = $LASTEXITCODE; Text = ($output -join "`n") }
    }

    $results += Run-Test -Name "I8: deployment-to-done finalization fails closed without an exact backlog row" -Body {
        $prefixOnly = Invoke-FinalizationGateCase -CaseName "i8-final-prefix" -TaskId "F-1" -BacklogRows "| [F-10](features/active/F-10_test.md) | P2 | Ready for Deploy | Test | Operator |"
        Assert-Result -Name "prefix-only row refuses" -Condition ($prefixOnly.ExitCode -eq 2 -and $prefixOnly.Text -match "no exact row for F-1") -FailureMessage ("expected exit 2 naming the missing exact row. Exit " + $prefixOnly.ExitCode + ". Output: " + $prefixOnly.Text)
        Assert-Result -Name "refusal names the remedy" -Condition ($prefixOnly.Text -match "Repair the row") -FailureMessage ("expected a remedy. Output: " + $prefixOnly.Text)

        $malformed = Invoke-FinalizationGateCase -CaseName "i8-final-malformed" -TaskId "F-1" -BacklogRows "| **F-1** | P2 | Production | Test | Operator |"
        Assert-Result -Name "malformed row refuses" -Condition ($malformed.ExitCode -eq 2 -and $malformed.Text -match "no exact row for F-1") -FailureMessage ("expected exit 2 for a malformed row. Exit " + $malformed.ExitCode + ". Output: " + $malformed.Text)

        $open = Invoke-FinalizationGateCase -CaseName "i8-final-open" -TaskId "F-1" -BacklogRows "| [F-1](features/active/F-1_test.md) | P2 | Ready for Deploy | Test | Operator |"
        Assert-Result -Name "exact non-terminal row still stops" -Condition ($open.ExitCode -eq 2 -and $open.Text -match "did not finalize the backlog") -FailureMessage ("expected the finalization stop. Exit " + $open.ExitCode + ". Output: " + $open.Text)

        $done = Invoke-FinalizationGateCase -CaseName "i8-final-done" -TaskId "F-1" -BacklogRows "| [F-1](features/archived/F-1_test.md) | P2 | Production | Test | Operator |" -ArchivedProduction $true
        Assert-Result -Name "exact terminal row advances" -Condition ($done.ExitCode -eq 0 -and $done.Text -notmatch "STOP") -FailureMessage ("expected exit 0. Exit " + $done.ExitCode + ". Output: " + $done.Text)
    }

    $results += Run-Test -Name "I11: deployment-to-done finalization fails closed without BACKLOG.md" -Body {
        $missing = Invoke-FinalizationGateCase -CaseName "i11-final-nofile" -TaskId "F-1" -BacklogRows "" -OmitBacklogFile $true
        Assert-Result -Name "missing BACKLOG.md refuses with exit 2" -Condition ($missing.ExitCode -eq 2 -and $missing.Text -match "BACKLOG\.md is missing at .*BACKLOG\.md") -FailureMessage ("expected exit 2 naming the missing path. Exit " + $missing.ExitCode + ". Output: " + $missing.Text)
        Assert-Result -Name "missing BACKLOG.md refusal names the remedy" -Condition ($missing.Text -match "Restore BACKLOG\.md with an exact row for F-1") -FailureMessage ("expected a remedy. Output: " + $missing.Text)
    }

    $results += Run-Test -Name "I8: stale-lock cleanup keeps whole-identifier semantics with separators" -Body {
        $caseRoot = Join-Path $tempRoot "i8-lock-separators"
        $ctx = New-TestContext -TempRoot $caseRoot -TaskId "F-1"
        $lockDir = Join-Path $caseRoot ".crucible/locks"
        New-Item -ItemType Directory -Path $lockDir -Force | Out-Null
        $removed = @("F-1-verification.lock", "lock-F-1_verification.lock")
        $kept = @("F-10_verification.lock", "F-1a_verification.lock", "F-1.2_verification.lock")
        foreach ($n in ($removed + $kept)) { "x" | Set-Content -LiteralPath (Join-Path $lockDir $n) -Encoding UTF8 }
        $handoffDir = Join-Path $caseRoot "handoffs"
        New-Item -ItemType Directory -Path $handoffDir -Force | Out-Null
        $handoffPath = Join-Path $handoffDir "F-1-20260530T120000Z.json"
        $handoffObj = @{ task_id = "F-1"; source_phase = "implementation"; target_phase = "verification"; cumulative_handoff_count = 1; reason = "lock test" }
        $handoffObj | ConvertTo-Json | Set-Content -LiteralPath $handoffPath -Encoding UTF8
        $ctx.LatestHandoff = Get-Item $handoffPath
        $ctx.Handoff = [PSCustomObject]$handoffObj
        $ctx.RepoRoot = $caseRoot
        Push-Location $caseRoot
        try { Normalize-CrucibleInputState -Context $ctx } finally { Pop-Location }
        foreach ($n in $removed) { Assert-Result -Name "$n removed" -Condition (-not (Test-Path -LiteralPath (Join-Path $lockDir $n))) -FailureMessage "$n is a lock for F-1 verification and must be cleaned" }
        foreach ($n in $kept) { Assert-Result -Name "$n kept" -Condition (Test-Path -LiteralPath (Join-Path $lockDir $n)) -FailureMessage "$n belongs to another task and must survive" }
    }

    $results += Run-Test -Name "Workspace cleanliness gate: start-phase probe and deploy-phase block with classification" -Body {
        $caseRoot = Join-Path $tempRoot "cleanliness-integration-test"
        New-Item -ItemType Directory -Path $caseRoot -Force | Out-Null

        # Setup mock backlog directory structure under .crucible/
        $backlogDir = Join-Path $caseRoot ".crucible/backlog"
        New-Item -ItemType Directory -Path (Join-Path $backlogDir "features/active") -Force | Out-Null
        New-Item -ItemType Directory -Path (Join-Path $backlogDir "features/archived") -Force | Out-Null
        New-Item -ItemType Directory -Path (Join-Path $backlogDir "bugs/active") -Force | Out-Null
        New-Item -ItemType Directory -Path (Join-Path $backlogDir "bugs/archived") -Force | Out-Null
        New-Item -ItemType Directory -Path (Join-Path $backlogDir "chores/active") -Force | Out-Null
        New-Item -ItemType Directory -Path (Join-Path $backlogDir "chores/archived") -Force | Out-Null

        # Create a spec file for F-100
        $specPath = Join-Path $backlogDir "features/active/F-100_test.md"
        @"
---
item_id: "F-100"
type: "Feature"
status: "Ready"
priority: "P2"
target_phase: "implementation"
created_at: "2026-06-18"
---
# F-100 Test
"@ | Set-Content -LiteralPath $specPath -Encoding UTF8

        # Create BACKLOG.md
        $backlogFile = Join-Path $backlogDir "BACKLOG.md"
        @"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 1 | F-100 |
| **P3** | 0 | - |

**Status Overview**: 1 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [F-100](features/active/F-100_test.md) | P2 | Ready | Test | Architect |
"@ | Set-Content -LiteralPath $backlogFile -Encoding UTF8

        # Setup mock dev-logs directory
        $devLogsDir = Join-Path $caseRoot ".crucible/dev-logs"
        New-Item -ItemType Directory -Path $devLogsDir -Force | Out-Null
        "## F-100`nSome valid dev log entry without secrets" | Set-Content -Path (Join-Path $devLogsDir "UNPUBLISHED_LOGS.md") -Encoding UTF8

        # Initialize a real git repo
        $originalLocation = (Get-Location).Path
        try {
            Set-Location $caseRoot
            & git init -q
            & git config user.name "Crucible Test"
            & git config user.email "test@crucible.local"
            "initial" | Set-Content -Path "dummy.txt" -Encoding UTF8
            & git add dummy.txt
            & git commit -m "initial commit" -q
        } finally {
            Set-Location $originalLocation
        }

        # Create untracked files
        # empty.tmp: zero-byte scratch file
        $null | Set-Content -Path (Join-Path $caseRoot "empty.tmp")
        # real.go: real source file with content
        "package main" | Set-Content -Path (Join-Path $caseRoot "real.go") -Encoding UTF8

        $scriptPath = Join-Path $caseRoot "run-cleanliness-test.ps1"
        $libPath = $CRUCIBLE_LIB.Replace("'", "''")
        $logFile = Join-Path $caseRoot "session/F-100/pipeline.log.jsonl"
        $cbHistoryFile = Join-Path $caseRoot "session/global/circuit_breakers.jsonl"

        # Part 1: Start-phase probe (grooming, Init = true)
        @"
`$ErrorActionPreference = "Stop"
`$Quiet = `$true
. '$libPath'
`$ctx = @{
    RepoRoot = '$caseRoot'
    SessionDir = Join-Path '$caseRoot' 'session'
    LogFile = '$logFile'
    CircuitBreakerHistoryFile = '$cbHistoryFile'
    TaskId = 'F-100'
    Quiet = `$true
    Init = `$true
    IsBootstrap = `$true
    FrameworkPowerShell = '$($REPO_ROOT.Replace("'", "''"))/powershell'
    Handoff = [PSCustomObject]@{
        task_id = 'F-100'
        source_phase = 'deployment'
        target_phase = 'grooming'
        cumulative_handoff_count = 1
        budget_tier = 'low'
    }
}

Push-Location '$caseRoot'
try {
    Invoke-RepositoryIntegrityGates -Context `$ctx
    Write-Host "PROBE_SUCCESS"
} finally {
    Pop-Location
}
"@ | Set-Content -LiteralPath $scriptPath -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $scriptPath 2>&1 })
        $output = $outputLines -join "`n"
        $exitCode = $LASTEXITCODE

        Assert-Result -Name "probe exits with 0" -Condition ($exitCode -eq 0 -and $output -match "PROBE_SUCCESS") -FailureMessage "expected probe success, got code $exitCode. Output: $output"
        Assert-Result -Name "probe outputs advisory" -Condition ($output -match "Pre-existing untracked files detected") -FailureMessage "expected advisory warning, got: $output"
        Assert-Result -Name "probe classifies empty.tmp" -Condition ($output -match "empty.tmp \[safe-to-remove") -FailureMessage "expected classification for empty.tmp, got: $output"
        Assert-Result -Name "probe classifies real.go" -Condition ($output -match "real.go \[SURFACE, do not delete\]") -FailureMessage "expected classification for real.go, got: $output"

        # Check log file for workspace_baseline event
        $logExists = Test-Path $logFile
        Assert-Result -Name "log file exists after probe" -Condition $logExists -FailureMessage "log file was not created by probe"
        if ($logExists) {
            $entries = @(Get-Content -LiteralPath $logFile -Encoding UTF8 | ForEach-Object { $_ | ConvertFrom-Json })
            $baselineEvent = @($entries | Where-Object { $_.event -eq "workspace_baseline" })[-1]
            Assert-Result -Name "workspace_baseline event logged" -Condition ($null -ne $baselineEvent) -FailureMessage "expected workspace_baseline event"
            Assert-Result -Name "baseline event contains pre-existing stray files" -Condition ($baselineEvent.notes -match "empty.tmp" -and $baselineEvent.notes -match "real.go") -FailureMessage ("expected stray files in notes, got: " + $baselineEvent.notes)
        }

        # Part 2: Deploy-phase cleanliness gate (deployment, target done, Init = false)
        # Re-create script to run deploy cleanliness gate
        @"
`$ErrorActionPreference = "Stop"
`$Quiet = `$true
. '$libPath'
`$ctx = @{
    RepoRoot = '$caseRoot'
    SessionDir = Join-Path '$caseRoot' 'session'
    LogFile = '$logFile'
    CircuitBreakerHistoryFile = '$cbHistoryFile'
    TaskId = 'F-100'
    Quiet = `$true
    Init = `$false
    IsBootstrap = `$false
    FrameworkPowerShell = '$($REPO_ROOT.Replace("'", "''"))/powershell'
    Handoff = [PSCustomObject]@{
        task_id = 'F-100'
        source_phase = 'deployment'
        target_phase = 'done'
        cumulative_handoff_count = 1
        budget_tier = 'low'
    }
}

Push-Location '$caseRoot'
try {
    Invoke-RepositoryIntegrityGates -Context `$ctx
    Write-Host "DEPLOY_SUCCESS_SHOULD_HAVE_BLOCKED"
} finally {
    Pop-Location
}
"@ | Set-Content -LiteralPath $scriptPath -Encoding UTF8

        $outputLines2 = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $scriptPath 2>&1 })
        $output2 = $outputLines2 -join "`n"
        $exitCode2 = $LASTEXITCODE

        Assert-Result -Name "deploy gate blocks with 2" -Condition ($exitCode2 -eq 2) -FailureMessage "expected exit code 2, got $exitCode2. Output: $output2"
        Assert-Result -Name "deploy gate output contains STOP message" -Condition ($output2 -match "Workspace is not clean") -FailureMessage "expected stop message, got: $output2"
        Assert-Result -Name "deploy gate output contains remedy" -Condition ($output2 -match "STASH or SURFACE untracked non-private files") -FailureMessage "expected remedy instructions, got: $output2"
        Assert-Result -Name "deploy gate classifies empty.tmp" -Condition ($output2 -match "empty.tmp \[safe-to-remove") -FailureMessage "expected classification for empty.tmp, got: $output2"
        Assert-Result -Name "deploy gate classifies real.go" -Condition ($output2 -match "real.go \[SURFACE, do not delete\]") -FailureMessage "expected classification for real.go, got: $output2"
    }

} finally {
    Remove-Item -LiteralPath $tempRoot -Recurse -Force -ErrorAction SilentlyContinue
}

$failed = @($results | Where-Object { -not $_ }).Count
if ($failed -gt 0) {
    Write-Host ("`n$failed Crucible gate test(s) failed.") -ForegroundColor Red
    exit 1
}
Write-Host "`nAll Crucible gate tests passed." -ForegroundColor Green
exit 0
