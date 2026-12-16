param(
    [ValidateSet('WindowsLint', 'LinuxLint', 'WindowsTest', 'WSLRace', 'WSLTemp')]
    [string[]]$Skip = @()
)

$ErrorActionPreference = 'Stop'
$repo = Split-Path -Parent $PSScriptRoot
$names = @('GOCACHE', 'GOLANGCI_LINT_CACHE', 'GOFLAGS', 'GOOS')
$previous = @{}
foreach ($name in $names) { $previous[$name] = [Environment]::GetEnvironmentVariable($name, 'Process') }
$results = [ordered]@{}
$legs = @('WindowsLint', 'LinuxLint', 'WindowsTest', 'WSLRace', 'WSLTemp')

function Test-Prerequisites {
    $missing = @()
    foreach ($tool in @('go', 'golangci-lint', 'wsl')) {
        if (-not (Get-Command $tool -ErrorAction SilentlyContinue)) { $missing += "$tool not found on PATH" }
    }
    if ($missing.Count -eq 0) {
        foreach ($tool in @('go', 'pwsh')) {
            & wsl -e bash -lc "command -v $tool" *> $null
            if ($LASTEXITCODE -ne 0) { $missing += "$tool not found in WSL (bash -lc)" }
        }
    }
    return $missing
}
try {
    $missing = @(Test-Prerequisites)
    if ($missing.Count -gt 0) {
        foreach ($m in $missing) { Write-Host "ERROR prerequisite: $m" }
        foreach ($leg in $legs) { $results[$leg] = 'FAIL (prerequisite missing)' }
        throw 'merge gate cannot run every leg; failing closed'
    }
    $env:GOCACHE = Join-Path ([IO.Path]::GetTempPath()) 'gocache-gobot'
    $env:GOLANGCI_LINT_CACHE = Join-Path ([IO.Path]::GetTempPath()) 'golangci-gobot'
    $env:GOFLAGS = '-mod=readonly'
    Push-Location $repo
    try {
        if ($Skip.Count -gt 0) { Write-Warning "DEBUG ONLY: merge gate is incomplete; skipped: $($Skip -join ', ')" }
        foreach ($leg in $legs) {
            if ($leg -in $Skip) { $results[$leg] = 'SKIP'; Write-Host "SKIP $leg"; continue }
            Write-Host "Running $leg"
            $code = 1
            try {
                switch ($leg) {
                    'WindowsLint' { $env:GOOS = 'windows'; & golangci-lint run ./...; $code = $LASTEXITCODE }
                    'LinuxLint' { $env:GOOS = 'linux'; & golangci-lint run ./...; $code = $LASTEXITCODE }
                    'WindowsTest' { $env:GOOS = 'windows'; & go test -mod=readonly -count=1 ./...; $code = $LASTEXITCODE }
                    default {
                        $env:GOOS = $null
                        $wslPath = & wsl -e wslpath -a $repo
                        if ($LASTEXITCODE -ne 0 -or -not $wslPath) { throw 'wslpath failed' }
                        $shellQuote = "'" + [char]34 + "'" + [char]34 + "'"
                        $quotedPath = "'" + ($wslPath -replace "'", $shellQuote) + "'"
                        $prefix = "cd $quotedPath && export GOCACHE=/tmp/gobot-premerge-go-cache GOLANGCI_LINT_CACHE=/tmp/gobot-premerge-lint-cache GOFLAGS=-mod=readonly && "
                        if ($leg -eq 'WSLRace') { $command = $prefix + 'go test -count=1 -race ./...' }
                        else {
                            # A private TMPDIR keeps concurrent WSL /tmp activity out of the leak diff.
                            $command = $prefix + 'export TMPDIR=$(mktemp -d /tmp/gobot-premerge-XXXXXX) && ' +
                                '/usr/bin/pwsh -NoProfile -File scripts/check_test_temp.ps1; rc=$?; ' +
                                'rmdir "$TMPDIR" 2>/dev/null || { echo "premerge TMPDIR not empty: $TMPDIR"; [ $rc -eq 0 ] && rc=1; }; exit $rc'
                        }
                        & wsl -e bash -lc $command
                        $code = $LASTEXITCODE
                    }
                }
            } catch { Write-Host "ERROR ${leg}: $_"; $code = 1 }
            if ($code -ne 0) { $results[$leg] = 'FAIL'; break }
            $results[$leg] = 'PASS'
        }
    } finally { Pop-Location }
} finally {
    foreach ($name in $names) { [Environment]::SetEnvironmentVariable($name, $previous[$name], 'Process') }
    Write-Host '--- Merge gate summary ---'
    foreach ($leg in $legs) {
        if (-not $results.Contains($leg)) { $results[$leg] = 'NOT RUN' }
        Write-Host "$($results[$leg]) $leg"
    }
}
$bad = @($results.Values | Where-Object { $_ -ne 'PASS' })
if ($bad.Count -gt 0) {
    Write-Host "MERGE GATE NOT PASSED: every leg must PASS (skipped or not-run legs do not count)."
    exit 1
}
Write-Host 'MERGE GATE PASSED'
exit 0
