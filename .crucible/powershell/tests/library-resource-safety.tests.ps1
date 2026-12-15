# Item 456: a repeated dot-source must not replace mutable script state.
# Literal scalar assignments are constants. An @() array is a constant only if
# every element is a non-interpolated quoted string; its source is identical on
# each load. Other arrays, hashtables, collection constructors, New-Object and
# $null are state. This is a syntactic check, not alias or mutation analysis.
# Reviewed exceptions below are lookup tables or a fixed character list; removing
# a state assignment makes its allowance stale.

$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$root = (Resolve-Path (Join-Path $PSScriptRoot '../..')).Path
. (Join-Path $PSScriptRoot '_harness.ps1')

$allow = @{
    'powershell/lib/crucible-core.ps1|BUDGET_CEILINGS' = 'Fixed tier ceiling lookup; accessor returns a clone.'
    'powershell/lib/crucible-core.ps1|PHASE_ROLE_MAP' = 'Fixed phase-to-role lookup.'
    'powershell/lib/crucible-gates-wedge-report.ps1|WEDGE_RECOVERY_BY_CODE' = 'Fixed recovery text lookup.'
    'powershell/lib/crucible-gates-wedge-report.ps1|WEDGE_GUARD_NAME_BY_CODE' = 'Fixed guard name lookup.'
    'powershell/lib/codex-launch-outcome.ps1|CodexUsageLimitApostrophes' = 'Fixed character variants, including character casts.'
}

function Find-UnsafeAssignments {
    param([string]$Source, [string]$Label)
    $tokens = $null; $errors = $null
    $tree = [System.Management.Automation.Language.Parser]::ParseInput($Source, [ref]$tokens, [ref]$errors)
    if ($errors.Count -gt 0) { throw "Parse error in ${Label}: $($errors[0].Message)" }
    $assignments = $tree.FindAll({ param($n) $n -is [System.Management.Automation.Language.AssignmentStatementAst] }, $true)
    foreach ($assignment in $assignments) {
        if ($assignment.Left -isnot [System.Management.Automation.Language.VariableExpressionAst] -or
            $assignment.Left.VariablePath.UserPath -notmatch '^script:(\w+)$') { continue }
        $name = $Matches[1]
        $insideFunction = $false
        for ($p = $assignment.Parent; $null -ne $p; $p = $p.Parent) {
            if ($p -is [System.Management.Automation.Language.FunctionDefinitionAst]) { $insideFunction = $true; break }
        }
        if ($insideFunction) { continue }
        $rhs = $assignment.Right.Extent.Text.Trim()
        $literalStrings = '(?s)^@\(\s*(?:(?:''(?:[^'']|'''')*''|"(?:[^"`$]|`.)*")\s*(?:,\s*|(?=\))))+\)$'
        $state = $rhs -match '(?is)@\{|@\(|\bNew-Object\b|\[\s*(?:System\.)?Collections\b[^\r\n]*::\s*new\s*\(|^\$null$' -or
            $null -ne $assignment.Right.Find({ param($n) $n -is [System.Management.Automation.Language.ArrayLiteralAst] -or ($n -is [System.Management.Automation.Language.UnaryExpressionAst] -and $n.TokenKind -eq 'Comma') }, $true)
        if (-not $state -or $rhs -match $literalStrings) { continue }
        $guarded = $false
        for ($p = $assignment.Parent; $null -ne $p; $p = $p.Parent) {
            if ($p -isnot [System.Management.Automation.Language.IfStatementAst]) { continue }
            foreach ($clause in $p.Clauses) {
                if ($assignment.Extent.StartOffset -lt $clause.Item2.Extent.StartOffset -or
                    $assignment.Extent.EndOffset -gt $clause.Item2.Extent.EndOffset) { continue }
                $condition = $clause.Item1.Extent.Text.Trim()
                $escaped = [regex]::Escape($name)
                if ($condition -match "(?i)^-not\s*\(\s*Test-Path\s+(?:(?:-Path|-LiteralPath)\s+)?['`"]?variable:script:$escaped['`"]?\s*\)$" -or
                    $condition -match ('(?i)^(?:\$null\s+-eq\s+\$script:{0}|\$script:{0}\s+-eq\s+\$null)$' -f $escaped)) { $guarded = $true }
            }
        }
        if (-not $guarded) { [pscustomobject]@{ Key = "$Label|$name"; Line = $assignment.Extent.StartLineNumber } }
    }
}

$results = @()
$results += Run-Test 'Re-sourcing preserves platform mocks' {
    $platform = Join-Path $root 'powershell/lib/platform.ps1'
    . $platform
    $script:MockPlatformIsWindows = $true
    $script:MockPwshCommandExists = $false
    try {
        . $platform
        $windows = if ($null -eq $script:MockPlatformIsWindows) { 'null' } else { [string]$script:MockPlatformIsWindows }
        $pwsh = if ($null -eq $script:MockPwshCommandExists) { 'null' } else { [string]$script:MockPwshCommandExists }
        Assert-Result 'mocks survive reload' ($windows -eq 'True' -and $pwsh -eq 'False') "expected True, False; got $windows, $pwsh"
    } finally {
        $script:MockPlatformIsWindows = $null
        $script:MockPwshCommandExists = $null
    }
}
$results += Run-Test 'Seeded assignments and guards' {
    $cases = @(
        @{ Source = '$script:Cache = @{}'; Count = 1 },
        @{ Source = '$script:Mock = $null'; Count = 1 },
        @{ Source = 'if (-not (Test-Path variable:script:Cache)) { $script:Cache = @{} }'; Count = 0 },
        @{ Source = 'if (-not (Test-Path variable:script:Other)) { $script:Cache = @{} }'; Count = 1 },
        @{ Source = 'if (Test-Path variable:script:Cache) { $script:Cache = @{} }'; Count = 1 },
        @{ Source = '$script:List = [System.Collections.ArrayList]::new()'; Count = 1 },
        @{ Source = '$script:List = [System.Collections.Generic.List[string]]::new()'; Count = 1 },
        @{ Source = '$script:List = New-Object System.Collections.ArrayList'; Count = 1 },
        @{ Source = '$script:Values = @(1, 2)'; Count = 1 },
        @{ Source = '$script:Values = @()'; Count = 1 },
        @{ Source = '$script:Values = ,1'; Count = 1 },
        @{ Source = '$script:Values = @("a", "b")'; Count = 0 },
        @{ Source = 'function f { $script:Cache = @{} }'; Count = 0 }
    )
    foreach ($case in $cases) {
        $found = @(Find-UnsafeAssignments $case.Source 'fixture')
        Assert-Result 'fixture classification' ($found.Count -eq $case.Count) "source: $($case.Source); expected $($case.Count), got $($found.Count)"
    }
}
$results += Run-Test 'Libraries do not reset mutable state' {
    $files = @(Get-ChildItem (Join-Path $root 'powershell/lib') -Filter '*.ps1' -File) + @(Get-Item (Join-Path $root 'powershell/crucible-lib.ps1'))
    $seen = @{}; $offenders = @()
    foreach ($file in $files) {
        $label = if ($file.Name -eq 'crucible-lib.ps1') { 'powershell/crucible-lib.ps1' } else { 'powershell/lib/' + $file.Name }
        foreach ($item in @(Find-UnsafeAssignments ([IO.File]::ReadAllText($file.FullName)) $label)) {
            if ($allow.ContainsKey($item.Key)) { $seen[$item.Key] = $true } else { $offenders += "$($item.Key):$($item.Line)" }
        }
    }
    $stale = @($allow.Keys | Where-Object { -not $seen.ContainsKey($_) })
    Assert-Result 'library state and reviewed allowances' ($offenders.Count -eq 0 -and $stale.Count -eq 0) "unguarded: $($offenders -join ', '); stale allowances: $($stale -join ', ')"
}
Write-TestFileSummary $results
