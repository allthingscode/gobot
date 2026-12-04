if (-not (Test-Path -LiteralPath Function:Resolve-FilesystemPath)) { . (Join-Path $PSScriptRoot "config-helpers.ps1") }

# I12's one reporting point (docs/policy.md section 8): a pipeline check that did not run is
# recorded here by the step that skipped it, and every receiving surface reads it back from
# here: the Reviewer's prompt, run-isolated-checks.ps1's closing list and the Human Gate menu.
# Each new line is "[<source> v2] <check>: <reason>", with "\" and ":" in the check name escaped so
# the first unescaped ": " ends it. A writer replaces or clears only its own (source, check)
# line, under the task's lock (I5), and publishes the file by rename. Item 258.

. (Join-Path $PSScriptRoot "file-lock.ps1")
. (Join-Path $PSScriptRoot "time.ps1")
. (Join-Path $PSScriptRoot "reason-text.ps1")

$script:ChecksNotRunLegacySource = "isolated checks"

function Get-ChecksNotRunPath {
    param(
        [Parameter(Mandatory = $true)][string]$SessionDir,
        [Parameter(Mandatory = $true)][string]$TaskId
    )
    $path = Join-Path (Join-Path (Join-Path $SessionDir $TaskId) "verification") "checks-not-run.txt"
    # [IO.File] resolves a relative path against the process directory, not the PowerShell location.
    return Resolve-FilesystemPath -Path $path
}

function Read-ChecksNotRunFile {
    # Internal read: callers hold the record lock for the entire operation.
    param([Parameter(Mandatory = $true)][string]$Path)
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) { return @() }
    $lines = [System.IO.File]::ReadAllLines((Resolve-FilesystemPath -Path $Path), [System.Text.UTF8Encoding]::new($false))
    return @($lines |
        ForEach-Object { $_.TrimStart([char]0xFEFF) } |
        Where-Object { -not [string]::IsNullOrWhiteSpace($_) })
}

function Get-ChecksNotRun {
    param(
        [Parameter(Mandatory = $true)][string]$SessionDir,
        [Parameter(Mandatory = $true)][string]$TaskId
    )
    $path = Get-ChecksNotRunPath -SessionDir $SessionDir -TaskId $TaskId
    if (-not (Test-Path -LiteralPath (Split-Path -Parent $path) -PathType Container)) { return @() }
    # ReadAllLines does not share deletion on Windows. Use the writer's lock so no
    # reader can hold the destination open while a writer renames or removes it.
    return @(Invoke-FileLock -LockPath ($path + ".lock") -ScriptBlock {
        Read-ChecksNotRunFile -Path $path
    })
}

function ConvertTo-ChecksNotRunName {
    param([Parameter(Mandatory = $true)][string]$Check)
    return $Check.Replace("\", "\\").Replace(":", "\:")
}

function Test-ChecksNotRunLineOwned {
    param(
        [Parameter(Mandatory = $true)][string]$Line,
        [Parameter(Mandatory = $true)][string]$Source,
        [Parameter(Mandatory = $true)][string]$Check
    )
    # Exact: an escaped name has no unescaped ":", so "lint" never owns "lint\: go".
    if ($Line.StartsWith("[" + $Source + " v2] " + (ConvertTo-ChecksNotRunName -Check $Check) + ": ", [System.StringComparison]::Ordinal)) { return $true }
    # Pre-escaping lines have no provable boundary when more than one ': ' occurs.
    # Only retire a legacy line with a single possible delimiter and a literal name;
    # otherwise preserve its history, even when it resembles a modern escaped name.
    if ($Check.Contains(":") -or $Check.Contains("\") -or $Line.Contains("\")) { return $false }
    if ([regex]::Matches($Line, ': ').Count -ne 1) { return $false }
    if ($Line.StartsWith("[" + $Source + "] " + $Check + ": ", [System.StringComparison]::Ordinal)) { return $true }
    return ($Source -eq $script:ChecksNotRunLegacySource -and
        -not $Line.StartsWith("[", [System.StringComparison]::Ordinal) -and
        $Line.StartsWith($Check + ": ", [System.StringComparison]::Ordinal))
}

function Update-ChecksNotRunRecord {
    # The whole read, change and publish runs under the task's exclusive lock.
    param(
        [Parameter(Mandatory = $true)][string]$SessionDir,
        [Parameter(Mandatory = $true)][string]$TaskId,
        [Parameter(Mandatory = $true)][string]$Source,
        [Parameter(Mandatory = $true)][string]$Check,
        [AllowEmptyString()][string]$NewLine = ""
    )
    $path = Get-ChecksNotRunPath -SessionDir $SessionDir -TaskId $TaskId
    $dir = Split-Path -Parent $path
    if (-not (Test-Path -LiteralPath $dir)) { New-Item -ItemType Directory -Path $dir -Force | Out-Null }
    Invoke-FileLock -LockPath ($path + ".lock") -TimeoutMessage "[CHECKS NOT RUN] Waiting for the record's lock." -ScriptBlock {
        $current = @(Read-ChecksNotRunFile -Path $path)
        $kept = @($current | Where-Object { -not (Test-ChecksNotRunLineOwned -Line $_ -Source $Source -Check $Check) })
        if (-not [string]::IsNullOrEmpty($NewLine)) { $kept = @($kept + $NewLine) }
        if ($kept.Count -eq $current.Count -and [string]::IsNullOrEmpty($NewLine)) { return }
        Publish-ChecksNotRunLines -Path $path -Lines $kept
    }
}

function Publish-ChecksNotRunLines {
    # Internal write: callers hold the record lock. Publishes by rename; no lines removes the file.
    param(
        [Parameter(Mandatory = $true)][string]$Path,
        [Parameter(Mandatory = $true)][AllowEmptyCollection()][string[]]$Lines
    )
    if ($Lines.Count -eq 0) {
        if (Test-Path -LiteralPath $Path) { Remove-Item -LiteralPath $Path -Force }
        return
    }
    $temp = $Path + "." + [System.Guid]::NewGuid().ToString("N") + ".tmp"
    try {
        [System.IO.File]::WriteAllText((Resolve-FilesystemPath -Path $temp), (($Lines -join "`n") + "`n"), [System.Text.UTF8Encoding]::new($false))
        [System.IO.File]::Move((Resolve-FilesystemPath -Path $temp), (Resolve-FilesystemPath -Path $Path), $true)
    } finally {
        if (Test-Path -LiteralPath $temp) { Remove-Item -LiteralPath $temp -Force }
    }
}

function Write-CheckNotRun {
    param(
        [Parameter(Mandatory = $true)][string]$SessionDir,
        [Parameter(Mandatory = $true)][string]$TaskId,
        [Parameter(Mandatory = $true)][ValidatePattern('^[a-z][a-z ]*[a-z]$')][string]$Source,
        [Parameter(Mandatory = $true)][string]$Check,
        [Parameter(Mandatory = $true)][string]$Reason
    )
    $flatCheck = ($Check -replace '[\r\n]+', ' ').Trim()
    $flatReason = ($Reason -replace '[\r\n]+', ' ').Trim()
    if ([string]::IsNullOrWhiteSpace($flatCheck) -or [string]::IsNullOrWhiteSpace($flatReason)) {
        throw "A check that did not run needs a name and a reason (source '$Source')."
    }
    Update-ChecksNotRunRecord -SessionDir $SessionDir -TaskId $TaskId -Source $Source -Check $flatCheck `
        -NewLine ("[" + $Source + " v2] " + (ConvertTo-ChecksNotRunName -Check $flatCheck) + ": " + $flatReason)
}

function Clear-ChecksNotRun {
    # Call only after the named check has executed; a skip stays recorded until then.
    param(
        [Parameter(Mandatory = $true)][string]$SessionDir,
        [Parameter(Mandatory = $true)][string]$TaskId,
        [Parameter(Mandatory = $true)][ValidatePattern('^[a-z][a-z ]*[a-z]$')][string]$Source,
        [Parameter(Mandatory = $true)][string]$Check
    )
    if (-not (Test-Path -LiteralPath (Get-ChecksNotRunPath -SessionDir $SessionDir -TaskId $TaskId) -PathType Leaf)) { return }
    Update-ChecksNotRunRecord -SessionDir $SessionDir -TaskId $TaskId -Source $Source -Check (($Check -replace '[\r\n]+', ' ').Trim())
}

# Retirement, item 259. A renamed or removed check never runs again under its old name, so
# its line would never clear, and absence from the config is not evidence that it ran. Only a
# human decision retires a line (retire-check-not-run.ps1): under the record's lock the line
# moves to checks-not-run-retired.txt with the UTC time, the reason and any replacement. The
# history is written before the line leaves the record, so a failure between the two shows
# the check in both rather than in neither. Only this function writes the history; nothing
# clears it. Each entry is "[retired <UTC>] <record line> | reason: <reason>" plus
# " | replaced by: <check>" when one is named.
function Get-ChecksNotRunRetiredPath {
    param(
        [Parameter(Mandatory = $true)][string]$SessionDir,
        [Parameter(Mandatory = $true)][string]$TaskId
    )
    return Join-Path (Split-Path -Parent (Get-ChecksNotRunPath -SessionDir $SessionDir -TaskId $TaskId)) "checks-not-run-retired.txt"
}

function Get-ChecksNotRunRetired {
    param(
        [Parameter(Mandatory = $true)][string]$SessionDir,
        [Parameter(Mandatory = $true)][string]$TaskId
    )
    $path = Get-ChecksNotRunPath -SessionDir $SessionDir -TaskId $TaskId
    if (-not (Test-Path -LiteralPath (Split-Path -Parent $path) -PathType Container)) { return @() }
    $retiredPath = Get-ChecksNotRunRetiredPath -SessionDir $SessionDir -TaskId $TaskId
    return @(Invoke-FileLock -LockPath ($path + ".lock") -ScriptBlock {
        Read-ChecksNotRunFile -Path $retiredPath
    })
}

function Move-CheckNotRunToRetired {
    # Returns the history entries written. Throws, changing nothing, when no line matches.
    [CmdletBinding(DefaultParameterSetName = "Check")]
    param(
        [Parameter(Mandatory = $true)][string]$SessionDir,
        [Parameter(Mandatory = $true)][string]$TaskId,
        [Parameter(Mandatory = $true, ParameterSetName = 'Check')]
        [ValidatePattern('^[a-z][a-z ]*[a-z]$')][string]$Source,
        [Parameter(Mandatory = $true, ParameterSetName = 'Check')][string]$Check,
        [Parameter(Mandatory = $true, ParameterSetName = 'Line')][string]$Line,
        [Parameter(Mandatory = $true)][string]$Reason,
        [AllowEmptyString()][string]$ReplacedBy = ""
    )
    $flatCheck = if ($PSCmdlet.ParameterSetName -eq 'Check') {
        ($Check -replace '[\r\n]+', ' ').Trim()
    } else { '' }
    $flatReason = ($Reason -replace '[\r\n]+', ' ').Trim()
    $flatReplacement = ($ReplacedBy -replace '[\r\n]+', ' ').Trim()
    if ($PSCmdlet.ParameterSetName -eq "Check" -and [string]::IsNullOrWhiteSpace($flatCheck)) {
        throw "Retiring a not-run check needs a check name (source '$Source')."
    }
    if ($PSCmdlet.ParameterSetName -eq "Line" -and [string]::IsNullOrWhiteSpace($Line)) {
        throw "Retiring a not-run check needs a non-blank line."
    }
    # Judge the reason as it will be stored: "looks<newline>good" flattens to a stock phrase.
    if (Test-GateReasonRefused -Reason $flatReason) {
        throw ("A retirement reason is required and cannot be only a stock phrase (" + ((Get-LowSignalGateReasons) -join ", ") + "); nothing was retired.")
    }
    $path = Get-ChecksNotRunPath -SessionDir $SessionDir -TaskId $TaskId
    $retiredPath = Get-ChecksNotRunRetiredPath -SessionDir $SessionDir -TaskId $TaskId
    $byLine = $PSCmdlet.ParameterSetName -eq "Line"
    $missing = if ($byLine) {
        "No not-run line matching the supplied line in " + $path + "; nothing was retired."
    } else {
        "No not-run line for check '" + $flatCheck + "' from source '" + $Source + "' in " + $path + "; nothing was retired."
    }
    if (-not (Test-Path -LiteralPath $path -PathType Leaf)) { throw $missing }
    return @(Invoke-FileLock -LockPath ($path + ".lock") -TimeoutMessage "[CHECKS NOT RUN] Waiting for the record's lock." -ScriptBlock {
        $current = @(Read-ChecksNotRunFile -Path $path)
        if ($byLine) {
            $owned = @($current | Where-Object { [string]::Equals($_, $Line, [StringComparison]::Ordinal) })
            $kept = @($current | Where-Object { -not [string]::Equals($_, $Line, [StringComparison]::Ordinal) })
        } else {
            $owned = @($current | Where-Object { Test-ChecksNotRunLineOwned -Line $_ -Source $Source -Check $flatCheck })
            $kept = @($current | Where-Object { -not (Test-ChecksNotRunLineOwned -Line $_ -Source $Source -Check $flatCheck) })
        }
        if ($owned.Count -eq 0) { throw $missing }
        $stamp = Get-UtcTimestamp
        $suffix = " | reason: " + $flatReason
        if (-not [string]::IsNullOrEmpty($flatReplacement)) { $suffix += " | replaced by: " + $flatReplacement }
        $entries = @($owned | ForEach-Object { "[retired " + $stamp + "] " + $_ + $suffix })
        Publish-ChecksNotRunLines -Path $retiredPath -Lines @(@(Read-ChecksNotRunFile -Path $retiredPath) + $entries)
        Publish-ChecksNotRunLines -Path $path -Lines $kept
        $entries
    })
}

function Format-ChecksNotRunSection {
    # The Reviewer prompt's copy of the record; empty when every check ran.
    param(
        [Parameter(Mandatory = $true)][string]$SessionDir,
        [Parameter(Mandatory = $true)][string]$TaskId
    )
    $lines = @(Get-ChecksNotRun -SessionDir $SessionDir -TaskId $TaskId)
    if ($lines.Count -eq 0) { return "" }
    return "## Checks Not Run`n`n" +
        "These pipeline checks did not run for this task. They are not passes. The record reaches subsequent prompts and the Human Gate:`n`n" +
        (($lines | ForEach-Object { "- " + $_ }) -join "`n") + "`n`n" +
        "Recorded in " + (Get-ChecksNotRunPath -SessionDir $SessionDir -TaskId $TaskId) + "."
}
