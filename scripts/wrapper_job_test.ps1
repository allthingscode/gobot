param(
    [switch]$InWrapper,
    [ValidateSet('Baseline', 'Job', 'Fallback')][string]$Mode = 'Job',
    [switch]$NormalExit,
    [string]$PidFile,
    [string]$ExitFile
)

$ErrorActionPreference = 'Stop'
$pwsh = Join-Path $PSHOME 'pwsh.exe'
if ($InWrapper) {
    if ($Mode -ne 'Baseline') {
        . (Join-Path $PSScriptRoot 'wrapper_job.ps1')
        $job = Initialize-WrapperJob -ForceChildAssignment:($Mode -eq 'Fallback')
        if (-not $job.Handle -or ($Mode -eq 'Fallback' -and -not $job.AssignChildren) -or
            ($Mode -eq 'Job' -and $job.AssignChildren)) { throw 'Required job setup failed' }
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
    $cases = if ($Mode -eq 'Baseline') { @('Baseline') } else { @('Job', 'Normal', 'Fallback') }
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
