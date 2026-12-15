# IdleTimeoutSeconds measures silence, not total runtime: a test that is still printing
# is not hung however long it takes. 300s is about 5x the worst gap between consecutive
# output lines measured across the suite's longest files (60.6s, in
# adopter-update-materialization.tests.ps1). NoTimeout is the debugging escape hatch.
# Both are parameters rather than environment variables because every child this runner
# spawns inherits the environment and would inherit the setting with it.
#
# One threshold governs both modes. A wall-clock cap cannot: it has to be set against the
# slowest legitimate file under the worst contention the pool can produce, so it is always
# either too tight for a slow test or too loose to catch a hang promptly. Silence does not
# scale with contention, so an idle cap needs no per-file exemptions.
param(
    [switch]$Serial,
    [int]$ThrottleLimit = 0,
    [switch]$Force,
    [int]$IdleTimeoutSeconds = 300,
    [switch]$NoTimeout,
    [switch]$Changed,
    [string]$Base = 'HEAD',
    [string]$Shard,
    [string]$ShardCount,
    [switch]$List
)

if ($PSBoundParameters.ContainsKey('Base')) { $Changed = $true }
$suiteClock = [System.Diagnostics.Stopwatch]::StartNew()
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
if ($null -ne [Environment]::GetEnvironmentVariable('CRUCIBLE_TEST_CASES')) {
    throw 'CRUCIBLE_TEST_CASES is only permitted for nested test files; unset it before running the test runner.'
}

$shardOption = if ($PSBoundParameters.ContainsKey('Shard')) { $Shard } else { $env:CRUCIBLE_TEST_SHARD }
$countOption = if ($PSBoundParameters.ContainsKey('ShardCount')) { $ShardCount } else { $env:CRUCIBLE_TEST_SHARD_COUNT }
$shardNumber = 0
$numberOfShards = 0
if ($null -ne $shardOption -or $null -ne $countOption) {
    if ($Changed) { throw 'Sharding cannot be combined with -Changed or -Base.' }
    if ($null -eq $shardOption -or $null -eq $countOption) {
        throw '-Shard and -ShardCount must be supplied together (or set CRUCIBLE_TEST_SHARD and CRUCIBLE_TEST_SHARD_COUNT).'
    }
    if (-not [int]::TryParse($countOption, [ref]$numberOfShards) -or $numberOfShards -lt 1) {
        throw '-ShardCount must be a positive integer.'
    }
    if (-not [int]::TryParse($shardOption, [ref]$shardNumber) -or $shardNumber -lt 1 -or $shardNumber -gt $numberOfShards) {
        throw "Shard '$shardOption' must be an integer between 1 and -ShardCount ($numberOfShards)."
    }
}

# The outer finally covers preflight exits as well as child failures, so a partial
# run always leaves its full-suite reminder as the last line. TODO item 201.
try {
if (-not $List) {
    $env:CRUCIBLE_SKIP_PROVENANCE = 'true'
    # Avoid shared pwsh startup-profile crashes in child processes (item 431).
    if ([string]::IsNullOrEmpty([Environment]::GetEnvironmentVariable('DOTNET_MultiCoreJitMinNumCpus'))) {
        $env:DOTNET_MultiCoreJitMinNumCpus = '1024'
    }
}

# Remove-Item reports most refusals inside a recursive delete (a file another process holds
# open, an entry it may not delete) as non-terminating errors, which SilentlyContinue
# discards: the root stays and nothing says so. Returns why a run root survived, or $null
# when it is gone. A terminating error still reaches the caller. Defined first so the outer
# finally can use it on every exit path. Item 393.
function Remove-TestRunRootDirectory {
    param([Parameter(Mandatory = $true)][string]$Path)

    $removalErrors = @()
    Remove-Item -LiteralPath $Path -Recurse -Force -ErrorAction SilentlyContinue -ErrorVariable removalErrors
    if (-not (Test-Path -LiteralPath $Path)) { return $null }
    $reasons = @($removalErrors | ForEach-Object { $_.Exception.Message } | Select-Object -Unique)
    if ($reasons.Count -eq 0) { return 'Remove-Item reported no error' }
    if ($reasons.Count -gt 3) { $reasons = @($reasons[0..2]) + ('and ' + ($reasons.Count - 3) + ' more') }
    return ($reasons -join '; ')
}

function Write-OwnTestRunRootSurvival {
    param([Parameter(Mandatory = $true)][string]$Path, [Parameter(Mandatory = $true)][string]$Reason)

    Write-Host ("Warning: this run's test run root survived cleanup: '" + $Path + "': " + $Reason +
        ". The next run collects it once this process has exited.") -ForegroundColor Yellow
}

$harness = Join-Path $PSScriptRoot 'tests/_harness.ps1'
# Unsharded execution reports harness failures before discovery. The Changed
# selector also uses the harness's isolated git config for its diff probes.
if ($Changed -or (-not $List -and $numberOfShards -eq 0)) { . $harness }

$testsDir = Join-Path $PSScriptRoot 'tests'
if ($Changed) {
    # Full-suite runs do not need selection or its git diff probes. Item 201.
    . (Join-Path $PSScriptRoot 'lib/test-selection.ps1')
    $selectionRoot = Split-Path -Parent $PSScriptRoot
    $selected = @(Get-AffectedTestFiles -Root $selectionRoot -Base $Base)
    if (-not $List) {
        foreach ($entry in $selected) {
            Write-Host ("SELECT " + $entry.File.Name + " - " + ($entry.Reasons -join '; ')) -ForegroundColor Cyan
        }
    }
    $testFiles = @($selected | ForEach-Object { $_.File })
    if ($testFiles.Count -eq 0) {
        if ($List) { exit 0 }
        $changedPaths = @(Get-TestSelectionChangedPaths -Root $selectionRoot -Base $Base)
        $description = if ($changedPaths.Count -gt 0) { $changedPaths -join ', ' } else { '(none)' }
        Write-Host "No affected test files selected. Changed files: $description"
        exit 0
    }
} else {
    $testFiles = @(Get-ChildItem -LiteralPath $testsDir -Filter '*.tests.ps1' -File | Sort-Object Name)
}

if ($testFiles.Count -eq 0) {
    Write-Host "No test files discovered under $testsDir" -ForegroundColor Red
    exit 1
}

# Timing-sensitive tests may miss deadlines when sharing the worker pool. Declare
#   # crucible-test: serial - <why it cannot share the pool>
# in the first 20 lines to run alone after the pool. Invalid markers or missing
# reasons fail before execution so typos cannot silently restore pooling and the
# marker cannot become a parking place for flaky tests. Item 154.
$serialReasons = @{}
$markerErrors = @()
foreach ($f in $testFiles) {
    foreach ($line in @(Get-Content -LiteralPath $f.FullName -TotalCount 20 -Encoding UTF8)) {
        if ($line -notmatch '^\s*#\s*crucible-test:\s*(.*)$') { continue }
        $value = $Matches[1].Trim()
        if ($value -match '^serial\b\s*[-:]?\s*(.*)$') {
            $reason = $Matches[1].Trim()
            if ($reason) {
                $serialReasons[$f.Name] = $reason
            } else {
                $markerErrors += ($f.Name + ": the serial marker gives no reason. Write '# crucible-test: serial - <why this file cannot share the pool>'.")
            }
        } else {
            $markerErrors += ($f.Name + ": unknown crucible-test marker '" + $value + "'. The only marker is 'serial - <reason>'.")
        }
        break
    }
}
if ($markerErrors.Count -gt 0) {
    foreach ($err in $markerErrors) { Write-Host $err -ForegroundColor Red }
    exit 1
}

# Measured Windows seconds from the 2026-12-10 run (176 files, 8 jobs).
# Regenerate: pwsh -File scripts/update-test-weights.ps1 -LogPath <runner-log>
# BEGIN GENERATED TEST WEIGHTS
$weights = @{
    'adopter-bootstrap.tests.ps1' = 65
    'adopter-install-materialization.tests.ps1' = 31
    'adopter-pipeline-e2e.tests.ps1' = 784
    'adopter-smoke.tests.ps1' = 49
    'adopter-update-materialization.tests.ps1' = 103
    'analyze-evals.tests.ps1' = 52
    'archive-task.tests.ps1' = 43
    'ascii-safe-text.tests.ps1' = 5
    'backlog-io.tests.ps1' = 19
    'backlog-lock.tests.ps1' = 22
    'blocked.tests.ps1' = 28
    'budget-overrun-circuit-breaker.tests.ps1' = 49
    'changed-path-consumers.tests.ps1' = 3
    'check-ascii.tests.ps1' = 40
    'check-assertion-deletion.tests.ps1' = 190
    'check-culture-sensitive-time.tests.ps1' = 11
    'check-file-affinity.tests.ps1' = 16
    'check-generated-docs.tests.ps1' = 138
    'check-linux-leg.tests.ps1' = 103
    'check-merge-conflicts.tests.ps1' = 216
    'check-mojibake.tests.ps1' = 47
    'check-prompt-version.tests.ps1' = 57
    'ci-docs-only.tests.ps1' = 6
    'clear-session-state.tests.ps1' = 9
    'codex-launch-outcome.tests.ps1' = 5
    'command-path-boundaries.tests.ps1' = 2
    'command-values.tests.ps1' = 3
    'commit-by-default-parity.tests.ps1' = 15
    'concurrent-worktrees.tests.ps1' = 74
    'config-helpers.tests.ps1' = 78
    'config-project-root.tests.ps1' = 3
    'config-reference-codex-models.tests.ps1' = 2
    'configured-runtime-paths.tests.ps1' = 63
    'crucible-command.tests.ps1' = 96
    'crucible-context.tests.ps1' = 15
    'crucible-doctor.tests.ps1' = 188
    'crucible-gates-affinity.tests.ps1' = 89
    'crucible-gates-breakers.tests.ps1' = 196
    'crucible-gates-budget-tier.tests.ps1' = 483
    'crucible-gates-completion.tests.ps1' = 104
    'crucible-gates-decision.tests.ps1' = 240
    'crucible-gates-handoff.tests.ps1' = 97
    'crucible-gates-human.tests.ps1' = 1269
    'crucible-gates-integrity.tests.ps1' = 70
    'crucible-gates-merge-rebase.tests.ps1' = 61
    'crucible-gates-reject-abandon.tests.ps1' = 279
    'crucible-gates-routing.tests.ps1' = 79
    'crucible-gates-wedge-report.tests.ps1' = 5
    'crucible-health.tests.ps1' = 26
    'crucible-lint-authoring.tests.ps1' = 49
    'crucible-refusals.tests.ps1' = 494
    'crucible-status.tests.ps1' = 24
    'crucible-usage.tests.ps1' = 6
    'crucible.tests.ps1' = 412
    'culture-timestamps.tests.ps1' = 40
    'deployment-approval-contract.tests.ps1' = 44
    'deployment-finalization-contract.tests.ps1' = 7
    'deprecated-entrypoint-references.tests.ps1' = 6
    'documented-commands.tests.ps1' = 25
    'documented-paths-ship.tests.ps1' = 28
    'entry-closure.tests.ps1' = 3
    'event-log.tests.ps1' = 8
    'examples-mirror-sync.tests.ps1' = 75
    'fabricated-test-result-circuit-breaker.tests.ps1' = 69
    'factory-shim.tests.ps1' = 67
    'file-lock.tests.ps1' = 12
    'filesystem-qualification.tests.ps1' = 2
    'fixture-capture-guard.tests.ps1' = 35
    'fixture-root-conformance.tests.ps1' = 12
    'format-owners-review.tests.ps1' = 8
    'format-owners.tests.ps1' = 179
    'framework-gitignore.tests.ps1' = 13
    'framework-worktree-hygiene.tests.ps1' = 21
    'gate-reason-rule.tests.ps1' = 9
    'git-discard-guard.tests.ps1' = 8
    'git-discard-safety.tests.ps1' = 136
    'git-test-isolation.tests.ps1' = 18
    'gitignore-conformance.tests.ps1' = 26
    'grooming-boundary.tests.ps1' = 2
    'grooming-closure.tests.ps1' = 11
    'grooming-stub-deviation.tests.ps1' = 2
    'grooming-task-reason.tests.ps1' = 34
    'handoff-root-relative.tests.ps1' = 33
    'handoff.tests.ps1' = 20
    'harness-crash-detection.tests.ps1' = 3
    'harness-progress.tests.ps1' = 13
    'harness-skip-summary.tests.ps1' = 18
    'hook-bypass-circuit-breaker.tests.ps1' = 14
    'human-gate-rework.tests.ps1' = 97
    'implementation-hooks.tests.ps1' = 133
    'implementation-instruction-contract.tests.ps1' = 15
    'init-project-config-version.tests.ps1' = 181
    'init-project-core.tests.ps1' = 107
    'init-project-instructions.tests.ps1' = 84
    'init-rerun-task-md.tests.ps1' = 76
    'injection-detector.tests.ps1' = 3
    'install-hooks.tests.ps1' = 28
    'install-manifest.tests.ps1' = 87
    'installed-bundle-safety.tests.ps1' = 891
    'item284-review.tests.ps1' = 61
    'launch-codex-specialist.tests.ps1' = 353
    'library-resource-safety.tests.ps1' = 3
    'line-ending-conformance.tests.ps1' = 23
    'local-helper-presence.tests.ps1' = 102
    'manifest-path-boundaries.tests.ps1' = 31
    'missing-directory-boundaries.tests.ps1' = 17
    'model-selection.tests.ps1' = 6
    'native-alias-sweep.tests.ps1' = 255
    'native-stderr-idiom.tests.ps1' = 15
    'new-handoff-entrypoint.tests.ps1' = 48
    'new-handoff.tests.ps1' = 294
    'no-code-closure.tests.ps1' = 64
    'operator-merge-verification.tests.ps1' = 358
    'orchestrator-advance.tests.ps1' = 3
    'path-owners-review.tests.ps1' = 11
    'path-owners-sites.tests.ps1' = 7
    'phase-prompt-handoff-example.tests.ps1' = 3
    'pipeline-dag.tests.ps1' = 3
    'platform-invoke-git.tests.ps1' = 3
    'platform.tests.ps1' = 9
    'pre-push-hook.tests.ps1' = 46
    'printed-commands.tests.ps1' = 66
    'process-path-boundaries.tests.ps1' = 38
    'profile-tests.tests.ps1' = 7
    'project-hook-chaining.tests.ps1' = 101
    'project-native-roots.tests.ps1' = 265
    'project-root.tests.ps1' = 26
    'provenance-manifest.tests.ps1' = 22
    'provider-path-boundaries.tests.ps1' = 9
    'rebaseline-handoff.tests.ps1' = 86
    'record-research-gate.tests.ps1' = 45
    'regex-hygiene.tests.ps1' = 2
    'repo-scan.tests.ps1' = 13
    'research-findings.tests.ps1' = 60
    'research-root-relative.tests.ps1' = 54
    'retire-check-not-run.tests.ps1' = 68
    'review-criteria-evidence.tests.ps1' = 2
    'reviewer-repair-pass-routing.tests.ps1' = 5
    'run-all-tests-runner.tests.ps1' = 522
    'run-all-tests-serial-marker.tests.ps1' = 25
    'run-all-tests-shards.tests.ps1' = 26
    'run-all-tests-stdin.tests.ps1' = 17
    'run-all-tests-worktree-cleanup.tests.ps1' = 467
    'run-isolated-checks.tests.ps1' = 358
    'run-lock.tests.ps1' = 22
    'runaway-loop-circuit-breaker.tests.ps1' = 14
    'runtime-root-relative.tests.ps1' = 5
    'scope-violation-circuit-breaker.tests.ps1' = 70
    'script-diagnostics.tests.ps1' = 81
    'script-invocations.tests.ps1' = 18
    'session-output.tests.ps1' = 64
    'shared-adopter-fixture.tests.ps1' = 14
    'shipped-tests-crucible-lint.tests.ps1' = 129
    'shipped-tests-framework-layout.tests.ps1' = 346
    'spec-lookup.tests.ps1' = 37
    'staged-gate-scans.tests.ps1' = 37
    'status-drift.tests.ps1' = 33
    'sticky-target.tests.ps1' = 5
    'sync-claude-agents.tests.ps1' = 48
    'task-checklist.tests.ps1' = 4
    'task-rewind.tests.ps1' = 28
    'temp-path-portability.tests.ps1' = 4
    'test-command-advice.tests.ps1' = 31
    'test-selection.tests.ps1' = 87
    'update-bundle-core.tests.ps1' = 408
    'update-bundle-custom-regions.tests.ps1' = 30
    'update-bundle-rename-prune.tests.ps1' = 116
    'update-bundle-scope-snapshot.tests.ps1' = 94
    'update-classification.tests.ps1' = 2
    'update-session-state-lock.tests.ps1' = 50
    'validate-backlog.tests.ps1' = 164
    'validate-config.tests.ps1' = 180
    'validate-dev-log.tests.ps1' = 5
    'validate-handoff-rebase-rework.tests.ps1' = 10
    'validate-handoff-reviewer-checks.tests.ps1' = 17
    'validate-handoff-schema.tests.ps1' = 63
    'watch-adopter-ci.tests.ps1' = 134
    'worktree.tests.ps1' = 35
}
# END GENERATED TEST WEIGHTS

if ($numberOfShards -gt 1) {
    # Place each file in the least-loaded shard, with ordinal names and then
    # shard number breaking ties. Serial work occupies the whole job, so charge
    # it for all four Windows CI worker slots even on other hosts.
    $byName = [Collections.Generic.SortedDictionary[string, IO.FileInfo]]::new([StringComparer]::Ordinal)
    foreach ($file in $testFiles) { $byName.Add($file.Name, $file) }
    $weighted = foreach ($file in $byName.Values) {
        $cost = $weights[$file.Name] ?? 30
        if ($serialReasons.ContainsKey($file.Name)) { $cost *= 4 }
        [PSCustomObject]@{ File = $file; Cost = $cost }
    }
    $loads = [long[]]::new([Math]::Min($numberOfShards, $testFiles.Count))
    $testFiles = @(foreach ($entry in ($weighted | Sort-Object Cost -Descending -Stable)) {
        $lightest = 0
        for ($i = 1; $i -lt $loads.Length; $i++) {
            if ($loads[$i] -lt $loads[$lightest]) { $lightest = $i }
        }
        $loads[$lightest] += $entry.Cost
        if ($lightest + 1 -eq $shardNumber) { $entry.File }
    })
}

if ($List) {
    $testFiles | ForEach-Object { $_.Name }
    exit 0
}
if ($numberOfShards -gt 0) {
    Write-Host "Shard ${shardNumber}/${numberOfShards}: selected $($testFiles.Count) test files." -ForegroundColor Cyan
    if ($testFiles.Count -eq 0) { exit 0 }
    . $harness
}

# Determine throttle limit if not provided
if ($ThrottleLimit -le 0) {
    if ($env:CRUCIBLE_TEST_JOBS -match '^\d+$') {
        $ThrottleLimit = [int]$env:CRUCIBLE_TEST_JOBS
    } else {
        $ThrottleLimit = [Environment]::ProcessorCount
    }
}

# Clamp ThrottleLimit to a sane range [1, 8]
if ($ThrottleLimit -gt 8) {
    $ThrottleLimit = 8
}
if ($ThrottleLimit -lt 1) {
    $ThrottleLimit = 1
}

$exitCode = 0
$runLock = $null

# Two concurrent runs of this script against the same checkout destroy each other's
# work: both build fixtures under one run root and the first to finish deletes it.
#
# The lock is taken after the no-test-files check so that path cannot exit holding
# it. The run root itself is created by _harness.ps1 above, before the lock exists;
# that is harmless because the root is named for this process and no other run will
# touch it.
#
# -Force is a command-line switch rather than an environment variable because every
# child this runner spawns inherits the environment and would inherit the bypass
# with it, disabling the guard everywhere at once.
if (-not $Force) {
    . (Join-Path $PSScriptRoot "lib/run-lock.ps1")
    $runLock = Enter-RunLock -ScopeRoot $PSScriptRoot
    if (-not $runLock.Acquired) {
        Write-Host "Another test run already holds the lock for this checkout." -ForegroundColor Red
        if ($null -ne $runLock.Holder) {
            Write-Host "  Held by PID $($runLock.Holder.ProcessId), started $($runLock.Holder.Started)" -ForegroundColor Red
        }
        Write-Host "  Lock file: $($runLock.LockPath)" -ForegroundColor Red
        Write-Host "  Wait for it to finish, or re-run with -Force if you are certain it is gone." -ForegroundColor Yellow
        exit 1
    }
}

try {
    . (Join-Path $PSScriptRoot "tests/_fixtures.ps1")

    # Collect run roots abandoned by runs that were killed, and by test files invoked
    # on their own. Both leave a root no finally will ever reach.
    #
    # This replaces an age-plus-ownership sweep over crucible-shared-adopter-*. The age
    # half is gone: a dead owner is proof of abandonment on its own, and the threshold
    # only ever delayed the collection it could not justify. Skipping the live root
    # this process is using falls out of the same check, since this process is alive.
    #
    # The whole DirectoryInfo is passed, not the name: a root whose pid has since been
    # reused by a later process is abandoned too, and only the creation time can tell that
    # apart from a second checkout's live run. Two such roots sat here for three days.
    #
    # Two runners can collect the same abandoned root at once. The one that reaches an
    # entry the other already deleted gets a terminating error from Remove-Item despite
    # SilentlyContinue, measured as Win32Exception native error 2 while the root itself
    # still existed. That is the deletion happening elsewhere, as is any failure on a root
    # that is gone afterwards. Any other failure is a real refusal and stops the run,
    # naming the root. Item 347.
    #
    # A non-terminating refusal leaves the root in place without stopping anything. That is a
    # warning, not a failure: the residue belongs to another run, is usually transient (a
    # scanner, an indexer, an exiting process), and the next collector retries. Each surviving
    # root is named with its reason when it happens and again in the run summary. Item 393.
    function Test-RemovalTargetVanished {
        param([System.Exception]$Exception)

        $e = $Exception
        if ($e -is [System.IO.FileNotFoundException] -or $e -is [System.IO.DirectoryNotFoundException] -or
            $e -is [System.Management.Automation.ItemNotFoundException]) { return $true }
        return ($e -is [System.ComponentModel.Win32Exception] -and $e.NativeErrorCode -in @(2, 3))
    }

    . (Join-Path $PSScriptRoot "lib/config-helpers.ps1")
    $tempPath = [System.IO.Path]::GetTempPath()
    function Normalize-TestLogDirectory([string]$Path) {
        $full = [IO.Path]::GetFullPath((Resolve-FilesystemPath -Path $Path))
        $root = [IO.Path]::GetPathRoot($full)
        if ($full.Length -gt $root.Length) {
            $full = $full.TrimEnd([IO.Path]::DirectorySeparatorChar, [IO.Path]::AltDirectorySeparatorChar)
        }
        return $full
    }
    $runRoot = Normalize-TestLogDirectory (Get-TestRunRoot)
    $logDirectory = if ($CRUCIBLE_TEST_ROOT_CREATED) {
        Normalize-TestLogDirectory $tempPath
    } else { $runRoot }
    $comparison = if ($IsWindows) { [StringComparison]::OrdinalIgnoreCase } else {
        [StringComparison]::Ordinal
    }
    if ($CRUCIBLE_TEST_ROOT_CREATED -and ($logDirectory.Equals($runRoot, $comparison) -or
        $logDirectory.StartsWith($runRoot + [IO.Path]::DirectorySeparatorChar, $comparison))) {
        $logDirectory = [IO.Path]::GetDirectoryName($runRoot)
    }
    $failureLog = Join-Path $logDirectory ('crucible-test-failures-' +
        [guid]::NewGuid().ToString('N') + '.log')
    function Save-TestFailure {
        param([string]$Name, [string]$Status, [string]$CleanupError, [string]$Output, [string]$ErrorText)

        $entry = "Failure in: $Name`n$Status`n"
        if ($CleanupError) { $entry += "Cleanup failed for ${Name}: $CleanupError`n" }
        $entry += "--- Standard Output ---`n$Output`n--- Standard Error ---`n$ErrorText`n"
        try {
            [IO.File]::AppendAllText((Resolve-FilesystemPath -Path $failureLog), $entry,
                [Text.UTF8Encoding]::new($false))
        } catch {
            Write-Host "Warning: Could not write failure log ${failureLog}: $_" -ForegroundColor Yellow
        }
    }
    $abandonedRoots = @(Get-ChildItem -Path $tempPath -Filter "crucible-test-run-*" -Directory -ErrorAction SilentlyContinue |
        Where-Object { Test-TestRunRootOrphaned -Directory $_ })
    $survivingRunRoots = @()
    foreach ($abandoned in $abandonedRoots) {
        try {
            $survivalReason = Remove-TestRunRootDirectory -Path $abandoned.FullName
        } catch {
            if ((Test-RemovalTargetVanished -Exception $_.Exception) -or -not (Test-Path -LiteralPath $abandoned.FullName)) { continue }
            throw ("Could not remove abandoned test run root '" + $abandoned.FullName + "': " + $_.Exception.Message)
        }
        if ($null -ne $survivalReason) {
            $survivingRunRoots += ("'" + $abandoned.FullName + "': " + $survivalReason)
            Write-Host ("Warning: abandoned test run root survived collection: '" + $abandoned.FullName + "': " + $survivalReason) -ForegroundColor Yellow
        }
    }

    function Write-SurvivingRunRootSummary {
        if ($survivingRunRoots.Count -eq 0) { return }
        Write-Host "Surviving abandoned run roots: $($survivingRunRoots.Count) (warning; the next run retries)" -ForegroundColor Yellow
        foreach ($survivor in $survivingRunRoots) {
            Write-Host ("  - " + $survivor) -ForegroundColor Yellow
        }
    }

    # Pre-stage the shared adopter fixture once before running worker tests. Nothing
    # records whether this call built it: the fixture lives inside the run root now, so
    # ownership of the ROOT decides who cleans up, and a nested runner that inherits
    # both variables must not delete either.
    Write-Host "Pre-staging shared adopter fixture..." -ForegroundColor Cyan
    try {
        if (-not $env:CRUCIBLE_SHARED_FIXTURE -or -not (Test-Path -LiteralPath $env:CRUCIBLE_SHARED_FIXTURE)) {
            $env:CRUCIBLE_SHARED_FIXTURE = Get-SharedAdopterFixture
        }
        Write-Host "Shared adopter fixture pre-staged at: $env:CRUCIBLE_SHARED_FIXTURE" -ForegroundColor Green
    } catch {
        Write-Host "Warning: Failed to pre-stage shared adopter fixture: $_" -ForegroundColor Yellow
    }

    $shell = (Get-Process -Id $PID).Path
    if (-not $shell) {
        $shell = 'pwsh'
    }

    # Scans child standard output for harness failure signatures (EXCEPTION OCCURRED:, SOME TESTS FAILED, FAILED:).
    function Test-OutputHasFailure {
        param([string]$Output)

        if ([string]::IsNullOrWhiteSpace($Output)) {
            return $false
        }

        return ($Output -cmatch 'EXCEPTION OCCURRED:' -or $Output -cmatch 'SOME TESTS FAILED' -or $Output -cmatch '\bFAILED:')
    }

    # Skips are the third outcome Run-Test can report, and a test whose precondition cannot
    # exist on this platform is not a pass. Get-TestOutputSkipNotes (tests/_harness.ps1) reads
    # them from each file's stdout into the run summary, which CI and scripts/test-linux.ps1
    # read. Without it the Linux leg would be quietly weaker than the Windows one rather than
    # measurably narrower. Items 102, 104 and 344.

    # Only idle measurement uses this factory, so tests can control silence and resets.
    function New-TestIdleClock {
        return [System.Diagnostics.Stopwatch]::StartNew()
    }

    # Consumes every line one stream has already produced, without blocking, restarting
    # the idle clock for each. Returns the still-pending read, or $null once the stream
    # has reached end of stream and must not be read again.
    function Read-PendingLines {
        param($Pending, $Reader, $Lines, $Idle)

        while ($null -ne $Pending -and $Pending.IsCompleted) {
            $line = $null
            try {
                $line = $Pending.Result
            } catch {
                # Killing a child closes its redirected pipes. Treat a read fault during
                # that shutdown exactly like end of stream.
                $line = $null
            }

            if ($null -eq $line) {
                $Pending = $null
            } else {
                [void]$Lines.Add($line)
                $Idle.Restart()
                $Pending = $Reader.ReadLineAsync()
            }
        }

        return $Pending
    }

    function Stop-TestProcess {
        param($Item)

        $proc = $Item.Proc
        $proc.Refresh()
        if (-not $proc.HasExited) { $proc.Kill($true) }
        $proc.WaitForExit()
        # Normal exits remain the hygiene check's responsibility. Only records in
        # this killed process's subtree authorize runner cleanup. Item 337.
        $records = @(Get-ChildItem -LiteralPath $Item.LedgerRoot -Filter '*.worktree' -File -Recurse)
        if ($records.Count -gt 0) {
            . (Join-Path $PSScriptRoot 'tests/_worktree-fixture.ps1')
            Write-Host "Cleaning fixture worktrees owned by the terminated test..."
            Remove-FrameworkTestWorktreeLedger -LedgerRoot $Item.LedgerRoot
        }
    }

    function Start-TestProcess {
        param($file, [switch]$StreamStandardOutput)

        $psi = New-Object System.Diagnostics.ProcessStartInfo
        $psi.FileName = $shell
        $psi.Arguments = "-NoProfile -NonInteractive -ExecutionPolicy Bypass -File `"$($file.FullName)`""
        $psi.UseShellExecute = $false
        $psi.RedirectStandardInput = $true
        $psi.RedirectStandardOutput = $true
        $psi.RedirectStandardError = $true
        $psi.CreateNoWindow = $true
        # Runner settings belong to this checkout's job. Workers may launch
        # nested runners over their own fixture suites.
        [void]$psi.Environment.Remove('CRUCIBLE_TEST_SHARD')
        [void]$psi.Environment.Remove('CRUCIBLE_TEST_SHARD_COUNT')

        $ledgerParent = if ($env:CRUCIBLE_TEST_WORKTREE_LEDGER) {
            $env:CRUCIBLE_TEST_WORKTREE_LEDGER
        } else { Get-TestRunRoot }
        $ledgerRoot = Join-Path $ledgerParent ('worktrees-' + [guid]::NewGuid().ToString('N'))
        New-Item -ItemType Directory -Path $ledgerRoot | Out-Null
        $psi.Environment['CRUCIBLE_TEST_WORKTREE_LEDGER'] = $ledgerRoot

        $p = New-Object System.Diagnostics.Process
        $p.StartInfo = $psi
        [void]$p.Start()
        # A test must get a binding error, never a prompt that waits on the runner's
        # console or open stdin pipe. Also give direct stdin readers immediate EOF.
        $p.StandardInput.Close()

        # Streaming callers read both redirected streams themselves. Parallel mode
        # buffers per-line reads without echoing them until the child exits. Each
        # line's arrival resets the idle clock; read-to-end only exposes completion
        # and cannot distinguish a hung child from a slow one.
        $outRead = if ($StreamStandardOutput) { $null } else { $p.StandardOutput.ReadLineAsync() }
        $errRead = if ($StreamStandardOutput) { $null } else { $p.StandardError.ReadLineAsync() }

        $sw = [System.Diagnostics.Stopwatch]::StartNew()

        return [PSCustomObject]@{
            File = $file
            LedgerRoot = $ledgerRoot
            Proc = $p
            OutRead = $outRead
            ErrRead = $errRead
            OutLines = (New-Object System.Collections.Generic.List[string])
            ErrLines = (New-Object System.Collections.Generic.List[string])
            Stopwatch = $sw
            Idle = New-TestIdleClock
            StopAttempted = $false
        }
    }

    . (Join-Path $PSScriptRoot 'lib/config-helpers.ps1')
    $sessionPath = Resolve-FilesystemPath -Path (Get-ConfiguredPath -Key 'session' -ProjectRoot (Split-Path -Parent $PSScriptRoot))
    $sessionCandidates = [Collections.Generic.Dictionary[string, IO.FileInfo]]::new([StringComparer]::Ordinal)
    $sessionDirty = $false

    function Get-RunnerSessionSnapshot {
        $snapshot = [Collections.Generic.Dictionary[string, string]]::new([StringComparer]::Ordinal)
        if (-not (Test-Path -LiteralPath $sessionPath)) { return $snapshot }
        if (-not (Test-Path -LiteralPath $sessionPath -PathType Container)) {
            throw "Configured session path is not a directory: $sessionPath"
        }
        $snapshot['.'] = 'directory'
        foreach ($entry in @(Get-ChildItem -LiteralPath $sessionPath -Recurse -Force)) {
            $name = Get-PathRelativeToDirectory -Path $entry.FullName -Directory $sessionPath -Separator '/'
            $snapshot[$name] = if ($entry.PSIsContainer) { 'directory' } else {
                'file ' + (Get-FileHash -LiteralPath $entry.FullName -Algorithm SHA256).Hash
            }
        }
        return $snapshot
    }

    function Compare-RunnerSessionSnapshot {
        param($Before, $After)
        $names = [Collections.Generic.HashSet[string]]::new([StringComparer]::Ordinal)
        foreach ($name in $Before.Keys) { [void]$names.Add($name) }
        foreach ($name in $After.Keys) { [void]$names.Add($name) }
        foreach ($name in $names) {
            if (-not $Before.ContainsKey($name)) { "added: $name ($($After[$name]))" }
            elseif (-not $After.ContainsKey($name)) { "removed: $name ($($Before[$name]))" }
            elseif ($Before[$name] -cne $After[$name]) { "changed: $name ($($Before[$name]) -> $($After[$name]))" }
        }
    }

    # Attribution needs to notice identical-byte rewrites as well as content changes.
    # Keep this separate from the content-only snapshots used for detection.
    function Get-RunnerSessionMetadataSnapshot {
        $snapshot = [Collections.Generic.Dictionary[string, string]]::new([StringComparer]::Ordinal)
        if (-not (Test-Path -LiteralPath $sessionPath)) { return $snapshot }
        $root = Get-Item -LiteralPath $sessionPath -Force
        if (-not $root.PSIsContainer) { throw "Configured session path is not a directory: $sessionPath" }
        foreach ($entry in @($root) + @(Get-ChildItem -LiteralPath $sessionPath -Recurse -Force)) {
            $name = if ($entry.FullName -eq $root.FullName) { '.' } else {
                Get-PathRelativeToDirectory -Path $entry.FullName -Directory $sessionPath -Separator '/'
            }
            $length = if ($entry.PSIsContainer) { 'directory' } else { [string]$entry.Length }
            $snapshot[$name] = "$length $($entry.LastWriteTimeUtc.Ticks)"
        }
        return $snapshot
    }

    function Test-RunnerSessionChange {
        param($Before, $After, $Files)
        $difference = @(Compare-RunnerSessionSnapshot -Before $Before -After $After)
        if ($difference.Count -eq 0) { return }
        $script:sessionDirty = $true
        Write-Host 'Session tree changed:' -ForegroundColor Red
        foreach ($line in $difference) { Write-Host "  $line" -ForegroundColor Red }
        $names = @($Files | ForEach-Object { $_.Name } | Sort-Object -CaseSensitive -Unique)
        Write-Host ("Session change overlapping files: " + ($names -join ', ')) -ForegroundColor Red
        foreach ($candidate in $Files) { $sessionCandidates[$candidate.Name] = $candidate }
    }

    function Invoke-SessionAttribution {
        if (-not $sessionDirty) { return }
        Write-Host 'Rerunning overlapping files serially for session attribution...' -ForegroundColor Yellow
        $writers = @()
        foreach ($name in @($sessionCandidates.Keys | Sort-Object -CaseSensitive)) {
            $before = Get-RunnerSessionSnapshot
            $metadataBefore = Get-RunnerSessionMetadataSnapshot
            $item = Start-TestProcess -file $sessionCandidates[$name]
            try {
                while ($true) {
                    $item.OutRead = Read-PendingLines -Pending $item.OutRead -Reader $item.Proc.StandardOutput -Lines $item.OutLines -Idle $item.Idle
                    $item.ErrRead = Read-PendingLines -Pending $item.ErrRead -Reader $item.Proc.StandardError -Lines $item.ErrLines -Idle $item.Idle
                    $item.Proc.Refresh()
                    if ($item.Proc.HasExited -and $null -eq $item.OutRead -and $null -eq $item.ErrRead) { break }
                    if (-not $NoTimeout -and $item.Idle.Elapsed.TotalSeconds -ge $IdleTimeoutSeconds) {
                        if (-not $item.Proc.HasExited) {
                            $item.StopAttempted = $true
                            Stop-TestProcess -Item $item
                        }
                        Write-Host "Session attribution rerun did not finish cleanly: $name" -ForegroundColor Red
                        break
                    }
                    Start-Sleep -Milliseconds 50
                }
                if ($item.Proc.HasExited -and $item.Proc.ExitCode -ne 0) {
                    Write-Host "Session attribution rerun failed: $name (exit $($item.Proc.ExitCode))" -ForegroundColor Red
                }
            } finally {
                if (-not $item.StopAttempted -and -not $item.Proc.HasExited) { Stop-TestProcess -Item $item }
                $item.Proc.Dispose()
            }
            $after = Get-RunnerSessionSnapshot
            $metadataAfter = Get-RunnerSessionMetadataSnapshot
            $difference = @(Compare-RunnerSessionSnapshot -Before $before -After $after)
            $metadataDifference = @(Compare-RunnerSessionSnapshot -Before $metadataBefore -After $metadataAfter)
            if ($difference.Count -gt 0 -or $metadataDifference.Count -gt 0) {
                $writers += $name
                Write-Host "Session attribution writer: $name" -ForegroundColor Red
                foreach ($line in $difference) { Write-Host "  $line" -ForegroundColor Red }
                foreach ($line in $metadataDifference) { Write-Host "  metadata $line" -ForegroundColor Red }
            }
        }
        if ($writers.Count -eq 0) {
            Write-Host 'Session attribution could not reproduce the change; rerun with -Serial to name the writer.' -ForegroundColor Red
        }
    }

    if ($Serial) {
        Write-Host "Running tests in serial mode..." -ForegroundColor Cyan
        $failedTests = @()
        $passCount = 0
        $skipNotes = @()
        $sessionBefore = Get-RunnerSessionSnapshot

        foreach ($file in $testFiles) {
            Write-Host "Running $($file.Name)..." -ForegroundColor Cyan

            $item = Start-TestProcess -file $file -StreamStandardOutput
            $proc = $item.Proc
            try {

            # Echo each line as the child produces it, so a test that is still running is
            # visible while it runs rather than only once it finishes. Both streams are
            # read concurrently: draining only stdout would let a child that fills the
            # stderr pipe block forever, and would also make a test that reports progress
            # on stderr look silent to the idle check below.
            $outLines = New-Object System.Collections.Generic.List[string]
            $errLines = New-Object System.Collections.Generic.List[string]
            $outRead = $proc.StandardOutput.ReadLineAsync()
            $errRead = $proc.StandardError.ReadLineAsync()
            $idle = New-TestIdleClock
            $pollMs = 250
            $isTimeout = $false
            $cleanupError = ''

            while ($null -ne $outRead -or $null -ne $errRead) {
                $pending = New-Object System.Collections.Generic.List[System.Threading.Tasks.Task]
                if ($null -ne $outRead) { [void]$pending.Add($outRead) }
                if ($null -ne $errRead) { [void]$pending.Add($errRead) }

                $completedIndex = [System.Threading.Tasks.Task]::WaitAny(
                    [System.Threading.Tasks.Task[]]$pending.ToArray(),
                    $pollMs
                )

                if ($completedIndex -eq -1) {
                    if (-not $NoTimeout -and $idle.Elapsed.TotalSeconds -ge $IdleTimeoutSeconds) {
                        $isTimeout = $true
                        $item.StopAttempted = $true
                        try { Stop-TestProcess -Item $item }
                        catch { $cleanupError = [string]$_ }
                        # Stop reading rather than waiting for the pending reads to end.
                        # A descendant may have escaped process-tree termination while
                        # retaining inherited handles. Do not let pending reads defeat
                        # the timeout even in that case.
                        break
                    }
                    continue
                }

                $completed = $pending[$completedIndex]
                try {
                    $line = $completed.Result
                } catch {
                    # Killing a timed-out child closes its redirected pipes. Treat a
                    # read fault during that shutdown exactly like end of stream.
                    $line = $null
                }

                if ($completed -eq $outRead) {
                    if ($null -eq $line) {
                        $outRead = $null
                    } else {
                        Write-Host $line
                        [void]$outLines.Add($line)
                        $idle.Restart()
                        $outRead = $proc.StandardOutput.ReadLineAsync()
                    }
                } else {
                    if ($null -eq $line) {
                        $errRead = $null
                    } else {
                        Write-Host $line -ForegroundColor Red
                        [void]$errLines.Add($line)
                        $idle.Restart()
                        $errRead = $proc.StandardError.ReadLineAsync()
                    }
                }
            }
            if (-not $isTimeout) { $proc.WaitForExit() }
            $idle.Stop()

            $outText = ($outLines -join "`n")

            foreach ($note in (Get-TestOutputSkipNotes -Output $outText)) {
                $skipNotes += ($file.Name + ": " + $note)
            }

            $testFailed = $false
            if ($isTimeout -or $proc.ExitCode -ne 0 -or (Test-OutputHasFailure -Output $outText)) {
                $testFailed = $true
            }

            if ($isTimeout) {
                Write-Host "FAIL  $($file.Name) (TIMEOUT after $($IdleTimeoutSeconds)s)" -ForegroundColor Red
                if ($cleanupError) {
                    Write-Host "Cleanup failed for $($file.Name): $cleanupError" -ForegroundColor Red
                }
            }

            if ($testFailed) {
                $failedTests += $file.Name
                $status = if ($isTimeout) { "Status: TIMEOUT after $($IdleTimeoutSeconds)s" }
                elseif ($proc.ExitCode -ne 0) { "Status: Failed with Exit Code $($proc.ExitCode)" }
                else { 'Status: Failed with output failure signature (Exit Code 0)' }
                Save-TestFailure -Name $file.Name -Status $status -CleanupError $cleanupError `
                    -Output $outText -ErrorText ($errLines -join "`n")
            } else {
                $passCount++
            }
            } finally {
                try {
                    if (-not $item.StopAttempted -and -not $proc.HasExited) { Stop-TestProcess -Item $item }
                } finally { $proc.Dispose() }
            }
            $sessionAfter = Get-RunnerSessionSnapshot
            Test-RunnerSessionChange -Before $sessionBefore -After $sessionAfter -Files @($file)
            $sessionBefore = $sessionAfter
        }

        Invoke-SessionAttribution
        Write-Host ""
        Write-Host "--- Test Summary ---" -ForegroundColor Cyan
        Write-Host "Passed: $passCount" -ForegroundColor Green
        if ($skipNotes.Count -gt 0) {
            # Named individually, not just totalled. A count alone tells a reader that the leg is
            # narrower than the other one without telling them where, which is how a skip becomes
            # permanent.
            Write-Host "Skipped: $($skipNotes.Count)" -ForegroundColor Yellow
            foreach ($note in ($skipNotes | Sort-Object)) {
                Write-Host ("  - " + $note) -ForegroundColor Yellow
            }
        }
        Write-SurvivingRunRootSummary
        if ($failedTests.Count -gt 0 -or $sessionDirty) {
            if ($failedTests.Count -gt 0) { Write-Host "Failure log: $failureLog" }
            $sortedFailed = @($failedTests | Sort-Object)
            if ($sortedFailed.Count -gt 0) { Write-Host "Failed: $($sortedFailed.Count) ($($sortedFailed -join ', '))" -ForegroundColor Red }
            if ($sessionDirty) { Write-Host 'Failed: session tree changed' -ForegroundColor Red }
            $exitCode = 1
        } else {
            Write-Host "All tests passed!" -ForegroundColor Green
            $exitCode = 0
        }
    } else {
        Write-Host "Running tests in parallel (ThrottleLimit = $ThrottleLimit)..." -ForegroundColor Cyan

        $parallelFiles = @($testFiles | Where-Object { -not $serialReasons.ContainsKey($_.Name) })
        $serialFiles = @($testFiles | Where-Object { $serialReasons.ContainsKey($_.Name) })

        # Sort parallel files by scheduling weight descending, then alphabetically ascending
        $parallelFiles = @($parallelFiles | Sort-Object @{Expression = { $weights[$_.Name] ?? 0 }; Descending = $true},
            @{Expression = { $_.Name }; Ascending = $true})

        $running = @()
        $completed = @()
        $runError = $null
        $sessionBefore = Get-RunnerSessionSnapshot
        $sessionWindow = [Collections.Generic.Dictionary[string, IO.FileInfo]]::new([StringComparer]::Ordinal)

        try {
            # 1. Run the pool, then each serial-marked file alone with the same loop.
            $phases = @(
                [PSCustomObject]@{ Files = $parallelFiles; Limit = $ThrottleLimit },
                [PSCustomObject]@{ Files = $serialFiles; Limit = 1 }
            )
            foreach ($phase in $phases) {
                $phaseFiles = @($phase.Files)
                $phaseLimit = $phase.Limit
                $nextIndex = 0
                if ($phaseLimit -eq 1 -and $phaseFiles.Count -gt 0) {
                    Write-Host "Running $($phaseFiles.Count) serial file(s) one at a time..." -ForegroundColor Cyan
                }
                while ($nextIndex -lt $phaseFiles.Count -or $running.Count -gt 0) {
                    # Fill the running pool up to the phase's limit
                    while ($running.Count -lt $phaseLimit -and $nextIndex -lt $phaseFiles.Count) {
                        $file = $phaseFiles[$nextIndex]
                        $nextIndex++
                        if ($serialReasons.ContainsKey($file.Name)) {
                            Write-Host "SERIAL $($file.Name) - $($serialReasons[$file.Name])" -ForegroundColor Cyan
                        }

                        $item = Start-TestProcess -file $file
                        $running += $item
                        $sessionWindow[$file.Name] = $file
                    }

                    # Check status of running processes
                    $stillRunning = @()
                    foreach ($item in $running) {
                        $proc = $item.Proc
                        $sw = $item.Stopwatch
                        $file = $item.File

                        $exited = $false
                        $isTimeout = $false
                        $cleanupError = ''

                        $item.OutRead = Read-PendingLines -Pending $item.OutRead -Reader $proc.StandardOutput -Lines $item.OutLines -Idle $item.Idle
                        $item.ErrRead = Read-PendingLines -Pending $item.ErrRead -Reader $proc.StandardError -Lines $item.ErrLines -Idle $item.Idle

                        $proc.Refresh()
                        $streamsClosed = ($null -eq $item.OutRead -and $null -eq $item.ErrRead)

                        if ($proc.HasExited -and $streamsClosed) {
                            $proc.WaitForExit()
                            $exited = $true
                        } elseif (-not $NoTimeout -and $item.Idle.Elapsed.TotalSeconds -ge $IdleTimeoutSeconds) {
                            # Silence for the whole window. A child still running is hung, and
                            # is killed. A child that has already exited is not: its pipes are
                            # held open by a process that inherited them, so report the exit
                            # code it really had rather than calling a finished test a timeout.
                            # Either way the pending reads are abandoned rather than waited
                            # out, since waiting on them is the hang this exists to break.
                            if (-not $proc.HasExited) {
                                $isTimeout = $true
                                $item.StopAttempted = $true
                                try { Stop-TestProcess -Item $item }
                                catch { $cleanupError = [string]$_ }
                            }
                            $item.OutRead = $null
                            $item.ErrRead = $null
                            $exited = $true
                        }

                        if ($exited) {
                            $sessionAfter = Get-RunnerSessionSnapshot
                            Test-RunnerSessionChange -Before $sessionBefore -After $sessionAfter -Files @($sessionWindow.Values)
                            $sessionBefore = $sessionAfter
                            $sessionWindow = [Collections.Generic.Dictionary[string, IO.FileInfo]]::new([StringComparer]::Ordinal)
                            foreach ($active in $running) {
                                if ($null -ne $active.Proc -and $active -ne $item) { $sessionWindow[$active.File.Name] = $active.File }
                            }
                            $sw.Stop()
                            $item.Idle.Stop()
                            $duration = [Math]::Round($sw.Elapsed.TotalSeconds, 2)

                            $outText = ($item.OutLines -join "`n")
                            $errText = ($item.ErrLines -join "`n")

                            $exitCodeValue = 0
                            if ($isTimeout) {
                                $exitCodeValue = -1
                            } else {
                                $exitCodeValue = $proc.ExitCode
                            }

                            $hasOutputFailure = ($exitCodeValue -eq 0) -and (Test-OutputHasFailure -Output $outText)

                            if ($exitCodeValue -eq 0 -and -not $hasOutputFailure) {
                                Write-Host "PASS  $($file.Name) ($($duration)s)" -ForegroundColor Green
                            } else {
                                if ($isTimeout) {
                                    Write-Host "FAIL  $($file.Name) (TIMEOUT after $($IdleTimeoutSeconds)s)" -ForegroundColor Red
                                    # Beside the FAIL line, as serial mode prints it. Item 340.
                                    if ($cleanupError) {
                                        Write-Host "Cleanup failed for $($file.Name): $cleanupError" -ForegroundColor Red
                                    }
                                } elseif ($hasOutputFailure) {
                                    Write-Host "FAIL  $($file.Name) ($($duration)s, Output Failure Signature)" -ForegroundColor Red
                                } else {
                                    Write-Host "FAIL  $($file.Name) ($($duration)s, ExitCode: $exitCodeValue)" -ForegroundColor Red
                                }
                            }

                            $completed += [PSCustomObject]@{
                                File = $file
                                ExitCode = $exitCodeValue
                                Output = $outText
                                Error = $errText
                                Duration = $duration
                                IsTimeout = $isTimeout
                                Timeout = $IdleTimeoutSeconds
                                CleanupError = $cleanupError
                            }

                            $proc.Dispose()
                            # The old pool array survives until the end of this tick. An
                            # exception on a later child must not stop this disposed one.
                            $item.Proc = $null
                        } else {
                            $stillRunning += $item
                        }
                    }

                    $running = $stillRunning

                    if ($running.Count -gt 0 -or $nextIndex -lt $phaseFiles.Count) {
                        # Wake as soon as any child produces a line rather than always
                        # sleeping out the poll interval. Draining only on a fixed tick would
                        # cap a child's throughput at one buffer per tick, and a child that
                        # fills its pipe faster than that blocks on the write - which an idle
                        # clock cannot distinguish from a hang, because a blocked writer is
                        # exactly as silent as one.
                        $pendingReads = New-Object System.Collections.Generic.List[System.Threading.Tasks.Task]
                        foreach ($item in $running) {
                            if ($null -ne $item.OutRead) { [void]$pendingReads.Add($item.OutRead) }
                            if ($null -ne $item.ErrRead) { [void]$pendingReads.Add($item.ErrRead) }
                        }

                        if ($pendingReads.Count -gt 0) {
                            [void][System.Threading.Tasks.Task]::WaitAny(
                                [System.Threading.Tasks.Task[]]$pendingReads.ToArray(),
                                100
                            )
                        } else {
                            Start-Sleep -Milliseconds 100
                        }
                    }
                }
            }
        }
        catch {
            $runError = $_
            throw
        } finally {
            $cleanupErrors = @()
            foreach ($item in $running) {
                if ($null -ne $item.Proc) {
                    try {
                        if (-not $item.StopAttempted -and -not $item.Proc.HasExited) { Stop-TestProcess -Item $item }
                    } catch { $cleanupErrors += ($item.File.Name + ': ' + [string]$_) }
                    finally { $item.Proc.Dispose() }
                }
            }
            if ($cleanupErrors.Count -gt 0) {
                if ($null -eq $runError) { throw ($cleanupErrors -join "`n") }
                # Report secondary cleanup errors without replacing the original error.
                Write-Host ("Cleanup failed: " + ($cleanupErrors -join "`n")) -ForegroundColor Red
            }
        }

        Invoke-SessionAttribution

        # 2. Print detailed failures
        $failedItems = @($completed | Where-Object { $_.ExitCode -ne 0 -or (Test-OutputHasFailure -Output $_.Output) })
        if ($failedItems.Count -gt 0) {
            Write-Host ""
            Write-Host "=== Detailed Failures ===" -ForegroundColor Red
            foreach ($item in $failedItems) {
                Write-Host "--------------------------------------------------" -ForegroundColor Red
                Write-Host "Failure in: $($item.File.Name)" -ForegroundColor Red
                $status = if ($item.IsTimeout) {
                    "Status: TIMEOUT after $($item.Timeout) seconds of silence"
                } elseif ($item.ExitCode -ne 0) {
                    "Status: Failed with Exit Code $($item.ExitCode) in $($item.Duration)s"
                } else {
                    "Status: Failed with output failure signature (Exit Code 0) in $($item.Duration)s"
                }
                Write-Host $status -ForegroundColor Red
                Save-TestFailure -Name $item.File.Name -Status $status -CleanupError $item.CleanupError `
                    -Output $item.Output -ErrorText $item.Error
                Write-Host "--------------------------------------------------" -ForegroundColor Red

                if ($item.CleanupError) {
                    Write-Host "Cleanup failed for $($item.File.Name): $($item.CleanupError)" -ForegroundColor Red
                }

                if (-not [string]::IsNullOrWhiteSpace($item.Output)) {
                    Write-Host "--- Standard Output ---" -ForegroundColor Yellow
                    Write-Host $item.Output
                }

                if (-not [string]::IsNullOrWhiteSpace($item.Error)) {
                    Write-Host "--- Standard Error ---" -ForegroundColor Red
                    Write-Host $item.Error
                }
            }
            Write-Host "=========================" -ForegroundColor Red
        }

        # 3. Final summary
        $failedTests = @()
        $passCount = 0
        $skipNotes = @()
        foreach ($item in $completed) {
            foreach ($note in (Get-TestOutputSkipNotes -Output $item.Output)) {
                $skipNotes += ($item.File.Name + ": " + $note)
            }
            if ($item.ExitCode -eq 0 -and -not (Test-OutputHasFailure -Output $item.Output)) {
                $passCount++
            } else {
                $failedTests += $item.File.Name
            }
        }

        Write-Host ""
        Write-Host "--- Test Summary ---" -ForegroundColor Cyan
        Write-Host "Passed: $passCount" -ForegroundColor Green
        if ($skipNotes.Count -gt 0) {
            # Named individually, not just totalled. A count alone tells a reader that the leg is
            # narrower than the other one without telling them where, which is how a skip becomes
            # permanent.
            Write-Host "Skipped: $($skipNotes.Count)" -ForegroundColor Yellow
            foreach ($note in ($skipNotes | Sort-Object)) {
                Write-Host ("  - " + $note) -ForegroundColor Yellow
            }
        }
        Write-SurvivingRunRootSummary
        if ($failedTests.Count -gt 0 -or $sessionDirty) {
            if ($failedTests.Count -gt 0) { Write-Host "Failure log: $failureLog" }
            $sortedFailed = @($failedTests | Sort-Object)
            if ($sortedFailed.Count -gt 0) { Write-Host "Failed: $($sortedFailed.Count) ($($sortedFailed -join ', '))" -ForegroundColor Red }
            if ($sessionDirty) { Write-Host 'Failed: session tree changed' -ForegroundColor Red }
            $exitCode = 1
        } else {
            Write-Host "All tests passed!" -ForegroundColor Green
            $exitCode = 0
        }
    }
} finally {
    try {
        # Deleting the root takes the shared fixture and the isolated git config with
        # it. Only the process that created the root may do this: a nested runner
        # inherits CRUCIBLE_TEST_ROOT from the outer suite and would otherwise delete
        # the outer run's fixtures while it is still using them.
        if ($CRUCIBLE_TEST_ROOT_CREATED -and $env:CRUCIBLE_TEST_ROOT -and (Test-Path -LiteralPath $env:CRUCIBLE_TEST_ROOT)) {
            Write-Host "Cleaning up test run root..." -ForegroundColor Cyan
            $ownRootReason = Remove-TestRunRootDirectory -Path $env:CRUCIBLE_TEST_ROOT
            if ($null -ne $ownRootReason) { Write-OwnTestRunRootSurvival -Path $env:CRUCIBLE_TEST_ROOT -Reason $ownRootReason }
        }
    } finally {
        if ($null -ne $runLock) {
            Exit-RunLock -Lock $runLock
        }
    }
}
$runnerRoot = Split-Path -Parent $PSScriptRoot
# The Linux stamp producer is framework-only and is omitted from installed bundles.
if ($IsWindows -and -not $Changed -and -not $List -and $numberOfShards -eq 0 -and
    (Test-Path -LiteralPath (Join-Path $runnerRoot 'scripts/test-linux.ps1') -PathType Leaf)) {
    try {
        $privateDir = Join-Path $runnerRoot '.private'
        [System.IO.Directory]::CreateDirectory($privateDir) | Out-Null
        $seconds = $suiteClock.Elapsed.TotalSeconds.ToString('R', [System.Globalization.CultureInfo]::InvariantCulture)
        [System.IO.File]::WriteAllText((Join-Path $privateDir 'windows-suite-seconds.txt'), $seconds, [System.Text.UTF8Encoding]::new($false))
    } catch {
        Write-Host "[WARN] Could not record Windows suite duration: $($_.Exception.Message)" -ForegroundColor Yellow
    }
}
if ($exitCode -ne 0) { exit $exitCode }
exit 0
} catch {
    if ($Changed) {
        [Console]::Error.WriteLine("Changed test run failed: $_")
        exit 1
    }
    [Console]::Error.WriteLine($_.Exception.Message)
    exit 1
} finally {
    if ($Changed) {
        # Empty selections exit before the normal runner cleanup. Item 201.
        $ownsRoot = Get-Variable -Name CRUCIBLE_TEST_ROOT_CREATED -Scope Local -ValueOnly -ErrorAction SilentlyContinue
        if ($ownsRoot -and $env:CRUCIBLE_TEST_ROOT -and (Test-Path -LiteralPath $env:CRUCIBLE_TEST_ROOT)) {
            $ownRootReason = Remove-TestRunRootDirectory -Path $env:CRUCIBLE_TEST_ROOT
            if ($null -ne $ownRootReason) { Write-OwnTestRunRootSurvival -Path $env:CRUCIBLE_TEST_ROOT -Reason $ownRootReason }
        }
        if (-not $List) {
            Write-Host 'Partial run: the full suite (no -Changed) and the Linux leg are still required before pushing.' -ForegroundColor Yellow
        }
    }
}
