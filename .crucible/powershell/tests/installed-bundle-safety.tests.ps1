# Item 427: shipped tests must work in an adopter without changing its session state.
$ErrorActionPreference = 'Stop'
$framework = (Resolve-Path (Join-Path $PSScriptRoot '../..')).Path
. (Join-Path $PSScriptRoot '_harness.ps1')
. (Join-Path $framework 'powershell/lib/platform.ps1')
$results = @()

if (-not (Test-Path -LiteralPath (Join-Path $framework '.git'))) {
    $results += Run-Test 'Installed bundle safety requires a framework source checkout' {
        Skip-Test 'The installed bundle is not a framework source checkout for the initializer.'
    }
    Write-TestFileSummary -Results $results
}

$fixture = New-TestFixtureRoot -NameHint 'refusals-layout'
try {
    Copy-Item -LiteralPath (Join-Path $framework 'powershell') -Destination $fixture -Recurse
    New-Item -ItemType Directory -Path (Join-Path $fixture 'scripts') | Out-Null
    Copy-Item -LiteralPath (Join-Path $framework 'scripts/test-linux.ps1') `
        -Destination (Join-Path $fixture 'scripts')
    [IO.File]::WriteAllText((Join-Path $fixture '.git'), 'fixture')
    Remove-Item -LiteralPath (Join-Path $fixture 'powershell/sync-example-mirror.ps1')
    $test = Join-Path $fixture 'powershell/tests/crucible-refusals.tests.ps1'
    $run = Invoke-ExternalCommand -SkipHandling Inspect {
        & (Get-Process -Id $PID).Path -NoProfile -File $test -Kind remaining-command
    }
    $results += Run-Test 'Missing checkout script fails' {
        Assert-Result 'missing script fails instead of skipping' `
            ($run.ExitCode -ne 0 -and $run.Output -match 'sync-example-mirror.ps1' -and
                $run.Output -notmatch 'SKIPPED:.*mirror-') $run.Output
    }
} finally {
    Remove-Item -LiteralPath $fixture -Recurse -Force
}

function Get-SessionSnapshot {
    param([string]$Path)
    if (-not (Test-Path -LiteralPath $Path -PathType Container)) { return '<missing session>' }
    $entries = @(Get-ChildItem -LiteralPath $Path -Recurse -Force | Sort-Object FullName)
    return @($entries | ForEach-Object {
        $relative = [IO.Path]::GetRelativePath($Path, $_.FullName).Replace('\', '/')
        if ($_.PSIsContainer) { 'dir ' + $relative }
        else {
            $hash = (Get-FileHash -LiteralPath $_.FullName -Algorithm SHA256).Hash
            'file ' + $relative + ' ' + $hash
        }
    }) -join "`n"
}

$fixture = New-TestFixtureRoot -NameHint 'item427'
try {
    $adopter = Join-Path $fixture 'adopter'
    New-Item -ItemType Directory -Path $adopter | Out-Null
    $git = Invoke-ExternalCommand { & git -C $adopter init -q -b master }
    if ($git.ExitCode -ne 0) { throw "Fixture git init failed: $($git.Output)" }
    [IO.File]::WriteAllText((Join-Path $adopter 'README.md'), "fixture`n",
        [Text.UTF8Encoding]::new($false))
    $git = Invoke-ExternalCommand { & git -C $adopter add README.md }
    if ($git.ExitCode -ne 0) { throw "Fixture git add failed: $($git.Output)" }
    $git = Invoke-ExternalCommand {
        & git -C $adopter -c user.name=Fixture -c user.email=fixture@example.test `
            -c commit.gpgSign=false commit -q -m fixture
    }
    if ($git.ExitCode -ne 0) { throw "Fixture git commit failed: $($git.Output)" }
    $shell = Get-PwshCommand
    $initializer = Join-Path $framework 'powershell/init-project.ps1'
    $install = Invoke-ExternalCommand {
        & $shell -NoProfile -File $initializer -ProjectRoot $adopter -Language python `
            -DefaultBranch master -Quiet
    }
    if ($install.ExitCode -ne 0) { throw "Fixture install failed: $($install.Output)" }

    Remove-Item -LiteralPath (Join-Path $adopter '.crucible/backlog/BACKLOG.md') `
        -Force -ErrorAction SilentlyContinue
    $session = Join-Path $adopter '.crucible/session'
    $globalDir = Join-Path $session 'global'
    New-Item -ItemType Directory -Path $globalDir -Force | Out-Null
    $state = '{"tasks":{},"phases":{"implementation":{"marker":"fixture state"}}}' + "`n"
    [IO.File]::WriteAllText((Join-Path $globalDir 'session_state.json'), $state,
        [Text.UTF8Encoding]::new($false))
    $before = Get-SessionSnapshot $session
    $names = @('clear-session-state', 'crucible-gates-handoff', 'crucible-refusals',
        'project-native-roots', 'worktree', 'new-handoff', 'validate-backlog', 'project-root')
    $runs = @{}
    Push-Location $adopter
    try {
        foreach ($name in $names) {
            $path = Join-Path $adopter ".crucible/powershell/tests/$name.tests.ps1"
            if (-not (Test-Path -LiteralPath $path -PathType Leaf)) {
                throw "Installed test missing: $path"
            }
            $runs[$name] = Invoke-NestedTestFile -Path $path
        }
    } finally {
        Pop-Location
    }
    $after = Get-SessionSnapshot $session
    foreach ($name in $names) {
        $run = $runs[$name]
        $skipLines = @($run.Output -split "`r?`n" | Where-Object { $_ -cmatch '^SKIPPED:' })
        $unnamedSkips = @($skipLines | Where-Object { $_ -cnotmatch '^SKIPPED: \S.+ - \S.+' })
        $results += Run-Test "Installed $name completes successfully" {
            Assert-Result 'child exits successfully and reaches its summary' `
                ($run.ExitCode -eq 0 -and
                    $run.Output -match '(?im)^ALL (?:CRUCIBLE GATE |WORKTREE )?TESTS PASSED\b' -and
                    $run.Output -cnotmatch 'EXCEPTION OCCURRED:|SOME TESTS FAILED|\bFAILED:') `
                ("exit $($run.ExitCode):`n$($run.Output)")
            Assert-Result 'each skip has a test name and reason' `
                ($unnamedSkips.Count -eq 0) ($skipLines -join "`n")
        }
    }
    $results += Run-Test 'Installed tests preserve the entire session tree' {
        Assert-Result 'session paths and file bytes match' ($before -ceq $after) `
            ("before:`n$before`nafter:`n$after")
    }
} finally {
    Remove-Item -LiteralPath $fixture -Recurse -Force
}
Write-TestFileSummary -Results $results
