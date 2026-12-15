# Shared test harness helper functions.
# Name does not contain "test" to prevent runner execution.

# Safe to load here: _ownership.ps1 has no load-time side effects, which is what lets
# _worktree-fixture.ps1 load it too without loading this file. See its header.
. (Join-Path $PSScriptRoot "_ownership.ps1")

# Runner fixtures need transitive dependencies as well as the runner's direct imports.
# Copy the library tree as a unit so a new dot-source needs no fixture file-list edit.
function Copy-TestRunnerLibraries {
    param([Parameter(Mandatory = $true)][string]$Destination)

    New-Item -ItemType Directory -Path $Destination -Force | Out-Null
    Get-ChildItem -LiteralPath (Join-Path $PSScriptRoot '../lib') -Force |
        Copy-Item -Destination $Destination -Recurse -Force
}

function Get-ProcessDeathDescription {
    param(
        [Parameter(Mandatory=$true)]
        [int64]$ExitCode
    )

    $signals = @{
        1 = "SIGHUP"; 2 = "SIGINT"; 3 = "SIGQUIT"; 4 = "SIGILL"; 5 = "SIGTRAP";
        6 = "SIGABRT"; 7 = "SIGBUS"; 8 = "SIGFPE"; 9 = "SIGKILL"; 10 = "SIGUSR1";
        11 = "SIGSEGV"; 12 = "SIGUSR2"; 13 = "SIGPIPE"; 14 = "SIGALRM"; 15 = "SIGTERM";
        16 = "SIGSTKFLT"; 17 = "SIGCHLD"; 18 = "SIGCONT"; 19 = "SIGSTOP"; 20 = "SIGTSTP";
        24 = "SIGXCPU"; 25 = "SIGXFSZ"; 31 = "SIGSYS"
    }

    if ($ExitCode -gt 128 -and $ExitCode -le 165) {
        $sigNum = [int]($ExitCode - 128)
        $sigName = if ($signals.ContainsKey($sigNum)) { $signals[$sigNum] } else { "SIG$sigNum" }
        return "child process died on $sigName (exit $ExitCode)"
    }

    $winCrashes = @{
        "3221225477"  = "STATUS_ACCESS_VIOLATION (0xC0000005)";
        "-1073741819" = "STATUS_ACCESS_VIOLATION (0xC0000005)";
        "3221226505"  = "STATUS_STACK_BUFFER_OVERRUN (0xC0000409)";
        "-1073740791" = "STATUS_STACK_BUFFER_OVERRUN (0xC0000409)";
        "3221225725"  = "STATUS_STACK_OVERFLOW (0xC00000FD)";
        "-1073741571" = "STATUS_STACK_OVERFLOW (0xC00000FD)";
        "3221225491"  = "STATUS_ILLEGAL_INSTRUCTION (0xC000001D)";
        "-1073741805" = "STATUS_ILLEGAL_INSTRUCTION (0xC000001D)";
        "3221225509"  = "STATUS_NONCONTINUABLE_EXCEPTION (0xC0000025)";
        "-1073741787" = "STATUS_NONCONTINUABLE_EXCEPTION (0xC0000025)";
        "3221225620"  = "STATUS_INTEGER_DIVIDE_BY_ZERO (0xC0000094)";
        "-1073741676" = "STATUS_INTEGER_DIVIDE_BY_ZERO (0xC0000094)";
        "3221225794"  = "STATUS_DLL_INIT_FAILED (0xC0000142)";
        "-1073741502" = "STATUS_DLL_INIT_FAILED (0xC0000142)"
    }

    $strCode = [string]$ExitCode
    if ($winCrashes.ContainsKey($strCode)) {
        return "child process crashed on $($winCrashes[$strCode]) (exit $ExitCode)"
    }

    return $null
}

function Format-ProcessExitMessage {
    param(
        [Parameter(Mandatory=$true)][int64]$ExitCode,
        [Parameter(Mandatory=$false)][int64]$ExpectedExitCode = 0,
        [Parameter(Mandatory=$false)][string]$Output = ""
    )

    $deathDesc = Get-ProcessDeathDescription -ExitCode $ExitCode
    $prefix = if (-not [string]::IsNullOrWhiteSpace($deathDesc)) { ($deathDesc + ": ") } else { "" }
    $outSuffix = if (-not [string]::IsNullOrEmpty($Output)) { (". Output: " + $Output) } else { "" }
    return ($prefix + "expected exit " + $ExpectedExitCode + ", got " + $ExitCode + $outSuffix)
}

function Assert-Result {
    param(
        [Parameter(Position=0, Mandatory=$true)][string]$Name,
        [Parameter(Position=1, Mandatory=$true)][bool]$Condition,
        # AllowEmptyString, Mandatory kept: the natural idiom is
        # -FailureMessage $result.Output, and a command that succeeds SILENTLY yields
        # "". Binding runs before $Condition is evaluated, so without this a PASSING
        # assertion throws. The two attributes are independent - omitting the argument
        # entirely is still a caller error. Same shape as the AllowEmptyCollection fix
        # in lib/gitignore-conformance.ps1.
        [Parameter(Position=2, Mandatory=$true)][AllowEmptyString()][string]$FailureMessage
    )
    if (-not $Condition) {
        $crashPrefix = ""
        $matchedCode = $null
        if ($FailureMessage -match '\bexpected exit\b.*?\bgot\s*:?\s*(-?\d+)\b') {
            $candidate = [int64]$Matches[1]
            $desc = Get-ProcessDeathDescription -ExitCode $candidate
            if (-not [string]::IsNullOrWhiteSpace($desc)) {
                $matchedCode = $candidate
            }
        }
        if ($null -ne $matchedCode) {
            $deathDesc = Get-ProcessDeathDescription -ExitCode $matchedCode
            if (-not [string]::IsNullOrWhiteSpace($deathDesc) -and $FailureMessage -notmatch [regex]::Escape($deathDesc)) {
                $crashPrefix = ($deathDesc + " - ")
            }
        }
        throw ("FAILED: " + $Name + " - " + $crashPrefix + $FailureMessage)
    }
}

# A third outcome, for a test whose precondition cannot exist on the platform it is running on.
# Until item 102 there were two, so such a test either failed the whole leg or was rewritten to
# pass without having run. Both happened: run-lock.tests.ps1 borrows a protected Windows process
# to get one whose start time cannot be read, asserts it found one rather than skipping - which is
# item 89's lesson, applied on purpose - and therefore failed every Linux run.
#
# Signalled by a sentinel prefix on a thrown string, matching Assert-Result's "FAILED: " idiom,
# because the runner already classifies a child by grepping its output for exactly those prefixes.
# "SKIPPED: " is deliberately not a substring of any signature Test-OutputHasFailure looks for.
#
# Skip still returns $true from Run-Test, so "$results | Where-Object { -not $_ }" still
# treats it as a non-failure. $results.Count therefore still includes it, which is why a
# file's own "ALL TESTS PASSED (n tests)" line overstates coverage. Write-TestFileSummary
# is the one place that count is corrected; a file that Skip-Tests must call it rather
# than printing $results.Count. Item 104.
$CRUCIBLE_SKIP_SENTINEL = "CRUCIBLE-TEST-SKIPPED: "
$script:CrucibleSkipCount = 0

function Skip-Test {
    param(
        # No default. A skip with no stated reason is the vacuous pass this exists to prevent,
        # one rename later.
        [Parameter(Position=0, Mandatory=$true)][string]$Reason
    )
    if ([string]::IsNullOrWhiteSpace($Reason)) {
        throw "Skip-Test: -Reason must say why this platform cannot run the test."
    }
    throw ($CRUCIBLE_SKIP_SENTINEL + $Reason)
}

# Claim in the process that uses the alias. A parent's PSDrive table cannot
# predict a child's system drives, and a separate availability check races.
# Script scope keeps the mapping alive after this helper returns. Callers own
# cleanup; null means exhaustion and must be reported with Skip-Test (I12).
function New-TestPSDriveLetter {
    param([Parameter(Mandatory = $true)][string]$Root)

    $pin = Get-Variable -Name TestPSDriveLetterPin -Scope Script -ErrorAction Ignore
    $candidates = if ($null -ne $pin) { @($pin.Value) } else { 'D'..'Z' }
    foreach ($candidate in $candidates) {
        # Do not shadow a drive inherited from an outer script or global scope.
        # New-PSDrive detects PSDrive collisions, but can alias an unmapped volume.
        # Check the native filesystem after claiming to catch a newly arrived volume.
        if (Get-PSDrive -Name $candidate -ErrorAction SilentlyContinue) { continue }
        try {
            $drive = New-PSDrive -Name $candidate -PSProvider FileSystem -Root $Root -Scope Script -ErrorAction Stop
            if ([IO.Directory]::Exists("${candidate}:\")) {
                Remove-PSDrive -Name $candidate -Scope Script -ErrorAction Stop
                continue
            }
            return $drive.Name
        } catch {
            if ($_.FullyQualifiedErrorId -ne 'DriveAlreadyExists,Microsoft.PowerShell.Commands.NewPSDriveCommand') { throw }
        }
    }
    return $null
}

# An exhaustion fixture asserts that a later claim finds no letter. A letter
# skipped here belongs to a volume or mapping that another process can release
# at any moment (item 359), so later claims in this process try only the letters
# held here. The pin survives re-dot-sourcing because nothing above sets it.
function Lock-TestPSDriveExhaustion {
    param([Parameter(Mandatory = $true)][string]$Root)

    $held = [Collections.Generic.List[string]]::new()
    while ($letter = New-TestPSDriveLetter -Root $Root) { $held.Add($letter) }
    $script:TestPSDriveLetterPin = $held.ToArray()
}

# A subst mapping is visible to the whole logon session, so a letter can be
# taken between any availability check and the claim (item 353). Claim first,
# then classify a failure: a letter that is now defined is a collision and the
# next letter is tried; any other failure propagates. Null means exhaustion.
function New-TestSubstDrive {
    param(
        [Parameter(Mandatory = $true)][string]$Path,
        [string[]]$Candidate = @('D'..'Z')
    )

    foreach ($letter in $Candidate) {
        if (Test-TestDriveLetterDefined -Letter $letter) { continue }
        $drive = $letter + ':'
        $res = Invoke-ExternalCommand { & subst $drive $Path }
        if ($res.ExitCode -eq 0) { return $drive }
        if (-not (Test-TestDriveLetterDefined -Letter $letter)) {
            throw ("subst $drive failed (exit $($res.ExitCode)): " + $res.Output.Trim())
        }
    }
    return $null
}

function Test-TestDriveLetterDefined {
    param([Parameter(Mandatory = $true)][string]$Letter)

    return [Environment]::GetLogicalDrives() -contains ($Letter + ':\')
}

function Remove-TestSubstDrive {
    param([Parameter(Mandatory = $true)][string]$Drive)

    $res = Invoke-ExternalCommand { & subst $Drive /D }
    if ($res.ExitCode -ne 0) { throw ("subst $Drive /D failed (exit $($res.ExitCode)): " + $res.Output.Trim()) }
}

# Runs Body with the mapped drive root and always removes the mapping. A failed
# removal is reported because a leaked mapping outlives this process.
function Use-TestSubstDrive {
    param(
        [Parameter(Mandatory = $true)][string]$Path,
        [Parameter(Mandatory = $true)][scriptblock]$Body
    )

    $drive = $null
    try {
        $drive = New-TestSubstDrive -Path $Path
        if (-not $drive) { Skip-Test 'No free D..Z drive letter is available for subst.' }
        & $Body ($drive + '\')
    } finally {
        if ($drive) { Remove-TestSubstDrive -Drive $drive }
    }
}

# Children cannot throw into their parent's Run-Test. Carry exhaustion across
# stdout, then let the parent report the named case through the normal sentinel.
function Skip-TestForPSDriveExhaustion {
    param([Parameter(Mandatory = $true)][AllowEmptyString()][string]$Output)

    if ($Output -match '(?m)^TEST-DRIVE-UNAVAILABLE\s*$') {
        Skip-Test 'No free D..Z PowerShell drive letter is available.'
    }
}

$script:CrucibleCaseFilter = [Environment]::GetEnvironmentVariable('CRUCIBLE_TEST_CASES')
$script:CrucibleRequestedCases = if ($null -ne $script:CrucibleCaseFilter) { @($script:CrucibleCaseFilter -split "`n") } else { @() }
$script:CrucibleCasesRun = [Collections.Generic.HashSet[string]]::new([StringComparer]::Ordinal)

function Test-SelectedCase {
    param([string]$Name)
    if ($null -eq $script:CrucibleCaseFilter) { return $true }
    if (-not ($script:CrucibleRequestedCases -ccontains $Name)) { return $false }
    [void]$script:CrucibleCasesRun.Add($Name)
    return $true
}

function Assert-SelectedCasesRan {
    foreach ($name in $script:CrucibleRequestedCases) {
        if (-not $script:CrucibleCasesRun.Contains($name)) {
            Write-Host ("Missing requested test case: " + $name) -ForegroundColor Red
            throw ("Missing requested test case: " + $name)
        }
    }
}

function Run-Test {
    param(
        [Parameter(Position=0, Mandatory=$true)][string]$Name,
        [Parameter(Position=1, Mandatory=$true)][scriptblock]$Body
    )

    if (-not (Test-SelectedCase $Name)) { return }
    Write-Host ("`nTest: " + $Name) -ForegroundColor Cyan
    try {
        & $Body
        Write-Host "PASSED" -ForegroundColor Green
        return $true
    } catch {
        $message = [string]$_.Exception.Message
        if ($message.StartsWith($CRUCIBLE_SKIP_SENTINEL)) {
            $script:CrucibleSkipCount++
            Write-Host ("SKIPPED: " + $Name + " - " + $message.Substring($CRUCIBLE_SKIP_SENTINEL.Length)) -ForegroundColor Yellow
            return $true
        }
        Write-Host "EXCEPTION OCCURRED: $_" -ForegroundColor Red
        if ($null -ne $_.ScriptStackTrace) {
            Write-Host $_.ScriptStackTrace -ForegroundColor Red
        }
        return $false
    }
}

# The per-file tail. Skip-Test returns $true, so $results.Count counts a skip as a test
# that ran. Files that never skip can keep printing that count; files that Skip-Test
# must come through here so a skip is not reported as a pass. Item 104.
function Write-TestFileSummary {
    param(
        [Parameter(Mandatory = $true)]
        [AllowEmptyCollection()]
        $Results
    )

    Assert-SelectedCasesRan
    $list = @($Results)
    $failed = @($list | Where-Object { $_ -eq $false }).Count
    $skipped = [int]$script:CrucibleSkipCount
    $passed = $list.Count - $failed - $skipped
    # A nested file's skip is not one of this file's cases, so it is counted apart.
    $nested = [int]$script:CrucibleNestedSkipCount
    $nestedSuffix = if ($nested -gt 0) { ", $nested nested skipped" } else { "" }

    if ($failed -gt 0) {
        Write-Host ("`nSOME TESTS FAILED ($failed failed, $passed passed, $skipped skipped$nestedSuffix)") -ForegroundColor Red
        exit 1
    }
    if ($skipped -gt 0) {
        Write-Host ("`nALL TESTS PASSED ($passed tests, $skipped skipped$nestedSuffix)") -ForegroundColor Green
    } else {
        Write-Host ("`nALL TESTS PASSED ($passed tests$nestedSuffix)") -ForegroundColor Green
    }
    exit 0
}

# The one reader of the skip contract: a stdout line that starts "SKIPPED: ". The runner
# counts these per file, and Invoke-NestedTestFile reads a nested file's capture with it.
function Get-TestOutputSkipNotes {
    param([AllowEmptyString()][string]$Output)

    $notes = @()
    if ([string]::IsNullOrWhiteSpace($Output)) {
        return ,$notes
    }
    foreach ($line in ($Output -split "`r?`n")) {
        if ($line -cmatch '^SKIPPED: (.+)$') { $notes += $Matches[1] }
    }
    return ,$notes
}

$script:CrucibleNestedSkipCount = 0

# A test file that runs another real test file captures it, and the capture forwards only
# a lowercased, indented display copy (item 338), so the child's anchored skip line never
# reached the runner. This runs the child and republishes each note once, prefixed with
# the child's name; the child's own line stays in the capture, so a skip is counted once
# at every level. Item 344.
function Invoke-NestedTestFile {
    param(
        [Parameter(Mandatory = $true)][string]$Path,
        [string[]]$Cases,
        [string[]]$Arguments = @()
    )

    $shell = (Get-Process -Id $PID).Path
    $previousCases = [Environment]::GetEnvironmentVariable('CRUCIBLE_TEST_CASES')
    try {
        if ($PSBoundParameters.ContainsKey('Cases')) {
            if ($Cases.Count -eq 0 -or @($Cases | Where-Object { $_ -match "`r|`n" }).Count -gt 0) { throw 'Cases must contain names without newlines.' }
            [Environment]::SetEnvironmentVariable('CRUCIBLE_TEST_CASES', ($Cases -join "`n"))
        }
        $cmd = Invoke-ExternalCommand -SkipHandling Nested { & $shell -NoProfile -ExecutionPolicy Bypass -File $Path @Arguments }
    } finally {
        if ($null -eq $previousCases) { Remove-Item Env:CRUCIBLE_TEST_CASES -ErrorAction SilentlyContinue } else { [Environment]::SetEnvironmentVariable('CRUCIBLE_TEST_CASES', $previousCases) }
    }
    $notes = Get-TestOutputSkipNotes -Output $cmd.Output
    $name = Split-Path -Leaf $Path
    foreach ($note in $notes) {
        $script:CrucibleNestedSkipCount++
        Write-Host ("SKIPPED: " + $name + ": " + $note) -ForegroundColor Yellow
    }
    return [PSCustomObject]@{ Output = $cmd.Output; ExitCode = $cmd.ExitCode; SkipNotes = $notes }
}

# Start-Process -WindowStyle does not exist on PowerShell's Linux edition; it throws "The parameter
# '-WindowStyle' is not supported for the cmdlet 'Start-Process' on this edition of PowerShell".
# Hidden is there only to stop a console window flashing on Windows, so the parameter is needed on
# one platform and rejected on the other. Two test files spawn a host process whose only job is to
# exist - run-lock.tests.ps1's pid-reuse fixture and framework-worktree-hygiene.tests.ps1's dead and
# live owners - and both failed the entire Linux leg on this one parameter. Item 102.
#
# Here rather than in each caller so the platform branch has one definition, and not dot-sourcing
# lib/platform.ps1 to reach Test-PlatformIsWindows: that file carries the mock state
# platform.tests.ps1 drives, and loading it from the harness would put a second loader in front of
# the file that tests it. Both callers already load it, so this asks rather than assumes.
function Start-HiddenHostProcess {
    param([Parameter(Mandatory = $true)][string[]]$Arguments)

    if (-not (Test-Path -LiteralPath Function:Test-PlatformIsWindows)) {
        throw "Start-HiddenHostProcess: dot-source lib/platform.ps1 before calling this."
    }

    $startArgs = @{
        FilePath     = (Get-PwshCommand)
        ArgumentList = $Arguments
        PassThru     = $true
    }
    if (Test-PlatformIsWindows) { $startArgs["WindowStyle"] = "Hidden" }
    return (Start-Process @startArgs)
}

function Invoke-ExternalCommand {
    param(
        [Parameter(Mandatory=$true)][scriptblock]$Command,
        # Preserve native pipeline objects and LASTEXITCODE for existing line captures.
        [switch]$AsLines,
        # Nested republishes notes; Fixture and Inspect explicitly retain them for assertions.
        [ValidateSet('Nested', 'Fixture', 'Inspect')][string]$SkipHandling
    )
    $output = [Collections.Generic.List[object]]::new()
    $lastForwardedProgress = $null
    $skipSeen = $false
    $receive = {
        # Treat any case-insensitive progress-prefix match as display data.
        # Forward without retaining it, including real child payload collisions.
        if ([string]$_ -match '^\s*fixture progress: ') {
            $forwardedProgress = ([string]$_).ToLowerInvariant()
            Write-Host $forwardedProgress
            $lastForwardedProgress = $forwardedProgress
            return
        }
        if ([string]$_ -cmatch '(?m)^SKIPPED: .+') { $skipSeen = $true }
        # Forward child lines without a timer. Lowercase the display
        # copy so a deliberately failing fixture cannot trip its parent's verdict.
        # Objects not matched as progress, including failure/skip contracts, stay captured.
        if (-not [string]::IsNullOrWhiteSpace([string]$_)) {
            $display = "    fixture progress: " + ([string]$_).ToLowerInvariant()
            # A nested line capture emits its display immediately before its
            # payload. Retain the payload and avoid displaying that copy twice.
            if ($display -cne $lastForwardedProgress) { Write-Host $display }
        }
        $lastForwardedProgress = $null
        if ($AsLines) { $_ } else { $output.Add($_) }
    }
    try {
        # Line callers historically captured stdout only. Leave stderr on its
        # stream unless the caller explicitly merges it inside Command. In-process
        # errors must retain the caller's preference, including Stop.
        if ($AsLines) { & $Command | ForEach-Object $receive }
        else { & $Command 2>&1 | ForEach-Object $receive }
        # Native commands update the global variable. Do not create a caller-local
        # shadow. Before any native invocation, preserve the absent value as null.
        $nativeExit = Get-Variable -Name LASTEXITCODE -Scope Global -ErrorAction SilentlyContinue
        $exitCode = if ($null -ne $nativeExit) { $nativeExit.Value } else { $null }
        if ($skipSeen -and -not $SkipHandling) {
            throw 'Invoke-ExternalCommand captured a SKIPPED: note without a declaration; use Invoke-NestedTestFile or declare a fixture or inspection with -SkipHandling.'
        }
    } catch {
        $partialOutput = @($output.ToArray())
        # Preserve inner capture data after adding this owner's earlier output.
        if ($_.Exception.Data.Contains('CrucibleCapturedOutput')) {
            $partialOutput += @($_.Exception.Data['CrucibleCapturedOutput'])
        }
        $_.Exception.Data['CrucibleCapturedOutput'] = $partialOutput
        throw
    }
    # Completion is a real boundary even when a successful child is silent.
    $status = if ($null -eq $exitCode) { 'no native exit' } else { "exit $exitCode" }
    Write-Host ("    fixture progress: command completed ($status)")
    if ($AsLines) { return }
    return [PSCustomObject]@{ Output = ($output -join "`n"); ExitCode = $exitCode }
}

# Everything a run creates in TEMP lives under one directory, so cleaning up after a
# run is one delete instead of a pattern match per artifact kind. Before this there
# were three separate mechanisms - an age-based fixture reaper, an ownership check on
# fixture names, and a pid-liveness reclaim in the run lock - each maintaining its own
# idea of which stray TEMP entry belonged to whom.
#
# That sentence was written for item 24 and was false for two years: 88 of 98 test files built their
# fixture root straight off the machine TEMP path, at 107 sites, so the delete collected the fixtures
# of nine files and a developer's TEMP accumulated 131 directories nothing could attribute. Item 88
# made it true. It is kept honest by fixture-root-conformance.tests.ps1, which fails when a test file
# reaches TEMP without a recorded exemption - there are five exemptions and each names its own line.
# The one that matters to a reader here is item 85's fixture worktrees, which stay directly in TEMP
# because a checkout of this repository needs the depth; residue there is detected rather than
# deleted, and _worktree-fixture.ps1 states the measurement.
#
# The owning process id is in the name because ownership cannot be inferred any other
# way, and it is still needed: the runner deletes its own root in a finally, but a run
# that is KILLED never reaches that finally, and a test file invoked on its own has no
# finally to reach. Those two cases are what Test-TestRunRootOrphaned collects.
#
# CRUCIBLE_TEST_ROOT is exported so the 80-odd child processes the runner spawns share
# the parent's root rather than each making one. A child therefore never creates a
# root and never deletes one.
#
# The name is 32 characters, and it used to be 56 because the unique part was a whole guid. Those
# 24 characters were the reason nothing deep could be built under here at all: a worktree of this
# repository under a run root projected exactly 260 characters against
# examples/gobot/.crucible/templates/project/.crucible/backlog/_example_F-001_example_feature.md,
# one over the Windows limit, on a machine whose TEMP path is 46 characters - so the fixture that
# item 85 landed sits directly in TEMP instead. Item 88 moved the other 88 files, which were doing
# the same thing for no such reason, and it had to start here: none of them could move until there
# was budget to move them into.
#
# Eight hex digits rather than 32: the pid is already in the name and a root is created once per
# process, so the digits only have to separate this run from residue left by a dead process that
# happened to hold the same pid. A collision there is benign rather than unlikely-and-fatal - the
# owner is dead, New-Item -Force adopts the directory, and the run's own finally deletes both.
function Get-TestRunRoot {
    if ($env:CRUCIBLE_TEST_ROOT -and (Test-Path -LiteralPath $env:CRUCIBLE_TEST_ROOT)) {
        return $env:CRUCIBLE_TEST_ROOT
    }

    $root = Join-Path ([System.IO.Path]::GetTempPath()) ("crucible-test-run-" + $PID + "-" + [guid]::NewGuid().ToString("N").Substring(0, 8))
    New-Item -ItemType Directory -Path $root -Force | Out-Null
    $env:CRUCIBLE_TEST_ROOT = $root
    return $root
}

# One place builds a fixture root, for the reason item 88 was filed about: 88 test files built
# their own directly off the machine TEMP path, so the runner's single delete collected almost
# nothing and Test-TestRunRootOrphaned could not attribute what was left. Measured while that
# migration landed, a developer's TEMP held 131 such directories going back three months.
#
# The unique suffix is eight hex digits rather than a whole guid, and that is what pays for the
# move. A run root costs 33 characters over bare TEMP; dropping 24 characters of guid off the
# fixture's own leaf gives most of them straight back, so converting a fixture is close to
# length-neutral instead of a 33-character step towards 'Filename too long'.
#
# No path budget is enforced here, and that is a decision rather than an omission. A version of
# this function refused any root that could not hold this repository's deepest tracked path, 94
# characters. Measured against what fixtures actually write, that was the wrong number: the
# deepest path the suite produced was 211 of the 259 available, and its payload below the fixture
# root was 133 - deeper than anything in the tree, because a fixture nests an agent workspace
# inside an installed bundle. Raising the constant to 133 does not fix it either. The deepest
# payload and the longest root belong to DIFFERENT fixtures, so a single global constant is the
# product of two independent maxima: it refuses roots that would have worked while still not
# proving that the one deep fixture fits. A budget assertion needs the payload, so it belongs
# where the payload is known - Assert-FrameworkTestWorktreePathBudget in _worktree-fixture.ps1 is
# that shape, and it is the one caller that can name its own committish.
function New-TestFixtureRoot {
    param([Parameter(Mandatory = $true)][string]$NameHint)

    $safe = ($NameHint -replace '[^A-Za-z0-9]+', '-').Trim('-')
    if ([string]::IsNullOrWhiteSpace($safe)) {
        throw "New-TestFixtureRoot: -NameHint must contain at least one alphanumeric character."
    }

    $path = Join-Path (Get-TestRunRoot) ($safe + "-" + [guid]::NewGuid().ToString("N").Substring(0, 8))
    New-Item -ItemType Directory -Path $path -Force | Out-Null
    return $path
}

# Ownership is decided by Test-OwnerProcessLive in _ownership.ps1: a dead owner is proof of
# abandonment, and so is a live owner that started after the root was created, because
# Windows reuses pids. Age is still not ownership and no threshold is used here.
#
# Names that do not carry a pid are reported orphaned. The caller has already
# established the directory is a run root, and an unparseable name cannot be
# attributed to a live process by any other means.
#
# -Directory rather than -Name because the name and the creation time have to come from the
# same directory. Two parameters would let a caller pair one root's name with another's
# timestamp, and the only production caller - the reaper in run-all-tests.ps1 - already holds
# the object.
function Test-TestRunRootOrphaned {
    param([Parameter(Mandatory=$true)][System.IO.DirectoryInfo]$Directory)

    # A directory that is not there is not residue anyone can collect, and its
    # CreationTimeUtc would be the 1601 epoch - a time every live process started after, so
    # it would read as orphaned for a reason that has nothing to do with ownership.
    # [System.IO.DirectoryInfo] coerces from a string, so a caller that passes a bare name
    # reaches exactly that.
    if (-not $Directory.Exists) {
        return $false
    }

    $segments = $Directory.Name.Split("-")
    if ($segments.Count -lt 5) {
        return $true
    }

    $ownerPid = 0
    if (-not [int]::TryParse($segments[3], [ref]$ownerPid)) {
        return $true
    }

    return (-not (Test-OwnerProcessLive -OwnerPid $ownerPid -CreatedUtc $Directory.CreationTimeUtc))
}

# Fixture repos git-init into TEMP, which inherits the DEVELOPER'S global git
# config. That made the suite's behaviour a property of the machine rather than of
# the repository: on a box with core.autocrlf=true, staging an LF file warns "LF
# will be replaced by CRLF", and the fixture's working copy of a shell script turns
# CRLF on the next checkout. Roughly two dozen fixtures defended against this by
# hand; about sixty did not.
#
# GIT_CONFIG_GLOBAL replaces only the GLOBAL layer, so a test that deliberately
# sets core.autocrlf in a repo's LOCAL config still wins. Measured, not assumed -
# init-project-core.tests.ps1 depends on exactly that precedence. Setting
# GIT_CONFIG_COUNT/KEY/VALUE instead would NOT work: those rank as command-line
# config and would override the local setting, silently gutting that test.
# The config used to be written to a fixed TEMP path shared by every run. The content
# is a constant, so concurrent runs wrote identical bytes and the sharing was almost
# safe - but WriteAllText is not atomic, so a run of a second checkout could read the
# file while another was rewriting it and get a truncated config. Moving it inside the
# run root was believed to leave exactly one writer. It did not. The run root is per RUN,
# not per process, and the parallel runner exports it to every child, so the same path
# went from two occasional writers to as many as eight simultaneous ones. That claim was
# recorded here as an invariant rather than as the assumption it was, which is why the
# change that falsified it went unnoticed for so long: a reader checks a stated invariant
# against the code below it, not against the callers above it. The writer count is no
# longer what makes this safe - the publish is. See the rename in the body.
function Initialize-GitTestIsolation {
    $configPath = Join-Path (Get-TestRunRoot) "gitconfig"

    # user.*             fixtures that commit without a local identity would fail
    #                    outright once the developer's global identity is out of scope.
    # merge.autoedit     without it a fixture merge can block on an editor.
    # init.defaultBranch pinned because it is the global setting most likely to differ
    #                    between two developers, and leaving it unpinned would preserve
    #                    the exact machine-dependence this function exists to remove.
    $lines = @(
        "[core]",
        "`tautocrlf = false",
        "`tsafecrlf = false",
        "[user]",
        "`tname = Crucible Test",
        "`temail = test@crucible.invalid",
        "[merge]",
        "`tautoedit = no",
        "[init]",
        "`tdefaultBranch = master"
    )

    # Create-if-absent, published by rename. Every process that dot-sources this file
    # calls this function, and under the parallel runner up to eight of them resolve the
    # same path inside one shared run root, so the write cannot be a plain WriteAllText
    # to $configPath: that opens the destination for truncation. A sibling READING it
    # through GIT_CONFIG_GLOBAL at that moment gets a truncated config; a sibling WRITING
    # it at that moment gets "the process cannot access the file because it is being used
    # by another process" and takes an unrelated test down with it. Staging under a unique
    # name and renaming into place means the destination is only ever created whole, and
    # only ever created once. The Test-Path is an optimisation, not the guard - two
    # processes can both pass it - and the loser of the rename is right to discard its
    # copy, because the bytes are a constant and the winner wrote the same ones.
    # -PathType Leaf on both checks, because "something occupies that name" is not the
    # question being asked either time. A directory there satisfies a bare Test-Path,
    # which would skip the publish and then point GIT_CONFIG_GLOBAL at a path git cannot
    # read as a config - silently, and looking exactly like isolation.
    if (-not (Test-Path -LiteralPath $configPath -PathType Leaf)) {
        $stagePath = $configPath + ".stage-" + $PID + "-" + [guid]::NewGuid().ToString("N")
        [System.IO.File]::WriteAllText($stagePath, (($lines -join "`n") + "`n"), (New-Object System.Text.UTF8Encoding($false)))
        try {
            [System.IO.File]::Move($stagePath, $configPath)
        } catch {
            # Losing the rename is the expected outcome of a tie, not an error. Any other
            # failure leaves the destination absent, and pointing GIT_CONFIG_GLOBAL at a
            # file that does not exist would hand the suite straight back to the global
            # config of whoever is running it - the one thing this function exists to
            # prevent. So the swallow is conditional on the file being there, whoever put
            # it there.
            Remove-Item -LiteralPath $stagePath -Force -ErrorAction SilentlyContinue
            if (-not (Test-Path -LiteralPath $configPath -PathType Leaf)) { throw }
        }
    }

    $env:GIT_CONFIG_GLOBAL = $configPath
    return $configPath
}

# Recorded BEFORE the root is first used, so run-all-tests.ps1 can tell whether it
# owns the root it runs in. run-all-tests-runner.tests.ps1 starts a dozen nested
# runners inside the outer suite; each inherits CRUCIBLE_TEST_ROOT and must not delete
# the outer run's directory on its way out.
$CRUCIBLE_TEST_ROOT_CREATED = -not ($env:CRUCIBLE_TEST_ROOT -and (Test-Path -LiteralPath $env:CRUCIBLE_TEST_ROOT))

$null = Initialize-GitTestIsolation

# The bash an agent's Bash tool runs: Git Bash beside git on Windows (System32 bash is WSL),
# bash on PATH elsewhere.
function Get-TestBash {
    if ([System.Environment]::OSVersion.Platform -eq [System.PlatformID]::Win32NT) {
        $git = Get-Command git -ErrorAction SilentlyContinue
        if ($null -ne $git) {
            $dir = Split-Path -Parent $git.Source
            for ($up = 0; $up -lt 3 -and -not [string]::IsNullOrEmpty($dir); $up++) {
                foreach ($candidate in @((Join-Path $dir "bin/bash.exe"), (Join-Path $dir "usr/bin/bash.exe"))) {
                    if (Test-Path -LiteralPath $candidate -PathType Leaf) { return $candidate }
                }
                $dir = Split-Path -Parent $dir
            }
        }
        throw "Git Bash was not found beside git; the Bash transport cannot be checked."
    }
    $found = Get-Command bash -ErrorAction SilentlyContinue
    if ($null -eq $found) { throw "bash was not found on PATH; the Bash transport cannot be checked." }
    return $found.Source
}
