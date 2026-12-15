. (Join-Path $PSScriptRoot "lib/crucible-core.ps1")

$helpersPath = Join-Path $PSScriptRoot "lib/config-helpers.ps1"
if (-not (Test-Path -LiteralPath $helpersPath)) {
    [Console]::Error.WriteLine("Required helper script not found at $helpersPath; your Crucible bundle is incomplete. Please see docs/updating.md to sync your bundle from the source repository.")
    exit 1
}
. $helpersPath

$taskChecklistPath = Join-Path $PSScriptRoot "lib/task-checklist.ps1"
if (-not (Test-Path -LiteralPath $taskChecklistPath)) {
    [Console]::Error.WriteLine("Required helper script not found at $taskChecklistPath; your Crucible bundle is incomplete. Please see docs/updating.md to sync your bundle from the source repository.")
    exit 1
}
. $taskChecklistPath

$timePath = Join-Path $PSScriptRoot "lib/time.ps1"
if (-not (Test-Path -LiteralPath $timePath)) {
    [Console]::Error.WriteLine("Required helper script not found at $timePath; your Crucible bundle is incomplete. Please see docs/updating.md to sync your bundle from the source repository.")
    exit 1
}
. $timePath

. (Join-Path $PSScriptRoot "lib/file-lock.ps1")
. (Join-Path $PSScriptRoot "lib/crucible-command.ps1")

$crucibleContextPath = Join-Path $PSScriptRoot "lib/crucible-context.ps1"
if (-not (Test-Path -LiteralPath $crucibleContextPath)) {
    [Console]::Error.WriteLine("Required helper script not found at $crucibleContextPath; your Crucible bundle is incomplete. Please see docs/updating.md to sync your bundle from the source repository.")
    exit 1
}
. $crucibleContextPath

$eventLogPath = Join-Path $PSScriptRoot "lib/event-log.ps1"
if (-not (Test-Path -LiteralPath $eventLogPath)) {
    [Console]::Error.WriteLine("Required helper script not found at $eventLogPath; your Crucible bundle is incomplete. Please see docs/updating.md to sync your bundle from the source repository.")
    exit 1
}
. $eventLogPath

$blockedPath = Join-Path $PSScriptRoot "lib/blocked.ps1"
if (-not (Test-Path -LiteralPath $blockedPath)) {
    [Console]::Error.WriteLine("Required helper script not found at $blockedPath; your Crucible bundle is incomplete. Please see docs/updating.md to sync your bundle from the source repository.")
    exit 1
}
. $blockedPath

$handoffPath = Join-Path $PSScriptRoot "lib/handoff.ps1"
if (-not (Test-Path -LiteralPath $handoffPath)) {
    [Console]::Error.WriteLine("Required helper script not found at $handoffPath; your Crucible bundle is incomplete. Please see docs/updating.md to sync your bundle from the source repository.")
    exit 1
}
. $handoffPath

$worktreePath = Join-Path $PSScriptRoot "lib/worktree.ps1"
if (-not (Test-Path -LiteralPath $worktreePath)) {
    [Console]::Error.WriteLine("Required helper script not found at $worktreePath; your Crucible bundle is incomplete. Please see docs/updating.md to sync your bundle from the source repository.")
    exit 1
}
. $worktreePath

$pipelineDagPath = Join-Path $PSScriptRoot "lib/pipeline-dag.ps1"
if (-not (Test-Path -LiteralPath $pipelineDagPath)) {
    [Console]::Error.WriteLine("Required helper script not found at $pipelineDagPath; your Crucible bundle is incomplete. Please see docs/updating.md to sync your bundle from the source repository.")
    exit 1
}
. $pipelineDagPath

$crucibleGatesPath = Join-Path $PSScriptRoot "lib/crucible-gates.ps1"
if (-not (Test-Path -LiteralPath $crucibleGatesPath)) {
    [Console]::Error.WriteLine("Required helper script not found at $crucibleGatesPath; your Crucible bundle is incomplete. Please see docs/updating.md to sync your bundle from the source repository.")
    exit 1
}
. $crucibleGatesPath

$sessionOutputPath = Join-Path $PSScriptRoot "lib/session-output.ps1"
if (-not (Test-Path -LiteralPath $sessionOutputPath)) {
    [Console]::Error.WriteLine("Required helper script not found at $sessionOutputPath; your Crucible bundle is incomplete. Please see docs/updating.md to sync your bundle from the source repository.")
    exit 1
}
. $sessionOutputPath

. (Join-Path $PSScriptRoot "lib/platform.ps1")

$taskRewindPath = Join-Path $PSScriptRoot "lib/task-rewind.ps1"
if (-not (Test-Path -LiteralPath $taskRewindPath)) {
    [Console]::Error.WriteLine("Required helper script not found at $taskRewindPath; your Crucible bundle is incomplete. Please see docs/updating.md to sync your bundle from the source repository.")
    exit 1
}
. $taskRewindPath

. (Join-Path $PSScriptRoot "lib/reason-text.ps1")
