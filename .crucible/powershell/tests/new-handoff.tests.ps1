$ErrorActionPreference = "Stop"
Set-StrictMode -Version Latest

$realRepoRoot = (Resolve-Path -Path "$PSScriptRoot/../..").Path
. (Join-Path $realRepoRoot "powershell/lib/platform.ps1")
$generator = Join-Path $realRepoRoot "powershell/new-handoff.ps1"
$schemaPath = Join-Path $realRepoRoot "schemas/handoff.schema.json"

# Isolate execution in a temp directory to prevent repo-root test pollution
$origLocation = Get-Location
. (Join-Path $PSScriptRoot '_harness.ps1')
$tempRoot = New-TestFixtureRoot -NameHint "new-handoff"

# Copy the powershell directory so relative file path artifacts exist for testing
Copy-Item -Path (Join-Path $realRepoRoot "powershell") -Destination (Join-Path $tempRoot "powershell") -Recurse -Force | Out-Null

# Set REPO_ROOT to temp root so new-handoff.ps1 resolves its target path to the temp directory
$REPO_ROOT = $tempRoot

Set-Location -LiteralPath $tempRoot

$handoffDir = ".crucible/session/handoffs"
$testTaskPrefix = "{task_id}"
$createdFiles = @()
$createdSpecFiles = @()

function Invoke-Test {
    param(
        [Parameter(Mandatory = $true)][string]$Name,
        [Parameter(Mandatory = $true)][scriptblock]$Script
    )
    if (-not (Test-SelectedCase $Name)) { return }
    Write-Host "`n[TEST] $Name" -ForegroundColor Cyan
    & $Script
    Write-Host "[PASS] $Name" -ForegroundColor Green
}

function New-TestTaskId {
    param([string]$Suffix)
    return "$testTaskPrefix-$Suffix"
}

function Register-TaskId {
    param([string]$TaskId)
    $backlogDir = Join-Path $tempRoot ".crucible/backlog"
    if (-not (Test-Path -LiteralPath $backlogDir)) {
        New-Item -ItemType Directory -Path $backlogDir -Force | Out-Null
    }
    $backlogFile = Join-Path $backlogDir "BACKLOG.md"
    $content = ""
    if (Test-Path -LiteralPath $backlogFile) {
        $content = Get-Content -LiteralPath $backlogFile -Raw -Encoding UTF8
    }
    if ($content -notmatch ('(?m)^\|\s*' + [regex]::Escape($TaskId) + '\s*\|')) {
        $content += "`n| $TaskId | Ready | Test |"
        $content | Set-Content -LiteralPath $backlogFile -Encoding UTF8
    }
}

function Invoke-Generator {
    param([hashtable]$InputArgs, [switch]$NoRegister)
    if ($InputArgs.ContainsKey("TaskId") -and -not $NoRegister) {
        Register-TaskId $InputArgs.TaskId
    }
    $savedError = [Console]::Error
    $diagnostics = [IO.StringWriter]::new()
    try {
        [Console]::SetError($diagnostics)
        $global:LASTEXITCODE = 0
        $output = Invoke-ExternalCommand -AsLines { & $generator @InputArgs 2>&1 }
        return @{
            ExitCode = $global:LASTEXITCODE
            Output   = ($output -join "`n") + $diagnostics.ToString()
        }
    } catch {
        return @{
            ExitCode = 1
            Output   = $_.Exception.Message
        }
    } finally {
        [Console]::SetError($savedError)
        $diagnostics.Dispose()
    }
}




function Track-HandoffFile {
    param([string]$TaskId)
    $latest = Get-ChildItem -Path $handoffDir -Filter ($TaskId + "-*.json") -ErrorAction SilentlyContinue |
        Sort-Object Name -Descending |
        Select-Object -First 1
    if ($null -ne $latest) {
        $script:createdFiles += $latest.FullName
        return $latest.FullName
    }
    return $null
}

# pwsh renders an uncaught 'throw' via ConciseView: ANSI color codes plus word-wrapping
# to the host width, with '|' gutters on continuation lines. A long thrown message (e.g.
# new-handoff's ProjectRoot-resolution error) gets split mid-phrase, so a literal -match
# against the raw stderr fails on Linux while passing on Windows PowerShell 5.1 (no ANSI,
# no wrap). Normalize before matching: strip ANSI, then collapse every run of non-word
# characters (newlines, gutters, punctuation, spaces) to a single space.
function ConvertTo-NormalizedOutput {
    param([string]$Text)
    if ([string]::IsNullOrEmpty($Text)) { return "" }
    $noAnsi = $Text -replace "$([char]0x1b)\[[0-9;]*m", ''
    return ($noAnsi -replace '[^\w]+', ' ').Trim()
}

try {
    Invoke-Test -Name "grooming->implementation success" -Script {
        $taskId = New-TestTaskId "GA"
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "grooming"
            Target = "implementation"
            Reason = "groomer handoff test"
            PromptVersion = "implementation_prompt-v21"
            Artifacts = @("powershell/crucible.ps1")
            FileAffinity = @("powershell/", "schemas/handoff.schema.json")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -ne 0) {
            throw "Generator failed: $($result.Output)"
        }
        $path = Track-HandoffFile -TaskId $taskId
        if (-not $path) { throw "No handoff file created for $taskId" }
        $obj = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json
        if ($obj.source_phase -ne "grooming" -or $obj.target_phase -ne "implementation") {
            throw "Unexpected transition payload in $path"
        }
        if (-not $obj.PSObject.Properties["file_affinity"]) {
            throw "Expected file_affinity for groomer payload"
        }
    }

    Invoke-Test -Name "reviewer->operator success with reviewer checks" -Script {
        $taskId = New-TestTaskId "RO"
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "verification"
            Target = "deployment"
            Reason = "review complete"
            PromptVersion = "reviewer_prompt-v1"
            SessionCycleId = "cycle-test"
            Artifacts = @("powershell/crucible.ps1")
            ReviewerChecksPassed = @("tests_pass", "vet_pass", "acceptance_criteria_met", "scope_bounded", "no_regressions", "no_hard_mandates_violated")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -ne 0) {
            throw "Generator failed: $($result.Output)"
        }
        $path = Track-HandoffFile -TaskId $taskId
        if (-not $path) { throw "No handoff file created for $taskId" }
        $obj = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json
        if (@($obj.reviewer_checks_passed).Count -ne 6) {
            throw "Expected six reviewer_checks_passed items in $path"
        }
    }

    # Item 136: the prompt and SOP pass the checks as one comma-joined string, which
    # pwsh -File binds as a single-element array.
    Invoke-Test -Name "verification->deployment splits a comma-joined -ReviewerChecksPassed" -Script {
        $taskId = New-TestTaskId "RJ"
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "verification"
            Target = "deployment"
            Reason = "review complete"
            PromptVersion = "reviewer_prompt-v1"
            SessionCycleId = "cycle-test"
            Artifacts = @("powershell/crucible.ps1")
            ReviewerChecksPassed = @("tests_pass,vet_pass,acceptance_criteria_met, scope_bounded,no_regressions,no_hard_mandates_violated")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -ne 0) {
            throw "Generator failed: $($result.Output)"
        }
        $path = Track-HandoffFile -TaskId $taskId
        if (-not $path) { throw "No handoff file created for $taskId" }
        $obj = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json
        $checks = @($obj.reviewer_checks_passed)
        if ($checks.Count -ne 6 -or $checks -contains "tests_pass,vet_pass,acceptance_criteria_met, scope_bounded,no_regressions,no_hard_mandates_violated" -or $checks[3] -ne "scope_bounded") {
            throw ("Expected six split and trimmed checks, got: " + ($checks -join " | "))
        }
    }

    Invoke-Test -Name "verification->deployment refuses an incomplete -ReviewerChecksPassed" -Script {
        $taskId = New-TestTaskId "RM"
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "verification"
            Target = "deployment"
            Reason = "review complete"
            PromptVersion = "reviewer_prompt-v1"
            SessionCycleId = "cycle-test"
            Artifacts = @("powershell/crucible.ps1")
            ReviewerChecksPassed = @("tests_pass,vet_pass")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -eq 0) {
            throw "Expected the generator to refuse two of six checks. Output: $($result.Output)"
        }
        if ((ConvertTo-NormalizedOutput $result.Output) -notmatch 'no_hard_mandates_violated') {
            throw "Expected the refusal to name a missing check. Output: $($result.Output)"
        }
        if (Track-HandoffFile -TaskId $taskId) { throw "A refused handoff was written for $taskId" }
    }

    # Item 162: a hand-written bootstrap on a cold task has no handoff or task.md to
    # take a cycle id from, and validation refused the empty one.
    Invoke-Test -Name "cold deployment->grooming bootstrap defaults session_cycle_id to initial" -Script {
        $taskId = New-TestTaskId "CB"
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "deployment"
            Target = "grooming"
            Reason = "Initial task bootstrap"
            BudgetTier = "low"
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -ne 0) {
            throw "Generator failed: $($result.Output)"
        }
        $path = Track-HandoffFile -TaskId $taskId
        if (-not $path) { throw "No handoff file created for $taskId" }
        $obj = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json
        if ($obj.session_cycle_id -ne "initial") {
            throw "Expected session_cycle_id 'initial', got '$($obj.session_cycle_id)'"
        }
    }

    Invoke-Test -Name "cold non-deployment handoff without a cycle id fails and leaves no .tmp" -Script {
        $taskId = New-TestTaskId "CT"
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "implementation"
            Target = "verification"
            Reason = "cold implementation handoff"
            Artifacts = @("powershell/crucible.ps1")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -eq 0) {
            throw "Expected validation to refuse an empty session_cycle_id. Output: $($result.Output)"
        }
        if ((ConvertTo-NormalizedOutput $result.Output) -notmatch 'requires session_cycle_id') {
            throw "Expected the refusal to name session_cycle_id. Output: $($result.Output)"
        }
        if (Track-HandoffFile -TaskId $taskId) { throw "A refused handoff was written for $taskId" }
        $leftover = @(Get-ChildItem -Path $handoffDir -Filter ($taskId + "-*.tmp") -ErrorAction SilentlyContinue)
        if ($leftover.Count -gt 0) { throw ("Validation failure left " + $leftover[0].Name) }
    }

    Invoke-Test -Name "researcher->groomer success with human decisions" -Script {
        $taskId = New-TestTaskId "RH"
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "research"
            Target = "grooming"
            Reason = "research complete with human decisions"
            PromptVersion = "researcher_prompt-v1"
            Artifacts = @("powershell/crucible.ps1")
            HumanApproved = @("alice", "bob")
            HumanDeferred = @("carol")
            HumanRejected = @("dave")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -ne 0) { throw "Generator failed: $($result.Output)" }
        $path = Track-HandoffFile -TaskId $taskId
        if (-not $path) { throw "No handoff file created for $taskId" }
        $obj = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json
        if ($obj.source_phase -ne "research" -or $obj.target_phase -ne "grooming") { throw "Unexpected transition payload in $path" }
        if (-not $obj.human_decisions) { throw "Expected human_decisions object" }
        if ($obj.human_decisions.approved.Count -ne 2) { throw "Expected 2 approved entries" }
    }

    Invoke-Test -Name "schema failure path (researcher->groomer missing human_decisions)" -Script {
        $taskId = New-TestTaskId "FAIL"
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "research"
            Target = "grooming"
            Reason = "research complete"
            PromptVersion = "researcher_prompt-v1"
            Artifacts = @("powershell/crucible.ps1")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -eq 0) {
            throw "Expected failure but generator succeeded"
        }
        if ($result.Output -notmatch "Schema validation failed") {
            throw "Expected schema validation failure message, got: $($result.Output)"
        }
    }

    Invoke-Test -Name "budget tier defaults from spec when not provided" -Script {
        $taskId = New-TestTaskId "BUDGET-DEFAULT"
        $specPath = ".crucible/backlog/chores/active/$($taskId).md"
        New-Item -ItemType Directory -Path (Split-Path -Parent $specPath) -Force | Out-Null
        @"
---
item_id: "$taskId"
type: "Chore"
status: "Ready"
target_phase: "implementation"
priority: "P2"
created_at: "2026-04-28"
budget_tier: "low"
---
"@ | Set-Content -LiteralPath $specPath -Encoding UTF8
        $script:createdSpecFiles += $specPath

        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "grooming"
            Target = "implementation"
            Reason = "budget default test"
            PromptVersion = "groomer_prompt-v16"
            Artifacts = @($specPath)
            FileAffinity = @("powershell/")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -ne 0) {
            throw "Generator failed: $($result.Output)"
        }
        $path = Track-HandoffFile -TaskId $taskId
        if (-not $path) { throw "No handoff file created for $taskId" }
        $obj = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json
        if ($obj.budget_tier -ne "low") {
            throw "Expected budget_tier=low, got: $($obj.budget_tier)"
        }
    }

    Invoke-Test -Name "extended budget tier is accepted by generator" -Script {
        $taskId = New-TestTaskId "BUDGET-EXTENDED"
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "grooming"
            Target = "implementation"
            Reason = "extended budget test"
            PromptVersion = "groomer_prompt-v16"
            BudgetTier = "extended"
            Artifacts = @("powershell/crucible.ps1")
            FileAffinity = @("powershell/")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -ne 0) {
            throw "Generator failed: $($result.Output)"
        }
        $path = Track-HandoffFile -TaskId $taskId
        if (-not $path) { throw "No handoff file created for $taskId" }
        $obj = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json
        if ($obj.budget_tier -ne "extended") {
            throw "Expected budget_tier=extended, got: $($obj.budget_tier)"
        }
    }

    Invoke-Test -Name "-FileAffinity entry with a quote character is refused and names the entry" -Script {
        # B-012's Groomer passed -FileAffinity through a nested pwsh -Command, and the escaped
        # quotes reached the script as characters.
        foreach ($case in @(
            @{ Suffix = "AFF-DQ"; Entry = '"internal/app/"'; Named = "internal app" },
            @{ Suffix = "AFF-SQ"; Entry = "'internal/tools/'"; Named = "internal tools" }
        )) {
            $taskId = New-TestTaskId $case.Suffix
            $result = Invoke-Generator -InputArgs @{
                TaskId = $taskId
                Source = "grooming"
                Target = "implementation"
                Reason = "quoted affinity"
                PromptVersion = "groomer_prompt-v16"
                Artifacts = @("powershell/crucible.ps1")
                FileAffinity = @(("powershell/," + $case.Entry))
                SchemaPath = $schemaPath
            }
            if ($result.ExitCode -eq 0) { throw "Expected refusal for -FileAffinity $($case.Entry), but the generator succeeded" }
            $normalized = ConvertTo-NormalizedOutput $result.Output
            if ($normalized -notmatch "FileAffinity entry contains a quote character") { throw "Expected the quote refusal message, got: $($result.Output)" }
            if ($normalized -notmatch $case.Named) { throw "Refusal should name the entry $($case.Entry), got: $($result.Output)" }
            if ($normalized -match "powershell") { throw "Refusal should name only the quoted entry, got: $($result.Output)" }
            if (Track-HandoffFile -TaskId $taskId) { throw "A refused -FileAffinity must not write a handoff for $taskId" }
        }
    }

    # Item 174: gobot R-040 passed -SuspiciousContent none twice, and each stored "none"
    # tripped the human_escalation breaker.
    Invoke-Test -Name "-SuspiciousContent that reads as 'nothing found' is refused" -Script {
        foreach ($value in @("none", "N/A", "None found")) {
            $taskId = New-TestTaskId ("SUSP-" + ($value -replace '[^A-Za-z]', ''))
            $result = Invoke-Generator -InputArgs @{
                TaskId = $taskId
                Source = "grooming"
                Target = "implementation"
                Reason = "sentinel suspicious content"
                PromptVersion = "groomer_prompt-v16"
                Artifacts = @("powershell/crucible.ps1")
                FileAffinity = @("powershell/")
                SuspiciousContent = $value
                SchemaPath = $schemaPath
            }
            if ($result.ExitCode -eq 0) { throw "Expected refusal for -SuspiciousContent '$value', but the generator succeeded" }
            if ((ConvertTo-NormalizedOutput $result.Output) -notmatch "reads as nothing found") { throw "Expected the sentinel refusal message, got: $($result.Output)" }
            if (Track-HandoffFile -TaskId $taskId) { throw "A refused -SuspiciousContent must not write a handoff for $taskId" }
        }
    }

    # Item 169: C-390's Architect passed quoted artifact paths through a native pwsh call.
    # The handoff was written, and only the next crucible.ps1 run caught the paths.
    Invoke-Test -Name "-Artifacts entry with a quote character is refused and names the exact value" -Script {
        $taskId = New-TestTaskId "ART-SQ"
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "implementation"
            Target = "verification"
            Reason = "quoted artifact"
            SessionCycleId = "cycle-test"
            Artifacts = @("powershell/crucible.ps1", "'powershell/new-handoff.ps1'")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -eq 0) { throw "Expected refusal for a quoted -Artifacts entry, but the generator succeeded" }
        if ($result.Output -notmatch "Artifacts entry contains a quote character") { throw "Expected the quote refusal message, got: $($result.Output)" }
        if ($result.Output -notmatch [regex]::Escape("['powershell/new-handoff.ps1']")) { throw "Refusal should show the exact value received, got: $($result.Output)" }
        if ($result.Output -match [regex]::Escape("[powershell/crucible.ps1]")) { throw "Refusal should name only the quoted entry, got: $($result.Output)" }
        if (Track-HandoffFile -TaskId $taskId) { throw "A refused -Artifacts must not write a handoff for $taskId" }
    }

    Invoke-Test -Name "-Artifacts entry that does not exist is refused and names it" -Script {
        $taskId = New-TestTaskId "ART-MISS"
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "implementation"
            Target = "verification"
            Reason = "missing artifact"
            SessionCycleId = "cycle-test"
            Artifacts = @("powershell/crucible.ps1,docs/NO_SUCH_FILE.md")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -eq 0) { throw "Expected refusal for a nonexistent -Artifacts entry, but the generator succeeded" }
        if ($result.Output -notmatch "Artifacts entry does not exist") { throw "Expected the missing-artifact refusal message, got: $($result.Output)" }
        if ($result.Output -notmatch [regex]::Escape("[docs/NO_SUCH_FILE.md]")) { throw "Refusal should name the missing entry, got: $($result.Output)" }
        if (Track-HandoffFile -TaskId $taskId) { throw "A refused -Artifacts must not write a handoff for $taskId" }
    }

    Invoke-Test -Name "-FileAffinity accepts separate and comma-joined unquoted paths" -Script {
        $taskId = New-TestTaskId "AFF-OK"
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "grooming"
            Target = "implementation"
            Reason = "unquoted affinity"
            PromptVersion = "groomer_prompt-v16"
            Artifacts = @("powershell/crucible.ps1")
            FileAffinity = @("internal/app/, internal/tools/", "schemas/handoff.schema.json")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -ne 0) { throw "Generator failed: $($result.Output)" }
        $path = Track-HandoffFile -TaskId $taskId
        if (-not $path) { throw "No handoff file created for $taskId" }
        $affinity = @((Get-Content -LiteralPath $path -Raw | ConvertFrom-Json).file_affinity)
        $expected = @("internal/app/", "internal/tools/", "schemas/handoff.schema.json")
        if (($affinity -join "|") -ne ($expected -join "|")) { throw "Expected file_affinity $($expected -join ', '), got: $($affinity -join ', ')" }
    }

    Invoke-Test -Name "groomer->reviewer success (Stub-Only Close-Out stub-only pass)" -Script {
        $taskId = New-TestTaskId "GR"
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "grooming"
            Target = "verification"
            Reason = "Stub-Only Close-Out: stub rows filed, parent task closed - no implementation work"
            PromptVersion = "groomer-sop-v1"
            Artifacts = @("powershell/crucible.ps1")
            StubSpecsCreated = @("backlog/features/active/F-001_Stub.md")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -ne 0) {
            throw "Generator failed: $($result.Output)"
        }
        $path = Track-HandoffFile -TaskId $taskId
        if (-not $path) { throw "No handoff file created for $taskId" }
        $obj = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json
        if ($obj.source_phase -ne "grooming" -or $obj.target_phase -ne "verification") {
            throw "Unexpected transition in $path"
        }
        if ($null -eq $obj.stub_specs_created -or $obj.stub_specs_created.Count -eq 0 -or $obj.stub_specs_created[0] -ne "backlog/features/active/F-001_Stub.md") {
            throw "Expected stub_specs_created to contain mock spec, got: $($obj.stub_specs_created)"
        }
        $validationResult = Invoke-ExternalCommand -AsLines { & "$REPO_ROOT/powershell/validate-handoff.ps1" -HandoffFile $path -SchemaPath $schemaPath 2>&1 }
        $validationJson = $validationResult | Where-Object { $_ -match '^\{' } | Select-Object -First 1
        if (-not $validationJson) { throw "Validator produced no JSON output" }
        $validated = $validationJson | ConvertFrom-Json
        if (-not $validated.ok) {
            throw "Validator rejected groomer->reviewer handoff: $($validated.message)"
        }
    }

    Invoke-Test -Name "groomer->reviewer rejected when stub_specs_created missing" -Script {
        $taskId = New-TestTaskId "GR-MISSING-STUB"
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "grooming"
            Target = "verification"
            Reason = "should fail - stub_specs_created is required"
            PromptVersion = "groomer-sop-v1"
            Artifacts = @("powershell/crucible.ps1")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -eq 0) {
            $path = Track-HandoffFile -TaskId $taskId
            throw "Expected failure but generator succeeded - file: $path"
        }
        if ($result.Output -notmatch "Schema validation failed") {
            throw "Expected schema validation failure, got: $($result.Output)"
        }
    }

    Invoke-Test -Name "groomer->reviewer rejected when reviewer_checks_passed present" -Script {
        $taskId = New-TestTaskId "GR-INVALID"
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "grooming"
            Target = "verification"
            Reason = "should fail - reviewer_checks_passed not allowed from groomer"
            PromptVersion = "groomer-sop-v1"
            Artifacts = @("powershell/crucible.ps1")
            StubSpecsCreated = @("backlog/features/active/F-001_Stub.md")
            ReviewerChecksPassed = @("tests_pass", "vet_pass", "acceptance_criteria_met", "scope_bounded", "no_regressions", "no_hard_mandates_violated")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -eq 0) {
            $path = Track-HandoffFile -TaskId $taskId
            throw "Expected failure but generator succeeded - file: $path"
        }
        if ($result.Output -notmatch "Schema validation failed") {
            throw "Expected schema validation failure, got: $($result.Output)"
        }
    }

    Invoke-Test -Name "budget tier mismatch is rejected by validator" -Script {
        $taskId = New-TestTaskId "BUDGET-MISMATCH"
        $specPath = ".crucible/backlog/chores/active/$($taskId).md"
        New-Item -ItemType Directory -Path (Split-Path -Parent $specPath) -Force | Out-Null
        @"
---
item_id: "$taskId"
type: "Chore"
status: "Ready"
target_phase: "implementation"
priority: "P2"
created_at: "2026-04-28"
budget_tier: "low"
---
"@ | Set-Content -LiteralPath $specPath -Encoding UTF8
        $script:createdSpecFiles += $specPath

        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "grooming"
            Target = "implementation"
            Reason = "budget mismatch test"
            PromptVersion = "groomer_prompt-v16"
            BudgetTier = "high"
            Artifacts = @($specPath)
            FileAffinity = @("powershell/")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -eq 0) {
            throw "Expected mismatch failure but generator succeeded"
        }
        if ($result.Output -notmatch "budget_tier_mismatch") {
            throw "Expected budget_tier_mismatch, got: $($result.Output)"
        }
    }

    Invoke-Test -Name "invalid budget tier is rejected without spec lookup" -Script {
        $taskId = New-TestTaskId "BUDGET-INVALID"
        $handoffPath = Join-Path $handoffDir "$taskId-20260530T120000Z.json"
        New-Item -ItemType Directory -Path (Split-Path -Parent $handoffPath) -Force | Out-Null
        [ordered]@{
            task_id = $taskId
            source_phase = "grooming"
            target_phase = "implementation"
            reason = "invalid budget test"
            generated_by = "new-handoff.ps1"
            tool_version = "1.0.0"
            handoff_retry_count = 0
            review_strike_count = 0
            rebase_count = 0
            budget_tier = "standard"
            cumulative_handoff_count = 2
            prompt_version = "groomer_prompt-v16"
            session_cycle_id = "cycle-invalid"
            artifacts = @("powershell/crucible.ps1")
            file_affinity = @("powershell/")
        } | ConvertTo-Json -Depth 10 | Set-Content -LiteralPath $handoffPath -Encoding UTF8
        $script:createdFiles += $handoffPath

        $result = Invoke-ExternalCommand {
            & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File "$REPO_ROOT/powershell/validate-handoff.ps1" -HandoffFile $handoffPath -SchemaPath $schemaPath
        }

        if ($result.ExitCode -eq 0) {
            throw "Expected invalid budget tier failure but validator passed"
        }
        if ($result.Output -notmatch "invalid_budget_tier") {
            throw "Expected invalid_budget_tier, got: $($result.Output)"
        }
        if ($result.Output -match "budget_tier_mismatch") {
            throw "Invalid tier should not depend on spec mismatch, got: $($result.Output)"
        }
    }

    Invoke-Test -Name "validate-handoff rejects hand-authored handoff lacking provenance" -Script {
        $taskId = New-TestTaskId "NO-PROVENANCE"
        $handoffPath = [System.IO.Path]::Combine($handoffDir, "$taskId-20260526T120000Z.json")
        @{
            task_id = $taskId
            source_phase = "grooming"
            target_phase = "implementation"
            reason = "hand-authored"
            handoff_retry_count = 0
            budget_tier = "low"
            cumulative_handoff_count = 1
            prompt_version = "1.0.0"
            artifacts = @("powershell/crucible.ps1")
            file_affinity = @("powershell/")
        } | ConvertTo-Json -Depth 10 | Set-Content -LiteralPath $handoffPath -Encoding UTF8
        $script:createdFiles += $handoffPath

        $result = Invoke-ExternalCommand {
            & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File "$REPO_ROOT/powershell/validate-handoff.ps1" -HandoffFile $handoffPath -SchemaPath $schemaPath
        }

        if ($result.ExitCode -eq 0) {
            throw "Expected provenance failure but validator passed"
        }
        if ($result.Output -notmatch "handoff_not_tool_generated") {
            throw "Expected handoff_not_tool_generated, got: $($result.Output)"
        }
    }

    Invoke-Test -Name "validate-handoff rejects invalid tool_version" -Script {
        $taskId = New-TestTaskId "BAD-TOOL-VERSION"
        $handoffPath = [System.IO.Path]::Combine($handoffDir, "$taskId-20260526T120000Z.json")
        @{
            task_id = $taskId
            source_phase = "grooming"
            target_phase = "implementation"
            reason = "bad version"
            generated_by = "new-handoff.ps1"
            tool_version = "2.0.0"
            handoff_retry_count = 0
            budget_tier = "low"
            cumulative_handoff_count = 1
            prompt_version = "1.0.0"
            artifacts = @("powershell/crucible.ps1")
            file_affinity = @("powershell/")
        } | ConvertTo-Json -Depth 10 | Set-Content -LiteralPath $handoffPath -Encoding UTF8
        $script:createdFiles += $handoffPath

        $result = Invoke-ExternalCommand {
            & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File "$REPO_ROOT/powershell/validate-handoff.ps1" -HandoffFile $handoffPath -SchemaPath $schemaPath
        }

        if ($result.ExitCode -eq 0) {
            throw "Expected tool_version failure but validator passed"
        }
        if ($result.Output -notmatch "handoff_not_tool_generated") {
            throw "Expected handoff_not_tool_generated, got: $($result.Output)"
        }
    }

    Invoke-Test -Name "fails when TaskId not in BACKLOG.md" -Script {
        $taskId = New-TestTaskId "NOT-IN-BACKLOG"
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "grooming"
            Target = "implementation"
            Reason = "should fail because not in backlog"
            SchemaPath = $schemaPath
        } -NoRegister
        if ($result.ExitCode -eq 0) {
            throw "Expected failure for task not in backlog, but succeeded"
        }
        if ((ConvertTo-NormalizedOutput $result.Output) -notmatch "not found in the bundle") {
            throw "Expected backlog search failure message, got: $($result.Output)"
        }
    }

    Invoke-Test -Name "fails when TaskId is only a prefix of another BACKLOG.md row" -Script {
        $taskId = New-TestTaskId "PREFIX-ONLY"
        Register-TaskId ($taskId + "0")
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "grooming"
            Target = "implementation"
            Reason = "only a look-alike row exists"
            SchemaPath = $schemaPath
        } -NoRegister
        if ($result.ExitCode -eq 0) {
            throw "Expected refusal for an ID that is only a prefix of another row, but succeeded"
        }
        if ((ConvertTo-NormalizedOutput $result.Output) -notmatch ("no exact row for " + (ConvertTo-NormalizedOutput $taskId) + " A row must start with")) {
            throw "Expected the missing exact row and remedy, got: $($result.Output)"
        }
    }

    Invoke-Test -Name "missing exact row refuses with exit 2, not a catchable throw" -Script {
        $taskId = New-TestTaskId "EXIT-TWO"
        Register-TaskId ($taskId + "0")
        $script = Join-Path $tempRoot "exit-two-runner.ps1"
        @(
            "param(`$Generator, `$TaskId, `$SchemaPath, `$Root)",
            "`$ErrorActionPreference = 'Stop'",
            "try {",
            "    `$global:LASTEXITCODE = 0",
            "    & `$Generator -TaskId `$TaskId -Source grooming -Target implementation -Reason x -SchemaPath `$SchemaPath -ProjectRoot `$Root 2>&1 | Out-Null",
            "    Write-Output ('CALLER_LASTEXIT=' + `$LASTEXITCODE)",
            "} catch { Write-Output ('CALLER_CAUGHT=' + `$_.Exception.Message) }"
        ) | Set-Content -LiteralPath $script -Encoding UTF8
        $inProc = Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -File $script $generator $taskId $schemaPath $tempRoot 2>&1 }
        $text = $inProc -join "`n"
        if ($text -match "CALLER_CAUGHT" -or $text -notmatch "CALLER_LASTEXIT=2") {
            throw "Expected an in-process caller to see exit 2 without a catch, got: $text"
        }
        $child = Invoke-ExternalCommand {
            & (Get-PwshCommand) -NoProfile -File $generator -TaskId $taskId -Source grooming -Target implementation -Reason x -SchemaPath $schemaPath -ProjectRoot $tempRoot
        }
        if ($child.ExitCode -ne 2) {
            throw "Expected exit code exactly 2, got $($child.ExitCode): $($child.Output)"
        }
    }

    Invoke-Test -Name "fails when ProjectRoot is omitted and CWD has no backlog" -Script {
        $taskId = New-TestTaskId "CWD-FAIL"
        
        # Temporarily switch to a completely fresh directory without backlog/config
        $emptyTempDir = New-TestFixtureRoot -NameHint "new-handoff-cwd-fail"
        $detached = Join-Path $emptyTempDir "detached"
        New-Item -ItemType Directory -Path $detached | Out-Null
        Copy-Item -LiteralPath $generator -Destination $detached
        Copy-Item -LiteralPath (Join-Path $realRepoRoot "powershell/lib") `
            -Destination $detached -Recurse
        $detachedGenerator = Join-Path $detached "new-handoff.ps1"
        $origLoc = Get-Location
        Set-Location -LiteralPath $emptyTempDir
        
        try {
            $result = Invoke-ExternalCommand {
                & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $detachedGenerator `
                    -TaskId $taskId `
                    -Source "grooming" `
                    -Target "implementation" `
                    -Reason "should fail CWD fallback" `
                    -SchemaPath $schemaPath
            }
        } finally {
            Set-Location -LiteralPath $origLoc
            if (Test-Path -LiteralPath $emptyTempDir) {
                Remove-Item -Recurse -Force -LiteralPath $emptyTempDir -ErrorAction SilentlyContinue
            }
        }
        
        if ($result.ExitCode -eq 0) {
            throw "Expected failure when ProjectRoot omitted and CWD has no backlog, but succeeded. Output: $($result.Output)"
        }
        $derivedParent = Split-Path -Path (Split-Path -Path $detachedGenerator -Parent) -Parent
        $isBundle = (Split-Path -Path $derivedParent -Leaf) -eq ".crucible"
        if ($isBundle) {
            if ((ConvertTo-NormalizedOutput $result.Output) -notmatch "not found in the bundle") {
                throw "Expected bundle root search failure message, got: $($result.Output)"
            }
        } else {
            if ((ConvertTo-NormalizedOutput $result.Output) -notmatch "not a valid Crucible project") {
                throw "Expected CWD validation failure message, got: $($result.Output)"
            }
        }
    }

    Invoke-Test -Name "file affinity falls back to spec frontmatter when not provided" -Script {
        $taskId = New-TestTaskId "AFFINITY-SPEC"
        $specPath = ".crucible/backlog/chores/active/$($taskId)_Spec_Affinity.md"
        New-Item -ItemType Directory -Path (Split-Path -Parent $specPath) -Force | Out-Null
        @"
---
item_id: "$taskId"
type: "Chore"
status: "Ready"
target_phase: "implementation"
priority: "P2"
created_at: "2026-04-28"
file_affinity: ["internal/cron/", "internal/config/"]
budget_tier: "low"
---
"@ | Set-Content -LiteralPath $specPath -Encoding UTF8
        $script:createdSpecFiles += $specPath

        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "grooming"
            Target = "implementation"
            Reason = "affinity spec fallback test"
            PromptVersion = "groomer_prompt-v16"
            Artifacts = @($specPath)
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -ne 0) {
            throw "Generator failed: $($result.Output)"
        }
        $path = Track-HandoffFile -TaskId $taskId
        if (-not $path) { throw "No handoff file created for $taskId" }
        $obj = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json
        if ($obj.file_affinity.Count -ne 2 -or $obj.file_affinity[0] -ne "internal/cron/" -or $obj.file_affinity[1] -ne "internal/config/") {
            throw "Expected file_affinity from spec YAML frontmatter, got: $($obj.file_affinity | Out-String)"
        }
    }

    Invoke-Test -Name "grooming->implementation refuses -FileAffinity wider than the spec frontmatter (item 164)" -Script {
        # B-022's shape: the frontmatter kept three files while the Groomer passed the two
        # packages. Every path is under internal/, which the top-level check could not see.
        $taskId = New-TestTaskId "AFFINITY-WIDEN"
        $specPath = ".crucible/backlog/bugs/active/$($taskId)_Affinity_Widen.md"
        New-Item -ItemType Directory -Path (Split-Path -Parent $specPath) -Force | Out-Null
        @"
---
item_id: "$taskId"
type: "Bug"
status: "Ready"
target_phase: "implementation"
priority: "P2"
created_at: "2026-10-05"
file_affinity:
  - "internal/agent/session_history.go"
  - "internal/agent/*_test.go"
  - "internal/context/manager_test.go"
budget_tier: "low"
---
"@ | Set-Content -LiteralPath $specPath -Encoding UTF8
        $script:createdSpecFiles += $specPath

        $baseArgs = @{
            TaskId = $taskId
            Source = "grooming"
            Target = "implementation"
            Reason = "affinity widening test"
            PromptVersion = "groomer_prompt-v16"
            Artifacts = @($specPath)
            SchemaPath = $schemaPath
        }

        $refusedArgs = $baseArgs.Clone()
        $refusedArgs.FileAffinity = @("internal/agent/", "internal/context/")
        $refused = Invoke-Generator -InputArgs $refusedArgs
        if ($refused.ExitCode -eq 0) { throw "Expected refusal for a widened -FileAffinity, but the generator succeeded" }
        $normalized = ConvertTo-NormalizedOutput $refused.Output
        if ($normalized -notmatch "internal agent internal context is not covered by the spec s frontmatter file_affinity") { throw "Expected the refusal to name both widened paths, got: $($refused.Output)" }
        if ($normalized -notmatch (ConvertTo-NormalizedOutput "$($taskId)_Affinity_Widen md")) { throw "Expected the refusal to name the spec to update, got: $($refused.Output)" }
        if (Track-HandoffFile -TaskId $taskId) { throw "A refused widening must not write a handoff for $taskId" }

        $coveredArgs = $baseArgs.Clone()
        $coveredArgs.FileAffinity = @("internal/agent/session_history.go", "internal/agent/history_test.go")
        $accepted = Invoke-Generator -InputArgs $coveredArgs
        if ($accepted.ExitCode -ne 0) { throw "Paths the frontmatter covers must be accepted, got: $($accepted.Output)" }
        if (-not (Track-HandoffFile -TaskId $taskId)) { throw "No handoff file created for $taskId" }
    }

    Invoke-Test -Name "file affinity falls back to spec frontmatter block list when not provided" -Script {
        $taskId = New-TestTaskId "AFFINITY-SPEC-BLOCK"
        $specPath = ".crucible/backlog/chores/active/$($taskId)_Spec_Affinity_Block.md"
        New-Item -ItemType Directory -Path (Split-Path -Parent $specPath) -Force | Out-Null
        @"
---
item_id: "$taskId"
type: "Chore"
status: "Ready"
target_phase: "implementation"
priority: "P2"
created_at: "2026-04-28"
file_affinity:
  - internal/cron/
  - internal/config/
budget_tier: "low"
---
"@ | Set-Content -LiteralPath $specPath -Encoding UTF8
        $script:createdSpecFiles += $specPath

        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "grooming"
            Target = "implementation"
            Reason = "affinity spec block fallback test"
            PromptVersion = "groomer_prompt-v16"
            Artifacts = @($specPath)
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -ne 0) {
            throw "Generator failed: $($result.Output)"
        }
        $path = Track-HandoffFile -TaskId $taskId
        if (-not $path) { throw "No handoff file created for $taskId" }
        $obj = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json
        if ($obj.file_affinity.Count -ne 2 -or $obj.file_affinity[0] -ne "internal/cron/" -or $obj.file_affinity[1] -ne "internal/config/") {
            throw "Expected file_affinity block list from spec YAML frontmatter, got: $($obj.file_affinity | Out-String)"
        }
    }

    Invoke-Test -Name "file affinity falls back to spec frontmatter when prior handoff has empty affinity" -Script {
        $taskId = New-TestTaskId "AFFINITY-EMPTY-PRIOR"
        $specPath = ".crucible/backlog/chores/active/$($taskId)_Spec_Affinity.md"
        New-Item -ItemType Directory -Path (Split-Path -Parent $specPath) -Force | Out-Null
        @"
---
item_id: "$taskId"
type: "Chore"
status: "Ready"
target_phase: "implementation"
priority: "P2"
created_at: "2026-04-28"
file_affinity: ["internal/cron/", "internal/config/"]
budget_tier: "low"
---
"@ | Set-Content -LiteralPath $specPath -Encoding UTF8
        $script:createdSpecFiles += $specPath

        $handoffPath = Join-Path $handoffDir "$taskId-20260530T120000Z.json"
        New-Item -ItemType Directory -Path (Split-Path -Parent $handoffPath) -Force | Out-Null
        [ordered]@{
            task_id = $taskId
            source_phase = "grooming"
            target_phase = "implementation"
            reason = "prior handoff"
            generated_by = "new-handoff.ps1"
            tool_version = "1.0.0"
            handoff_retry_count = 0
            review_strike_count = 0
            rebase_count = 0
            budget_tier = "low"
            cumulative_handoff_count = 1
            prompt_version = "groomer_prompt-v16"
            session_cycle_id = "cycle-1"
            artifacts = @("powershell/crucible.ps1")
            file_affinity = @()
        } | ConvertTo-Json -Depth 10 | Set-Content -LiteralPath $handoffPath -Encoding UTF8
        $script:createdFiles += $handoffPath

        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "implementation"
            Target = "verification"
            Reason = "empty prior fallback test"
            PromptVersion = "impl_prompt-v1"
            Artifacts = @("powershell/crucible.ps1")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -ne 0) {
            throw "Generator failed: $($result.Output)"
        }
        $path = Track-HandoffFile -TaskId $taskId
        if (-not $path) { throw "No handoff file created for $taskId" }
        $obj = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json
        if ($obj.file_affinity.Count -ne 2 -or $obj.file_affinity[0] -ne "internal/cron/" -or $obj.file_affinity[1] -ne "internal/config/") {
            throw "Expected file_affinity to fall back to spec frontmatter, got: $($obj.file_affinity | Out-String)"
        }
    }

    Invoke-Test -Name "file affinity unions prior handoff and spec frontmatter" -Script {
        $taskId = New-TestTaskId "AFFINITY-UNION"
        $specPath = ".crucible/backlog/chores/active/$($taskId)_Spec_Affinity.md"
        New-Item -ItemType Directory -Path (Split-Path -Parent $specPath) -Force | Out-Null
        @"
---
item_id: "$taskId"
type: "Chore"
status: "Ready"
target_phase: "implementation"
priority: "P2"
created_at: "2026-04-28"
file_affinity: ["internal/cron/", "internal/config/", "internal/db/", "internal/api/"]
budget_tier: "low"
---
"@ | Set-Content -LiteralPath $specPath -Encoding UTF8
        $script:createdSpecFiles += $specPath

        $handoffPath = Join-Path $handoffDir "$taskId-20260530T120000Z.json"
        New-Item -ItemType Directory -Path (Split-Path -Parent $handoffPath) -Force | Out-Null
        [ordered]@{
            task_id = $taskId
            source_phase = "grooming"
            target_phase = "implementation"
            reason = "prior handoff"
            generated_by = "new-handoff.ps1"
            tool_version = "1.0.0"
            handoff_retry_count = 0
            review_strike_count = 0
            rebase_count = 0
            budget_tier = "low"
            cumulative_handoff_count = 1
            prompt_version = "groomer_prompt-v16"
            session_cycle_id = "cycle-1"
            artifacts = @("powershell/crucible.ps1")
            file_affinity = @("internal/cron/", "internal/config/")
        } | ConvertTo-Json -Depth 10 | Set-Content -LiteralPath $handoffPath -Encoding UTF8
        $script:createdFiles += $handoffPath

        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "implementation"
            Target = "verification"
            Reason = "union fallback test"
            PromptVersion = "impl_prompt-v1"
            Artifacts = @("powershell/crucible.ps1")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -ne 0) {
            throw "Generator failed: $($result.Output)"
        }
        $path = Track-HandoffFile -TaskId $taskId
        if (-not $path) { throw "No handoff file created for $taskId" }
        $obj = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json
        
        $expected = @("internal/api/", "internal/config/", "internal/db/", "internal/cron/")
        foreach ($exp in $expected) {
            if ($obj.file_affinity -notcontains $exp) {
                throw "Expected resolved file_affinity to contain '$exp', got: $($obj.file_affinity -join ', ')"
            }
        }
        if ($obj.file_affinity.Count -ne 4) {
            throw "Expected 4 items in file_affinity, got: $($obj.file_affinity.Count)"
        }
    }

    Invoke-Test -Name "falls back to primary branch HEAD when no task branch exists" -Script {
        $taskId = New-TestTaskId "NO-BRANCH-FALLBACK"
        $gitRepoDir = [System.IO.Path]::Combine($tempRoot, "git-fallback-test")
        New-Item -ItemType Directory -Path $gitRepoDir -Force | Out-Null
        Copy-Item -Path (Join-Path $tempRoot "powershell") -Destination (Join-Path $gitRepoDir "powershell") -Recurse -Force | Out-Null
        
        $origRepoRoot = $REPO_ROOT
        $REPO_ROOT = $gitRepoDir
        Set-Location -LiteralPath $gitRepoDir
        try {
            & git init -b master --quiet
            & git config user.name "Test"
            & git config user.email "test@example.com"
            & git config commit.gpgSign false
            
            $configDir = Join-Path $gitRepoDir ".crucible"
            New-Item -ItemType Directory -Path $configDir -Force | Out-Null
            @(
                "project: HandoffFallbackTest",
                "paths:",
                "  backlog: .crucible/backlog",
                "  session: .crucible/session",
                "  workspaces: .crucible/.agent-workspaces"
            ) | Set-Content -LiteralPath (Join-Path $configDir "config.yaml") -Encoding UTF8

            $backlogDir = Join-Path $gitRepoDir ".crucible/backlog"
            New-Item -ItemType Directory -Path $backlogDir -Force | Out-Null
            $backlogFile = Join-Path $backlogDir "BACKLOG.md"
            "| $taskId | Ready | Test |" | Set-Content -LiteralPath $backlogFile -Encoding UTF8
            
            Set-Content -LiteralPath "dummy.txt" -Value "hello"
            & git add dummy.txt .crucible/config.yaml .crucible/backlog/BACKLOG.md
            & git commit -m "initial commit" --quiet
            
            $expectedHead = (Invoke-ExternalCommand -AsLines { & git rev-parse HEAD }).Trim()
            
            $result = Invoke-Generator -InputArgs @{
                TaskId = $taskId
                Source = "deployment"
                Target = "grooming"
                Reason = "resolve task"
                SessionCycleId = "cycle-test"
                SchemaPath = $schemaPath
                ProjectRoot = $gitRepoDir
            } -NoRegister
            
            if ($result.ExitCode -ne 0) {
                throw "Generator failed: $($result.Output)"
            }
            
            $sessionHandoffDir = Join-Path $gitRepoDir ".crucible/session/handoffs"
            $latest = Get-ChildItem -Path $sessionHandoffDir -Filter ($taskId + "-*.json") |
                Sort-Object Name -Descending | Select-Object -First 1
                
            if ($null -eq $latest) {
                throw "No handoff file created for $taskId at $sessionHandoffDir"
            }
            
            $obj = Get-Content -LiteralPath $latest.FullName -Raw | ConvertFrom-Json
            if ($null -ne $obj.commit_hash) {
                throw "Expected commit_hash to stay null when no task branch exists, got: $($obj.commit_hash)"
            }
            if ($obj.base_commit -ne $expectedHead) {
                throw "Expected base_commit to fall back to master HEAD ($expectedHead), got: $($obj.base_commit)"
            }
        } finally {
            $REPO_ROOT = $origRepoRoot
            Set-Location -LiteralPath $tempRoot
            if (Test-Path -LiteralPath $gitRepoDir) {
                Remove-Item -Recurse -Force -LiteralPath $gitRepoDir -ErrorAction SilentlyContinue
            }
        }
    }

    # Item 403: a later handoff must not inherit a stale task-branch commit.
    Invoke-Test -Name "omitted commit hash follows the task branch and inherits without a branch" -Script {
        $taskId = "F-HANDOFF-TIP"
        $gitRepoDir = Join-Path $tempRoot "git-handoff-tip-test"
        New-Item -ItemType Directory -Path $gitRepoDir -Force | Out-Null
        $origRepoRoot = $REPO_ROOT
        $REPO_ROOT = $gitRepoDir
        Set-Location -LiteralPath $gitRepoDir
        try {
            & git init -b master --quiet
            & git config user.name "Test"
            & git config user.email "test@example.com"
            & git config commit.gpgSign false
            $configDir = Join-Path $gitRepoDir ".crucible"
            $backlogDir = Join-Path $configDir "backlog"
            New-Item -ItemType Directory -Path $backlogDir -Force | Out-Null
            @("project: HandoffTipTest", "paths:", "  backlog: .crucible/backlog", "  session: .crucible/session", "  workspaces: .crucible/.agent-workspaces") |
                Set-Content -LiteralPath (Join-Path $configDir "config.yaml") -Encoding UTF8
            "| $taskId | Ready | Test |" | Set-Content -LiteralPath (Join-Path $backlogDir "BACKLOG.md") -Encoding UTF8
            Set-Content -LiteralPath "work.txt" -Value "A"
            & git add work.txt .crucible/config.yaml .crucible/backlog/BACKLOG.md
            & git commit -m "commit A" --quiet
            & git checkout -b "task/$taskId" --quiet
            $tipA = (Invoke-ExternalCommand -AsLines { & git rev-parse HEAD }).Trim()
            $argsForHandoff = @{
                TaskId = $taskId; Source = "implementation"; Target = "verification"
                Reason = "implementation complete"; SessionCycleId = "cycle-test"
                SchemaPath = $schemaPath; ProjectRoot = $gitRepoDir
            }
            $first = Invoke-Generator -InputArgs ($argsForHandoff + @{ CommitHash = $tipA }) -NoRegister
            if ($first.ExitCode -ne 0) { throw "First handoff failed: $($first.Output)" }
            $handoffs = Join-Path $gitRepoDir ".crucible/session/handoffs"
            $firstFile = Get-ChildItem -Path $handoffs -Filter ($taskId + "-*.json") | Select-Object -First 1
            $firstHash = (Get-Content -LiteralPath $firstFile.FullName -Raw | ConvertFrom-Json).commit_hash
            if ($firstHash -ne $tipA) { throw "First handoff should record A ($tipA), got $firstHash" }

            Set-Content -LiteralPath "work.txt" -Value "B"
            & git add work.txt
            & git commit -m "commit B" --quiet
            $tipB = (Invoke-ExternalCommand -AsLines { & git rev-parse HEAD }).Trim()
            & git checkout master --quiet
            Move-Item -LiteralPath $firstFile.FullName -Destination (Join-Path $handoffs ($taskId + "-20000101-000000.json"))
            $second = Invoke-Generator -InputArgs $argsForHandoff -NoRegister
            if ($second.ExitCode -ne 0) { throw "Later handoff failed: $($second.Output)" }
            $secondFile = Get-ChildItem -Path $handoffs -Filter ($taskId + "-*.json") | Sort-Object Name -Descending | Select-Object -First 1
            $secondHash = (Get-Content -LiteralPath $secondFile.FullName -Raw | ConvertFrom-Json).commit_hash

            Move-Item -LiteralPath $secondFile.FullName -Destination (Join-Path $handoffs ($taskId + "-20000101-000001.json"))
            & git branch -D "task/$taskId" --quiet
            $control = Invoke-Generator -InputArgs $argsForHandoff -NoRegister
            if ($control.ExitCode -ne 0) { throw "No-branch handoff failed: $($control.Output)" }
            $controlFile = Get-ChildItem -Path $handoffs -Filter ($taskId + "-*.json") | Sort-Object Name -Descending | Select-Object -First 1
            $controlHash = (Get-Content -LiteralPath $controlFile.FullName -Raw | ConvertFrom-Json).commit_hash
            if ($controlHash -ne $secondHash) { throw "No-branch handoff should inherit $secondHash, got $controlHash" }
            if ($secondHash -ne $tipB) { throw "Later handoff should record B ($tipB), got $secondHash (A: $tipA)" }
        } finally {
            $REPO_ROOT = $origRepoRoot
            Set-Location -LiteralPath $tempRoot
            if (Test-Path -LiteralPath $gitRepoDir) {
                Remove-Item -Recurse -Force -LiteralPath $gitRepoDir -ErrorAction SilentlyContinue
            }
        }
    }

    # The deployment prompt said -CommitHash could be omitted and the hash would be
    # inherited. Nothing upstream carries one - no phase before deployment merges anything -
    # so the handoff was refused for a missing field. The tip of the task branch is the
    # commit being deployed and git already knows it. Found by TODO item 61.
    Invoke-Test -Name "deployment->done derives commit_hash from the task branch tip when omitted" -Script {
        $taskId = "F-DEPLOY-TIP"
        $gitRepoDir = [System.IO.Path]::Combine($tempRoot, "git-deploy-tip-test")
        New-Item -ItemType Directory -Path $gitRepoDir -Force | Out-Null
        Copy-Item -Path (Join-Path $tempRoot "powershell") -Destination (Join-Path $gitRepoDir "powershell") -Recurse -Force | Out-Null

        $origRepoRoot = $REPO_ROOT
        $REPO_ROOT = $gitRepoDir
        Set-Location -LiteralPath $gitRepoDir
        try {
            & git init -b master --quiet
            & git config user.name "Test"
            & git config user.email "test@example.com"
            & git config commit.gpgSign false

            $configDir = Join-Path $gitRepoDir ".crucible"
            New-Item -ItemType Directory -Path $configDir -Force | Out-Null
            @(
                "project: HandoffDeployTipTest",
                "paths:",
                "  backlog: .crucible/backlog",
                "  session: .crucible/session",
                "  workspaces: .crucible/.agent-workspaces"
            ) | Set-Content -LiteralPath (Join-Path $configDir "config.yaml") -Encoding UTF8

            $backlogDir = Join-Path $gitRepoDir ".crucible/backlog"
            New-Item -ItemType Directory -Path $backlogDir -Force | Out-Null
            "| $taskId | Ready | Test |" | Set-Content -LiteralPath (Join-Path $backlogDir "BACKLOG.md") -Encoding UTF8

            Set-Content -LiteralPath "dummy.txt" -Value "hello"
            & git add dummy.txt .crucible/config.yaml .crucible/backlog/BACKLOG.md
            & git commit -m "initial commit" --quiet
            $masterHead = (Invoke-ExternalCommand -AsLines { & git rev-parse HEAD }).Trim()

            & git checkout -b "task/$taskId" --quiet
            Set-Content -LiteralPath "feature.txt" -Value "work"
            & git add feature.txt
            & git commit -m "task work" --quiet
            $taskTip = (Invoke-ExternalCommand -AsLines { & git rev-parse HEAD }).Trim()
            & git checkout master --quiet

            $sessionHandoffDir = Join-Path $gitRepoDir ".crucible/session/handoffs"

            $result = Invoke-Generator -InputArgs @{
                TaskId = $taskId
                Source = "deployment"
                Target = "done"
                Reason = "Deployment complete. Pipeline resolved."
                SessionCycleId = "cycle-test"
                SchemaPath = $schemaPath
                ProjectRoot = $gitRepoDir
            } -NoRegister

            if ($result.ExitCode -ne 0) {
                throw "Omitting -CommitHash on deployment->done must succeed as the prompt documents it. Output: $($result.Output)"
            }

            $written = Get-ChildItem -Path $sessionHandoffDir -Filter ($taskId + "-*.json") |
                Sort-Object Name -Descending | Select-Object -First 1
            if ($null -eq $written) {
                throw "No handoff file created for $taskId at $sessionHandoffDir"
            }
            $obj = Get-Content -LiteralPath $written.FullName -Raw | ConvertFrom-Json
            if ($obj.commit_hash -ne $taskTip) {
                throw "Expected the task branch tip ($taskTip), got: $($obj.commit_hash)"
            }
            # Recording the primary branch head would still satisfy the schema while naming
            # a commit that is not the work being deployed.
            if ($obj.commit_hash -eq $masterHead) {
                throw "Recorded the primary branch head instead of the tip of task/$taskId"
            }

            # An explicit hash is the specialist overriding the derivation, so it has to win
            # even though a prior handoff now carries the derived one.
            $explicit = Invoke-Generator -InputArgs @{
                TaskId = $taskId
                Source = "deployment"
                Target = "done"
                Reason = "Deployment complete. Pipeline resolved."
                SessionCycleId = "cycle-test"
                CommitHash = $masterHead
                SchemaPath = $schemaPath
                ProjectRoot = $gitRepoDir
            } -NoRegister
            if ($explicit.ExitCode -ne 0) {
                throw "Passing -CommitHash explicitly failed: $($explicit.Output)"
            }
            $writtenExplicit = Get-ChildItem -Path $sessionHandoffDir -Filter ($taskId + "-*.json") |
                Sort-Object Name -Descending | Select-Object -First 1
            $objExplicit = Get-Content -LiteralPath $writtenExplicit.FullName -Raw | ConvertFrom-Json
            if ($objExplicit.commit_hash -ne $masterHead) {
                throw "Expected the explicitly passed hash ($masterHead), got: $($objExplicit.commit_hash)"
            }

            # With the branch gone the prior handoff's hash names work that no longer exists
            # on any branch. Inheriting it let the handoff through on a dangling commit; with
            # nothing to inherit, a feature task with no branch is refused for the missing
            # field, as it should be. Found by TODO item 159.
            & git branch -D "task/$taskId" --quiet
            $noBranch = Invoke-Generator -InputArgs @{
                TaskId = $taskId
                Source = "deployment"
                Target = "done"
                Reason = "Deployment complete. Pipeline resolved."
                SessionCycleId = "cycle-test"
                SchemaPath = $schemaPath
                ProjectRoot = $gitRepoDir
            } -NoRegister
            if ($noBranch.ExitCode -eq 0 -or $noBranch.Output -notmatch 'commit_hash') {
                throw "Expected a missing commit_hash refusal with no task branch, not an inherited hash. Exit: $($noBranch.ExitCode). Output: $($noBranch.Output)"
            }
        } finally {
            $REPO_ROOT = $origRepoRoot
            Set-Location -LiteralPath $tempRoot
            if (Test-Path -LiteralPath $gitRepoDir) {
                Remove-Item -Recurse -Force -LiteralPath $gitRepoDir -ErrorAction SilentlyContinue
            }
        }
    }

    # Item 170: C-393's Architect passed an eight-character -CommitHash and it was written as
    # given, with nothing checking that it named a commit.
    Invoke-Test -Name "-CommitHash and -BaseCommit are recorded as full SHAs, and one naming no commit is refused" -Script {
        $taskId = "F-HASH-RESOLVE"
        $gitRepoDir = [System.IO.Path]::Combine($tempRoot, "git-hash-resolve-test")
        New-Item -ItemType Directory -Path $gitRepoDir -Force | Out-Null
        Copy-Item -Path (Join-Path $tempRoot "powershell") -Destination (Join-Path $gitRepoDir "powershell") -Recurse -Force | Out-Null

        $origRepoRoot = $REPO_ROOT
        $REPO_ROOT = $gitRepoDir
        Set-Location -LiteralPath $gitRepoDir
        try {
            & git init -b master --quiet
            & git config user.name "Test"
            & git config user.email "test@example.com"
            & git config commit.gpgSign false

            $configDir = Join-Path $gitRepoDir ".crucible"
            New-Item -ItemType Directory -Path $configDir -Force | Out-Null
            @(
                "project: HandoffHashResolveTest",
                "paths:",
                "  backlog: .crucible/backlog",
                "  session: .crucible/session",
                "  workspaces: .crucible/.agent-workspaces"
            ) | Set-Content -LiteralPath (Join-Path $configDir "config.yaml") -Encoding UTF8
            $backlogDir = Join-Path $gitRepoDir ".crucible/backlog"
            New-Item -ItemType Directory -Path $backlogDir -Force | Out-Null
            "| $taskId | Ready | Test |" | Set-Content -LiteralPath (Join-Path $backlogDir "BACKLOG.md") -Encoding UTF8

            Set-Content -LiteralPath "dummy.txt" -Value "hello"
            & git add dummy.txt .crucible/config.yaml .crucible/backlog/BACKLOG.md
            & git commit -m "initial commit" --quiet
            $fullSha = (Invoke-ExternalCommand -AsLines { & git rev-parse HEAD }).Trim()
            $shortSha = $fullSha.Substring(0, 8)
            $sessionHandoffDir = Join-Path $gitRepoDir ".crucible/session/handoffs"

            $short = Invoke-Generator -InputArgs @{
                TaskId = $taskId
                Source = "deployment"
                Target = "done"
                Reason = "Deployment complete. Pipeline resolved."
                SessionCycleId = "cycle-test"
                CommitHash = $shortSha
                BaseCommit = $shortSha
                SchemaPath = $schemaPath
                ProjectRoot = $gitRepoDir
            } -NoRegister
            if ($short.ExitCode -ne 0) { throw "An abbreviated hash naming a commit must be accepted: $($short.Output)" }
            $written = Get-ChildItem -Path $sessionHandoffDir -Filter ($taskId + "-*.json") | Sort-Object Name -Descending | Select-Object -First 1
            $obj = Get-Content -LiteralPath $written.FullName -Raw | ConvertFrom-Json
            if ($obj.commit_hash -ne $fullSha) { throw "Expected commit_hash $fullSha, got: $($obj.commit_hash)" }
            if ($obj.base_commit -ne $fullSha) { throw "Expected base_commit $fullSha, got: $($obj.base_commit)" }
            Remove-Item -LiteralPath $written.FullName -Force

            foreach ($case in @(@{ Param = "CommitHash"; Other = "BaseCommit" }, @{ Param = "BaseCommit"; Other = "CommitHash" })) {
                $bad = Invoke-Generator -InputArgs @{
                    TaskId = $taskId
                    Source = "deployment"
                    Target = "done"
                    Reason = "Deployment complete. Pipeline resolved."
                    SessionCycleId = "cycle-test"
                    $case.Param = "deadbeef"
                    $case.Other = $fullSha
                    SchemaPath = $schemaPath
                    ProjectRoot = $gitRepoDir
                } -NoRegister
                if ($bad.ExitCode -eq 0) { throw "Expected -$($case.Param) naming no commit to be refused, but the generator succeeded" }
                if ($bad.Output -notmatch [regex]::Escape("-$($case.Param) [deadbeef] does not name a commit")) { throw "Refusal should name -$($case.Param) and the exact value, got: $($bad.Output)" }
                if (Get-ChildItem -Path $sessionHandoffDir -Filter ($taskId + "-*.json") -ErrorAction SilentlyContinue) { throw "A refused -$($case.Param) must not write a handoff" }
            }
        } finally {
            $REPO_ROOT = $origRepoRoot
            Set-Location -LiteralPath $tempRoot
            if (Test-Path -LiteralPath $gitRepoDir) {
                Remove-Item -Recurse -Force -LiteralPath $gitRepoDir -ErrorAction SilentlyContinue
            }
        }
    }

    # "omit it to inherit the commit hash automatically" was not a true description of
    # anything: no phase before deployment records a commit_hash, so there was never a value
    # to inherit and the handoff was refused for a missing field. The tool derives one now,
    # but a doc that says "inherit" is still naming a mechanism that does not exist.
    Invoke-Test -Name "deployment docs do not promise an inherited commit hash" -Script {
        $docs = @(
            (Join-Path $realRepoRoot "prompts/deployment_prompt.md"),
            (Join-Path $realRepoRoot "sops/deployment.md")
        )
        $offenders = @()
        foreach ($doc in $docs) {
            if (-not (Test-Path -LiteralPath $doc)) {
                throw "Deployment doc not found: $doc"
            }
            if ($doc -like '*deployment_prompt.md') {
                $pointer = Get-Content -LiteralPath $doc -Raw -Encoding UTF8
                if (-not $pointer.Contains('/sops/deployment.md#step-7')) { throw 'Missing commit hash owner pointer' }
            }
            $mentions = 0
            $lines = @(Get-Content -LiteralPath $doc -Encoding UTF8)
            for ($i = 0; $i -lt $lines.Count; $i++) {
                if ($lines[$i] -notmatch '(?i)commit[ _]?hash') { continue }
                $mentions++
                if ($lines[$i] -match '(?i)inherit') {
                    $offenders += ((Split-Path -Leaf $doc) + ":" + ($i + 1))
                }
            }
            if ($mentions -lt 1) {
                throw "No commit hash line found in $doc, so this guard would report clean without reading anything"
            }
        }
        if ($offenders.Count -gt 0) {
            throw ("these tell the specialist the commit hash is inherited, and nothing upstream carries one: " + ($offenders -join ", "))
        }
    }

    Invoke-Test -Name "inherits genuine commit_hash and base_commit from prior handoff" -Script {
        $taskId = New-TestTaskId "INHERIT-COMMIT"
        $priorHandoff = [ordered]@{
            task_id                  = $taskId
            source_phase             = "implementation"
            target_phase             = "verification"
            reason                   = "initial handoff"
            generated_by             = "new-handoff.ps1"
            tool_version             = "1.0.0"
            handoff_retry_count      = 0
            review_strike_count      = 0
            rebase_count             = 0
            budget_tier              = "low"
            cumulative_handoff_count = 1
            prompt_version           = "test-v1"
            session_cycle_id         = "cycle-test"
            artifacts                = @()
            commit_hash              = "1234567890abcdef1234567890abcdef12345678"
            base_commit              = "abcdef1234567890abcdef1234567890abcdef12"
        }
        $sessionHandoffDir = Join-Path $REPO_ROOT ".crucible/session/handoffs"
        New-Item -ItemType Directory -Path $sessionHandoffDir -Force | Out-Null
        $priorPath = Join-Path $sessionHandoffDir ("${taskId}-20260803T120000Z.json")
        try {
            $priorHandoff | ConvertTo-Json -Depth 10 | Set-Content -LiteralPath $priorPath -Encoding UTF8

            $result = Invoke-Generator -InputArgs @{
                TaskId = $taskId
                Source = "grooming"
                Target = "implementation"
                Reason = "next phase"
                SessionCycleId = "cycle-test"
                SchemaPath = $schemaPath
            }
            if ($result.ExitCode -ne 0) {
                throw "Generator failed: $($result.Output)"
            }
            $latest = Track-HandoffFile -TaskId $taskId
            $obj = Get-Content -LiteralPath $latest -Raw | ConvertFrom-Json
            if ($obj.commit_hash -ne "1234567890abcdef1234567890abcdef12345678") {
                throw "Expected inherited commit_hash '1234567890abcdef1234567890abcdef12345678', got: $($obj.commit_hash)"
            }
            if ($obj.base_commit -ne "abcdef1234567890abcdef1234567890abcdef12") {
                throw "Expected inherited base_commit 'abcdef1234567890abcdef1234567890abcdef12', got: $($obj.base_commit)"
            }
        } finally {
            if (Test-Path -LiteralPath $priorPath) {
                Remove-Item -LiteralPath $priorPath -Force -ErrorAction SilentlyContinue
            }
        }
    }

    Invoke-Test -Name "UTF-8 BOM hygiene validation" -Script {
        $taskId = New-TestTaskId "BOM-CHECK"
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "grooming"
            Target = "implementation"
            Reason = "BOM check test"
            PromptVersion = "groomer_prompt-v16"
            Artifacts = @("powershell/crucible.ps1")
            FileAffinity = @("powershell/")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -ne 0) {
            throw "Generator failed: $($result.Output)"
        }
        $path = Track-HandoffFile -TaskId $taskId
        if (-not $path) { throw "No handoff file created for $taskId" }
        
        # Read first 3 bytes of the file
        $bytes = [System.IO.File]::ReadAllBytes($path)
        if ($bytes.Length -ge 3 -and $bytes[0] -eq 0xEF -and $bytes[1] -eq 0xBB -and $bytes[2] -eq 0xBF) {
            throw "Handoff file contains UTF-8 BOM (EF BB BF)!"
        }
        
        # Assert it still parses as JSON
        $content = [System.IO.File]::ReadAllText($path, [System.Text.Encoding]::UTF8)
        $obj = $content | ConvertFrom-Json
        if ($obj.task_id -ne $taskId) {
            throw "Handoff JSON failed to parse properly or has incorrect task_id"
        }
    }

    function New-PriorHandoff {
        param([string]$TaskId, [string]$SourcePhase, [string]$TargetPhase, [int]$Strike)
        $handoffPath = Join-Path $handoffDir "$TaskId-20260530T120000Z.json"
        New-Item -ItemType Directory -Path (Split-Path -Parent $handoffPath) -Force | Out-Null
        [ordered]@{
            task_id = $TaskId
            source_phase = $SourcePhase
            target_phase = $TargetPhase
            reason = "prior handoff"
            generated_by = "new-handoff.ps1"
            tool_version = "1.0.0"
            handoff_retry_count = 0
            review_strike_count = $Strike
            rebase_count = 0
            budget_tier = "low"
            cumulative_handoff_count = 3
            prompt_version = "verification_prompt-v26"
            session_cycle_id = "cycle-strike"
            artifacts = @("powershell/crucible.ps1")
            file_affinity = @("powershell/")
        } | ConvertTo-Json -Depth 10 | Set-Content -LiteralPath $handoffPath -Encoding UTF8
        $script:createdFiles += $handoffPath
    }

    Invoke-Test -Name "verification->implementation auto-increments review_strike_count" -Script {
        $taskId = New-TestTaskId "STRIKE-VI"
        New-PriorHandoff -TaskId $taskId -SourcePhase "implementation" -TargetPhase "verification" -Strike 1
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "verification"
            Target = "implementation"
            Reason = "Changes requested"
            PromptVersion = "verification_prompt-v26"
            Artifacts = @("powershell/crucible.ps1")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -ne 0) { throw "Generator failed: $($result.Output)" }
        $path = Track-HandoffFile -TaskId $taskId
        if (-not $path) { throw "No handoff file created for $taskId" }
        $obj = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json
        if ([int]$obj.review_strike_count -ne 2) {
            throw "Expected review_strike_count 2 (inherited 1 + 1), got: $($obj.review_strike_count)"
        }
    }

    # The deployment prompt's merge-simulation route. The generator runs validate-handoff,
    # which allows deployment -> implementation only on rework re-entry, so the command the
    # prompt prescribes has to pass and the same command without -RebaseCount has to fail.
    # The second half is why the flag is there. Item 127.
    Invoke-Test -Name "deployment->implementation merge-conflict handoff needs -RebaseCount above the incoming count" -Script {
        $taskId = New-TestTaskId "REBASE-SIM"
        New-PriorHandoff -TaskId $taskId -SourcePhase "verification" -TargetPhase "deployment" -Strike 0
        $baseArgs = @{
            TaskId = $taskId
            Source = "deployment"
            Target = "implementation"
            Reason = "Merge conflict detected during simulation. See conflict_report.json."
            PromptVersion = "deployment_prompt-v33"
            Artifacts = @("powershell/crucible.ps1")
            SchemaPath = $schemaPath
        }

        $refused = Invoke-Generator -InputArgs $baseArgs
        if ($refused.ExitCode -eq 0) {
            $null = Track-HandoffFile -TaskId $taskId
            throw "Expected deployment->implementation without -RebaseCount to be refused at an incoming rebase_count of 0"
        }
        if ((ConvertTo-NormalizedOutput $refused.Output) -notmatch 'invalid_transition') {
            throw "Expected the refusal to be invalid_transition, got: $($refused.Output)"
        }

        $withCount = $baseArgs.Clone()
        $withCount["RebaseCount"] = 1
        $accepted = Invoke-Generator -InputArgs $withCount
        if ($accepted.ExitCode -ne 0) { throw "Generator refused the prescribed handoff: $($accepted.Output)" }
        $path = Track-HandoffFile -TaskId $taskId
        if (-not $path) { throw "No handoff file created for $taskId" }
        $obj = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json
        if ([int]$obj.rebase_count -ne 1) {
            throw "Expected rebase_count 1, got: $($obj.rebase_count)"
        }
    }

    Invoke-Test -Name "explicit -ReviewStrikeCount overrides auto-increment on verification->implementation" -Script {
        $taskId = New-TestTaskId "STRIKE-VI-OVERRIDE"
        New-PriorHandoff -TaskId $taskId -SourcePhase "implementation" -TargetPhase "verification" -Strike 1
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "verification"
            Target = "implementation"
            Reason = "Changes requested"
            ReviewStrikeCount = 0
            PromptVersion = "verification_prompt-v26"
            Artifacts = @("powershell/crucible.ps1")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -ne 0) { throw "Generator failed: $($result.Output)" }
        $path = Track-HandoffFile -TaskId $taskId
        if (-not $path) { throw "No handoff file created for $taskId" }
        $obj = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json
        if ([int]$obj.review_strike_count -ne 0) {
            throw "Expected explicit review_strike_count 0 to win, got: $($obj.review_strike_count)"
        }
    }

    Invoke-Test -Name "non verification->implementation transition inherits review_strike_count unchanged" -Script {
        $taskId = New-TestTaskId "STRIKE-INHERIT"
        New-PriorHandoff -TaskId $taskId -SourcePhase "grooming" -TargetPhase "implementation" -Strike 2
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "implementation"
            Target = "verification"
            Reason = "Implementation complete"
            PromptVersion = "implementation_prompt-v29"
            Artifacts = @("powershell/crucible.ps1")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -ne 0) { throw "Generator failed: $($result.Output)" }
        $path = Track-HandoffFile -TaskId $taskId
        if (-not $path) { throw "No handoff file created for $taskId" }
        $obj = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json
        if ([int]$obj.review_strike_count -ne 2) {
            throw "Expected review_strike_count to inherit 2 unchanged, got: $($obj.review_strike_count)"
        }
    }

    # A Groomer copied the SOP's own version into -PromptVersion. The source prompt names
    # the prompt that ran, so it wins. Item 168.
    Invoke-Test -Name "The source prompt's version wins over a mismatched -PromptVersion" -Script {
        $taskId = New-TestTaskId "PV-MISMATCH"
        $promptDir = Join-Path $tempRoot ".crucible/session/$taskId/grooming"
        New-Item -ItemType Directory -Path $promptDir -Force | Out-Null
        Set-Content -LiteralPath (Join-Path $promptDir "prompt.md") -Value "<!-- prompt_version: grooming_prompt-v29 -->`nGrooming: $taskId" -Encoding UTF8
        $result = Invoke-Generator -InputArgs @{
            TaskId = $taskId
            Source = "grooming"
            Target = "implementation"
            Reason = "Ready for implementation"
            PromptVersion = "groomer-sop-v5"
            Artifacts = @("powershell/crucible.ps1")
            FileAffinity = @("powershell/")
            SchemaPath = $schemaPath
        }
        if ($result.ExitCode -ne 0) { throw "Generator failed: $($result.Output)" }
        $path = Track-HandoffFile -TaskId $taskId
        if (-not $path) { throw "No handoff file created for $taskId" }
        $obj = Get-Content -LiteralPath $path -Raw | ConvertFrom-Json
        if ($obj.prompt_version -ne "grooming_prompt-v29") {
            throw "Expected the source prompt's grooming_prompt-v29, got: $($obj.prompt_version)"
        }
    }

    Assert-SelectedCasesRan
    Write-Host "`nALL TESTS PASSED" -ForegroundColor Green
} finally {
    Set-Location -LiteralPath $origLocation
    if (Test-Path -LiteralPath $tempRoot) {
        Remove-Item -Recurse -Force -LiteralPath $tempRoot -ErrorAction SilentlyContinue
    }
}
exit 0
