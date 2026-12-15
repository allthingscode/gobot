param(
    [switch]$InWrapper,
    [ValidateSet('Baseline', 'Job', 'Fallback', 'Dedicated')][string]$Mode = 'Job',
    [switch]$NormalExit,
    [string]$PidFile,
    [string]$ExitFile
)

$ErrorActionPreference = 'Stop'
$pwsh = (Get-Process -Id $PID).Path
if ($InWrapper) {
    if ($Mode -ne 'Baseline') {
        . (Join-Path $PSScriptRoot 'wrapper_job.ps1')
        $jobPath = if ($Mode -eq 'Dedicated') { Join-Path $PSScriptRoot 'not-the-launch-script.ps1' } else { $PSCommandPath }
        $job = Initialize-WrapperJob -WrapperPath $jobPath -DedicatedProcess:($Mode -eq 'Dedicated') -ForceChildAssignment:($Mode -eq 'Fallback')
        if (-not $job.Handle -or ($Mode -eq 'Fallback' -and -not $job.AssignChildren) -or
            ($Mode -in @('Job', 'Dedicated') -and $job.AssignChildren)) { throw 'Required job setup failed' }
    }
    $child = Start-Process -FilePath $pwsh -ArgumentList '-NoProfile', '-Command', 'while ($true) { Start-Sleep -Seconds 1 }' -NoNewWindow -PassThru
    if ($Mode -ne 'Baseline') { Add-WrapperJobChild $job $child.Id }
    [IO.File]::WriteAllText($PidFile, "$PID $($child.Id)")
    if ($NormalExit) {
        while (-not (Test-Path -LiteralPath $ExitFile)) { Start-Sleep -Milliseconds 50 }
        exit 0
    }
    $child | Wait-Process
    exit 0
}

$fixture = Join-Path ([IO.Path]::GetTempPath()) ('wrapper-job-' + [guid]::NewGuid())
New-Item -ItemType Directory -Path $fixture | Out-Null
$recorded = @()
try {
    . (Join-Path $PSScriptRoot 'task_arguments.ps1')
    $taskArgs = Get-GobotTaskArguments -ScriptPath "C:\test path\start_gobot.ps1" -EnvPrefix "`$env:GOBOT_STORAGE='example'; "
    if ($taskArgs -notlike "*`$env:GOBOT_STORAGE='example'; & 'C:\test path\start_gobot.ps1' -DedicatedProcess*") {
        throw "Unexpected task arguments: $taskArgs"
    }
    Write-Host 'Task arguments include DedicatedProcess and preserve the storage prefix.'

    . (Join-Path $PSScriptRoot 'wrapper_job.ps1')
    $inShellJob = Initialize-WrapperJob -WrapperPath (Join-Path $PSScriptRoot 'not-the-launch-script.ps1')
    if (-not $inShellJob.Handle -or -not $inShellJob.AssignChildren) { throw 'In-shell job did not select per-child assignment' }
    $placeholder = $null
    try {
        $placeholder = Start-Process -FilePath $pwsh -ArgumentList '-NoProfile', '-Command', 'while ($true) { Start-Sleep -Seconds 1 }' -NoNewWindow -PassThru
        $recorded += $placeholder.Id
        $null = $placeholder.Handle
        Add-WrapperJobChild $inShellJob $placeholder.Id
        $inShellJob.Handle.Dispose()
        if (-not $placeholder.WaitForExit(5000)) { throw 'In-shell child survived job disposal' }
        Write-Host 'In-shell caller survived job disposal; assigned child exited.'
    } finally {
        $inShellJob.Handle.Dispose()
    }
    $cases = if ($Mode -eq 'Baseline') { @('Baseline') } else { @('Job', 'Normal', 'Fallback', 'Dedicated') }
    foreach ($case in $cases) {
        $pidPath = Join-Path $fixture "$case.pid"
        $exitPath = Join-Path $fixture "$case.exit"
        $childMode = if ($case -eq 'Normal') { 'Job' } else { $case }
        $arguments = @('-NoProfile', '-File', ('"' + $PSCommandPath + '"'), '-InWrapper', '-Mode', $childMode,
            '-PidFile', ('"' + $pidPath + '"'), '-ExitFile', ('"' + $exitPath + '"'))
        if ($case -eq 'Normal') { $arguments += '-NormalExit' }
        $wrapper = Start-Process -FilePath $pwsh -ArgumentList $arguments -NoNewWindow -PassThru
        $recorded += $wrapper.Id
        $deadline = [DateTime]::UtcNow.AddSeconds(30)
        while (-not (Test-Path -LiteralPath $pidPath) -and [DateTime]::UtcNow -lt $deadline -and -not $wrapper.HasExited) {
            Start-Sleep -Milliseconds 50
            $wrapper.Refresh()
        }
        if (-not (Test-Path -LiteralPath $pidPath)) { throw "$case did not record PIDs" }
        $wrapperId, $childId = ([IO.File]::ReadAllText($pidPath).Trim() -split ' ') | ForEach-Object { [int]$_ }
        $recorded += $childId
        if ($wrapperId -ne $wrapper.Id) { throw "$case recorded the wrong wrapper" }
        $child = Get-Process -Id $childId
        # Open both OS handles before terminating the wrapper, avoiding PID reuse races.
        $null = $wrapper.Handle
        $null = $child.Handle
        if ($case -eq 'Normal') { [IO.File]::WriteAllText($exitPath, 'exit') }
        else { Stop-Process -Id $wrapperId -Force }
        if (-not $wrapper.WaitForExit(15000)) { throw "$case wrapper did not exit" }
        if ($case -eq 'Normal' -and $wrapper.ExitCode -ne 0) { throw "Normal wrapper exit code: $($wrapper.ExitCode)" }
        if (-not $child.WaitForExit(5000)) { throw "$case child survived wrapper exit" }
        Write-Host "$case`: wrapper and child exited"
    }
} finally {
    foreach ($id in $recorded) { Stop-Process -Id $id -Force -ErrorAction SilentlyContinue }
    Remove-Item -LiteralPath $fixture -Recurse -Force -ErrorAction SilentlyContinue
}
Write-Host 'Wrapper job tests passed.'
