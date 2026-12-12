# Run the full suite with an isolated temp root and report retained entries.
# Same package set as the CI test step it wraps.
$ErrorActionPreference = 'Stop'
$root = Join-Path ([IO.Path]::GetTempPath()) ('gobot-test-temp-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $root | Out-Null
$previous = @{}
foreach ($name in @('TMPDIR', 'TEMP', 'TMP')) {
    $previous[$name] = [Environment]::GetEnvironmentVariable($name, 'Process')
    [Environment]::SetEnvironmentVariable($name, $root, 'Process')
}
$status = 1
try {
    $before = @(Get-ChildItem -LiteralPath $root -Force | ForEach-Object { $_.Name })
    & go test -race -count=1 -mod=readonly ./internal/... ./cmd/...
    $status = $LASTEXITCODE
    $after = @(Get-ChildItem -LiteralPath $root -Force | ForEach-Object { $_.Name })
    $newEntries = @($after | Where-Object { $_ -cnotin $before })
    Write-Host "New temporary entries: $($newEntries.Count)"
    foreach ($entry in $newEntries) { Write-Host "  $entry" }
    if ($newEntries.Count -gt 0 -and $status -eq 0) { $status = 1 }
} finally {
    foreach ($name in @('TMPDIR', 'TEMP', 'TMP')) {
        [Environment]::SetEnvironmentVariable($name, $previous[$name], 'Process')
    }
    try { Remove-Item -LiteralPath $root -Recurse -Force -ErrorAction Stop }
    catch { Write-Error "Failed to remove isolated temp root: $_" -ErrorAction Continue; if ($status -eq 0) { $status = 1 } }
}
exit $status
