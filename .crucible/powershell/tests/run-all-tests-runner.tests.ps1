# Tests for powershell/run-all-tests.ps1.
# Verifies that run-all-tests.ps1 exits non-zero when zero test files are discovered in both parallel and serial modes,
# and exits zero when a test file is discovered and passes.

$ErrorActionPreference = "Stop"
$REPO_ROOT = (Resolve-Path -Path "$PSScriptRoot/../..").Path
. (Join-Path $PSScriptRoot '_harness.ps1')
. (Join-Path $REPO_ROOT "powershell/lib/platform.ps1")

$RUNNER_SCRIPT = Join-Path $REPO_ROOT "powershell/run-all-tests.ps1"
$HARNESS_SCRIPT = Join-Path $PSScriptRoot "_harness.ps1"

$results = @()

$tempRoot = New-TestFixtureRoot -NameHint "test-runner"

try {
    function Stage-RunnerScratch {
        param([string]$Dir)

        $powershellDir = Join-Path $Dir "powershell"
        $testsDir = Join-Path $powershellDir "tests"
        New-Item -ItemType Directory -Path $testsDir -Force | Out-Null

        Copy-Item -LiteralPath $RUNNER_SCRIPT -Destination (Join-Path $powershellDir "run-all-tests.ps1") -Force
        # Every helper, not just _harness.ps1: it dot-sources _ownership.ps1 since item 90, and a
        # fixture that copies "the real script" by name goes stale the moment the caller gains a
        # second one. No _*.ps1 matches the runner's *test*.ps1 discovery glob, so copying all of
        # them cannot smuggle a test file into the scratch suite.
        Copy-Item -Path (Join-Path (Split-Path -Parent $HARNESS_SCRIPT) "_*.ps1") -Destination $testsDir -Force

        # The runner dot-sources its concurrency lock from lib/, so a scratch copy is
        # not runnable without it. The lock is scoped to the runner's own directory,
        # which is why these nested runs do not collide with the outer suite.
        $libDir = Join-Path $powershellDir "lib"
        New-Item -ItemType Directory -Path $libDir -Force | Out-Null
        Copy-TestRunnerLibraries -Destination $libDir

        # The nested runner reaps run roots for real. That is safe because collection is
        # by dead owner, and the outer suite's root is owned by a process that is very
        # much alive. Only the fixture build is stubbed, since it needs a whole
        # framework this scratch root does not have.
        $fixturesContent = @'
function Get-SharedAdopterFixture { return $null }
'@
        Set-Content -LiteralPath (Join-Path $testsDir "_fixtures.ps1") -Value $fixturesContent -Encoding UTF8

        return $powershellDir
    }

    function Set-ControlledIdleClock {
        param([string]$Runner, [string]$Directory)
        # The runner is a separate process: replace only its clock factory in this
        # scratch copy. Tick files and reset acknowledgements cross that boundary.
        $factory = @'
function New-TestIdleClock {
    $clock = [pscustomobject]@{ Base = 0; Directory = '__CLOCK_DIR__' }
    $clock | Add-Member ScriptProperty Elapsed {
        $now = @(Get-ChildItem -LiteralPath $this.Directory -Filter '*.tick').Count
        return [TimeSpan]::FromSeconds(($now - $this.Base) * 4)
    }
    $clock | Add-Member ScriptMethod Restart {
        $this.Base = @(Get-ChildItem -LiteralPath $this.Directory -Filter '*.tick').Count
        [IO.File]::WriteAllText((Join-Path $this.Directory ("ack-" + $this.Base)), 'reset')
    }
    $clock | Add-Member ScriptMethod Stop { }
    return $clock
}
'@
        New-Item -ItemType Directory -Path $Directory -Force | Out-Null
        $source = [IO.File]::ReadAllText($Runner)
        $pattern = '(?s)function New-TestIdleClock \{.*?\n    \}'
        Assert-Result 'idle clock factory remains calibrated' ([regex]::Matches($source, $pattern).Count -eq 1) 'clock seam changed'
        $replacement = $factory.Replace('__CLOCK_DIR__', $Directory.Replace("'", "''"))
        $source = [regex]::Replace($source, $pattern, [Text.RegularExpressions.MatchEvaluator]{ param($m) $replacement })
        [IO.File]::WriteAllText($Runner, $source, [Text.UTF8Encoding]::new($false))
    }

    function Set-ReadyIdleClock {
        param([string]$Runner, [string]$ReadyFile)
        # The fixture emits its only line after creating this file. Restart runs when
        # the runner reads that line, so startup consumes none of the virtual idle window.
        # Once ready, Elapsed stays past the window; the fixtures print nothing further.
        $factory = @'
function New-TestIdleClock {
    $clock = [pscustomobject]@{ Ready = $false }
    $clock | Add-Member ScriptProperty Elapsed {
        if ($this.Ready) { return [TimeSpan]::FromSeconds(4) }
        return [TimeSpan]::Zero
    }
    $clock | Add-Member ScriptMethod Restart {
        if (Test-Path -LiteralPath '__READY_FILE__') { $this.Ready = $true }
    }
    $clock | Add-Member ScriptMethod Stop { }
    return $clock
}
'@
        $source = [IO.File]::ReadAllText($Runner)
        $pattern = '(?s)function New-TestIdleClock \{.*?\n    \}'
        Assert-Result 'ready idle clock factory remains calibrated' `
            ([regex]::Matches($source, $pattern).Count -eq 1) 'clock seam changed'
        $replacement = $factory.Replace('__READY_FILE__', $ReadyFile.Replace("'", "''"))
        $source = [regex]::Replace($source, $pattern, [Text.RegularExpressions.MatchEvaluator]{
            param($m) $replacement
        })
        [IO.File]::WriteAllText($Runner, $source, [Text.UTF8Encoding]::new($false))
    }

    function New-ControlledTalkingChild {
        param([string]$Runner, [string]$Directory, [switch]$Stderr, [switch]$Silent)
        Set-ControlledIdleClock -Runner $Runner -Directory $Directory
        $body = @'
$clockDir = '__CLOCK_DIR__'
foreach ($number in 1..7) {
    [IO.File]::WriteAllText((Join-Path $clockDir "$number.tick"), 'tick')
    __WRITE_PROGRESS__
    $deadline = [datetime]::UtcNow.AddSeconds(120)
    while (-not (Test-Path -LiteralPath (Join-Path $clockDir "ack-$number"))) {
        if ([datetime]::UtcNow -gt $deadline) { throw 'progress was not acknowledged' }
        Start-Sleep -Milliseconds 10
    }
}
__FINISH__
'@
        $write = if ($Stderr) { '[Console]::Error.WriteLine("stderr progress $number")' } else { 'Write-Host "progress $number"' }
        $finish = if ($Silent) {
            # Eight virtual seconds of silence must trip the five-second idle cap.
            '[IO.File]::WriteAllText((Join-Path $clockDir "8.tick"), "tick"); [IO.File]::WriteAllText((Join-Path $clockDir "9.tick"), "tick"); Start-Sleep -Seconds 120'
        } else { 'exit 0' }
        return $body.Replace('__CLOCK_DIR__', $Directory.Replace("'", "''")).Replace('__WRITE_PROGRESS__', $write).Replace('__FINISH__', $finish)
    }

    $results += Run-Test -Name 'Only a full Windows suite records its duration' -Body {
        if (-not $IsWindows) { return }
        $scratchDir = Join-Path $tempRoot 'suite-duration'
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        New-Item -ItemType Directory -Path (Join-Path $scratchDir 'scripts') -Force | Out-Null
        [IO.File]::WriteAllText((Join-Path $scratchDir 'scripts/test-linux.ps1'), '# framework marker')
        $runnerCopy = Join-Path $psDir 'run-all-tests.ps1'
        [IO.File]::WriteAllText((Join-Path $psDir 'tests/pass.tests.ps1'), 'exit 0')
        $durationFile = Join-Path $scratchDir '.private/windows-suite-seconds.txt'
        $full = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -File $runnerCopy -Serial }
        Assert-Result 'full run succeeds' ($full.ExitCode -eq 0) $full.Output
        Assert-Result 'full run records a duration' (Test-Path -LiteralPath $durationFile) $full.Output
        [IO.File]::WriteAllText($durationFile, '1234')
        $list = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -File $runnerCopy -List }
        $shard = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -File $runnerCopy -Serial -Shard 1 -ShardCount 1 }
        Assert-Result 'list and shard succeed' ($list.ExitCode -eq 0 -and $shard.ExitCode -eq 0) ($list.Output + $shard.Output)
        Assert-Result 'partial runs preserve the last full duration' ([IO.File]::ReadAllText($durationFile) -eq '1234') 'duration was overwritten'
    }

    $results += Run-Test -Name 'Installed runner does not record a Windows suite duration' -Body {
        if (-not $IsWindows) { return }
        $adopter = Join-Path $tempRoot 'duration-adopter'
        $bundle = Join-Path $adopter '.crucible'
        $psDir = Stage-RunnerScratch -Dir $bundle
        [IO.File]::WriteAllText((Join-Path $psDir 'tests/pass.tests.ps1'), 'exit 0')
        $runnerCopy = Join-Path $psDir 'run-all-tests.ps1'
        $full = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -File $runnerCopy -Serial }
        Assert-Result 'installed full run succeeds' ($full.ExitCode -eq 0) $full.Output
        Assert-Result 'installed full run leaves no private directory' `
            (-not (Test-Path -LiteralPath (Join-Path $bundle '.private'))) $full.Output
    }

    foreach ($mode in @('parallel', 'serial')) {
        foreach ($value in @('', '2048')) {
            $results += Run-Test -Name "Child inherits JIT setting ($mode, caller='$value')" -Body {
                $scratchDir = Join-Path $tempRoot "jit-$mode-$value"
                $psDir = Stage-RunnerScratch -Dir $scratchDir
                $witness = Join-Path $scratchDir 'jit-value.txt'
                $body = '[IO.File]::WriteAllText(''' + $witness.Replace("'", "''") +
                    ''', [string]$env:DOTNET_MultiCoreJitMinNumCpus)'
                [IO.File]::WriteAllText((Join-Path $psDir 'tests/jit.tests.ps1'), $body,
                    [Text.UTF8Encoding]::new($false))
                $previous = $env:DOTNET_MultiCoreJitMinNumCpus
                try {
                    $env:DOTNET_MultiCoreJitMinNumCpus = $value
                    Assert-Result 'caller value is present' `
                        ($null -ne [Environment]::GetEnvironmentVariable('DOTNET_MultiCoreJitMinNumCpus')) `
                        'expected the caller environment variable to be present'
                    $runnerArgs = @('-NoProfile', '-File', (Join-Path $psDir 'run-all-tests.ps1'))
                    if ($mode -eq 'serial') { $runnerArgs += '-Serial' }
                    $run = Invoke-ExternalCommand { & (Get-PwshCommand) @runnerArgs }
                } finally {
                    $env:DOTNET_MultiCoreJitMinNumCpus = $previous
                }
                $expected = if ($value) { $value } else { '1024' }
                Assert-Result 'runner succeeds' ($run.ExitCode -eq 0) $run.Output
                $observed = [IO.File]::ReadAllText($witness)
                Assert-Result 'child sees JIT setting' ($observed -eq $expected) `
                    "expected $expected, got '$observed'"
            }
        }
    }

    $results += Run-Test -Name "Exits non-zero when zero test files discovered (parallel mode)" -Body {
        $scratchDir = Join-Path $tempRoot "parallel-empty"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"

        Assert-Result -Name "parallel empty exit code" -Condition ($exitCode -ne 0) -FailureMessage ("expected non-zero exit code, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "parallel empty output warning" -Condition ($output -match "No test files discovered") -FailureMessage ("expected 'No test files discovered' in output: " + $output)
    }

    $results += Run-Test -Name "Exits non-zero when zero test files discovered (serial mode)" -Body {
        $scratchDir = Join-Path $tempRoot "serial-empty"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy -Serial 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"

        Assert-Result -Name "serial empty exit code" -Condition ($exitCode -ne 0) -FailureMessage ("expected non-zero exit code, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "serial empty output warning" -Condition ($output -match "No test files discovered") -FailureMessage ("expected 'No test files discovered' in output: " + $output)
    }

    $results += Run-Test -Name "Exits zero when test files are discovered and pass" -Body {
        $scratchDir = Join-Path $tempRoot "synthetic-pass"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
        $testsDir = Join-Path $psDir "tests"

        $syntheticTest = Join-Path $testsDir "synthetic.tests.ps1"
        $syntheticContent = @'
$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "_harness.ps1")
$results = @()
$results += Run-Test -Name "Synthetic pass" -Body {
    Assert-Result -Name "Always passes" -Condition ($true) -FailureMessage "Never fails"
}
if ($results -contains $false) { exit 1 }
exit 0
'@
        Set-Content -LiteralPath $syntheticTest -Value $syntheticContent -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"

        Assert-Result -Name "synthetic pass exit code" -Condition ($exitCode -eq 0) -FailureMessage ("expected exit code 0, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "synthetic pass summary" -Condition ($output -match "Passed: 1") -FailureMessage ("expected 'Passed: 1' in output: " + $output)
        # The other half of item 102's skip reporting: a run with nothing skipped must not print a
        # Skipped line at all. Without this, a summary that always printed "Skipped: 0" - or one
        # whose count came from somewhere other than the child output - would satisfy the skip test
        # below without measuring anything.
        Assert-Result -Name "no skip line when nothing skipped" -Condition ($output -notmatch "Skipped:") -FailureMessage ("a run with no skipped test still reported a skip count: " + $output)
    }

    foreach ($mode in @('parallel', 'serial')) {
        $results += Run-Test -Name ("Failure details survive cleanup in $mode mode") -Body {
            $scratchDir = Join-Path $tempRoot ("failure-log-" + $mode)
            $psDir = Stage-RunnerScratch -Dir $scratchDir
            $runnerCopy = Join-Path $psDir 'run-all-tests.ps1'
            foreach ($number in 1..2) {
                $body = @'
. (Join-Path $PSScriptRoot '_harness.ps1')
Run-Test -Name 'Planted case NUMBER' -Body {
    Assert-Result 'Planted assertion NUMBER' $false 'planted message NUMBER'
}
[Console]::Error.WriteLine('planted stderr NUMBER')
exit 1
'@.Replace('NUMBER', [string]$number)
                Set-Content -LiteralPath (Join-Path $psDir "tests/failure$number.tests.ps1") `
                    -Value $body -Encoding UTF8
            }
            Set-Content -LiteralPath (Join-Path $psDir 'tests/silent-exit.tests.ps1') `
                -Value 'exit 3' -Encoding UTF8
            # Keep the created runner root and its sibling log inside this fixture.
            foreach ($path in @($runnerCopy, (Join-Path $psDir 'tests/_harness.ps1'))) {
                $source = [IO.File]::ReadAllText($path)
                $tempCall = '[System.IO.Path]::Get' + 'TempPath()'
                Assert-Result 'scratch temp seam exists' ($source.Contains($tempCall)) $path
                $source = $source.Replace($tempCall, ("'" + $scratchDir.Replace("'", "''") + "'"))
                [IO.File]::WriteAllText($path, $source, [Text.UTF8Encoding]::new($false))
            }
            $oldRunRoot = $env:CRUCIBLE_TEST_ROOT
            try {
                $env:CRUCIBLE_TEST_ROOT = $null
                $modeArgs = @(if ($mode -eq 'serial') { '-Serial' })
                $run = Invoke-ExternalCommand {
                    & (Get-PwshCommand) -NoProfile -File $runnerCopy @modeArgs
                }
            } finally {
                $env:CRUCIBLE_TEST_ROOT = $oldRunRoot
            }
            Assert-Result 'planted failures fail the run' ($run.ExitCode -ne 0) $run.Output
            $match = [regex]::Match($run.Output, '(?m)^Failure log: (.+)\r?$')
            Assert-Result 'failure log path is printed' $match.Success $run.Output
            $logPath = $match.Groups[1].Value.Trim()
            Assert-Result 'failure log path is absolute' ([IO.Path]::IsPathRooted($logPath)) $logPath
            Assert-Result 'failure log is beside the run root' ((Split-Path -Parent $logPath) -eq $scratchDir) $logPath
            Assert-Result 'failure log exists after cleanup' (Test-Path -LiteralPath $logPath) $logPath
            $log = [IO.File]::ReadAllText($logPath)
            foreach ($number in 1..2) {
                $entry = [regex]::Match($log, "(?ms)^Failure in: failure$number\.tests\.ps1`n.*?(?=^Failure in: |\z)").Value
                Assert-Result "case $number is in its entry" ($entry.Contains("Planted case $number")) $log
                Assert-Result "message $number is in its entry" ($entry.Contains("planted message $number")) $log
                Assert-Result "stderr $number is in its entry" ($entry.Contains("planted stderr $number")) $log
            }
            $entry = [regex]::Match($log, '(?ms)^Failure in: silent-exit\.tests\.ps1
.*?(?=^Failure in: |\z)').Value
            Assert-Result 'silent exit has status' ($entry -match 'Status: Failed with Exit Code 3') $log

        }
    }

    foreach ($mode in @('parallel', 'serial')) {
        $results += Run-Test -Name "Inherited run root contains failure log ($mode)" -Body {
            $scratchDir = Join-Path $tempRoot ("inherited-log-" + $mode)
            $psDir = Stage-RunnerScratch -Dir $scratchDir
            $runRoot = Join-Path $scratchDir 'inherited-root'
            New-Item -ItemType Directory -Path $runRoot | Out-Null
            Set-Content -LiteralPath (Join-Path $psDir 'tests/fail.tests.ps1') -Value 'exit 3' -Encoding UTF8
            $oldRunRoot = $env:CRUCIBLE_TEST_ROOT
            try {
                $env:CRUCIBLE_TEST_ROOT = $runRoot
                $modeArgs = @(if ($mode -eq 'serial') { '-Serial' })
                $run = Invoke-ExternalCommand {
                    & (Get-PwshCommand) -NoProfile -File (Join-Path $psDir 'run-all-tests.ps1') @modeArgs
                }
            } finally {
                $env:CRUCIBLE_TEST_ROOT = $oldRunRoot
            }
            $match = [regex]::Match($run.Output, '(?m)^Failure log: (.+)\r?$')
            Assert-Result 'nested runner fails and prints a log' ($run.ExitCode -ne 0 -and $match.Success) $run.Output
            $logPath = $match.Groups[1].Value.Trim()
            Assert-Result 'log is inside inherited root' ((Split-Path -Parent $logPath) -eq $runRoot) $logPath
            Assert-Result 'nested log exists' (Test-Path -LiteralPath $logPath) $logPath
            $outside = @(Get-ChildItem -LiteralPath $scratchDir -Filter 'crucible-test-failures-*.log')
            Assert-Result 'no log outside inherited root' ($outside.Count -eq 0) $run.Output
        }
    }

    foreach ($mode in @('parallel', 'serial')) {
        $results += Run-Test -Name "Log write failure does not interrupt the run ($mode)" -Body {
            $scratchDir = Join-Path $tempRoot ("unwritable-log-" + $mode)
            $psDir = Stage-RunnerScratch -Dir $scratchDir
            $runnerCopy = Join-Path $psDir 'run-all-tests.ps1'
            $source = [IO.File]::ReadAllText($runnerCopy)
            $source = $source.Replace('    function Save-TestFailure {',
                "    `$failureLog = `$runRoot`n    function Save-TestFailure {")
            [IO.File]::WriteAllText($runnerCopy, $source, [Text.UTF8Encoding]::new($false))
            foreach ($number in 1..2) {
                Set-Content -LiteralPath (Join-Path $psDir "tests/fail$number.tests.ps1") `
                    -Value 'exit 3' -Encoding UTF8
            }
            $modeArgs = @(if ($mode -eq 'serial') { '-Serial' })
            $run = Invoke-ExternalCommand {
                & (Get-PwshCommand) -NoProfile -File $runnerCopy @modeArgs
            }
            Assert-Result 'write failure preserves exit code' ($run.ExitCode -eq 1) $run.Output
            Assert-Result 'write failure warns' ($run.Output -match 'Warning: Could not write failure log') $run.Output
            Assert-Result 'both failures reach summary' (
                $run.Output -match 'Failed: 2 \(fail1.tests.ps1, fail2.tests.ps1\)') $run.Output
        }
    }

    $results += Run-Test -Name 'Linux wrapper translates failure paths and preserves exit code' -Body {
        $wrapper = [IO.File]::ReadAllText((Join-Path $REPO_ROOT 'scripts/test-linux.ps1'))
        $start = $wrapper.IndexOf('Invoke-WslBash $runScript | ForEach-Object {')
        $end = $wrapper.IndexOf('$runCodes = Get-LinuxLegRunExitCodes', $start)
        $functionStart = $wrapper.IndexOf('function Invoke-WslBash(')
        $functionEnd = $wrapper.IndexOf('function Get-WslBash(', $functionStart)
        $syncEnd = $wrapper.IndexOf('# Guard against HEAD', $end)
        Assert-Result 'wrapper output handling found' ($start -ge 0 -and $end -gt $start -and
            $functionStart -ge 0 -and $functionEnd -gt $functionStart -and $syncEnd -gt $end) $wrapper
        $bashFunction = $wrapper.Substring($functionStart, $functionEnd - $functionStart)
        $snippet = $wrapper.Substring($start, $end - $start)
        $syncExit = $wrapper.Substring($end, $syncEnd - $end)
        $libPath = (Join-Path $REPO_ROOT 'powershell/lib/linux-leg-stamp.ps1').Replace("'", "''")
        $fixture = ". '$libPath'`n" + @'
function Invoke-Wsl($WslArgs) {
    if ($WslArgs[1] -eq 'wslpath') {
        $global:LASTEXITCODE = 0
        return '\\wsl.localhost\Test Distro\tmp\crucible-test-failures-abc.log'
    }
    Write-Output 'ordinary output'
    Write-Output 'Failure log: /tmp/crucible-test-failures-abc.log'
    $global:LASTEXITCODE = 3
}
$runScript = 'fixture'
$legClock = [System.Diagnostics.Stopwatch]::StartNew()
'@
        $fixturePath = Join-Path $tempRoot 'linux-wrapper-fixture.ps1'
        [IO.File]::WriteAllText($fixturePath, ($fixture + "`n" + $bashFunction + "`n" +
            $snippet + "`nexit `$exitCode`n"),
            [Text.UTF8Encoding]::new($false))
        $run = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -File $fixturePath }
        Assert-Result 'normal output is retained' ($run.Output -match 'ordinary output') $run.Output
        Assert-Result 'wrapper has no clock error' (-not $run.Output.Contains('null-valued expression')) $run.Output
        $expected = 'Failure log: \\wsl.localhost\Test Distro\tmp\crucible-test-failures-abc.log'
        Assert-Result 'Windows path is printed' ($run.Output.Contains($expected)) $run.Output
        $suiteRun = $run
        [IO.File]::WriteAllText($fixturePath, ($fixture + "`n" + $bashFunction + "`n" +
            '$SyncOnly = $true' + "`n" + $snippet + "`n" + $syncExit),
            [Text.UTF8Encoding]::new($false))
        $run = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -File $fixturePath }
        Assert-Result 'sync-only failure preserves exit code' ($run.ExitCode -eq 3) $run.Output
        Assert-Result 'suite exit code survives conversion' (
            $suiteRun.ExitCode -eq 3) $suiteRun.Output
    }

    # Item 102. A test whose precondition cannot exist on the running platform is neither a pass
    # nor a failure, and before this there was no third answer: run-lock.tests.ps1 asserted its
    # Windows-only precondition on purpose, so it failed every Linux run. Both modes are exercised
    # because the runner carries two separate summary blocks.
    foreach ($mode in @("parallel", "serial")) {
        $results += Run-Test -Name ("A skipped test does not fail the run and is named in the summary (" + $mode + " mode)") -Body {
            $scratchDir = Join-Path $tempRoot ("synthetic-skip-" + $mode)
            $psDir = Stage-RunnerScratch -Dir $scratchDir
            $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
            $testsDir = Join-Path $psDir "tests"

            $syntheticTest = Join-Path $testsDir "synthetic-skip.tests.ps1"
            $syntheticContent = @'
$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "_harness.ps1")
$results = @()
$results += Run-Test -Name "Synthetic skip" -Body {
    Skip-Test "this platform cannot supply the precondition"
}
if ($results -contains $false) { exit 1 }
exit 0
'@
            Set-Content -LiteralPath $syntheticTest -Value $syntheticContent -Encoding UTF8

            if ($mode -eq "serial") {
                $outputLines = @(Invoke-ExternalCommand -AsLines -SkipHandling Fixture { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy -Serial 2>&1 })
            } else {
                $outputLines = @(Invoke-ExternalCommand -AsLines -SkipHandling Fixture { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy 2>&1 })
            }
            $exitCode = $LASTEXITCODE
            $output = $outputLines -join "`n"

            Assert-Result -Name "a skip does not fail the run" -Condition ($exitCode -eq 0) -FailureMessage ("expected exit code 0, got " + $exitCode + ". Output: " + $output)
            Assert-Result -Name "the skip is counted" -Condition ($output -match "Skipped: 1") -FailureMessage ("expected 'Skipped: 1' in output: " + $output)
            Assert-Result -Name "the summary names the file and the test" -Condition ($output -match "synthetic-skip\.tests\.ps1: Synthetic skip") -FailureMessage ("the skip was counted without saying which test it was: " + $output)
            Assert-Result -Name "the summary carries the stated reason" -Condition ($output -match "this platform cannot supply the precondition") -FailureMessage ("the reason given to Skip-Test did not reach the summary: " + $output)
            # The distinction that makes this worth having. A skip that printed PASSED for the test
            # would be the vacuous pass the mechanism exists to replace, and the run would look
            # identical to one where the assertion really ran.
            # -cnotmatch, and anchored at both ends. The harness prints exactly "PASSED" on its own
            # line; the summary prints "Passed: 1", and -notmatch is case-insensitive, so the
            # obvious spelling of this assertion fails against the run's own summary line.
            Assert-Result -Name "the skipped test is not reported as passed" -Condition ($output -cnotmatch "(?m)^PASSED\s*$") -FailureMessage ("a skipped test printed PASSED as well as SKIPPED: " + $output)
        }
    }

    $results += Run-Test -Name "Exits non-zero when child test prints failure signature and exits 0 (parallel mode)" -Body {
        $scratchDir = Join-Path $tempRoot "parallel-stdout-fail"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
        $testsDir = Join-Path $psDir "tests"

        $syntheticTest = Join-Path $testsDir "unaggregated-fail.tests.ps1"
        $syntheticContent = @'
$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "_harness.ps1")
Run-Test -Name "Failing test" -Body {
    Assert-Result -Name "Synthetic failure" -Condition ($false) -FailureMessage "boom"
}
exit 0
'@
        Set-Content -LiteralPath $syntheticTest -Value $syntheticContent -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"

        Assert-Result -Name "parallel stdout fail exit code" -Condition ($exitCode -ne 0) -FailureMessage ("expected non-zero exit code, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "parallel stdout fail summary" -Condition ($output -match "Failed: 1 \(unaggregated-fail.tests.ps1\)") -FailureMessage ("expected 'Failed: 1 (unaggregated-fail.tests.ps1)' in output: " + $output)
        Assert-Result -Name "parallel stdout fail detailed failure output" -Condition ($output -match "EXCEPTION OCCURRED: FAILED: Synthetic failure - boom") -FailureMessage ("expected captured exception output in detailed failure: " + $output)
    }

    $results += Run-Test -Name "Exits non-zero when child test prints failure signature and exits 0 (serial mode)" -Body {
        $scratchDir = Join-Path $tempRoot "serial-stdout-fail"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
        $testsDir = Join-Path $psDir "tests"

        $syntheticTest = Join-Path $testsDir "unaggregated-fail.tests.ps1"
        $syntheticContent = @'
$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "_harness.ps1")
Run-Test -Name "Failing test" -Body {
    Assert-Result -Name "Synthetic failure" -Condition ($false) -FailureMessage "boom"
}
exit 0
'@
        Set-Content -LiteralPath $syntheticTest -Value $syntheticContent -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy -Serial 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"

        Assert-Result -Name "serial stdout fail exit code" -Condition ($exitCode -ne 0) -FailureMessage ("expected non-zero exit code, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "serial stdout fail summary" -Condition ($output -match "Failed: 1 \(unaggregated-fail.tests.ps1\)") -FailureMessage ("expected 'Failed: 1 (unaggregated-fail.tests.ps1)' in output: " + $output)
    }

    $results += Run-Test -Name "Serial mode kills a silent child after the idle timeout" -Body {
        $scratchDir = Join-Path $tempRoot "serial-idle-timeout"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
        $testsDir = Join-Path $psDir "tests"

        $syntheticContent = @'
Start-Sleep -Seconds 20
exit 0
'@
        Set-Content -LiteralPath (Join-Path $testsDir "silent.tests.ps1") -Value $syntheticContent -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy -Serial -IdleTimeoutSeconds 1 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"

        Assert-Result -Name "silent timeout exit code" -Condition ($exitCode -ne 0) -FailureMessage ("expected non-zero exit code, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "silent timeout report" -Condition ($output -match "FAIL  silent.tests.ps1 \(TIMEOUT after 1s\)") -FailureMessage ("expected timeout failure in output: " + $output)
    }

    $results += Run-Test -Name "Serial mode lets a slow talking child exceed the idle timeout" -Body {
        $scratchDir = Join-Path $tempRoot "serial-talking"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
        $testsDir = Join-Path $psDir "tests"

        # Seven acknowledged four-second virtual steps exceed the total cap.
        $syntheticContent = New-ControlledTalkingChild -Runner $runnerCopy -Directory (Join-Path $scratchDir 'clock')
        Set-Content -LiteralPath (Join-Path $testsDir "talking.tests.ps1") -Value $syntheticContent -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy -Serial -IdleTimeoutSeconds 5 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"

        Assert-Result -Name "talking child exit code" -Condition ($exitCode -eq 0) -FailureMessage ("expected exit code 0, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "talking child completes all progress" -Condition ($output -match "progress 7") -FailureMessage ("expected final progress line in output: " + $output)
        Assert-Result -Name "talking child has no timeout report" -Condition ($output -notmatch "TIMEOUT") -FailureMessage ("did not expect timeout in output: " + $output)
    }

    foreach ($mode in @('serial', 'parallel')) {
        $results += Run-Test -Name ("Controlled silence trips the idle cap in " + $mode) -Body {
            $scratchDir = Join-Path $tempRoot ($mode + '-controlled-silence')
            $psDir = Stage-RunnerScratch -Dir $scratchDir
            $runnerCopy = Join-Path $psDir 'run-all-tests.ps1'
            $body = New-ControlledTalkingChild -Runner $runnerCopy -Directory (Join-Path $scratchDir 'clock') -Silent
            Set-Content -LiteralPath (Join-Path $psDir 'tests/silence.tests.ps1') -Value $body -Encoding UTF8
            $modeArgs = @(if ($mode -eq 'serial') { '-Serial' })
            $run = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -File $runnerCopy @modeArgs -IdleTimeoutSeconds 5 }
            Assert-Result 'progress was acknowledged before silence' (Test-Path -LiteralPath (Join-Path $scratchDir 'clock/ack-7')) $run.Output
            Assert-Result 'virtual silence times out' ($run.ExitCode -ne 0 -and $run.Output -match 'TIMEOUT after 5s') $run.Output
        }
    }

    $results += Run-Test -Name "Serial mode NoTimeout lets a silent child finish" -Body {
        $scratchDir = Join-Path $tempRoot "serial-no-timeout"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
        $testsDir = Join-Path $psDir "tests"

        $syntheticContent = @'
Start-Sleep -Seconds 20
exit 0
'@
        Set-Content -LiteralPath (Join-Path $testsDir "silent-finish.tests.ps1") -Value $syntheticContent -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy -Serial -IdleTimeoutSeconds 1 -NoTimeout 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"

        Assert-Result -Name "NoTimeout child exit code" -Condition ($exitCode -eq 0) -FailureMessage ("expected exit code 0, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "NoTimeout child has no timeout report" -Condition ($output -notmatch "TIMEOUT") -FailureMessage ("did not expect timeout in output: " + $output)
    }

    $results += Run-Test -Name "Serial mode resets the idle timeout from stderr" -Body {
        $scratchDir = Join-Path $tempRoot "serial-stderr-talking"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
        $testsDir = Join-Path $psDir "tests"

        # Seven acknowledged four-second virtual steps exceed the total cap.
        $syntheticContent = New-ControlledTalkingChild -Runner $runnerCopy -Directory (Join-Path $scratchDir 'clock') -Stderr
        Set-Content -LiteralPath (Join-Path $testsDir "stderr-talking.tests.ps1") -Value $syntheticContent -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy -Serial -IdleTimeoutSeconds 5 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"

        Assert-Result -Name "stderr talking child exit code" -Condition ($exitCode -eq 0) -FailureMessage ("expected exit code 0, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "stderr talking child completes all progress" -Condition ($output -match "stderr progress 7") -FailureMessage ("expected final stderr progress line in output: " + $output)
        Assert-Result -Name "stderr talking child has no timeout report" -Condition ($output -notmatch "TIMEOUT") -FailureMessage ("did not expect timeout in output: " + $output)
    }

    function Test-LeakedPipeTimeout {
        param([switch]$Parallel)

        $mode = if ($Parallel) { 'parallel' } else { 'serial' }
        $scratchDir = Join-Path $tempRoot "$mode-orphan-holder"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir 'run-all-tests.ps1'
        $holderPidFile = Join-Path $scratchDir 'holder-pid.txt'
        $readyFile = Join-Path $scratchDir 'ready.txt'
        $intermediate = Join-Path $scratchDir 'intermediate.ps1'
        Set-ReadyIdleClock -Runner $runnerCopy -ReadyFile $readyFile

        # The intermediate inherits both pipes, starts the holder with those handles,
        # records its PID, and exits. The test waits for that exit before announcing
        # readiness, so the holder is orphaned before the runner kills the test tree.
        $launcher = @'
# Own hidden console: the test's console host dies in the tree kill and would take a
# holder sharing that console with it. The std handles are still inherited.
$holderInfo = [Diagnostics.ProcessStartInfo]::new((Get-Process -Id $PID).Path)
foreach ($a in '-NoProfile', '-Command', 'Start-Sleep -Seconds 300') {
    $holderInfo.ArgumentList.Add($a)
}
$holderInfo.UseShellExecute = $false
$holderInfo.CreateNoWindow = $true
$holder = [Diagnostics.Process]::Start($holderInfo)
try {
    [IO.File]::WriteAllText('__HOLDER_PID__', [string]$holder.Id)
} catch {
    try { $holder.Kill() } catch {}
    throw
}
'@
        $launcher = $launcher.Replace('__HOLDER_PID__', $holderPidFile.Replace("'", "''"))
        [IO.File]::WriteAllText($intermediate, $launcher, [Text.UTF8Encoding]::new($false))
        $child = @'
$launcher = Start-Process -FilePath (Get-Process -Id $PID).Path -NoNewWindow -PassThru `
    -ArgumentList '-NoProfile','-File','"__INTERMEDIATE__"'
if (-not $launcher.WaitForExit(30000)) { throw 'launcher did not exit' }
$stream = [IO.File]::Open('__READY_FILE__', [IO.FileMode]::Create,
    [IO.FileAccess]::Write, [IO.FileShare]::ReadWrite)
[Console]::Out.WriteLine('HOLDER-READY')
Start-Sleep -Seconds 300
$stream.Dispose()
'@
        $child = $child.Replace('__INTERMEDIATE__', $intermediate.Replace("'", "''"))
        $child = $child.Replace('__READY_FILE__', $readyFile.Replace("'", "''"))
        $testFile = Join-Path $psDir 'tests/orphan-holder.tests.ps1'
        [IO.File]::WriteAllText($testFile, $child, [Text.UTF8Encoding]::new($false))

        $psi = New-Object System.Diagnostics.ProcessStartInfo
        $psi.FileName = Get-PwshCommand
        $psi.Arguments = "-NoProfile -ExecutionPolicy Bypass -File `"$runnerCopy`""
        if (-not $Parallel) { $psi.Arguments += ' -Serial' }
        $psi.Arguments += ' -IdleTimeoutSeconds 2'
        $psi.UseShellExecute = $false
        $psi.RedirectStandardOutput = $true
        $psi.RedirectStandardError = $true
        $psi.CreateNoWindow = $true
        $p = New-Object System.Diagnostics.Process
        $p.StartInfo = $psi
        $started = $false
        $holderStopped = $false
        $runnerStart = [datetime]::Now
        try {
            $started = $p.Start()
            $outTask = $p.StandardOutput.ReadToEndAsync()
            $errTask = $p.StandardError.ReadToEndAsync()
            $exited = $p.WaitForExit(60000)
            Assert-Result 'leaked-pipe runner exits within its bound' $exited 'runner hung'
            $holderPid = 0
            if (Test-Path -LiteralPath $holderPidFile) {
                [void][int]::TryParse([IO.File]::ReadAllText($holderPidFile), [ref]$holderPid)
            }
            $holder = if ($holderPid -gt 0) {
                Get-Process -Id $holderPid -ErrorAction SilentlyContinue
            }
            Assert-Result 'leaked-pipe holder survives the tree kill' ($null -ne $holder) `
                "holder PID $holderPid is not alive"
            if ($holder.StartTime -ge $runnerStart) { $holder.Kill() }
            $holderStopped = $holder.WaitForExit(5000)
            Assert-Result 'runner output reads complete' `
                ([System.Threading.Tasks.Task]::WaitAll(
                    [System.Threading.Tasks.Task[]]@($outTask, $errTask), 5000)) `
                'runner output remained open after holder cleanup'
            $output = $outTask.Result
            Assert-Result 'leaked-pipe holder ready' ($output -match 'HOLDER-READY') $output
            Assert-Result 'leaked-pipe timeout report' `
                ($output -match 'FAIL  orphan-holder.tests.ps1 \(TIMEOUT after 2s\)') $output
            Assert-Result 'leaked-pipe exit code' ($p.ExitCode -ne 0) $output
        } finally {
            if ($started -and -not $p.HasExited) {
                try { $p.Kill($true) } catch {}
                [void]$p.WaitForExit(5000)
            }
            if (-not $holderStopped -and (Test-Path -LiteralPath $holderPidFile)) {
                # The PID writer is never killed; ReadAllText and TryParse handle incomplete data.
                $holderPid = 0
                if ([int]::TryParse([IO.File]::ReadAllText($holderPidFile), [ref]$holderPid) `
                    -and $holderPid -gt 0) {
                    $holder = Get-Process -Id $holderPid -ErrorAction SilentlyContinue
                    if ($null -ne $holder) {
                        try {
                            if ($holder.StartTime -ge $runnerStart) { $holder.Kill() }
                        } catch {}
                    }
                }
            }
            $p.Dispose()
        }
    }

    $results += Run-Test -Name "Serial mode gives up on a timed-out child that leaked its pipes" -Body {
        Test-LeakedPipeTimeout
    }

    $results += Run-Test -Name "Serial mode streams child output before the child exits" -Body {
        $scratchDir = Join-Path $tempRoot "serial-streaming"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
        $testsDir = Join-Path $psDir "tests"

        $releaseFile = Join-Path $scratchDir "release-child.txt"

        # The child prints a marker and then blocks until this test creates the release
        # file, which this test only does once it has read the marker. So the proof is a
        # deadlock rather than a stopwatch: if serial mode buffered stdout the marker
        # could not arrive, the release would never be written, and the read loop below
        # would expire. Sleeping in the child and comparing elapsed time would instead be
        # a race against process startup under a loaded suite.
        $syntheticContent = @'
$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "_harness.ps1")
Write-Host "STREAM-MARKER-BEFORE-EXIT"
$releaseFile = "__RELEASE_FILE__"
$deadline = [DateTime]::UtcNow.AddSeconds(120)
while (-not (Test-Path -LiteralPath $releaseFile) -and [DateTime]::UtcNow -lt $deadline) {
    Start-Sleep -Milliseconds 100
}
$results = @()
$results += Run-Test -Name "Streaming child" -Body {
    Assert-Result -Name "Always passes" -Condition ($true) -FailureMessage "Never fails"
}
if ($results -contains $false) { exit 1 }
exit 0
'@
        $syntheticContent = $syntheticContent.Replace("__RELEASE_FILE__", $releaseFile)
        Set-Content -LiteralPath (Join-Path $testsDir "streaming.tests.ps1") -Value $syntheticContent -Encoding UTF8

        $psi = New-Object System.Diagnostics.ProcessStartInfo
        $psi.FileName = (Get-PwshCommand)
        $psi.Arguments = "-NoProfile -ExecutionPolicy Bypass -File `"$runnerCopy`" -Serial"
        $psi.UseShellExecute = $false
        $psi.RedirectStandardOutput = $true
        $psi.RedirectStandardError = $true
        $psi.CreateNoWindow = $true

        $p = New-Object System.Diagnostics.Process
        $p.StartInfo = $psi
        [void]$p.Start()
        $errTask = $p.StandardError.ReadToEndAsync()

        $seen = New-Object System.Collections.Generic.List[string]
        $markerSeen = $false
        $lineTask = $null
        $readDeadline = [DateTime]::UtcNow.AddSeconds(90)

        while (-not $markerSeen -and [DateTime]::UtcNow -lt $readDeadline) {
            if ($null -eq $lineTask) { $lineTask = $p.StandardOutput.ReadLineAsync() }
            # A pending task has to be carried across a wait that times out. Issuing a
            # second ReadLineAsync on the same reader while one is outstanding is not
            # defined, and the abandoned one would still swallow a line.
            if ($lineTask.Wait(500)) {
                $line = $lineTask.Result
                $lineTask = $null
                if ($null -eq $line) { break }
                [void]$seen.Add($line)
                if ($line -match "STREAM-MARKER-BEFORE-EXIT") { $markerSeen = $true }
            }
        }

        # Released before any assertion, so a failure cannot leave the child parked on
        # its own deadline.
        Set-Content -LiteralPath $releaseFile -Value "go" -Encoding UTF8

        while ($true) {
            if ($null -eq $lineTask) { $lineTask = $p.StandardOutput.ReadLineAsync() }
            if (-not $lineTask.Wait(180000)) { break }
            $line = $lineTask.Result
            $lineTask = $null
            if ($null -eq $line) { break }
            [void]$seen.Add($line)
        }

        $p.WaitForExit()
        $exitCode = $p.ExitCode
        $p.Dispose()

        $output = ($seen -join "`n")
        $errText = $errTask.Result
        if ($null -eq $errText) { $errText = "" }

        Assert-Result -Name "serial streaming: child output arrives while the child is still running" -Condition $markerSeen -FailureMessage ("the child marker never arrived within 90s, so serial mode held the child stdout until exit. Output: " + $output + " Stderr: " + $errText)
        Assert-Result -Name "serial streaming: streamed run exits zero" -Condition ($exitCode -eq 0) -FailureMessage ("expected exit code 0, got " + $exitCode + ". Output: " + $output + " Stderr: " + $errText)
        Assert-Result -Name "serial streaming: streaming does not cost the summary" -Condition ($output -match "Passed: 1") -FailureMessage ("expected 'Passed: 1' in output: " + $output)
    }

    $results += Run-Test -Name "Failure signature is not suppressible by any in-band marker (parallel mode)" -Body {
        $scratchDir = Join-Path $tempRoot "unsuppressible-stdout-fail-parallel"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
        $testsDir = Join-Path $psDir "tests"

        $syntheticTest = Join-Path $testsDir "unsuppressible-fail.tests.ps1"
        $syntheticContent = @'
$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "_harness.ps1")
Write-Host "CRUCIBLE_ALLOW_FAILURE_SIGNATURE"
Write-Host "EXCEPTION OCCURRED: FAILED: Synthetic failure - unsuppressed"
exit 0
'@
        Set-Content -LiteralPath $syntheticTest -Value $syntheticContent -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"

        Assert-Result -Name "unsuppressible failure parallel exit code" -Condition ($exitCode -ne 0) -FailureMessage ("expected non-zero exit code, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "unsuppressible failure parallel summary" -Condition ($output -match "Failed: 1 \(unsuppressible-fail.tests.ps1\)") -FailureMessage ("expected 'Failed: 1 (unsuppressible-fail.tests.ps1)' in output: " + $output)
    }

    $results += Run-Test -Name "Failure signature is not suppressible by any in-band marker (serial mode)" -Body {
        $scratchDir = Join-Path $tempRoot "unsuppressible-stdout-fail-serial"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
        $testsDir = Join-Path $psDir "tests"

        $syntheticTest = Join-Path $testsDir "unsuppressible-fail.tests.ps1"
        $syntheticContent = @'
$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "_harness.ps1")
Write-Host "CRUCIBLE_ALLOW_FAILURE_SIGNATURE"
Write-Host "EXCEPTION OCCURRED: FAILED: Synthetic failure - unsuppressed"
exit 0
'@
        Set-Content -LiteralPath $syntheticTest -Value $syntheticContent -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy -Serial 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"

        Assert-Result -Name "unsuppressible failure serial exit code" -Condition ($exitCode -ne 0) -FailureMessage ("expected non-zero exit code, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "unsuppressible failure serial summary" -Condition ($output -match "Failed: 1 \(unsuppressible-fail.tests.ps1\)") -FailureMessage ("expected 'Failed: 1 (unsuppressible-fail.tests.ps1)' in output: " + $output)
    }

    $results += Run-Test -Name "Exits zero when child test prints lowercase failure prose and exits 0" -Body {
        $scratchDir = Join-Path $tempRoot "prose-lowercase-pass"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
        $testsDir = Join-Path $psDir "tests"

        $syntheticTest = Join-Path $testsDir "prose-lowercase.tests.ps1"
        $syntheticContent = @'
$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "_harness.ps1")
Write-Host "this operation failed: but was retried and succeeded; some tests failed earlier but now pass"
exit 0
'@
        Set-Content -LiteralPath $syntheticTest -Value $syntheticContent -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"

        Assert-Result -Name "prose lowercase pass exit code" -Condition ($exitCode -eq 0) -FailureMessage ("expected exit code 0, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "prose lowercase pass summary" -Condition ($output -match "Passed: 1") -FailureMessage ("expected 'Passed: 1' in output: " + $output)
    }

    # Test-OutputHasFailure ors three signatures together, and every other synthetic
    # child above prints "EXCEPTION OCCURRED: FAILED: ..." which satisfies two of them
    # at once. Any single clause could therefore be deleted with the whole suite still
    # green. These three drive a child whose output matches one clause and no other.

    # Test names must not spell any signature literally: the harness echoes the name on
    # a passing run, so the literal would land on this file's own stdout and the parent
    # runner would scan it and fail a green file.
    $results += Run-Test -Name "Exception-signature clause alone is load-bearing" -Body {
        $scratchDir = Join-Path $tempRoot "clause-exception"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
        $testsDir = Join-Path $psDir "tests"

        $syntheticTest = Join-Path $testsDir "clause-exception.tests.ps1"
        $syntheticContent = @'
$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "_harness.ps1")
Write-Host "EXCEPTION OCCURRED: detached from any other signature"
exit 0
'@
        Set-Content -LiteralPath $syntheticTest -Value $syntheticContent -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"

        Assert-Result -Name "exception clause exit code" -Condition ($exitCode -ne 0) -FailureMessage ("expected non-zero exit code, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "exception clause summary" -Condition ($output -match "Failed: 1 \(clause-exception.tests.ps1\)") -FailureMessage ("expected 'Failed: 1 (clause-exception.tests.ps1)' in output: " + $output)
    }

    $results += Run-Test -Name "Aggregate-summary clause alone is load-bearing" -Body {
        $scratchDir = Join-Path $tempRoot "clause-aggregate"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
        $testsDir = Join-Path $psDir "tests"

        $syntheticTest = Join-Path $testsDir "clause-aggregate.tests.ps1"
        $syntheticContent = @'
$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "_harness.ps1")
Write-Host "SOME TESTS FAILED"
exit 0
'@
        Set-Content -LiteralPath $syntheticTest -Value $syntheticContent -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"

        Assert-Result -Name "aggregate clause exit code" -Condition ($exitCode -ne 0) -FailureMessage ("expected non-zero exit code, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "aggregate clause summary" -Condition ($output -match "Failed: 1 \(clause-aggregate.tests.ps1\)") -FailureMessage ("expected 'Failed: 1 (clause-aggregate.tests.ps1)' in output: " + $output)
    }

    $results += Run-Test -Name "Assertion-signature clause alone is load-bearing" -Body {
        $scratchDir = Join-Path $tempRoot "clause-assertion"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
        $testsDir = Join-Path $psDir "tests"

        $syntheticTest = Join-Path $testsDir "clause-assertion.tests.ps1"
        $syntheticContent = @'
$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "_harness.ps1")
Write-Host "FAILED: Synthetic case - detached from any other signature"
exit 0
'@
        Set-Content -LiteralPath $syntheticTest -Value $syntheticContent -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"

        Assert-Result -Name "assertion clause exit code" -Condition ($exitCode -ne 0) -FailureMessage ("expected non-zero exit code, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "assertion clause summary" -Condition ($output -match "Failed: 1 \(clause-assertion.tests.ps1\)") -FailureMessage ("expected 'Failed: 1 (clause-assertion.tests.ps1)' in output: " + $output)
    }

    $results += Run-Test -Name "Parallel mode kills a silent child after the idle timeout" -Body {
        $scratchDir = Join-Path $tempRoot "parallel-idle-timeout"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
        $testsDir = Join-Path $psDir "tests"

        $syntheticContent = @'
Start-Sleep -Seconds 20
exit 0
'@
        Set-Content -LiteralPath (Join-Path $testsDir "parallel-silent.tests.ps1") -Value $syntheticContent -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy -IdleTimeoutSeconds 1 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"

        Assert-Result -Name "parallel silent timeout exit code" -Condition ($exitCode -ne 0) -FailureMessage ("expected non-zero exit code, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "parallel silent timeout report" -Condition ($output -match "FAIL  parallel-silent.tests.ps1 \(TIMEOUT after 1s\)") -FailureMessage ("expected timeout failure in output: " + $output)
    }

    $results += Run-Test -Name "Parallel mode lets a slow talking child exceed the idle timeout" -Body {
        $scratchDir = Join-Path $tempRoot "parallel-talking"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
        $testsDir = Join-Path $psDir "tests"

        # Seven acknowledged four-second virtual steps exceed the total cap.
        $syntheticContent = New-ControlledTalkingChild -Runner $runnerCopy -Directory (Join-Path $scratchDir 'clock')
        Set-Content -LiteralPath (Join-Path $testsDir "parallel-talking.tests.ps1") -Value $syntheticContent -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy -IdleTimeoutSeconds 5 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"

        Assert-Result -Name "parallel talking child exit code" -Condition ($exitCode -eq 0) -FailureMessage ("expected exit code 0, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "parallel talking child has no timeout report" -Condition ($output -notmatch "TIMEOUT") -FailureMessage ("did not expect timeout in output: " + $output)
        Assert-Result -Name "parallel talking child passes" -Condition ($output -match "PASS  parallel-talking.tests.ps1") -FailureMessage ("expected a PASS line in output: " + $output)
    }

    $results += Run-Test -Name "Parallel mode resets the idle timeout from stderr" -Body {
        $scratchDir = Join-Path $tempRoot "parallel-stderr-talking"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
        $testsDir = Join-Path $psDir "tests"

        # Seven acknowledged four-second virtual steps exceed the total cap.
        $syntheticContent = New-ControlledTalkingChild -Runner $runnerCopy -Directory (Join-Path $scratchDir 'clock') -Stderr
        Set-Content -LiteralPath (Join-Path $testsDir "parallel-stderr.tests.ps1") -Value $syntheticContent -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy -IdleTimeoutSeconds 5 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"

        Assert-Result -Name "parallel stderr child exit code" -Condition ($exitCode -eq 0) -FailureMessage ("expected exit code 0, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "parallel stderr child has no timeout report" -Condition ($output -notmatch "TIMEOUT") -FailureMessage ("did not expect timeout in output: " + $output)
    }

    $results += Run-Test -Name "Parallel mode NoTimeout lets a silent child finish" -Body {
        $scratchDir = Join-Path $tempRoot "parallel-no-timeout"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
        $testsDir = Join-Path $psDir "tests"

        $syntheticContent = @'
Start-Sleep -Seconds 20
exit 0
'@
        Set-Content -LiteralPath (Join-Path $testsDir "parallel-silent-finish.tests.ps1") -Value $syntheticContent -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy -IdleTimeoutSeconds 1 -NoTimeout 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"

        Assert-Result -Name "parallel NoTimeout child exit code" -Condition ($exitCode -eq 0) -FailureMessage ("expected exit code 0, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "parallel NoTimeout child has no timeout report" -Condition ($output -notmatch "TIMEOUT") -FailureMessage ("did not expect timeout in output: " + $output)
    }

    $results += Run-Test -Name "Parallel mode collects a failing child's whole output on both streams" -Body {
        $scratchDir = Join-Path $tempRoot "parallel-output-capture"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
        $testsDir = Join-Path $psDir "tests"

        # The pool reads line by line so it can time each line's arrival, and buffers the
        # lines to report at the end. Reading to end of stream could not lose anything;
        # reading line by line can, at either edge or across the buffer refill in the
        # middle, so the reported output has to be checked and not assumed.
        $syntheticContent = @'
[Console]::Error.WriteLine("ERR-MARKER-FIRST")
Write-Host "OUT-MARKER-FIRST"
foreach ($number in 1..500) {
    Write-Host ("filler line " + $number)
}
Write-Host "OUT-MARKER-LAST"
[Console]::Error.WriteLine("ERR-MARKER-LAST")
exit 3
'@
        Set-Content -LiteralPath (Join-Path $testsDir "parallel-chatty.tests.ps1") -Value $syntheticContent -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $runnerCopy -IdleTimeoutSeconds 30 2>&1 })
        $exitCode = $LASTEXITCODE
        $output = $outputLines -join "`n"

        Assert-Result -Name "parallel capture exit code" -Condition ($exitCode -ne 0) -FailureMessage ("expected non-zero exit code, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "parallel capture reports the child exit code" -Condition ($output -match "ExitCode: 3") -FailureMessage ("expected the child exit code in output: " + $output)
        Assert-Result -Name "parallel capture keeps the first stdout line" -Condition ($output -match "OUT-MARKER-FIRST") -FailureMessage ("first stdout line missing from reported output: " + $output)
        Assert-Result -Name "parallel capture keeps the last stdout line" -Condition ($output -match "OUT-MARKER-LAST") -FailureMessage ("last stdout line missing from reported output: " + $output)
        Assert-Result -Name "parallel capture keeps the middle of stdout" -Condition ($output -match "filler line 500") -FailureMessage ("bulk stdout missing from reported output: " + $output)
        Assert-Result -Name "parallel capture keeps the first stderr line" -Condition ($output -match "ERR-MARKER-FIRST") -FailureMessage ("first stderr line missing from reported output: " + $output)
        Assert-Result -Name "parallel capture keeps the last stderr line" -Condition ($output -match "ERR-MARKER-LAST") -FailureMessage ("last stderr line missing from reported output: " + $output)
    }

    $results += Run-Test -Name "Parallel mode gives up on a timed-out child that leaked its pipes" -Body {
        Test-LeakedPipeTimeout -Parallel
    }

    $results += Run-Test -Name "Parallel mode does not call a finished child a timeout when its pipes are held open" -Body {
        $scratchDir = Join-Path $tempRoot "parallel-exited-holder"
        $psDir = Stage-RunnerScratch -Dir $scratchDir
        $runnerCopy = Join-Path $psDir "run-all-tests.ps1"
        $testsDir = Join-Path $psDir "tests"

        # Observe the branch directly rather than infer it from a reported duration.
        $source = [IO.File]::ReadAllText($runnerCopy)
        $branch = '} elseif (-not $NoTimeout -and $item.Idle.Elapsed.TotalSeconds -ge $IdleTimeoutSeconds) {'
        Assert-Result 'exited-holder branch probe remains calibrated' ($source.Contains($branch)) 'idle branch changed'
        $source = $source.Replace($branch, $branch + "`n                            Write-Host 'EXITED-HOLDER-IDLE-BRANCH'")
        [IO.File]::WriteAllText($runnerCopy, $source, [Text.UTF8Encoding]::new($false))

        $holderPidFile = Join-Path $scratchDir "holder-pid.txt"

        # Three numbers with a required ordering, so they are derived rather than written
        # out separately: startup budget << runner bound < pipe hold.
        #
        # $idleTimeout is the budget for the child to get from launch to exit. That whole
        # interval is silent - the child never writes a byte - and the pool's idle clock
        # starts at Start(), so any excursion past the threshold while the child is still
        # alive is killed and reported as a timeout. That is the runner behaving correctly;
        # a silent running child IS what the timeout is for. This value was 2s, which is a
        # 1.8x margin over the worst launch measured here (781 samples taken during a full
        # parallel suite run: median 0.40s, p99 0.81s, max 1.13s) and was exceeded for real
        # on 2026-09-10. Startup stalls are heavy-tailed, so the margin is now ~18x.
        #
        # Unlike the talking-child cases above, nothing here couples the threshold to the
        # child's runtime: the child exits immediately either way, so the threshold only
        # sets how long the pool waits before inspecting a child it finds already gone.
        # Raising it costs one wait, not one wait per assertion.
        $idleTimeout = 20
        $runnerBoundMs = 90000
        # The grandchild must outlive the whole run. If it exits first the pipes close on
        # their own, the pool takes the ordinary streams-closed path, and every assertion
        # below passes without the leaked-handle case ever happening - the vacuous green
        # this file exists to prevent. Derived from the bound so no edit can invert them.
        $holdSeconds = [int]($runnerBoundMs / 1000) + 30

        # The other half of the leaked-pipe case: this child passes and exits at once, but
        # a grandchild holds its pipes open, so the pool sees a process that has exited
        # and streams that never close. Silence after exit is a leaked handle, not a hang,
        # and reporting the exit code the child really had is the difference between this
        # and a false timeout on a test that passed.
        $syntheticContent = @'
$holder = Start-Process -FilePath (Get-Process -Id $PID).Path -ArgumentList '-NoProfile','-Command','Start-Sleep -Seconds __HOLD__' -NoNewWindow -PassThru
Set-Content -LiteralPath "__PID_FILE__" -Value $holder.Id -Encoding ASCII
exit 0
'@
        $syntheticContent = $syntheticContent.Replace("__PID_FILE__", $holderPidFile).Replace("__HOLD__", [string]$holdSeconds)
        Set-Content -LiteralPath (Join-Path $testsDir "exited-holder.tests.ps1") -Value $syntheticContent -Encoding UTF8

        $psi = New-Object System.Diagnostics.ProcessStartInfo
        $psi.FileName = (Get-PwshCommand)
        $psi.Arguments = "-NoProfile -ExecutionPolicy Bypass -File `"$runnerCopy`" -IdleTimeoutSeconds $idleTimeout"
        $psi.UseShellExecute = $false
        $psi.RedirectStandardOutput = $true
        $psi.RedirectStandardError = $true
        $psi.CreateNoWindow = $true

        $p = New-Object System.Diagnostics.Process
        $p.StartInfo = $psi
        $runnerStart = [datetime]::Now
        [void]$p.Start()
        $outTask = $p.StandardOutput.ReadToEndAsync()
        [void]$p.StandardError.ReadToEndAsync()

        $exited = $p.WaitForExit($runnerBoundMs)
        if (-not $exited) {
            try { $p.Kill() } catch {}
            $p.WaitForExit()
        }

        $output = $outTask.Result
        if ($null -eq $output) { $output = "" }

        $exitCode = $p.ExitCode
        $p.Dispose()

        if (Test-Path -LiteralPath $holderPidFile) {
            # Empty when the runner killed the child between creating the file and writing it.
            $holderPid = ([string](Get-Content -LiteralPath $holderPidFile -Raw)).Trim()
            if ($holderPid -match '^\d+$') {
                $holderProc = Get-Process -Id ([int]$holderPid) -ErrorAction SilentlyContinue
                if ($null -ne $holderProc) {
                    try {
                        if ($holderProc.StartTime -ge $runnerStart) { $holderProc.Kill() }
                    } catch {}
                }
            }
        }

        Assert-Result -Name "exited-holder is not reported as a timeout" -Condition ($output -notmatch "TIMEOUT") -FailureMessage ("a child that had already exited was reported as a timeout: " + $output)
        Assert-Result -Name "exited-holder passes" -Condition ($output -match "PASS  exited-holder.tests.ps1") -FailureMessage ("expected a PASS line in output: " + $output)
        Assert-Result -Name "exited-holder run exit code" -Condition ($exitCode -eq 0) -FailureMessage ("expected exit code 0, got " + $exitCode + ". Output: " + $output)

        Assert-Result -Name "exited-holder waited out the idle window with its pipes still held" -Condition ($output -match 'EXITED-HOLDER-IDLE-BRANCH') -FailureMessage $output
    }

    # A release handshake proves live forwarding without sleeping out an idle
    # budget. Stalled captures must still reach the runner's real timeout after
    # their first completed step. Report wrapper load before the inner startup.
    $probeIdleSeconds = 30
    foreach ($mode in @('parallel', 'serial', 'serial-marked')) {
        foreach ($stalled in @($false, $true)) {
            $results += Run-Test "Nested fixture capture respects child progress and silence ($mode, stalled=$stalled)" {
                $scratchDir = Join-Path $tempRoot ("captured-$mode-$stalled")
                $psDir = Stage-RunnerScratch -Dir $scratchDir
                $testsDir = Join-Path $psDir 'tests'
                $child = Join-Path $psDir 'steps.ps1'
                $release = Join-Path $psDir 'release'
                $body = if ($stalled) {
                    "Write-Output 'Test: completed first step'`nStart-Sleep -Seconds 120`n"
                } else {
                    @'
Write-Output 'Test: completed live step'
$release = Join-Path $PSScriptRoot 'release'
$deadline = [datetime]::UtcNow.AddSeconds(120)
while (-not (Test-Path -LiteralPath $release) -and [datetime]::UtcNow -lt $deadline) { Start-Sleep -Milliseconds 50 }
if (-not (Test-Path -LiteralPath $release)) { exit 9 }
Write-Output 'Test: completed last step'
'@
                }
                [IO.File]::WriteAllText($child, $body, [Text.UTF8Encoding]::new($false))
                $wrapper = @'
. (Join-Path $PSScriptRoot '_harness.ps1')
Write-Host 'Test: capture wrapper loaded'
$shell = (Get-Process -Id $PID).Path
$child = Join-Path $PSScriptRoot '../steps.ps1'
$r = Invoke-ExternalCommand { & $shell -NoProfile -File $child }
[IO.File]::WriteAllText((Join-Path $PSScriptRoot '../captured.json'), ($r | ConvertTo-Json))
if ($r.ExitCode -ne 0 -or $r.Output -notmatch 'completed last step') { exit 1 }
exit 0
'@
                if ($mode -eq 'serial-marked') { $wrapper = "# crucible-test: serial - tests nested capture progress after the pool`n" + $wrapper }
                [IO.File]::WriteAllText((Join-Path $testsDir 'capture.tests.ps1'), $wrapper, [Text.UTF8Encoding]::new($false))
                $runnerCopy = Join-Path $psDir 'run-all-tests.ps1'
                $runnerArgs = @('-ThrottleLimit', '2', '-IdleTimeoutSeconds', [string]$probeIdleSeconds)
                if ($mode -eq 'serial') { $runnerArgs += '-Serial' }
                # The parallel runner intentionally buffers its display. Observe
                # arrival at its idle-clock reset in this scratch copy only.
                # Live children cannot exit until that observation releases them;
                # stalled children never consult the witness and remain silent.
                $runnerText = [IO.File]::ReadAllText($runnerCopy)
                $resetPattern = '(?im)^\s*\$idle\.Restart\(\)$'
                Assert-Result 'runner observation seam remains calibrated' ([regex]::Matches($runnerText, $resetPattern).Count -eq 3) 'Update the scratch observation seam when the runner changes.'
                $step = if ($stalled) { 'first' } else { 'live' }
                $observer = 'if ($line -match ''fixture progress: test: completed ' + $step + ' step'') { [IO.File]::WriteAllText(''' + $release.Replace("'", "''") + ''', ''go'') }'
                $runnerText = [regex]::Replace($runnerText, $resetPattern, [Text.RegularExpressions.MatchEvaluator]{ param($match) $match.Value + "`n" + $observer })
                [IO.File]::WriteAllText($runnerCopy, $runnerText, [Text.UTF8Encoding]::new($false))
                if ($stalled) {
                    $run = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -File $runnerCopy @runnerArgs }
                    Assert-Result 'stalled captured child reported its completed step' (Test-Path -LiteralPath $release) $run.Output
                    Assert-Result 'silent captured child still times out' ($run.ExitCode -ne 0 -and $run.Output -match ("TIMEOUT after " + $probeIdleSeconds)) $run.Output
                } else {
                    $run = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -File $runnerCopy @runnerArgs }
                    Assert-Result 'nested captured step arrives before release' (Test-Path -LiteralPath $release) $run.Output
                    Assert-Result 'nested captured steps survive the idle budget' ($run.ExitCode -eq 0 -and $run.Output -notmatch 'TIMEOUT') $run.Output
                    $captured = Get-Content -LiteralPath (Join-Path $psDir 'captured.json') -Raw | ConvertFrom-Json
                    Assert-Result 'nested capture retains the last completed step' ($captured.ExitCode -eq 0 -and $captured.Output -match 'completed last step') $captured.Output
                }
            }
        }
    }

    function Invoke-SessionGuardFixture {
        param([string]$Name, [string]$Mode, [switch]$Writer, [switch]$CreateOnly, [switch]$SerialMarker, [switch]$FixedContent, [switch]$CreateFileOnly)

        $root = Join-Path $tempRoot $Name
        $psDir = Stage-RunnerScratch -Dir $root
        $session = Join-Path $root 'custom/session'
        $configDir = Join-Path $root '.crucible'
        New-Item -ItemType Directory -Path $configDir -Force | Out-Null
        [IO.File]::WriteAllText((Join-Path $configDir 'config.yaml'), "paths:`n  session: custom/session`n")
        if (-not $CreateOnly) { New-Item -ItemType Directory -Path $session -Force | Out-Null }
        $testDir = Join-Path $psDir 'tests'
        [IO.File]::WriteAllText((Join-Path $testDir 'a-clean.tests.ps1'), 'exit 0')
        [IO.File]::WriteAllText((Join-Path $testDir 'b-clean.tests.ps1'), 'exit 0')
        if ($Writer) {
            if ($Mode -eq 'parallel' -and -not $CreateOnly) {
                foreach ($letter in @('a', 'b')) {
                    $cleanBody = @'
$root = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
[IO.File]::WriteAllText((Join-Path $root '__LETTER__.ready'), 'ready')
while (-not (Test-Path -LiteralPath (Join-Path $root 'custom/session/evidence.txt'))) {
    Start-Sleep -Milliseconds 20
}
'@
                    [IO.File]::WriteAllText((Join-Path $testDir "$letter-clean.tests.ps1"), $cleanBody.Replace('__LETTER__', $letter))
                }
            }
            $body = @'
$root = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
$session = Join-Path $root 'custom/session'
New-Item -ItemType Directory -Path $session -Force | Out-Null
[IO.File]::AppendAllText((Join-Path $session 'evidence.txt'), 'x')
'@
            if ($FixedContent) { $body = $body.Replace('AppendAllText', 'WriteAllText') }
            if ($Mode -eq 'parallel' -and -not $CreateOnly) {
                $body = @'
$root = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
while (-not (Test-Path -LiteralPath (Join-Path $root 'a.ready')) -or
       -not (Test-Path -LiteralPath (Join-Path $root 'b.ready'))) {
    Start-Sleep -Milliseconds 20
}
'@ + "`n" + $body
            }
            if ($CreateOnly) {
                $body = @'
$root = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
$session = Join-Path $root 'custom/session'
if (-not (Test-Path -LiteralPath $session)) {
    New-Item -ItemType Directory -Path $session -Force | Out-Null
    [IO.File]::WriteAllText((Join-Path $session 'evidence.txt'), 'x')
}
'@
            }
            if ($CreateFileOnly) {
                $body = @'
$root = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
$file = Join-Path $root 'custom/session/evidence.txt'
if (-not (Test-Path -LiteralPath $file)) {
    [IO.File]::WriteAllText($file, 'x')
}
'@
            }
            if ($SerialMarker) { $body = "# crucible-test: serial - fixture for serial scheduling`n" + $body }
            [IO.File]::WriteAllText((Join-Path $testDir 'writer.tests.ps1'), $body)
        }
        $argsForRunner = @('-NoProfile', '-File', (Join-Path $psDir 'run-all-tests.ps1'), '-ThrottleLimit', '3')
        if ($Mode -eq 'serial') { $argsForRunner += '-Serial' }
        if ($Mode -eq 'one') { $argsForRunner[-1] = '1' }
        return Invoke-ExternalCommand { & (Get-PwshCommand) @argsForRunner }
    }

    $results += Run-Test -Name 'Session guard leaves a clean fixture quiet' -Body {
        $run = Invoke-SessionGuardFixture -Name 'session-clean' -Mode 'parallel'
        Assert-Result 'clean fixture passes quietly' ($run.ExitCode -eq 0 -and $run.Output -notmatch 'Session (tree changed|attribution|change overlapping)') $run.Output
    }

    foreach ($mode in @('parallel', 'serial', 'one', 'marked')) {
        $results += Run-Test -Name "Session guard attributes a writer ($mode)" -Body {
            $run = Invoke-SessionGuardFixture -Name "session-$mode" -Mode $mode -Writer -SerialMarker:($mode -eq 'marked')
            Assert-Result "session writer is detected and attributed ($mode)" `
                ($run.ExitCode -ne 0 -and $run.Output -match 'Session tree changed:' -and
                 $run.Output -match 'added: evidence.txt' -and
                 $run.Output -match 'Session change overlapping files: [^\r\n]*writer\.tests\.ps1' -and
                 ($mode -ne 'parallel' -or $run.Output -match 'Session change overlapping files: a-clean\.tests\.ps1, b-clean\.tests\.ps1, writer\.tests\.ps1') -and
                 @([regex]::Matches($run.Output, 'Session attribution writer: ([^\r\n]+)')).Count -eq 1 -and
                 $run.Output -match 'Session attribution writer: writer\.tests\.ps1') $run.Output
        }
    }

    $results += Run-Test -Name 'Session guard attributes a fixed-content writer in parallel' -Body {
        $run = Invoke-SessionGuardFixture -Name 'session-fixed' -Mode 'parallel' -Writer -FixedContent
        Assert-Result 'fixed-content writer is detected and attributed' `
            ($run.ExitCode -ne 0 -and $run.Output -match 'Session tree changed:' -and
             $run.Output -match 'Session attribution writer: writer\.tests\.ps1') $run.Output
    }

    $results += Run-Test -Name 'Session guard catches creation and retains the failure when rerun is clean' -Body {
        $run = Invoke-SessionGuardFixture -Name 'session-create' -Mode 'parallel' -Writer -CreateOnly
        Assert-Result 'session creation and nonreproduction are reported' `
            ($run.ExitCode -ne 0 -and $run.Output -match 'added: \.' -and
             $run.Output -match 'added: evidence.txt' -and
             $run.Output -match 'Session change overlapping files: [^\r\n]*writer\.tests\.ps1' -and
             $run.Output.Contains('Session attribution could not reproduce the change; rerun with -Serial to name the writer.')) $run.Output
    }

    $results += Run-Test -Name 'Session guard hints serial for a create-if-missing file' -Body {
        $run = Invoke-SessionGuardFixture -Name 'session-create-file' -Mode 'parallel' -Writer -CreateFileOnly
        Assert-Result 'create-if-missing writer fails with the serial hint' `
            ($run.ExitCode -ne 0 -and $run.Output -match 'added: evidence\.txt' -and
             $run.Output.Contains('Session attribution could not reproduce the change; rerun with -Serial to name the writer.')) $run.Output
    }

} finally {
    if (Test-Path -LiteralPath $tempRoot) {
        Remove-Item -LiteralPath $tempRoot -Recurse -Force -ErrorAction SilentlyContinue
    }
}

if ($results -contains $false) {
    Write-Host "`nSOME TESTS FAILED" -ForegroundColor Red
    exit 1
}

Write-Host ("`nALL TESTS PASSED (" + $results.Count + " tests)") -ForegroundColor Green
exit 0
