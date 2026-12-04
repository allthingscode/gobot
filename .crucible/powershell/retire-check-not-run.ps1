# Retires one not-run line for a check that was renamed or removed (item 259). Such a check
# never runs again under its old name, so its line would never clear on its own, and its
# absence from the config is not evidence that it ran. A human decides; this records it.
#
# The line moves from checks-not-run.txt to checks-not-run-retired.txt with the UTC time, the
# reason and the replacing check when one is named. The Human Gate menu shows the history;
# the Reviewer prompt does not. Refused: no matching line, and a reason that is empty or only a
# stock phrase (the Human Gate's rule), judged after line breaks are flattened as stored.
#
# Usage:
#   retire-check-not-run.ps1 -TaskId F-012 -Source "isolated checks" -Check "lint: go" `
#     -Reason "lint: go was renamed lint-go in config.yaml" -ReplacedBy "lint-go"
#   retire-check-not-run.ps1 -TaskId F-012 -Line "[isolated checks] lint: exit 1: see log" `
#     -Reason "lint was removed from config.yaml"
# -Line matches the exact stored text, including case; all identical lines are retired.

[CmdletBinding(DefaultParameterSetName = "Check")]
param(
    [Parameter(Mandatory = $true)]
    [string]$TaskId,

    # The bracketed source on the line, for example "isolated checks" or "scope gate".
    [Parameter(Mandatory = $true, ParameterSetName = "Check")]
    [string]$Source,

    [Parameter(Mandatory = $true, ParameterSetName = "Check")]
    [string]$Check,

    [Parameter(Mandatory = $true, ParameterSetName = "Line")]
    [string]$Line,

    [Parameter(Mandatory = $true)]
    [string]$Reason,

    [string]$ReplacedBy = "",

    [Parameter(Mandatory = $false)]
    [string]$ProjectRoot = ""
)

$ErrorActionPreference = "Stop"

# I11: the helpers keep their exceptions; this command owns refusal.
trap {
    [Console]::Error.WriteLine($_.Exception.Message)
    exit 1
}

$Quiet = $true
. (Join-Path $PSScriptRoot "crucible-lib.ps1")
. (Join-Path $PSScriptRoot "lib/project-root.ps1")


$REPO_ROOT = Resolve-CrucibleProjectRoot -ProjectRoot $ProjectRoot -ScriptRoot $PSScriptRoot
$sessionRoot = Get-ConfiguredPath -Key "session" -ProjectRoot $REPO_ROOT

$selection = if ($PSCmdlet.ParameterSetName -eq "Line") {
    @{ Line = $Line }
} else {
    @{ Source = $Source; Check = $Check }
}
$entries = @(Move-CheckNotRunToRetired -SessionDir $sessionRoot -TaskId $TaskId `
    -Reason $Reason -ReplacedBy $ReplacedBy @selection)

Write-Host ("[CHECK RETIRED] " + $TaskId) -ForegroundColor Green
foreach ($entry in $entries) { Write-Host ("  " + $entry) }
Write-Host ("  history: " + (Get-ChecksNotRunRetiredPath -SessionDir $sessionRoot -TaskId $TaskId))
exit 0
