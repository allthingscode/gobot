# Item 417, class: gate workflow gap (a human decision with no supported operation).
# Lower and equal tiers are refused, following the CLI's invalid-input convention.
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot '_harness.ps1')
$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot '../..')).Path
. (Join-Path $repoRoot 'powershell/crucible-lib.ps1')
$pwshCmd = Get-PwshCommand
$crucible = Join-Path $repoRoot 'powershell/crucible.ps1'
$validator = Join-Path $repoRoot 'powershell/validate-handoff.ps1'
$tempRoot = New-TestFixtureRoot -NameHint 'gate-budget-417'
$results = @()

function New-BudgetGateFixture {
    param([string]$Name, [string]$Source = 'grooming', [string]$Target = 'implementation')
    $project = Join-Path $tempRoot $Name
    New-Item -ItemType Directory -Path $project -Force | Out-Null
    $gitInit = Invoke-ExternalCommand { git -C $project init --quiet --initial-branch=main }
    Assert-Result -Name 'fixture has an isolated git repository' `
        -Condition ($gitInit.ExitCode -eq 0) -FailureMessage $gitInit.Output
    $init = Invoke-ExternalCommand {
        & $pwshCmd -NoProfile -File (Join-Path $repoRoot 'powershell/init-project.ps1') `
            -ProjectRoot $project -ProjectName 'Budget gate fixture' -Quiet
    }
    Assert-Result -Name 'fixture initializes' -Condition ($init.ExitCode -eq 0) -FailureMessage $init.Output
    $session = Join-Path $project '.crucible/session'
    $handoffDir = Join-Path $session 'handoffs'
    $spec = Join-Path $project '.crucible/backlog/features/active/F-417_Budget.md'
    New-Item -ItemType Directory -Path $handoffDir, (Split-Path -Parent $spec) -Force | Out-Null
    @'
---
item_id: F-417
title: Budget gate fixture
type: Feature
status: Grooming
priority: P2
budget_tier: medium
---
# Budget gate fixture

## Acceptance Criteria
- The requested behavior is covered by a regression test.
'@ | Set-Content -LiteralPath $spec -Encoding utf8
    @'
# Backlog

## Active Items
| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [F-417](features/active/F-417_Budget.md) | P2 | Grooming | Budget gate fixture | Architect |
'@ | Set-Content -LiteralPath (Join-Path $project '.crucible/backlog/BACKLOG.md') -Encoding utf8
    $handoff = Join-Path $handoffDir 'F-417-20261201T000000Z.json'
    $handoffValues = @{
        task_id = 'F-417'; source_phase = $Source; target_phase = $Target
        reason = 'The scoped implementation is ready'
        generated_by = 'new-handoff.ps1'; tool_version = '1.0.0'
        budget_tier = 'medium'; cumulative_handoff_count = 2
        handoff_retry_count = 0; review_strike_count = 0; rebase_count = 0
        prompt_version = 'test-v1'; session_cycle_id = 'item417-cycle'
        artifacts = @('.crucible/backlog/features/active/F-417_Budget.md')
        file_affinity = @('.crucible/backlog/features/active/F-417_Budget.md')
        suspicious_content = ''
    }
    $null = Invoke-ExternalCommand { git -C $project config core.hooksPath .no-hooks }
    $null = Invoke-ExternalCommand { git -C $project config commit.gpgSign false }
    $null = Invoke-ExternalCommand { git -C $project add . }
    $commit = Invoke-ExternalCommand { git -C $project commit --quiet -m 'Budget gate fixture' }
    Assert-Result -Name 'fixture has a base commit for the next phase worktree' `
        -Condition ($commit.ExitCode -eq 0) -FailureMessage $commit.Output
    if ($Source -eq 'deployment') {
        $head = Invoke-ExternalCommand { git -C $project rev-parse HEAD }
        Assert-Result -Name 'deployment fixture has a real commit hash' `
            -Condition ($head.ExitCode -eq 0) -FailureMessage $head.Output
        $handoffValues.commit_hash = $head.Output.Trim()
    }
    $handoffValues | ConvertTo-Json -Depth 8 | Set-Content -LiteralPath $handoff -Encoding utf8
    Push-Location $project
    try {
        $valid = Invoke-ExternalCommand { & $pwshCmd -NoProfile -File $validator -HandoffFile $handoff }
    } finally { Pop-Location }
    Assert-Result -Name 'fixture handoff passes current validator' `
        -Condition ($valid.ExitCode -eq 0) -FailureMessage $valid.Output
    return @{ Project = $project; Session = $session; Spec = $spec; Handoff = $handoff }
}

function Get-BudgetFixtureSnapshot {
    param([hashtable]$Fixture)
    return (@(Get-ChildItem -LiteralPath $Fixture.Project -File -Recurse -Force |
        Sort-Object FullName | ForEach-Object {
            $_.FullName + ':' + (Get-FileHash -LiteralPath $_.FullName -Algorithm SHA256).Hash
        }) -join "`n")
}

function Invoke-BudgetGateFixture {
    param([hashtable]$Fixture, [string]$Tier, [string]$Outcome = 'accepted')
    $options = @{ BudgetTier = $Tier }
    if ($Outcome) {
        $options.GateOutcome = $Outcome
        $options.GateReason = 'The requested scope requires additional implementation capacity'
    }
    Push-Location $Fixture.Project
    try {
        return Invoke-ExternalCommand {
            & $pwshCmd -NoProfile -File $crucible -Init -TaskId F-417 `
                -ProjectRoot $Fixture.Project -Quiet @options
        }
    } finally { Pop-Location }
}

try {
    $results += Run-Test -Name 'Item 417 grooming acceptance raises medium to high without editing the handoff' -Body {
        $fixture = New-BudgetGateFixture -Name 'raise'
        $handoffBefore = (Get-FileHash -LiteralPath $fixture.Handoff).Hash
        $run = Invoke-BudgetGateFixture -Fixture $fixture -Tier high
        Assert-Result -Name 'accepted raise passes the grooming gate' `
            -Condition ($run.ExitCode -eq 0) -FailureMessage $run.Output
        Assert-Result -Name 'agent-written handoff bytes are preserved' `
            -Condition ((Get-FileHash -LiteralPath $fixture.Handoff).Hash -eq $handoffBefore) `
            -FailureMessage 'The groomer handoff was edited'
        $specText = Get-Content -LiteralPath $fixture.Spec -Raw
        Assert-Result -Name 'spec records high tier' -Condition ($specText -match '(?m)^budget_tier: *"?high"?\s*$') `
            -FailureMessage $specText
        $records = @(Get-ChildItem -Path (Join-Path $fixture.Session 'global/gate_decisions/F-417-*.json'))
        Assert-Result -Name 'exactly one gate decision records the raise' -Condition ($records.Count -eq 1) `
            -FailureMessage ('Expected one decision, got ' + $records.Count)
        $recordText = Get-Content -LiteralPath $records[0].FullName -Raw
        $record = $recordText | ConvertFrom-Json
        # Do not dictate the new record field layout; both endpoints must be auditable.
        Assert-Result -Name 'accepted record identifies the task and budget raise' `
            -Condition ($record.task_id -eq 'F-417' -and $record.outcome -eq 'accepted' -and
                $recordText -match 'budget' -and $recordText -match '"medium"' -and $recordText -match '"high"') `
            -FailureMessage $recordText
        $beforeRepeat = Get-BudgetFixtureSnapshot -Fixture $fixture
        $repeat = Invoke-BudgetGateFixture -Fixture $fixture -Tier high
        Assert-Result -Name 'repeated raise reports the tier mismatch' `
            -Condition ($repeat.Output -match 'spec and handoff tiers to match before the raise') `
            -FailureMessage $repeat.Output
        Assert-Result -Name 'repeated raise points to plain init recovery' `
            -Condition ($repeat.ExitCode -ne 0 -and $repeat.Output -match 'plain -Init' -and
                $repeat.Output -match 'without -BudgetTier') -FailureMessage $repeat.Output
        Assert-Result -Name 'repeated raise refusal preserves every fixture file' `
            -Condition ((Get-BudgetFixtureSnapshot -Fixture $fixture) -ceq $beforeRepeat) `
            -FailureMessage $repeat.Output
        $contextPath = Join-Path $fixture.Session 'F-417/implementation/context.md'
        Assert-Result -Name 'next phase receives a context bundle' -Condition (Test-Path -LiteralPath $contextPath) `
            -FailureMessage $run.Output
        $contextText = Get-Content -LiteralPath $contextPath -Raw
        Assert-Result -Name 'effective tier remains high despite medium handoff' `
            -Condition ($contextText -match 'Budget Tier: high' -and $contextText -notmatch 'Budget Tier: medium') `
            -FailureMessage $contextText
    }

    $results += Run-Test -Name 'Item 437 refuses an extended raise from mismatched tiers' -Body {
        $fixture = New-BudgetGateFixture -Name 'mismatch-extended'
        $spec = [IO.File]::ReadAllText($fixture.Spec).Replace('budget_tier: medium', 'budget_tier: high')
        [IO.File]::WriteAllText($fixture.Spec, $spec, [Text.UTF8Encoding]::new($false))
        $gateDir = Join-Path $fixture.Session 'global/gate_decisions'
        New-Item -ItemType Directory -Path $gateDir -Force | Out-Null
        [IO.File]::WriteAllText((Join-Path $gateDir 'other-record.json'), '{"fixture":"preserve"}')
        $before = Get-BudgetFixtureSnapshot -Fixture $fixture
        $run = Invoke-BudgetGateFixture -Fixture $fixture -Tier extended
        Assert-Result -Name 'mismatched tiers refuse extended raise' `
            -Condition ($run.ExitCode -ne 0 -and
                $run.Output -match 'spec and handoff tiers to match before the raise') `
            -FailureMessage $run.Output
        Assert-Result -Name 'mismatch preserves spec handoff and decision bytes' `
            -Condition ((Get-BudgetFixtureSnapshot -Fixture $fixture) -ceq $before) `
            -FailureMessage 'Fixture files changed during refusal'
    }

    $results += Run-Test -Name 'Item 417 mixed-case grooming tier remains authorized after a raise' -Body {
        $fixture = New-BudgetGateFixture -Name 'mixed-case'
        $handoffText = [IO.File]::ReadAllText($fixture.Handoff)
        [IO.File]::WriteAllText($fixture.Handoff,
            $handoffText.Replace('"medium"', '"Medium"'), [Text.UTF8Encoding]::new($false))
        $handoffBefore = (Get-FileHash -LiteralPath $fixture.Handoff).Hash
        # The schema requires lowercase, so exercise the precheck's accepted casing
        # directly through the real persistence and authorization helpers.
        $handoff = Get-Content -LiteralPath $fixture.Handoff -Raw | ConvertFrom-Json
        $plan = Get-GroomingBudgetRaisePlan -Handoff $handoff -BudgetTier high -ProjectRoot $fixture.Project
        Assert-Result -Name 'precheck accepts mixed-case handoff tier' `
            -Condition ($plan.From -ceq 'medium' -and $plan.To -ceq 'high') `
            -FailureMessage ($plan | Out-String)
        $context = @{
            BudgetRaise = $plan; Handoff = $handoff; LatestHandoff = Get-Item -LiteralPath $fixture.Handoff
            SessionDir = $fixture.Session; RepoRoot = $fixture.Project; BudgetCeilings = Get-BudgetCeilings
            GateReason = 'The requested scope requires additional implementation capacity'
        }
        $null = Invoke-GroomingBudgetRaise -Context $context
        $specTier = Get-SpecBudgetTier -SpecPath $fixture.Spec
        Assert-Result -Name 'raise persists the higher spec tier' `
            -Condition ($specTier -ceq 'high') -FailureMessage $specTier
        foreach ($tier in @($specTier, 'High')) {
            Assert-Result -Name ('recorded raise authorizes mixed-case handoff with spec tier ' + $tier) `
                -Condition (Test-RecordedGroomingBudgetRaise -Handoff $handoff -HandoffFile $fixture.Handoff `
                    -SpecTier $tier -ProjectRoot $fixture.Project) `
                -FailureMessage 'The recorded raise does not authorize the casing accepted by its precheck'
        }
        $recordPath = $context.BudgetDecisionRecordPath
        $recordText = [IO.File]::ReadAllText($recordPath)
        [IO.File]::WriteAllText($recordPath,
            $recordText.Replace('"medium"', '"Medium"').Replace('"high"', '"High"'),
            [Text.UTF8Encoding]::new($false))
        Assert-Result -Name 'mixed-case record endpoints authorize the same raise' `
            -Condition (Test-RecordedGroomingBudgetRaise -Handoff $handoff -HandoffFile $fixture.Handoff `
                -SpecTier high -ProjectRoot $fixture.Project) `
            -FailureMessage 'Record endpoint casing changed authorization'
        Assert-Result -Name 'mixed-case handoff remains immutable' `
            -Condition ((Get-FileHash -LiteralPath $fixture.Handoff).Hash -eq $handoffBefore) `
            -FailureMessage 'The mixed-case handoff was edited'
    }

    $results += Run-Test -Name 'Item 417 approved research closure refuses a budget raise without writes' -Body {
        $fixture = New-BudgetGateFixture -Name 'approved-closure' -Target done
        $research = Join-Path (Split-Path -Parent $fixture.Handoff) 'F-417-20261130T000000Z.json'
        @{
            task_id = 'F-417'; source_phase = 'research'; target_phase = 'grooming'
            human_decisions = @{ approved = @('F-417') }
        } | ConvertTo-Json -Depth 8 | Set-Content -LiteralPath $research -Encoding utf8
        $before = Get-BudgetFixtureSnapshot -Fixture $fixture
        Push-Location $fixture.Project
        try {
            $plain = Invoke-ExternalCommand {
                & $pwshCmd -NoProfile -File $crucible -Init -TaskId F-417 `
                    -ProjectRoot $fixture.Project -Quiet -GateOutcome accepted `
                    -GateReason 'The research already approved this closure'
            }
        } finally { Pop-Location }
        Assert-Result -Name 'plain acceptance establishes that no closure gate is pending' `
            -Condition ($plain.ExitCode -ne 0 -and $plain.Output -match 'No gate is pending') `
            -FailureMessage $plain.Output
        Assert-Result -Name 'plain refusal preserves every fixture file' `
            -Condition ((Get-BudgetFixtureSnapshot -Fixture $fixture) -ceq $before) `
            -FailureMessage $plain.Output
        $run = Invoke-BudgetGateFixture -Fixture $fixture -Tier high
        Assert-Result -Name 'budget request with no pending gate preserves every fixture file' `
            -Condition ((Get-BudgetFixtureSnapshot -Fixture $fixture) -ceq $before) `
            -FailureMessage $run.Output
        Assert-Result -Name 'budget request explains the absent gate' `
            -Condition ($run.ExitCode -ne 0 -and $run.Output -match 'No gate is pending') `
            -FailureMessage $run.Output
    }
    foreach ($case in @(
        @{ Name = 'lower tier'; Tier = 'low'; Source = 'grooming'
            Target = 'implementation'; Outcome = 'accepted' },
        @{ Name = 'same tier'; Tier = 'medium'; Source = 'grooming'
            Target = 'implementation'; Outcome = 'accepted' },
        @{ Name = 'non-grooming gate'; Tier = 'high'; Source = 'deployment'
            Target = 'done'; Outcome = 'accepted' },
        @{ Name = 'missing acceptance'; Tier = 'high'; Source = 'grooming'
            Target = 'implementation'; Outcome = '' },
        @{ Name = 'rejected outcome'; Tier = 'high'; Source = 'grooming'
            Target = 'implementation'; Outcome = 'rejected' },
        @{ Name = 'redirected outcome'; Tier = 'high'; Source = 'grooming'
            Target = 'implementation'; Outcome = 'redirected' },
        @{ Name = 'abandoned outcome'; Tier = 'high'; Source = 'grooming'
            Target = 'implementation'; Outcome = 'abandoned' }
    )) {
        $results += Run-Test -Name ('Item 417 refuses ' + $case.Name + ' without changes') -Body {
            $fixture = New-BudgetGateFixture -Name ($case.Name.Replace(' ', '-')) `
                -Source $case.Source -Target $case.Target
            $before = Get-BudgetFixtureSnapshot -Fixture $fixture
            $run = Invoke-BudgetGateFixture -Fixture $fixture -Tier $case.Tier -Outcome $case.Outcome
            Assert-Result -Name 'invalid budget option is refused' -Condition ($run.ExitCode -ne 0) `
                -FailureMessage $run.Output
            Assert-Result -Name 'refusal leaves every fixture file unchanged' `
                -Condition ((Get-BudgetFixtureSnapshot -Fixture $fixture) -ceq $before) `
                -FailureMessage $run.Output
            Assert-Result -Name 'refusal explains the budget option rule rather than a missing parameter' `
                -Condition ($run.Output -match '(?i)budget.?tier' -and
                    $run.Output -match '(?i)rais|higher|grooming|accept' -and
                    $run.Output -notmatch '(?i)parameter cannot be found|NamedParameterNotFound') `
                -FailureMessage $run.Output
        }
    }
} finally {
    if ([IO.Path]::GetFullPath($tempRoot).StartsWith(
        [IO.Path]::GetFullPath((Get-TestRunRoot)), [StringComparison]::OrdinalIgnoreCase)) {
        Remove-Item -LiteralPath $tempRoot -Recurse -Force
    }
}

if ($results -contains $false) {
    Write-Host "`nItem 417 budget gate reproduction failed." -ForegroundColor Red
    exit 1
}
Write-Host "`nAll item 417 budget gate tests passed." -ForegroundColor Green
exit 0
