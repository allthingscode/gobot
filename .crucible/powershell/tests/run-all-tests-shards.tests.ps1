# The runner's list mode exposes shard membership without launching the suite. Item 420.
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot '_harness.ps1')
. (Join-Path $PSScriptRoot '../lib/platform.ps1')

$runner = Join-Path $PSScriptRoot '../run-all-tests.ps1'
$shell = Get-RunningPowerShellCommand
$results = @(Run-Test 'The runner exposes shard selection' {
    $tokens = $null; $parseErrors = $null
    $ast = [System.Management.Automation.Language.Parser]::ParseFile((Resolve-Path -LiteralPath $runner).Path, [ref]$tokens, [ref]$parseErrors)
    $parameters = @($ast.ParamBlock.Parameters | ForEach-Object { $_.Name.VariablePath.UserPath })
    Assert-Result 'Shard and ShardCount parameters exist' (($parameters -contains 'Shard') -and ($parameters -contains 'ShardCount')) 'The runner has no shard selector.'
    Assert-Result 'List exposes the shard plan without running tests' ($parameters -contains 'List') 'Use the runner listing to inspect membership safely.'
})
if ($results -contains $false) { Write-TestFileSummary -Results $results }

function Get-ListedTests {
    param([string]$RunnerPath, [hashtable]$Options = @{})

    $names = [Collections.Generic.List[string]]::new()
    $run = Invoke-ExternalCommand {
        $global:LASTEXITCODE = 0
        & $RunnerPath -List @Options | ForEach-Object { $names.Add($_) }
    }
    Assert-Result 'runner lists the selection successfully' ($run.ExitCode -eq 0) $run.Output
    return $names.ToArray()
}

$savedShard = $env:CRUCIBLE_TEST_SHARD
$savedShardCount = $env:CRUCIBLE_TEST_SHARD_COUNT
try {
    $env:CRUCIBLE_TEST_SHARD = $null
    $env:CRUCIBLE_TEST_SHARD_COUNT = $null

    $expected = @(Get-ChildItem -LiteralPath $PSScriptRoot -Filter '*.tests.ps1' -File | ForEach-Object { $_.Name })
    foreach ($count in 1..4) {
        $results += Run-Test "All test files belong to one of $count shards" {
            Assert-Result 'suite has enough files to exercise all shards' ($expected.Count -ge 4) "Discovered $($expected.Count) test files."
            $seen = [Collections.Generic.HashSet[string]]::new([StringComparer]::Ordinal)
            foreach ($shard in 1..$count) {
                $names = @(Get-ListedTests -RunnerPath $runner -Options @{ Shard = $shard; ShardCount = $count })
                Assert-Result "shard $shard of $count contains tests" ($names.Count -gt 0) 'The shard was empty.'
                foreach ($name in $names) {
                    Assert-Result 'every file is assigned only once' ($seen.Add($name)) "$name appeared again in shard $shard of $count."
                }
            }
            $differences = @(Compare-Object -ReferenceObject $expected -DifferenceObject @($seen) -CaseSensitive)
            Assert-Result 'shard union is the discovered suite' ($differences.Count -eq 0) ($differences | Out-String)
        }
    }

    $results += Run-Test 'The matrix environment selects the same shard as explicit arguments' {
        $explicit = @(Get-ListedTests -RunnerPath $runner -Options @{ Shard = 2; ShardCount = 2 })
        $env:CRUCIBLE_TEST_SHARD = '2'
        $env:CRUCIBLE_TEST_SHARD_COUNT = '2'
        try {
            $fromEnv = @(Get-ListedTests -RunnerPath $runner)
            Assert-Result 'environment and command line list the same files in the same order' (($explicit -join "`n") -ceq ($fromEnv -join "`n")) 'Shard selection changed with the source of its options.'
            $override = @(Get-ListedTests -RunnerPath $runner -Options @{ Shard = 1; ShardCount = 1 })
            Assert-Result 'explicit options override the environment' ($override.Count -eq $expected.Count) "Expected $($expected.Count) files, found $($override.Count)."
        } finally {
            $env:CRUCIBLE_TEST_SHARD = $null
            $env:CRUCIBLE_TEST_SHARD_COUNT = $null
        }
    }

    foreach ($case in @(
        @{ Label = 'shard below one'; Args = @('-Shard', 0, '-ShardCount', 2); Message = 'between 1 and -ShardCount' },
        @{ Label = 'shard above count'; Args = @('-Shard', 3, '-ShardCount', 2); Message = 'between 1 and -ShardCount' },
        @{ Label = 'zero shard count'; Args = @('-Shard', 1, '-ShardCount', 0); Message = '-ShardCount must be a positive integer' },
        @{ Label = 'missing shard count'; Args = @('-Shard', 1); Message = '-Shard and -ShardCount must be supplied together' },
        @{ Label = 'malformed environment shard'; Args = @('-ShardCount', 2); EnvShard = '1.5'; Message = 'between 1 and -ShardCount' },
        @{ Label = 'changed selection'; Args = @('-Shard', 1, '-ShardCount', 2, '-Changed'); Message = 'cannot be combined with -Changed or -Base' },
        @{ Label = 'implicit changed selection'; Args = @('-Shard', 1, '-ShardCount', 2, '-Base', 'HEAD'); Message = 'cannot be combined with -Changed or -Base' }
    )) {
        $results += Run-Test "Runner rejects $($case.Label)" {
            $runnerArgs = $case.Args
            $env:CRUCIBLE_TEST_SHARD = $case.EnvShard
            try {
                $run = Invoke-ExternalCommand { & $shell -NoProfile -NonInteractive -File $runner -List @runnerArgs }
            } finally {
                $env:CRUCIBLE_TEST_SHARD = $null
            }
            Assert-Result "$($case.Label) exits nonzero" ($run.ExitCode -ne 0) $run.Output
            Assert-Result "$($case.Label) explains the refusal" ($run.Output.Contains($case.Message)) $run.Output
        }
    }

    $results += Run-Test 'An executing shard keeps its serial phase and scopes the matrix options to the runner' {
        $root = New-TestFixtureRoot -NameHint 'shard-scheduling'
        $testsDir = Join-Path $root 'powershell/tests'
        New-Item -ItemType Directory -Path $testsDir -Force | Out-Null
        $scratchRunner = Join-Path $root 'powershell/run-all-tests.ps1'
        Copy-Item -LiteralPath $runner -Destination $scratchRunner
        Copy-Item -Path (Join-Path $PSScriptRoot '_*.ps1') -Destination $testsDir
        Copy-TestRunnerLibraries -Destination (Join-Path $root 'powershell/lib')
        [IO.File]::WriteAllText((Join-Path $testsDir '_fixtures.ps1'), 'function Get-SharedAdopterFixture { return $null }')
        $worker = @'
if ($env:CRUCIBLE_TEST_SHARD -or $env:CRUCIBLE_TEST_SHARD_COUNT) {
    throw 'Nested runners must not inherit the outer shard options.'
}
exit 0
'@
        [IO.File]::WriteAllText((Join-Path $testsDir 'marked.tests.ps1'), "# crucible-test: serial - scheduling probe`n" + $worker)
        [IO.File]::WriteAllText((Join-Path $testsDir 'pool.tests.ps1'), $worker)
        $firstShard = @(Get-ListedTests -RunnerPath $scratchRunner -Options @{ Shard = 1; ShardCount = 2 })
        $markedShard = if ('marked.tests.ps1' -cin $firstShard) { '1' } else { '2' }
        $env:CRUCIBLE_TEST_SHARD = $markedShard
        $env:CRUCIBLE_TEST_SHARD_COUNT = '2'
        try {
            $run = Invoke-ExternalCommand { & $shell -NoProfile -NonInteractive -File $scratchRunner -ThrottleLimit 2 -IdleTimeoutSeconds 30 }
        } finally {
            $env:CRUCIBLE_TEST_SHARD = $null
            $env:CRUCIBLE_TEST_SHARD_COUNT = $null
        }
        Assert-Result 'shard executes the marked worker successfully' ($run.ExitCode -eq 0 -and $run.Output -match '(?m)^PASS  marked\.tests\.ps1 ') $run.Output
        Assert-Result 'selected marked worker runs in the serial phase' ($run.Output -match '(?m)^SERIAL marked\.tests\.ps1 - scheduling probe') $run.Output
        Assert-Result 'worker in the other shard is excluded from execution' ($run.Output -notmatch '(?m)^PASS  pool\.tests\.ps1 ') $run.Output
    }
} finally {
    $env:CRUCIBLE_TEST_SHARD = $savedShard
    $env:CRUCIBLE_TEST_SHARD_COUNT = $savedShardCount
}

Write-TestFileSummary -Results $results
