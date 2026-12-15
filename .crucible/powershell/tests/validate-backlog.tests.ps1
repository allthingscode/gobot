# Regression tests for powershell/validate-backlog.ps1.
#
# Focus: Check B (Broken Links) must catch missing-file links in the
# scaffold's unified `## Active Items` table, and must not flag links
# inside HTML comments. Historically the broken-links pass was gated on
# legacy `## **Features**` / `## **Bugs**` / `## **Chores**` section
# headers and never triggered on adopters using the scaffolded template.

$ErrorActionPreference = "Stop"
$REPO_ROOT = (Resolve-Path -Path "$PSScriptRoot/../..").Path
. (Join-Path $PSScriptRoot '_harness.ps1')
. (Join-Path $REPO_ROOT "powershell/lib/platform.ps1")
$SCRIPT = Join-Path $REPO_ROOT "powershell/validate-backlog.ps1"
$results = @()







function New-MinimalBacklogTree {
    param([string]$Root)
    New-Item -ItemType Directory -Path (Join-Path $Root "features/active")  -Force | Out-Null
    New-Item -ItemType Directory -Path (Join-Path $Root "features/archived") -Force | Out-Null
    New-Item -ItemType Directory -Path (Join-Path $Root "bugs/active")      -Force | Out-Null
    New-Item -ItemType Directory -Path (Join-Path $Root "bugs/archived")    -Force | Out-Null
    New-Item -ItemType Directory -Path (Join-Path $Root "chores/active")    -Force | Out-Null
    New-Item -ItemType Directory -Path (Join-Path $Root "chores/archived")  -Force | Out-Null
}

function New-SpecFile {
    param(
        [string]$Root,
        [string]$RelPath,
        [string]$ItemId,
        [string]$Priority = "P2",
        [string]$Title = "Sample",
        [string]$Status = "Ready",
        [string[]]$FileAffinity = @(),
        [string]$BudgetTier = "",
        [string]$Type = "Chore"
    )
    $full = Join-Path $Root $RelPath
    New-Item -ItemType Directory -Path (Split-Path -Parent $full) -Force | Out-Null
    
    $affinityBlock = ""
    if ($FileAffinity.Count -gt 0) {
        $affinityBlock = "`nfile_affinity:`n" + (($FileAffinity | ForEach-Object { "  - " + $_ }) -join "`n")
    }
    
    $budgetBlock = ""
    if ($BudgetTier) {
        $budgetBlock = "`nbudget_tier: `"$BudgetTier`""
    }
    
    @"
---
item_id: "$ItemId"
type: "$Type"
status: "$Status"
priority: "$Priority"$affinityBlock$budgetBlock
target_phase: "implementation"
created_at: "2026-05-25"
---

# $Title
"@ | Set-Content -LiteralPath $full -Encoding UTF8
}

function Invoke-Validator {
    param([string]$BacklogPath, [string]$ProjectRoot = "", [switch]$KeepWorkingDirectory)
    if (-not $ProjectRoot -and -not $KeepWorkingDirectory) {
        $ProjectRoot = Split-Path -Parent $BacklogPath
    }
    $cmdArgs = @("-BacklogPath", $BacklogPath)
    if (-not [string]::IsNullOrWhiteSpace($ProjectRoot)) {
        $cmdArgs += @("-ProjectRoot", $ProjectRoot)
    }
    $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $SCRIPT @cmdArgs 2>&1 })
    return @{ ExitCode = $LASTEXITCODE; Output = ($outputLines -join "`n") }
}

$tempRoot = New-TestFixtureRoot -NameHint "validate-backlog-test"

try {
    foreach ($case in @(
        @{ Dir = 'bugs'; Id = 'B-462'; Status = 'Ready'; Row = $false },
        @{ Dir = 'bugs'; Id = 'B-463'; Status = 'Resolved'; Row = $true },
        @{ Dir = 'features'; Id = 'F-462'; Status = 'Ready'; Row = $false },
        @{ Dir = 'chores'; Id = 'C-462'; Status = 'Resolved'; Row = $false }
    )) {
        $results += Run-Test -Name ("Item462 bare spec: $($case.Dir) $($case.Status)") -Body {
            $root = Join-Path $tempRoot ("item462-" + $case.Id)
            New-MinimalBacklogTree -Root $root
            $relPath = "$($case.Dir)/$($case.Id)_Sample.md"
            New-SpecFile -Root $root -RelPath $relPath -ItemId $case.Id -Status $case.Status
            $backlog = Join-Path $root 'BACKLOG.md'
            $row = if ($case.Row) { "| [$($case.Id)]($relPath) | P2 | $($case.Status) | Sample | Operator |" } else { '' }
            Set-Content -LiteralPath $backlog -Value "# Backlog`n## Active Items`n| ID | Priority | Status | Title | Target |`n|---|---|---|---|---|`n$row" -Encoding UTF8
            $r = Invoke-Validator -BacklogPath $backlog
            if ($case.Status -eq 'Resolved') {
                Assert-Result 'terminal bare spec warns and passes' ($r.ExitCode -eq 0 -and $r.Output.Contains("[WARN] Misplaced spec: $relPath")) ("exit $($r.ExitCode): $($r.Output)")
            } else {
                Assert-Result 'live bare spec is rejected and named' ($r.ExitCode -eq 2 -and $r.Output.Contains("Misplaced spec: $relPath")) ("exit $($r.ExitCode): $($r.Output)")
            }
        }
    }
    foreach ($case in @(
        @{ Field = 'priority'; Value = 'high' }, @{ Field = 'priority'; Value = 'P4' },
        @{ Field = 'priority'; Value = '""' }, @{ Field = 'budget_tier'; Value = 'bad-tier' },
        @{ Field = 'budget_tier'; Value = '""' }
    )) {
        $results += Run-Test -Name ("Rereview255 validator refuses " + $case.Field + '=' + $case.Value) -Body {
            $root = Join-Path $tempRoot ('rereview-' + $results.Count)
            New-MinimalBacklogTree -Root $root
            $path = Join-Path $root 'chores/active/C-255.md'
            $priority = if ($case.Field -eq 'priority') { $case.Value } else { 'P2' }
            $budget = if ($case.Field -eq 'budget_tier') { $case.Value } else { 'low' }
            Set-Content -LiteralPath $path -Value ("---`nitem_id: C-255`ntype: chore`npriority: $priority`nbudget_tier: $budget`n---") -Encoding UTF8
            $backlog = Join-Path $root 'BACKLOG.md'
            Set-Content -LiteralPath $backlog -Value '# Backlog' -Encoding UTF8
            $r = Invoke-Validator -BacklogPath $backlog -ProjectRoot $root
            Assert-Result 'validator error names field and spec' ($r.ExitCode -eq 2 -and $r.Output.Contains($case.Field) -and $r.Output.Contains($path)) $r.Output
        }
    }
    $results += Run-Test -Name "Review255 malformed filename is a validation error without a crash" -Body {
        $root = Join-Path $tempRoot "review255-filename"
        New-MinimalBacklogTree -Root $root
        New-SpecFile -Root $root -RelPath "chores/active/_draft.md" -ItemId "C-255"
        $backlog = Join-Path $root "BACKLOG.md"
        Set-Content -LiteralPath $backlog -Value "# Backlog`n## Active Items`n| ID | Status |`n|---|---|" -Encoding UTF8
        $r = Invoke-Validator -BacklogPath $backlog -ProjectRoot $root
        Assert-Result "malformed filename reported" ($r.ExitCode -eq 2 -and $r.Output.Contains("Invalid spec filename: '_draft.md'")) $r.Output
        Assert-Result "validator completes diagnostics" (-not $r.Output.Contains("BACKLOG VALIDATION ERROR:")) $r.Output
    }

    $results += Run-Test -Name "Item255 validator shares quoted identity budget and status readers" -Body {
        $root = Join-Path $tempRoot "item255-quotes"
        New-MinimalBacklogTree -Root $root
        $active = Join-Path $root "chores/active/C-255.md"
        Set-Content -LiteralPath $active -Value "---`nitem_id: 'C-255'`npriority: 'P2'`ntype: 'chore'`nstatus: 'Stub'`nbudget_tier: 'low'`n---" -Encoding UTF8
        $archived = Join-Path $root "chores/archived/C-256.md"
        Set-Content -LiteralPath $archived -Value "---`nstatus: 'Resolved'`n---" -Encoding UTF8
        $backlog = Join-Path $root "BACKLOG.md"
        Set-Content -LiteralPath $backlog -Encoding UTF8 -Value @"
# Backlog
## Priority Summary
| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 1 | C-255 |
| **P3** | 0 | - |
## Active Items
| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [C-255](chores/active/C-255.md) | P2 | Stub | Test | Groomer |
"@
        $r = Invoke-Validator -BacklogPath $backlog -ProjectRoot $root
        Assert-Result "quoted scalars validate" ($r.ExitCode -eq 0) $r.Output
        Set-Content -LiteralPath $active -Value "---`nitem_id: C-255`npriority: P2`ntype: chore`nstatus: Stub`nbudget_tier: bad-tier`n---" -Encoding UTF8
        $r = Invoke-Validator -BacklogPath $backlog -ProjectRoot $root
        Assert-Result "raw invalid tier reported" ($r.ExitCode -ne 0 -and $r.Output.Contains("'bad-tier'")) $r.Output
        Set-Content -LiteralPath $active -Value "---`nitem_id: C-255`ntype: chore`nstatus: Stub`nbudget_tier: low`n---" -Encoding UTF8
        $r = Invoke-Validator -BacklogPath $backlog -ProjectRoot $root
        Assert-Result "missing priority defaults P2" ($r.ExitCode -eq 0) $r.Output
    }

    $results += Run-Test -Name "Validator helper initialization performs no command discovery" -Body {
        # Item 262: an absent helper is a function-table lookup, not a search of
        # modules and executable PATH entries. Count the expensive operation rather
        # than timing it: WSL's inherited Windows PATH makes misses especially slow.
        $probe = Join-Path $tempRoot 'helper-initialization.ps1'
        $probeScript = @'
param([string]$LibraryPath, [string]$DependencyNames, [string]$IsolatedHelper)
$ErrorActionPreference = 'Stop'
$helpers = $DependencyNames -split ','
foreach ($helper in $helpers) {
    if (Test-Path -LiteralPath "Function:$helper") {
        throw "fresh child unexpectedly already defines $helper"
    }
}
# Sibling imports can transitively supply the missing dependency (git.ps1, for
# example, loads config-helpers.ps1). Stub their guards to isolate each import.
if ($IsolatedHelper) {
    foreach ($helper in $helpers) {
        if ($helper -ne $IsolatedHelper) {
            Set-Item -LiteralPath "Function:$helper" -Value { }
        }
    }
}
$lookups = [Collections.Generic.List[string]]::new()
function Get-Command {
    [CmdletBinding()]
    param([Parameter(Position = 0)][string]$Name)
    $lookups.Add($Name)
    Microsoft.PowerShell.Core\Get-Command @PSBoundParameters
}
. $LibraryPath
foreach ($helper in $helpers) {
    if (-not (Test-Path -LiteralPath "Function:$helper")) {
        throw "guarded dependency $helper was not loaded by $LibraryPath"
    }
}
if ($lookups.Count -ne 0) {
    throw ("expected 0 dependency command-discovery calls, got " + $lookups.Count + ": " + ($lookups -join ', '))
}
Write-Output 'guarded dependencies loaded; zero dependency command-discovery calls'
'@
        [IO.File]::WriteAllText($probe, $probeScript, [Text.UTF8Encoding]::new($false))
        $dependencies = [ordered]@{
            'backlog-io' = @('Get-ConfiguredPath', 'Get-PwshCommand', 'Open-FileLockHandle')
            'crucible-command' = @('Get-ConfiguredCrucibleRoot')
            'worktree' = @('Invoke-GitChecked', 'Resolve-PathFromRoot')
            'archive-task' = @('Invoke-WithBacklogLock', 'Test-PathWithinDirectory')
            'project-root' = @('Resolve-FilesystemPath')
        }
        foreach ($library in $dependencies.Keys) {
            # One entirely cold child per library, then a fresh child per guard.
            foreach ($isolatedHelper in (@('') + $dependencies[$library])) {
                $libraryPath = Join-Path $REPO_ROOT "powershell/lib/$library.ps1"
                $names = $dependencies[$library] -join ','
                $output = @(Invoke-ExternalCommand -AsLines {
                    & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $probe -LibraryPath $libraryPath -DependencyNames $names -IsolatedHelper $isolatedHelper 2>&1
                })
                $exitCode = $LASTEXITCODE
                $mode = if ($isolatedHelper) { "isolated $isolatedHelper" } else { 'cold' }
                Assert-Result -Name "$library ($mode) loads dependencies with zero discovery calls" -Condition ($exitCode -eq 0) -FailureMessage ("expected exit 0, got ${exitCode}: " + ($output -join "`n"))
            }
        }
    }

    foreach ($case in @('summary-only', 'fix-summary', 'valid-row')) {
        $results += Run-Test -Name "Item404 orphan check: $case" -Body {
            $root = Join-Path $tempRoot "item404-$case"
            New-MinimalBacklogTree -Root $root
            New-SpecFile -Root $root -RelPath 'bugs/active/B-404_Sample.md' -ItemId 'B-404' -Type 'Bug'
            $backlog = Join-Path $root 'BACKLOG.md'
            $summary = if ($case -eq 'fix-summary') { '| **P2** | 0 | - |' } else { '| **P2** | 1 | B-404 |' }
            $row = if ($case -eq 'valid-row') { '| [B-404](bugs/active/B-404_Sample.md) | P2 | Ready | Sample | Architect |' } else { '' }
            @"
# Backlog
## Priority Summary
| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
$summary
| **P3** | 0 | - |
## Active Items
| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
$row
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8
            if ($case -eq 'fix-summary') {
                $fixOutput = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $SCRIPT -BacklogPath $backlog -ProjectRoot $root -FixSummary 2>&1 })
                $p2Line = @(Get-Content -LiteralPath $backlog -Encoding UTF8 | Where-Object { $_ -match '^\| \*\*P2\*\* \|' })
                Assert-Result 'summary excludes row-less ID' ($p2Line.Count -eq 1 -and $p2Line[0] -notmatch 'B-404') ($p2Line -join "`n")
            }
            $r = Invoke-Validator -BacklogPath $backlog
            if ($case -eq 'valid-row') {
                Assert-Result 'proper row passes' ($r.ExitCode -eq 0) $r.Output
            } else {
                Assert-Result 'missing row reports orphan' ($r.ExitCode -eq 2 -and $r.Output.Contains('Orphaned file: bugs/active/B-404_Sample.md has no entry in BACKLOG.md')) $r.Output
            }
        }
    }

    # --- Test 1: clean tree with one valid link passes ---
    $results += Run-Test -Name "Clean tree with valid Active Items link passes" -Body {
        $root = Join-Path $tempRoot "clean"
        New-MinimalBacklogTree -Root $root
        New-SpecFile -Root $root -RelPath "chores/active/C-001_Hello.md" -ItemId "C-001" -Priority "P2" -Title "Hello"
        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 1 | C-001 |
| **P3** | 0 | - |

**Status Overview**: 1 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [C-001](chores/active/C-001_Hello.md) | P2 | Ready | Hello | Architect |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        $r = Invoke-Validator -BacklogPath $backlog
        Assert-Result -Name "clean tree exit 0" -Condition ($r.ExitCode -eq 0) -FailureMessage ("expected exit 0, got " + $r.ExitCode + ". Output: " + $r.Output)
    }

    $results += Run-Test -Name "FixSummary keeps an edit made to BACKLOG.md while it waits for the lock" -Body {
        $root = Join-Path $tempRoot "fix-summary-race"
        New-MinimalBacklogTree -Root $root
        New-SpecFile -Root $root -RelPath "chores/active/C-001_Hello.md" -ItemId "C-001" -Priority "P2" -Title "Hello"
        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 0 | - |
| **P3** | 0 | - |

**Status Overview**: 0 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [C-001](chores/active/C-001_Hello.md) | P2 | Ready | Hello | Architect |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        . (Join-Path $REPO_ROOT "powershell/lib/backlog-io.ps1")
        $lockPath = Get-BacklogLockFilePath -BacklogPath $backlog
        # The handle holds the lock before the child reads the backlog; a pathname alone
        # is immediately acquirable. Dispose only after the concurrent edit is complete.
        $lockHandle = $null
        $seen = @()
        try {
            $lockHandle = [System.IO.FileStream]::new($lockPath, [IO.FileMode]::OpenOrCreate,
                [IO.FileAccess]::ReadWrite, [IO.FileShare]::None, 1, [IO.FileOptions]::DeleteOnClose)
            $psi = [System.Diagnostics.ProcessStartInfo]::new((Get-PwshCommand))
            foreach ($a in @("-NoProfile", "-ExecutionPolicy", "Bypass", "-File", $SCRIPT, "-BacklogPath", $backlog, "-ProjectRoot", $root, "-FixSummary")) { $psi.ArgumentList.Add($a) }
            $psi.RedirectStandardOutput = $true
            $psi.UseShellExecute = $false
            $proc = [System.Diagnostics.Process]::Start($psi)
            while ($null -ne ($line = $proc.StandardOutput.ReadLine())) {
                $seen += $line
                if ($line -like "Auto-fixing Priority Summary*") { break }
            }
            Add-Content -LiteralPath $backlog -Value "| [C-002](chores/active/C-002_Added.md) | P2 | Ready | Added meanwhile | Architect |" -Encoding UTF8
        } finally {
            if ($null -ne $lockHandle) { $lockHandle.Dispose() }
        }
        $rest = $proc.StandardOutput.ReadToEnd()
        $proc.WaitForExit()
        $output = (($seen -join "`n") + "`n" + $rest)

        $after = Get-Content -LiteralPath $backlog -Raw -Encoding UTF8
        Assert-Result -Name "concurrent row survives" -Condition ($after -match 'Added meanwhile') -FailureMessage ("the row added while FixSummary waited was overwritten. Output: " + $output)
        Assert-Result -Name "stale read is reported" -Condition ($proc.ExitCode -eq 2 -and $output -match 'changed while it was being validated') -FailureMessage ("expected exit 2 naming the concurrent change, got " + $proc.ExitCode + ". Output: " + $output)
    }

    # --- Test 2 (REGRESSION): missing-file link in `## Active Items` table must fail ---
    $results += Run-Test -Name "REGRESSION: missing-file link in Active Items table is caught" -Body {
        $root = Join-Path $tempRoot "drift"
        New-MinimalBacklogTree -Root $root
        New-SpecFile -Root $root -RelPath "chores/active/C-001_Hello.md" -ItemId "C-001" -Priority "P2" -Title "Hello"
        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 1 | C-001 |
| **P3** | 0 | - |

**Status Overview**: 1 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [C-001](chores/active/C-001_Hello.md) | P2 | Ready | Hello | Architect |
| [C-999](chores/active/C-999_Ghost.md) | P2 | Ready | Phantom row | Architect |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        $r = Invoke-Validator -BacklogPath $backlog
        Assert-Result -Name "drift exit non-zero" -Condition ($r.ExitCode -ne 0) -FailureMessage ("expected non-zero exit, got " + $r.ExitCode + ". Output: " + $r.Output)
        Assert-Result -Name "drift error mentions C-999 path" -Condition ($r.Output -match "C-999_Ghost\.md") -FailureMessage ("expected broken-link error mentioning the missing file. Output: " + $r.Output)
        Assert-Result -Name "drift error labeled broken link" -Condition ($r.Output -match "Broken link") -FailureMessage ("expected 'Broken link' in error output. Output: " + $r.Output)
    }

    # --- Test 3: HTML-commented example link must not be flagged ---
    $results += Run-Test -Name "HTML-commented example link does not produce false positive" -Body {
        $root = Join-Path $tempRoot "templated"
        New-MinimalBacklogTree -Root $root
        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 0 | - |
| **P3** | 0 | - |

**Status Overview**: 0 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
<!-- Example active item link: | [F-001](features/active/F-001_example_feature.md) | P1 | Ready | Example | Groomer | -->
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        $r = Invoke-Validator -BacklogPath $backlog
        Assert-Result -Name "templated exit 0" -Condition ($r.ExitCode -eq 0) -FailureMessage ("expected exit 0 (commented example link should be skipped), got " + $r.ExitCode + ". Output: " + $r.Output)
    }

    # --- Test 4: Stub-Only Close-Out - row Status=Stub + spec status=Stub passes ---
    $results += Run-Test -Name "Stub-Only Close-Out: row Status=Stub matches spec status=Stub" -Body {
        $root = Join-Path $tempRoot "stub-only-closeout-ok"
        New-MinimalBacklogTree -Root $root
        New-SpecFile -Root $root -RelPath "chores/active/C-001_Stub_Item.md" -ItemId "C-001" -Priority "P2" -Title "Stub Item" -Status "Stub"
        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 1 | C-001 |
| **P3** | 0 | - |

**Status Overview**: 1 active items.

## Active Items

| ID | Status | Title | Target |
|---|---|---|---|
| [C-001](chores/active/C-001_Stub_Item.md) | Stub | Stub Item | Groomer |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        $r = Invoke-Validator -BacklogPath $backlog
        Assert-Result -Name "stub-only-closeout-ok exit 0" -Condition ($r.ExitCode -eq 0) -FailureMessage ("expected exit 0, got " + $r.ExitCode + ". Output: " + $r.Output)
    }

    # --- Test 5 (REGRESSION): row says Stub but spec frontmatter says Ready (mislabeled stub) ---
    $results += Run-Test -Name "REGRESSION: mislabeled stub (row Stub, spec Ready) is caught" -Body {
        $root = Join-Path $tempRoot "stub-only-closeout-mislabeled"
        New-MinimalBacklogTree -Root $root
        New-SpecFile -Root $root -RelPath "chores/active/C-001_Mislabeled.md" -ItemId "C-001" -Priority "P2" -Title "Mislabeled" -Status "Ready"
        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 1 | C-001 |
| **P3** | 0 | - |

**Status Overview**: 1 active items.

## Active Items

| ID | Status | Title | Target |
|---|---|---|---|
| [C-001](chores/active/C-001_Mislabeled.md) | Stub | Mislabeled | Groomer |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        $r = Invoke-Validator -BacklogPath $backlog
        Assert-Result -Name "mislabeled exit non-zero" -Condition ($r.ExitCode -ne 0) -FailureMessage ("expected non-zero exit, got " + $r.ExitCode + ". Output: " + $r.Output)
        Assert-Result -Name "mislabeled error labeled" -Condition ($r.Output -match "Stub-row convention") -FailureMessage ("expected 'Stub-row convention' in output. Output: " + $r.Output)
        Assert-Result -Name "mislabeled mentions Ready" -Condition ($r.Output -match "spec frontmatter status is 'Ready'") -FailureMessage ("expected explanation of the spec's actual status. Output: " + $r.Output)
    }

    # --- Test 6 (REGRESSION): spec says status=Stub but BACKLOG row says Ready (orphan stub) ---
    $results += Run-Test -Name "REGRESSION: orphan stub spec (spec Stub, row Ready) is caught" -Body {
        $root = Join-Path $tempRoot "stub-only-closeout-orphan"
        New-MinimalBacklogTree -Root $root
        New-SpecFile -Root $root -RelPath "chores/active/C-001_Orphan.md" -ItemId "C-001" -Priority "P2" -Title "Orphan" -Status "Stub"
        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 1 | C-001 |
| **P3** | 0 | - |

**Status Overview**: 1 active items.

## Active Items

| ID | Status | Title | Target |
|---|---|---|---|
| [C-001](chores/active/C-001_Orphan.md) | Ready | Orphan | Architect |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        $r = Invoke-Validator -BacklogPath $backlog
        Assert-Result -Name "orphan exit non-zero" -Condition ($r.ExitCode -ne 0) -FailureMessage ("expected non-zero exit, got " + $r.ExitCode + ". Output: " + $r.Output)
        Assert-Result -Name "orphan error labeled" -Condition ($r.Output -match "Stub-row convention") -FailureMessage ("expected 'Stub-row convention' in output. Output: " + $r.Output)
        Assert-Result -Name "orphan mentions spec path" -Condition ($r.Output -match "C-001_Orphan\.md") -FailureMessage ("expected the spec path in the error. Output: " + $r.Output)
    }

    # --- Test 7 (REGRESSION): stale archived spec status is repaired when a non-first BACKLOG row is terminal ---
    $results += Run-Test -Name "REGRESSION: stale archived status is repaired from non-first terminal BACKLOG row" -Body {
        $root = Join-Path $tempRoot "archived-stale-terminal"
        New-MinimalBacklogTree -Root $root
        $specPath = Join-Path $root "chores/archived/C-304_Multi_Model_Routing_Audit.md"
        New-SpecFile -Root $root -RelPath "chores/archived/C-303_Previous_Resolved.md" -ItemId "C-303" -Priority "P2" -Title "Previous Resolved" -Status "Resolved"
        New-SpecFile -Root $root -RelPath "chores/archived/C-304_Multi_Model_Routing_Audit.md" -ItemId "C-304" -Priority "P2" -Title "Multi Model Routing Audit" -Status "Ready for Deploy"
        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 0 | - |
| **P3** | 0 | - |

**Status Overview**: 0 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [C-303](chores/archived/C-303_Previous_Resolved.md) | P2 | Resolved | Previous Resolved | Operator |
| [C-304](chores/archived/C-304_Multi_Model_Routing_Audit.md) | P2 | Resolved | Multi Model Routing Audit | Operator |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        $r = Invoke-Validator -BacklogPath $backlog
        $updated = Get-Content -LiteralPath $specPath -Raw
        Assert-Result -Name "stale terminal exit 0" -Condition ($r.ExitCode -eq 0) -FailureMessage ("expected exit 0 after auto-repair, got " + $r.ExitCode + ". Output: " + $r.Output)
        Assert-Result -Name "stale terminal repaired" -Condition ($updated -match 'status:\s*"Resolved"') -FailureMessage ("expected archived spec status to be repaired to Resolved. Content: " + $updated)
        Assert-Result -Name "stale terminal output warns" -Condition ($r.Output -match "Repaired archived spec status") -FailureMessage ("expected repair warning in output. Output: " + $r.Output)
    }

    # --- Test 8: stale archived spec status still fails when BACKLOG row is not terminal ---
    $results += Run-Test -Name "Archived stale status fails when BACKLOG row is not terminal" -Body {
        $root = Join-Path $tempRoot "archived-stale-nonterminal"
        New-MinimalBacklogTree -Root $root
        New-SpecFile -Root $root -RelPath "chores/archived/C-305_Still_In_Flight.md" -ItemId "C-305" -Priority "P2" -Title "Still In Flight" -Status "Ready for Deploy"
        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 0 | - |
| **P3** | 0 | - |

**Status Overview**: 0 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [C-305](chores/archived/C-305_Still_In_Flight.md) | P2 | Ready for Deploy | Still In Flight | Operator |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        $r = Invoke-Validator -BacklogPath $backlog
        Assert-Result -Name "stale nonterminal exit non-zero" -Condition ($r.ExitCode -ne 0) -FailureMessage ("expected non-zero exit, got " + $r.ExitCode + ". Output: " + $r.Output)
        Assert-Result -Name "stale nonterminal error" -Condition ($r.Output -match "Archived file has incorrect status") -FailureMessage ("expected archived status error. Output: " + $r.Output)
    }

    # --- Test 9: archived file with missing status remains malformed and fails ---
    $results += Run-Test -Name "Archived file with missing status frontmatter is caught" -Body {
        $root = Join-Path $tempRoot "archived-missing-status"
        New-MinimalBacklogTree -Root $root
        $specPath = Join-Path $root "features/archived/F-101_Missing_Status.md"
        New-Item -ItemType Directory -Path (Split-Path -Parent $specPath) -Force | Out-Null
@"
---
item_id: "F-101"
type: "Feature"
priority: "P1"
target_phase: "done"
---

# Missing Status
"@ | Set-Content -LiteralPath $specPath -Encoding UTF8
        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 0 | - |
| **P3** | 0 | - |

**Status Overview**: 0 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [F-101](features/archived/F-101_Missing_Status.md) | P1 | Production | Missing Status | Operator |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        $r = Invoke-Validator -BacklogPath $backlog
        Assert-Result -Name "missing status exit non-zero" -Condition ($r.ExitCode -ne 0) -FailureMessage ("expected non-zero exit, got " + $r.ExitCode + ". Output: " + $r.Output)
        Assert-Result -Name "missing status error" -Condition ($r.Output -match "missing status frontmatter") -FailureMessage ("expected missing status error. Output: " + $r.Output)
    }

    # Found while fixing item 182: the frontmatter was joined into one string, so an unquoted
    # status read on through every later line and a correctly archived spec failed.
    $results += Run-Test -Name "Archived spec with an unquoted terminal status passes" -Body {
        $root = Join-Path $tempRoot "archived-unquoted-status"
        New-MinimalBacklogTree -Root $root
        $specPath = Join-Path $root "features/archived/F-102_Unquoted.md"
        New-Item -ItemType Directory -Path (Split-Path -Parent $specPath) -Force | Out-Null
@"
---
item_id: F-102
type: feature
status: Production
priority: P1
---

# Unquoted Status
"@ | Set-Content -LiteralPath $specPath -Encoding UTF8
        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 0 | - |
| **P3** | 0 | - |

**Status Overview**: 0 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [F-102](features/archived/F-102_Unquoted.md) | P1 | Production | Unquoted Status | Operator |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        $r = Invoke-Validator -BacklogPath $backlog
        Assert-Result -Name "no archived status error" -Condition ($r.Output -notmatch "Archived file has (incorrect|missing) status") -FailureMessage ("an unquoted Production status was rejected. Output: " + $r.Output)
        Assert-Result -Name "not rewritten as stale" -Condition ($r.Output -notmatch "Repaired archived spec status") -FailureMessage ("an unquoted Production status was treated as stale and rewritten. Output: " + $r.Output)
        Assert-Result -Name "exit zero" -Condition ($r.ExitCode -eq 0) -FailureMessage ("expected exit 0, got " + $r.ExitCode + ". Output: " + $r.Output)
    }

    # --- Test 9: mojibake detection in BACKLOG.md fails validation ---
    $results += Run-Test -Name "Mojibake detection in BACKLOG.md fails validation" -Body {
        $root = Join-Path $tempRoot "mojibake"
        New-MinimalBacklogTree -Root $root
        New-SpecFile -Root $root -RelPath "chores/active/C-001_Hello.md" -ItemId "C-001" -Priority "P2" -Title "Hello"
        $backlog = Join-Path $root "BACKLOG.md"
        $dirtyText = "bad " + [char]0x00C3 + [char]0x00A9 + " marker"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 1 | C-001 |
| **P3** | 0 | - |

**Status Overview**: 1 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [C-001](chores/active/C-001_Hello.md) | P2 | Ready | $dirtyText | Architect |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        $r = Invoke-Validator -BacklogPath $backlog
        Assert-Result -Name "mojibake exit non-zero" -Condition ($r.ExitCode -ne 0) -FailureMessage ("expected non-zero exit, got " + $r.ExitCode + ". Output: " + $r.Output)
        Assert-Result -Name "mojibake error message" -Condition ($r.Output -match "Mojibake detected in BACKLOG.md") -FailureMessage ("expected mojibake detection message. Output: " + $r.Output)
    }

    # --- Test 10: file_affinity path-existence check ---
    $results += Run-Test -Name "file_affinity validation: valid, wildcard, and nonexistent paths" -Body {
        $affinityTimer = [Diagnostics.Stopwatch]::StartNew()
        $root = Join-Path $tempRoot "affinity-validation"
        New-MinimalBacklogTree -Root $root
        
        # Create some real project files
        $projDir = Join-Path $root "internal/doctor"
        New-Item -ItemType Directory -Path $projDir -Force | Out-Null
        New-Item -ItemType File -Path (Join-Path $projDir "helper.go") -Force | Out-Null
        New-Item -ItemType File -Path (Join-Path $root "root_script.ps1") -Force | Out-Null
        
        # Case A: Clean spec with valid file, directory, and wildcard affinities
        New-SpecFile -Root $root -RelPath "chores/active/C-001_Good_Affinity.md" -ItemId "C-001" -Priority "P2" -Title "Good Affinity" -FileAffinity @(
            "internal/doctor",
            "root_script.ps1",
            "internal/doctor/*.go"
        )
        
        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 1 | C-001 |
| **P3** | 0 | - |

**Status Overview**: 1 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [C-001](chores/active/C-001_Good_Affinity.md) | P2 | Ready | Good Affinity | Architect |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        # Run validation - should PASS
        $r = Invoke-Validator -BacklogPath $backlog -ProjectRoot $root
        Assert-Result -Name "good affinity passes" -Condition ($r.ExitCode -eq 0) -FailureMessage ("expected exit 0, got " + $r.ExitCode + ". Output: " + $r.Output)

        # Planned files must distinguish missing paths from stale markers. Item 220.
        foreach ($style in @("block", "flow")) {
            foreach ($case in @(
                @{ Entry = "planned.go (new)"; Warning = "" },
                @{ Entry = "root_script.ps1 (new)"; Warning = "File affinity path marked new already exists" },
                @{ Entry = "missing.go"; Warning = "File affinity path does not exist" }
            )) {
                New-SpecFile -Root $root -RelPath "chores/active/C-001_Good_Affinity.md" -ItemId "C-001" -Priority "P2" -Title "Good Affinity" -FileAffinity @($case.Entry)
                if ($style -eq "flow") {
                    $specPath = Join-Path $root "chores/active/C-001_Good_Affinity.md"
                    $content = Get-Content -LiteralPath $specPath -Raw
                    $content = $content.Replace("file_affinity:`n  - " + $case.Entry, 'file_affinity: ["' + $case.Entry + '"]')
                    [IO.File]::WriteAllText($specPath, $content, [Text.UTF8Encoding]::new($false))
                }
                $r = Invoke-Validator -BacklogPath $backlog -ProjectRoot $root
                Assert-Result -Name "$style $($case.Entry) remains advisory" -Condition ($r.ExitCode -eq 0) -FailureMessage $r.Output
                $warnings = @($r.Output -split "`n" | Where-Object { $_ -match '\[WARN\] File affinity' })
                Assert-Result -Name "$style $($case.Entry) warning" -Condition (($case.Warning -eq "" -and $warnings.Count -eq 0) -or ($case.Warning -ne "" -and $warnings.Count -eq 1 -and $warnings[0].Contains($case.Warning))) -FailureMessage $r.Output
            }
        }
        New-SpecFile -Root $root -RelPath "chores/active/C-001_Good_Affinity.md" -ItemId "C-001" -Priority "P2" -Title "Good Affinity" -FileAffinity @("root_script.ps1")

        # Item 231: the validator shares the scope reader, which reads the whole frontmatter.
        # Its old copy stopped at line 50, so an entry after that was never checked.
        New-SpecFile -Root $root -RelPath "chores/active/C-001_Good_Affinity.md" -ItemId "C-001" -Priority "P2" -Title "Good Affinity" -FileAffinity @("missing_late.go")
        $longSpec = Join-Path $root "chores/active/C-001_Good_Affinity.md"
        $filler = ((1..55) | ForEach-Object { "note_" + $_ + ": filler" }) -join "`n"
        $longText = (Get-Content -LiteralPath $longSpec -Raw).Replace("file_affinity:", $filler + "`nfile_affinity:")
        [IO.File]::WriteAllText($longSpec, $longText, [Text.UTF8Encoding]::new($false))
        $r = Invoke-Validator -BacklogPath $backlog -ProjectRoot $root
        Assert-Result -Name "affinity after line 50 is checked" -Condition ($r.Output -match "File affinity path does not exist: .*missing_late\.go") -FailureMessage $r.Output
        New-SpecFile -Root $root -RelPath "chores/active/C-001_Good_Affinity.md" -ItemId "C-001" -Priority "P2" -Title "Good Affinity" -FileAffinity @("root_script.ps1")

        # Case B: Spec with a nonexistent literal path
        New-SpecFile -Root $root -RelPath "chores/active/C-002_Bad_Affinity.md" -ItemId "C-002" -Priority "P2" -Title "Bad Affinity" -FileAffinity @(
            "internal/doctor",
            "scripts/nonexistent.ps1"
        )
        
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 2 | C-001, C-002 |
| **P3** | 0 | - |

**Status Overview**: 2 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [C-001](chores/active/C-001_Good_Affinity.md) | P2 | Ready | Good Affinity | Architect |
| [C-002](chores/active/C-002_Bad_Affinity.md) | P2 | Ready | Bad Affinity | Architect |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        # Run validation - should PASS with warning
        $r = Invoke-Validator -BacklogPath $backlog -ProjectRoot $root
        Assert-Result -Name "bad affinity warning passes" -Condition ($r.ExitCode -eq 0) -FailureMessage ("expected exit 0 (warn-only), got " + $r.ExitCode + ". Output: " + $r.Output)
        Assert-Result -Name "bad affinity warning contains spec path" -Condition ($r.Output.Contains("C-002_Bad_Affinity.md")) -FailureMessage ("expected warning message referencing the bad spec file. Output: " + $r.Output)
        Assert-Result -Name "bad affinity warning contains bad path" -Condition ($r.Output.Contains("scripts/nonexistent.ps1")) -FailureMessage ("expected warning message referencing the bad path. Output: " + $r.Output)

        # Case C: Spec with a wildcard pattern matching nothing
        New-SpecFile -Root $root -RelPath "chores/active/C-002_Bad_Affinity.md" -ItemId "C-002" -Priority "P2" -Title "Bad Affinity" -FileAffinity @(
            "internal/doctor/*.py"
        )
        # Run validation - should PASS with warning
        $r = Invoke-Validator -BacklogPath $backlog -ProjectRoot $root
        Assert-Result -Name "bad wildcard warning passes" -Condition ($r.ExitCode -eq 0) -FailureMessage ("expected exit 0 (warn-only), got " + $r.ExitCode + ". Output: " + $r.Output)
        Assert-Result -Name "bad wildcard warning message" -Condition ($r.Output.Contains("internal/doctor/*.py")) -FailureMessage ("expected warning message referencing the bad wildcard path. Output: " + $r.Output)
        Write-Host ("Affinity validation cases completed in {0:F2}s." -f $affinityTimer.Elapsed.TotalSeconds)
    }

    # --- Test 11: file_affinity is ProjectRoot-aware from different CWD ---
    $results += Run-Test -Name "file_affinity validation: ProjectRoot-aware from foreign CWD" -Body {
        $root = Join-Path $tempRoot "project-root-aware"
        New-MinimalBacklogTree -Root $root
        
        # Create a real project file
        New-Item -ItemType File -Path (Join-Path $root "valid_root_file.ps1") -Force | Out-Null
        
        # Spec with file_affinity referencing the root file
        New-SpecFile -Root $root -RelPath "chores/active/C-001_Root_Aware.md" -ItemId "C-001" -Priority "P2" -Title "Root Aware" -FileAffinity @(
            "valid_root_file.ps1"
        )
        
        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 1 | C-001 |
| **P3** | 0 | - |

**Status Overview**: 1 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [C-001](chores/active/C-001_Root_Aware.md) | P2 | Ready | Root Aware | Architect |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        # Switch CWD to a completely different folder
        $foreignDir = Join-Path $tempRoot "foreign-cwd"
        New-Item -ItemType Directory -Path $foreignDir -Force | Out-Null
        
        $origCwd = (Get-Location).Path
        try {
            # Set CWD to foreign directory
            Set-Location -LiteralPath $foreignDir
            
            # Run validator, passing -ProjectRoot targeting $root
            $r = Invoke-Validator -BacklogPath $backlog -ProjectRoot $root
            Assert-Result -Name "resolves correctly from foreign CWD" -Condition ($r.ExitCode -eq 0) -FailureMessage ("expected exit 0, got " + $r.ExitCode + ". Output: " + $r.Output)
        } finally {
            Set-Location -LiteralPath $origCwd
        }
    }

    # --- Test 12: budget_tier validation: valid, absent, and invalid values ---
    $results += Run-Test -Name "budget_tier validation: valid, absent, and invalid values" -Body {
        $root = Join-Path $tempRoot "budget-tier-validation"
        New-MinimalBacklogTree -Root $root
        
        # Spec with valid budget_tier
        New-SpecFile -Root $root -RelPath "chores/active/C-001_Good_Budget.md" -ItemId "C-001" -Priority "P2" -Title "Good Budget" -BudgetTier "low"
        # Spec with absent budget_tier (should be OK)
        New-SpecFile -Root $root -RelPath "chores/active/C-002_Absent_Budget.md" -ItemId "C-002" -Priority "P2" -Title "Absent Budget"
        
        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 2 | C-001, C-002 |
| **P3** | 0 | - |

**Status Overview**: 2 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [C-001](chores/active/C-001_Good_Budget.md) | P2 | Ready | Good Budget | Architect |
| [C-002](chores/active/C-002_Absent_Budget.md) | P2 | Ready | Absent Budget | Architect |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        # Run validation - should PASS
        $r = Invoke-Validator -BacklogPath $backlog -ProjectRoot $root
        Assert-Result -Name "good and absent budget tiers pass" -Condition ($r.ExitCode -eq 0) -FailureMessage ("expected exit 0, got " + $r.ExitCode + ". Output: " + $r.Output)

        # Spec with invalid budget_tier
        New-SpecFile -Root $root -RelPath "chores/active/C-003_Bad_Budget.md" -ItemId "C-003" -Priority "P2" -Title "Bad Budget" -BudgetTier "small"

        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 3 | C-001, C-002, C-003 |
| **P3** | 0 | - |

**Status Overview**: 3 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [C-001](chores/active/C-001_Good_Budget.md) | P2 | Ready | Good Budget | Architect |
| [C-002](chores/active/C-002_Absent_Budget.md) | P2 | Ready | Absent Budget | Architect |
| [C-003](chores/active/C-003_Bad_Budget.md) | P2 | Ready | Bad Budget | Architect |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        # Run validation - should FAIL
        $r = Invoke-Validator -BacklogPath $backlog -ProjectRoot $root
        Assert-Result -Name "invalid budget tier fails" -Condition ($r.ExitCode -ne 0) -FailureMessage ("expected exit non-zero, got " + $r.ExitCode + ". Output: " + $r.Output)
        Assert-Result -Name "invalid budget tier error message" -Condition ($r.Output -match "Invalid budget_tier.*'small'") -FailureMessage ("expected invalid budget tier error referencing 'small'. Output: " + $r.Output)
    }

    # --- Test 13: a 'budget_tier' documentation comment must not false-positive ---
    $results += Run-Test -Name "budget_tier comment line does not false-positive" -Body {
        $root = Join-Path $tempRoot "budget-tier-comment"
        New-MinimalBacklogTree -Root $root

        $spec = Join-Path $root "chores/active/C-010_Commented_Budget.md"
        New-Item -ItemType Directory -Path (Split-Path -Parent $spec) -Force | Out-Null
@"
---
item_id: "C-010"
type: "Chore"
status: "Ready"
priority: "P2"
# budget_tier: The token budget category (low, medium, high, extended)
budget_tier: "low"
target_phase: "implementation"
created_at: "2026-05-25"
---

# C-010 Commented Budget
"@ | Set-Content -LiteralPath $spec -Encoding UTF8

        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 1 | C-010 |
| **P3** | 0 | - |

**Status Overview**: 1 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [C-010](chores/active/C-010_Commented_Budget.md) | P2 | Ready | Commented Budget | Architect |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        $r = Invoke-Validator -BacklogPath $backlog -ProjectRoot $root
        Assert-Result -Name "comment line does not trip budget_tier check" -Condition ($r.ExitCode -eq 0) -FailureMessage ("expected exit 0, got " + $r.ExitCode + ". Output: " + $r.Output)
        Assert-Result -Name "no spurious budget_tier error" -Condition (-not ($r.Output -match "Invalid budget_tier")) -FailureMessage ("expected no budget_tier error from a comment line. Output: " + $r.Output)
    }

    # --- Test 14: valid type lowercase bare -> passes ---
    $results += Run-Test -Name "valid type lowercase bare passes" -Body {
        $root = Join-Path $tempRoot "type-valid-bare"
        New-MinimalBacklogTree -Root $root

        $spec = Join-Path $root "chores/active/C-011_Type_Bare.md"
        New-Item -ItemType Directory -Path (Split-Path -Parent $spec) -Force | Out-Null
@"
---
item_id: "C-011"
type: chore
status: "Ready"
priority: "P2"
target_phase: "implementation"
created_at: "2026-05-25"
---

# C-011 Type Bare
"@ | Set-Content -LiteralPath $spec -Encoding UTF8

        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 1 | C-011 |
| **P3** | 0 | - |

**Status Overview**: 1 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [C-011](chores/active/C-011_Type_Bare.md) | P2 | Ready | Type Bare | Architect |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        $r = Invoke-Validator -BacklogPath $backlog -ProjectRoot $root
        Assert-Result -Name "bare type exit 0" -Condition ($r.ExitCode -eq 0) -FailureMessage ("expected exit 0, got " + $r.ExitCode + ". Output: " + $r.Output)
    }

    # --- Test 15: valid type quoted capitalized -> passes ---
    $results += Run-Test -Name "valid type quoted capitalized passes" -Body {
        $root = Join-Path $tempRoot "type-valid-quoted"
        New-MinimalBacklogTree -Root $root
        New-SpecFile -Root $root -RelPath "chores/active/C-012_Type_Quoted.md" -ItemId "C-012" -Priority "P2" -Title "Type Quoted" -Type "Research"

        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 1 | C-012 |
| **P3** | 0 | - |

**Status Overview**: 1 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [C-012](chores/active/C-012_Type_Quoted.md) | P2 | Ready | Type Quoted | Architect |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        $r = Invoke-Validator -BacklogPath $backlog -ProjectRoot $root
        Assert-Result -Name "quoted type exit 0" -Condition ($r.ExitCode -eq 0) -FailureMessage ("expected exit 0, got " + $r.ExitCode + ". Output: " + $r.Output)
    }

    # --- Test 16: invalid type value -> ERROR, non-zero exit ---
    $results += Run-Test -Name "invalid type value is caught" -Body {
        $root = Join-Path $tempRoot "type-invalid"
        New-MinimalBacklogTree -Root $root
        New-SpecFile -Root $root -RelPath "chores/active/C-013_Type_Bad.md" -ItemId "C-013" -Priority "P2" -Title "Type Bad" -Type "epic"

        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 1 | C-013 |
| **P3** | 0 | - |

**Status Overview**: 1 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [C-013](chores/active/C-013_Type_Bad.md) | P2 | Ready | Type Bad | Architect |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        $r = Invoke-Validator -BacklogPath $backlog -ProjectRoot $root
        Assert-Result -Name "invalid type exit non-zero" -Condition ($r.ExitCode -ne 0) -FailureMessage ("expected non-zero exit, got " + $r.ExitCode + ". Output: " + $r.Output)
        Assert-Result -Name "invalid type error message" -Condition ($r.Output -match "Invalid type.*'epic'") -FailureMessage ("expected invalid type error referencing 'epic'. Output: " + $r.Output)
        Assert-Result -Name "invalid type lists allowed" -Condition ($r.Output -match "feature, bug, chore, research") -FailureMessage ("expected allowed values in error. Output: " + $r.Output)
    }

    # --- Test 17: missing type -> WARN, exit code 0 ---
    $results += Run-Test -Name "missing type produces warning but passes" -Body {
        $root = Join-Path $tempRoot "type-missing"
        New-MinimalBacklogTree -Root $root

        $spec = Join-Path $root "chores/active/C-014_Type_Missing.md"
        New-Item -ItemType Directory -Path (Split-Path -Parent $spec) -Force | Out-Null
@"
---
item_id: "C-014"
status: "Ready"
priority: "P2"
target_phase: "implementation"
created_at: "2026-05-25"
---

# C-014 Type Missing
"@ | Set-Content -LiteralPath $spec -Encoding UTF8

        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 1 | C-014 |
| **P3** | 0 | - |

**Status Overview**: 1 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [C-014](chores/active/C-014_Type_Missing.md) | P2 | Ready | Type Missing | Architect |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        $r = Invoke-Validator -BacklogPath $backlog -ProjectRoot $root
        Assert-Result -Name "missing type exit 0" -Condition ($r.ExitCode -eq 0) -FailureMessage (Format-ProcessExitMessage -ExitCode $r.ExitCode -ExpectedExitCode 0 -Output $r.Output)
        Assert-Result -Name "missing type warns" -Condition ($r.Output -match '\[WARN\]') -FailureMessage ("expected [WARN] in output. Output: " + $r.Output)
        Assert-Result -Name "missing type message" -Condition ($r.Output -match "Missing type") -FailureMessage ("expected 'Missing type' in output. Output: " + $r.Output)
    }

    # --- Test 18: type documentation comment above real declaration -> real declaration wins ---
    $results += Run-Test -Name "type comment line does not false-positive" -Body {
        $root = Join-Path $tempRoot "type-comment"
        New-MinimalBacklogTree -Root $root

        $spec = Join-Path $root "chores/active/C-020_Commented_Type.md"
        New-Item -ItemType Directory -Path (Split-Path -Parent $spec) -Force | Out-Null
@"
---
item_id: "C-020"
# type: feature|bug|chore|research
type: "Chore"
status: "Ready"
priority: "P2"
target_phase: "implementation"
created_at: "2026-05-25"
---

# C-020 Commented Type
"@ | Set-Content -LiteralPath $spec -Encoding UTF8

        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 1 | C-020 |
| **P3** | 0 | - |

**Status Overview**: 1 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [C-020](chores/active/C-020_Commented_Type.md) | P2 | Ready | Commented Type | Architect |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        $r = Invoke-Validator -BacklogPath $backlog -ProjectRoot $root
        Assert-Result -Name "comment line does not trip type check" -Condition ($r.ExitCode -eq 0) -FailureMessage ("expected exit 0, got " + $r.ExitCode + ". Output: " + $r.Output)
        Assert-Result -Name "no spurious type error" -Condition (-not ($r.Output -match "Invalid type")) -FailureMessage ("expected no type error from a comment line. Output: " + $r.Output)
    }

    # --- Test 19: archived spec with invalid type -> not flagged ---
    $results += Run-Test -Name "archived spec with invalid type is not flagged" -Body {
        $root = Join-Path $tempRoot "type-archived"
        New-MinimalBacklogTree -Root $root
        New-SpecFile -Root $root -RelPath "chores/archived/C-021_Archived_Type.md" -ItemId "C-021" -Priority "P2" -Title "Archived Type" -Status "Resolved" -Type "epic"

        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 0 | - |
| **P3** | 0 | - |

**Status Overview**: 0 active items.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [C-021](chores/archived/C-021_Archived_Type.md) | P2 | Resolved | Archived Type | Operator |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        $r = Invoke-Validator -BacklogPath $backlog -ProjectRoot $root
        Assert-Result -Name "archived invalid type exit 0" -Condition ($r.ExitCode -eq 0) -FailureMessage ("expected exit 0, got " + $r.ExitCode + ". Output: " + $r.Output)
        Assert-Result -Name "archived no type error" -Condition (-not ($r.Output -match "Invalid type")) -FailureMessage ("expected no type error for archived spec. Output: " + $r.Output)
    }

    # --- REGRESSION: an archived spec with no table row must be reported ---
    # Measured on the dogfood adopter 2026-09-05: R-029 was archived "Resolved" with no
    # BACKLOG.md row. That row is a load-bearing index, and its absence made two readers
    # treat a finished task as nonexistent. This validator passed the same backlog.
    # The fixture reproduces the exact shape, including the prose sentence naming R-029:
    # matching the bare ID anywhere in the file would accept that sentence as a row.
    $results += Run-Test -Name "REGRESSION: archived spec with no BACKLOG.md row is reported" -Body {
        $root = Join-Path $tempRoot "rowless-archive"
        New-MinimalBacklogTree -Root $root
        New-SpecFile -Root $root -RelPath "chores/active/C-001_Hello.md" -ItemId "C-001" -Priority "P2" -Title "Hello"
        New-SpecFile -Root $root -RelPath "features/archived/R-028_Audit.md" -ItemId "R-028" -Priority "P2" -Title "Audit" -Status "Resolved" -Type "Research"
        New-SpecFile -Root $root -RelPath "features/archived/R-029_Audit.md" -ItemId "R-029" -Priority "P2" -Title "Audit" -Status "Resolved" -Type "Research"
        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 1 | C-001 |
| **P3** | 0 | - |

**Status Overview**: 1 active items.

R-029 discovery was archived as Resolved after filing C-001.

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
| [C-001](chores/active/C-001_Hello.md) | P2 | Ready | Hello | Architect |
| [R-028](features/archived/R-028_Audit.md) | P2 | Resolved | Audit | Researcher |
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        $r = Invoke-Validator -BacklogPath $backlog
        Assert-Result -Name "rowless archived spec is reported" -Condition ($r.Output -match "no BACKLOG.md row: features/archived/R-029_Audit.md") -FailureMessage ("expected a warning naming R-029, whose only mention is prose. Output: " + $r.Output)
        Assert-Result -Name "archived spec with a row is not reported" -Condition (-not ($r.Output -match "no BACKLOG.md row: features/archived/R-028_Audit.md")) -FailureMessage ("R-028 has a row and must not be reported. Output: " + $r.Output)
        Assert-Result -Name "report does not fail the run" -Condition ($r.ExitCode -eq 0) -FailureMessage ("expected exit 0 so an existing adopter backlog still passes on upgrade, got " + $r.ExitCode + ". Output: " + $r.Output)
    }

    # TODO item 60. Run bare from a directory that is not a Crucible project, this used to
    # resolve the backlog against the working directory and report on whatever it found -
    # in the case that surfaced it, "Backlog file not found" naming a path in a repository
    # the Groomer had never been pointed at. The caller has to be told what to pass.
    $results += Run-Test -Name "Bare invocation from an unrelated directory names -ProjectRoot" -Body {
        $unrelated = Join-Path $tempRoot "unrelated-cwd"
        New-Item -ItemType Directory -Path $unrelated -Force | Out-Null

        $detached = Join-Path $tempRoot "bare-validator/powershell"
        New-Item -ItemType Directory -Path $detached -Force | Out-Null
        Copy-Item -LiteralPath $SCRIPT -Destination $detached
        Copy-Item -LiteralPath (Join-Path $REPO_ROOT "powershell/lib") -Destination $detached -Recurse
        $bareScript = Join-Path $detached "validate-backlog.ps1"

        $project = Join-Path $tempRoot "validator-project"
        $bundle = Join-Path $project ".crucible"
        $scripts = Join-Path $bundle "powershell"
        New-Item -ItemType Directory -Path $scripts, (Join-Path $bundle "backlog") -Force |
            Out-Null
        Copy-Item -LiteralPath $SCRIPT -Destination $scripts
        Copy-Item -LiteralPath (Join-Path $REPO_ROOT "powershell/lib") -Destination $scripts -Recurse
        [IO.File]::WriteAllText((Join-Path $bundle "config.yaml"), "crucible_root: .crucible`n")
        $fixtureBacklog = @'
# Backlog

## Priority Summary
| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 0 | - |
| **P3** | 0 | - |

## Active Items
| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
'@
        [IO.File]::WriteAllText((Join-Path $bundle "backlog/BACKLOG.md"), $fixtureBacklog)
        foreach ($bareScript in @($bareScript, (Join-Path $scripts "validate-backlog.ps1"))) {
            Push-Location $unrelated
            try {
                $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $bareScript 2>&1 })
                $exitCode = $LASTEXITCODE
            } finally {
                Pop-Location
            }
            $output = ($outputLines -join "`n")

            $scriptRoot = Split-Path -Path $bareScript -Parent
            $derivedParent = Split-Path -Path $scriptRoot -Parent
            if ((Split-Path -Path $derivedParent -Leaf) -eq ".crucible") {
                $derivedParent = Split-Path -Path $derivedParent -Parent
            }
            $derivedRoot = (Resolve-Path -LiteralPath $derivedParent).Path
            $scriptLivesInProject = (Test-Path -LiteralPath (Join-Path $derivedRoot ".crucible/config.yaml")) -or
                (Test-Path -LiteralPath (Join-Path $derivedRoot ".crucible/backlog"))

            if ($scriptLivesInProject) {
                Assert-Result -Name "finds the enclosing project" -Condition ($exitCode -eq 0) -FailureMessage ("the script lives under an adopter .crucible, so a cwd change must not hide that project. Expected exit 0, got " + $exitCode + ". Output: " + $output)
            } else {
                Assert-Result -Name "refuses to run" -Condition ($exitCode -ne 0) -FailureMessage ("expected a non-zero exit, got " + $exitCode + ". Output: " + $output)
                Assert-Result -Name "names -ProjectRoot" -Condition ($output -match '\-ProjectRoot') -FailureMessage ("the failure has to name the parameter the caller must pass. Output: " + $output)
            }
            Assert-Result -Name "does not report on the unrelated directory" -Condition ($output -notmatch "Backlog file not found") -FailureMessage ("it reported a missing backlog for a project nobody named, which is the defect. Output: " + $output)
        }
    }

    # -BacklogPath answers the same question explicitly, so it must keep working on its own.
    # Every existing caller in the framework - init-project.ps1 and this file's own fixtures -
    # relies on that, and making the root mandatory everywhere would have broken them.
    $results += Run-Test -Name "An explicit -BacklogPath still needs no project root" -Body {
        $root = Join-Path $tempRoot "backlogpath-only"
        New-MinimalBacklogTree -Root $root
        $backlog = Join-Path $root "BACKLOG.md"
@"
# Backlog

## Priority Summary

| Priority | Active Count | Item IDs |
|---|---|---|
| **P0** | 0 | - |
| **P1** | 0 | - |
| **P2** | 0 | - |
| **P3** | 0 | - |

## Active Items

| ID | Priority | Status | Title | Target |
|---|---|---|---|---|
"@ | Set-Content -LiteralPath $backlog -Encoding UTF8

        $unrelated = Join-Path $tempRoot "backlogpath-only-cwd"
        New-Item -ItemType Directory -Path $unrelated -Force | Out-Null
        Push-Location $unrelated
        try {
            $r = Invoke-Validator -BacklogPath $backlog -KeepWorkingDirectory
        } finally {
            Pop-Location
        }
        Assert-Result -Name "validates the named backlog" -Condition ($r.ExitCode -eq 0) -FailureMessage ("expected exit 0, got " + $r.ExitCode + ". Output: " + $r.Output)
    }

    # The prompt taught the failing form: it spelled out -ProjectRoot on every other script
    # it invoked and omitted it here alone. Asserting over every prompt and SOP at once is
    # what turns one corrected line into a rule, the way item 58's four drifted copies
    # showed a single fix does not hold.
    $results += Run-Test -Name "Every prompt and SOP invocation names the project" -Body {
        $docFiles = @()
        $docFiles += @(Get-ChildItem -Path (Join-Path $REPO_ROOT "prompts") -Filter "*.md" -File)
        $docFiles += @(Get-ChildItem -Path (Join-Path $REPO_ROOT "sops") -Filter "*.md" -File)
        Assert-Result -Name "prompts and SOPs were found" -Condition ($docFiles.Count -ge 2) -FailureMessage "no prompt or SOP files matched, so the scan below would report clean without reading anything"

        $invocations = 0
        $offenders = @()
        foreach ($docFile in $docFiles) {
            $lines = @(Get-Content -LiteralPath $docFile.FullName -Encoding UTF8)
            for ($i = 0; $i -lt $lines.Count; $i++) {
                if ($lines[$i] -notmatch 'validate-backlog\.ps1') { continue }
                $invocations++
                if ($lines[$i] -notmatch '\-ProjectRoot' -and $lines[$i] -notmatch '\-BacklogPath') {
                    $offenders += ($docFile.Name + ":" + ($i + 1))
                }
            }
        }
        Assert-Result -Name "invocations were found" -Condition ($invocations -ge 1) -FailureMessage "no validate-backlog.ps1 invocation was found in any prompt or SOP, so this guard proves nothing"
        Assert-Result -Name "none omits the project" -Condition ($offenders.Count -eq 0) -FailureMessage ("these tell a specialist to run validate-backlog.ps1 without saying which project: " + (($offenders | Sort-Object) -join ", "))
    }
} finally {
    if (Test-Path -LiteralPath $tempRoot) {
        Remove-Item -LiteralPath $tempRoot -Recurse -Force -ErrorAction SilentlyContinue
    }
}

$failures = @($results | Where-Object { -not $_ }).Count
if ($failures -gt 0) {
    Write-Host ("`n{0} test(s) failed." -f $failures) -ForegroundColor Red
    exit 1
}
Write-Host "`nALL TESTS PASSED" -ForegroundColor Green
exit 0
