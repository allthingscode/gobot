# Item 184: validate-handoff.ps1 enforces the whole handoff schema with Test-Json, not
# only the required fields a hand-written interpreter knew how to read. Each case below
# was accepted before.

$ErrorActionPreference = "Continue"
$REPO_ROOT = (Resolve-Path -Path "$PSScriptRoot/../..").Path
. (Join-Path $PSScriptRoot '_harness.ps1')
$validateScript = Join-Path $REPO_ROOT "powershell/validate-handoff.ps1"
. (Join-Path $REPO_ROOT "powershell/lib/platform.ps1")
$pwshCmd = Get-PwshCommand
$results = @()

function Invoke-ValidatorOn {
    param([Parameter(Mandatory = $true)][hashtable]$Overrides, [string]$BudgetCase = '')
    $h = [ordered]@{
        task_id                  = "C-997"
        source_phase             = "grooming"
        target_phase             = "verification"
        reason                   = "Stub-Only Close-Out"
        generated_by             = "new-handoff.ps1"
        tool_version             = "1.0.0"
        handoff_retry_count      = 0
        review_strike_count      = 0
        rebase_count             = 0
        budget_tier              = "low"
        cumulative_handoff_count = 2
        prompt_version           = "grooming_prompt-v1"
        session_cycle_id         = "initial"
        artifacts                = @("README.md")
        stub_specs_created       = @("chores/active/C-996_Stub.md")
    }
    foreach ($k in $Overrides.Keys) { $h[$k] = $Overrides[$k] }
    $root = New-TestFixtureRoot -NameHint "vh-schema"
    try {
        $hf = Join-Path $root "handoff.json"
        $h | ConvertTo-Json -Depth 8 | Set-Content -LiteralPath $hf -Encoding UTF8
        if ($BudgetCase) {
            $specDir = Join-Path $root '.crucible/backlog/chores/active'
            $gateDir = Join-Path $root '.crucible/session/global/gate_decisions'
            New-Item -ItemType Directory -Path $specDir, $gateDir -Force | Out-Null
            Copy-Item -LiteralPath (Join-Path $REPO_ROOT 'templates/project/.crucible/config.yaml') `
                -Destination (Join-Path $root '.crucible/config.yaml')
            $specTier = if ($BudgetCase -eq 'lowering') { 'low' } else { 'high' }
            "---`nitem_id: C-997`nbudget_tier: $specTier`n---`n" |
                Set-Content -LiteralPath (Join-Path $specDir 'C-997_Budget.md') -Encoding UTF8
            $record = @{
                task_id = 'C-997'; outcome = 'accepted'; session_cycle_id = 'initial'
                source_phase = 'grooming'; target_phase = $h.target_phase
                budget_raise = @{
                    from = $h.budget_tier; to = $specTier
                    handoff_sha256 = (Get-FileHash -LiteralPath $hf -Algorithm SHA256).Hash
                }
            }
            switch ($BudgetCase) {
                'wrong task' { $record.task_id = 'C-996' }
                'wrong cycle' { $record.session_cycle_id = 'old' }
                'wrong gate' { $record.source_phase = 'deployment' }
                'wrong target' { $record.target_phase = 'research' }
                'rejected' { $record.outcome = 'rejected' }
                'wrong from' { $record.budget_raise.from = 'medium' }
                'wrong to' { $record.budget_raise.to = 'extended' }
                'changed handoff' { $record.budget_raise.handoff_sha256 = 'stale' }
                'missing endpoints' { $record.budget_raise.Remove('from') }
            }
            if ($BudgetCase -ne 'no record') {
                $record | ConvertTo-Json -Depth 8 |
                    Set-Content -LiteralPath (Join-Path $gateDir 'C-997-decision.json') -Encoding UTF8
            }
            if ($BudgetCase -eq 'malformed') {
                '{' | Set-Content -LiteralPath (Join-Path $gateDir 'C-997-decision.json') -Encoding UTF8
            }
        }
        Push-Location $root
        try {
            $out = Invoke-ExternalCommand -AsLines { & $pwshCmd -NoProfile -ExecutionPolicy Bypass -File $validateScript -HandoffFile $hf 2>&1 }
            return @{ Code = $LASTEXITCODE; Out = ($out -join '') }
        } finally { Pop-Location }
    } finally {
        Remove-Item -Recurse -Force $root -ErrorAction SilentlyContinue
    }
}

$results += Run-Test "a well-formed handoff validates" {
    $r = Invoke-ValidatorOn -Overrides @{}
    Assert-Result "valid-exit" ($r.Code -eq 0) ("expected exit 0, got " + $r.Code + ". Output: " + $r.Out)
}

$results += Run-Test "a counter written as a string is refused and named" {
    $r = Invoke-ValidatorOn -Overrides @{ handoff_retry_count = "-9" }
    Assert-Result "invalid-exit" ($r.Code -eq 1) ("expected exit 1, got " + $r.Code + ". Output: " + $r.Out)
    Assert-Result "names-field" ($r.Out -match 'schema_violation' -and $r.Out -match '/handoff_retry_count') ("expected a schema_violation naming /handoff_retry_count. Output: " + $r.Out)
}

$results += Run-Test "a negative counter is refused and named" {
    $r = Invoke-ValidatorOn -Overrides @{ review_strike_count = -1 }
    Assert-Result "invalid-exit" ($r.Code -eq 1) ("expected exit 1, got " + $r.Code + ". Output: " + $r.Out)
    Assert-Result "names-field" ($r.Out -match '/review_strike_count') ("expected /review_strike_count to be named. Output: " + $r.Out)
}

$results += Run-Test "grooming -> verification with no stub specs is refused" {
    $r = Invoke-ValidatorOn -Overrides @{ stub_specs_created = @() }
    Assert-Result "invalid-exit" ($r.Code -eq 1) ("expected exit 1, got " + $r.Code + ". Output: " + $r.Out)
    Assert-Result "names-rule" ($r.Out -match 'grooming -> verification rule' -and $r.Out -match 'minItems') ("expected the grooming -> verification rule to be named. Output: " + $r.Out)
    Assert-Result "no-branch-noise" (-not ($r.Out -match "at '/source_phase'")) ("if-clauses that do not apply must not be reported. Output: " + $r.Out)
}

$results += Run-Test "a type error is reported without noise from rules the handoff passes" {
    $r = Invoke-ValidatorOn -Overrides @{ file_affinity = "src/" }
    Assert-Result "invalid-exit" ($r.Code -eq 1) ("expected exit 1, got " + $r.Code + ". Output: " + $r.Out)
    Assert-Result "names-field" ($r.Out -match '/file_affinity') ("expected /file_affinity to be named. Output: " + $r.Out)
    Assert-Result "no-not-noise" (-not ($r.Out -match 'reviewer_checks_passed|human_decisions')) ("a forbidden field that is absent must not be reported. Output: " + $r.Out)
}

foreach ($case in @('authorized', 'no record', 'wrong task', 'wrong cycle', 'wrong gate', 'wrong target', 'rejected',
    'wrong from', 'wrong to', 'changed handoff', 'missing endpoints', 'malformed', 'lowering')) {
    $results += Run-Test "budget mismatch authorization: $case" {
        $overrides = @{ source_phase = 'grooming'; target_phase = 'implementation'; file_affinity = @('README.md') }
        if ($case -eq 'lowering') { $overrides.budget_tier = 'medium' }
        $r = Invoke-ValidatorOn -Overrides $overrides -BudgetCase $case
        $expected = if ($case -eq 'authorized') { 0 } else { 1 }
        Assert-Result 'authorization controls mismatch' ($r.Code -eq $expected) $r.Out
        if ($expected -eq 1) {
            Assert-Result 'unapproved mismatch stays a validation failure' ($r.Out -match 'budget_tier_mismatch') $r.Out
        }
    }
}

$results += Run-Test 'a recorded raise cannot authorize a non-grooming handoff' {
    $r = Invoke-ValidatorOn -Overrides @{ source_phase = 'research'; target_phase = 'grooming'
        human_decisions = @{ approved = @('Proceed'); deferred = @(); rejected = @() } } -BudgetCase authorized
    Assert-Result 'non-grooming mismatch refused' ($r.Code -eq 1 -and $r.Out -match 'budget_tier_mismatch') $r.Out
}

$passed = @($results | Where-Object { $_ }).Count
$total = $results.Count
Write-Host ("`n[validate-handoff-schema] {0}/{1} passed" -f $passed, $total) -ForegroundColor Cyan
if ($passed -ne $total) { exit 1 }
