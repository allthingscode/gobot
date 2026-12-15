function Initialize-SessionSnapshotFixture {
    param([string]$Path)
    $files = @{
        'global/session_state.json' = '{"task":"C-100","status":"active"}'
        'C-100/implementation/codex-last-message.txt' = 'Implementation in progress.'
        'C-100/architect/task.md' = '# Task C-100'
        'C-100/config.yaml' = 'adopter: session copy'
        'README.md' = 'Adopter session notes.'
    }
    foreach ($relative in $files.Keys) {
        $file = Join-Path $Path $relative
        New-Item -ItemType Directory -Path (Split-Path -Parent $file) -Force | Out-Null
        [IO.File]::WriteAllText($file, $files[$relative], [Text.UTF8Encoding]::new($false))
    }
    $name = 'caf' + [char]0x00E9 + '.txt'
    try {
        [IO.File]::WriteAllText((Join-Path $Path $name), 'non-ASCII filename', [Text.UTF8Encoding]::new($false))
    } catch {
        Write-Host "Skipping non-ASCII filename: $($_.Exception.Message)"
    }
}

function Get-SessionTreeSnapshot {
    param([string]$Path, [string[]]$Exclude = @())
    if (-not (Test-Path -LiteralPath $Path -PathType Container)) { return '<missing session>' }
    return @(
        Get-ChildItem -LiteralPath $Path -Recurse -Force | Sort-Object FullName | ForEach-Object {
            $relative = [IO.Path]::GetRelativePath($Path, $_.FullName).Replace('\', '/')
            if ($relative -cin $Exclude) { return }
            if ($_.PSIsContainer) { 'dir ' + $relative }
            else { 'file ' + $relative + ' ' + (Get-FileHash -LiteralPath $_.FullName -Algorithm SHA256).Hash }
        }
    ) -join "`n"
}
