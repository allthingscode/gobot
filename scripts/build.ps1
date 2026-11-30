param([string]$Output = 'bin/gobot.exe')
$oldBuildLocation = Get-Location
$oldBuildCGO = [Environment]::GetEnvironmentVariable('CGO_ENABLED', 'Process')
$resourceCreated = $false
try {
    Set-Location -LiteralPath (Split-Path -Parent $PSScriptRoot)
    $env:CGO_ENABLED = '0'
    # scripts/build.ps1 - Build gobot with version injection
    # Usage: .\scripts\build.ps1

    $COMMIT = @(git rev-parse HEAD 2>$null)
    if ($LASTEXITCODE -ne 0 -or $COMMIT.Count -ne 1 -or $COMMIT[0] -cnotmatch '^(?:[0-9a-f]{40}|[0-9a-f]{64})$') { throw 'Cannot determine git HEAD for build identity' }
    $COMMIT = $COMMIT[0]
    $changes = @(git status --porcelain 2>$null)
    if ($LASTEXITCODE -ne 0) { throw 'Cannot determine git status for build identity' }
    $DIRTY = if ($changes.Count -gt 0) { 'true' } else { 'false' }
    $VERSION = git describe --tags --always --dirty 2>$null
    if (-not $VERSION) { $VERSION = "v0.1.0-dev" }
    $BUILD_TIME = (Get-Date -Format "yyyy-MM-ddTHH:mm:ssZ")
    $LDFLAGS = "-X main.version=$VERSION -X main.commitHash=$COMMIT -X main.buildDirty=$DIRTY -X main.buildTime=$BUILD_TIME"

    $resourcePath = Join-Path (Get-Location).Path 'resource.syso'
    if (-not (Test-Path -LiteralPath $resourcePath) -and (Get-Command goversioninfo -ErrorAction SilentlyContinue)) {
        $resourceCreated = $true
        Write-Host "Generating Windows version resources..."
        goversioninfo -platform-specific -o resource.syso versioninfo.json
    }

    Write-Host "Resolving modules in readonly mode..."
    go list -mod=readonly -m all > $null
    if ($LASTEXITCODE -ne 0) {
        Write-Error "Module resolution failed"
        exit 1
    }

    $outputPath = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($Output)
    $parent = Split-Path -Parent $outputPath
    if (-not (Test-Path -LiteralPath $parent -PathType Container)) { New-Item -ItemType Directory -Path $parent -Force | Out-Null }
    Write-Host "Building gobot $VERSION ($COMMIT)..."
    go build -mod=readonly -buildvcs=false -ldflags $LDFLAGS -o $outputPath ./cmd/gobot
    $EXIT_CODE = $LASTEXITCODE

    if ($EXIT_CODE -eq 0) {
        Write-Host "Build successful: $outputPath"
    } else {
        Write-Error "Build failed"
        exit 1
    }

    Write-Host 'Verify before human launch/registration: pwsh -NoProfile -File scripts/check_selected_binary.ps1'
} finally {
    try {
        if ($resourceCreated -and (Test-Path -LiteralPath $resourcePath)) { Remove-Item -LiteralPath $resourcePath -Force -ErrorAction Stop }
    } finally {
        [Environment]::SetEnvironmentVariable('CGO_ENABLED', $oldBuildCGO, 'Process')
        Set-Location $oldBuildLocation
    }
}
