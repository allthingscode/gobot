# Tests for the shared install manifest helper.

$ErrorActionPreference = "Stop"
$REPO_ROOT = (Resolve-Path -Path "$PSScriptRoot/../..").Path
. (Join-Path $PSScriptRoot '_harness.ps1')
. (Join-Path $PSScriptRoot '_fixtures.ps1')
. (Join-Path $REPO_ROOT "powershell/lib/platform.ps1")
$HELPER = Join-Path $REPO_ROOT "powershell/lib/install-manifest.ps1"
. $HELPER

$results = @()

$tempRoot = New-TestFixtureRoot -NameHint "manifest-test"

$expectedScaffoldCount = @(Invoke-ExternalCommand -AsLines { git -C $REPO_ROOT ls-files templates/project/.crucible }).Count

try {
    $results += Run-Test -Name "Item 415 bundle comparison follows committed shipped content" -Body {
        $framework = Join-Path $tempRoot "staleness-framework"
        New-Item -ItemType Directory -Path $framework -Force | Out-Null
        $null = Invoke-ExternalCommand { git -C $framework init --quiet }
        $null = Invoke-ExternalCommand { git -C $framework config user.name Test }
        $null = Invoke-ExternalCommand { git -C $framework config user.email test@example.com }
        Copy-Item -LiteralPath (Join-Path $REPO_ROOT "install-manifest.json") -Destination $framework

        # Build only this disposable repo's index and commits with plumbing; never
        # stage or commit anything in the framework worktree under test.
        function Set-StalenessFixtureFile {
            param([string]$Path, [string]$Content)
            $file = Join-Path $framework $Path
            $null = New-Item -ItemType Directory -Path (Split-Path -Parent $file) -Force
            [IO.File]::WriteAllText($file, $Content)
            $blob = (Invoke-ExternalCommand -AsLines { git -C $framework hash-object -w -- $file }).Trim()
            $null = Invoke-ExternalCommand { git -C $framework update-index --add --cacheinfo "100644,$blob,$Path" }
        }
        function New-StalenessFixtureCommit {
            param([string]$Parent = "")
            $tree = (Invoke-ExternalCommand -AsLines { git -C $framework write-tree }).Trim()
            $parents = if ($Parent) { @('-p', $Parent) } else { @() }
            return (Invoke-ExternalCommand -AsLines { git -C $framework -c commit.gpgSign=false commit-tree $tree @parents -m fixture }).Trim()
        }

        Set-StalenessFixtureFile "install-manifest.json" (Get-Content -LiteralPath (Join-Path $framework "install-manifest.json") -Raw)
        Set-StalenessFixtureFile "VERSION" "1.0.0`n"
        Set-StalenessFixtureFile "docs/shipped.md" "original`n"
        $installed = New-StalenessFixtureCommit
        Assert-Result "Item 415 identical commits are current" (-not (Test-FrameworkBundleStale $framework $installed $installed)) "identical content warned"

        Set-StalenessFixtureFile "powershell/gates/check-ascii.ps1" "maintainer change`n"
        Set-StalenessFixtureFile "powershell/sync-example-mirror.ps1" "dev-only`n"
        Set-StalenessFixtureFile "docs/investigations/note.md" "dev-only`n"
        $unshipped = New-StalenessFixtureCommit $installed
        Assert-Result "Item 415 unshipped commits are current" (-not (Test-FrameworkBundleStale $framework $installed $unshipped)) "unshipped content warned"

        Set-StalenessFixtureFile "docs/shipped.md" "changed`n"
        $modified = New-StalenessFixtureCommit $unshipped
        Assert-Result "Item 415 shipped modification warns" (Test-FrameworkBundleStale $framework $installed $modified) "shipped modification was missed"
        Set-StalenessFixtureFile "docs/shipped.md" "original`n"
        $reverted = New-StalenessFixtureCommit $modified
        Assert-Result "Item 415 reverted content is current" (-not (Test-FrameworkBundleStale $framework $installed $reverted)) "net identical content warned"

        Set-StalenessFixtureFile "docs/added.md" "new`n"
        $added = New-StalenessFixtureCommit $reverted
        Assert-Result "Item 415 shipped addition warns" (Test-FrameworkBundleStale $framework $installed $added) "shipped addition was missed"
        $null = Invoke-ExternalCommand { git -C $framework update-index --force-remove -- docs/shipped.md docs/added.md }
        $deleted = New-StalenessFixtureCommit $added
        Assert-Result "Item 415 shipped deletion warns" (Test-FrameworkBundleStale $framework $installed $deleted) "shipped deletion was missed"
        [IO.File]::WriteAllText((Join-Path $framework "VERSION"), "dirty`n")
        Assert-Result "Item 415 comparison ignores working tree" (-not (Test-FrameworkBundleStale $framework $installed $unshipped)) "working-tree content affected commit comparison"
        Assert-Result "Item 415 missing installed commit warns" (Test-FrameworkBundleStale $framework ('0' * 40) $installed) "missing commit suppressed warning"
        Assert-Result "Item 415 missing head warns" (Test-FrameworkBundleStale $framework $installed "") "missing HEAD suppressed warning"
        Assert-Result "Item 415 git error warns" (Test-FrameworkBundleStale $tempRoot $installed $unshipped) "non-repository suppressed warning"
    }

    # Guards the counts below against vacuous green: if the scaffold tree ever reads as
    # empty, every count comparison would agree at 0 and prove nothing.
    $results += Run-Test -Name "Expected scaffold count derived from framework tree is non-zero" -Body {
        Assert-Result -Name "derived scaffold count non-zero" -Condition ($expectedScaffoldCount -gt 0) -FailureMessage "Failed to derive scaffold count from framework via git ls-files templates/project/.crucible"
    }

    $results += Run-Test -Name "Manifest loads and helper functions are exposed" -Body {
        $manifest = Get-InstallManifest -FrameworkRoot $REPO_ROOT
        Assert-Result -Name "scaffold source" -Condition ($manifest.scaffold_source -eq "templates/project/.crucible") -FailureMessage "unexpected scaffold_source"
        Assert-Result -Name "root manifest file" -Condition (@($manifest.root_files) -contains "install-manifest.json") -FailureMessage "install-manifest.json should be installed as runtime content"
        foreach ($functionName in "Get-InstallManifest", "Get-FrameworkOwnedFiles", "Convert-FrameworkPathToAdopter", "Test-AdopterOwnedPath", "Test-NestedCrucibleRuntimePath", "Test-ScaffoldTemplateComplete") {
            Assert-Result -Name "function $functionName" -Condition ($null -ne (Get-Command $functionName -ErrorAction SilentlyContinue)) -FailureMessage "missing helper function"
        }
    }

    $results += Run-Test -Name "Get-FrameworkOwnedFiles walk vs AtCommit HEAD parity for scaffold snapshot" -Body {
        $manifest = Get-InstallManifest -FrameworkRoot $REPO_ROOT
        $scaffoldPrefix = (ConvertTo-ManifestRelativePath -Path ([string]$manifest.scaffold_source)).TrimEnd("/") + "/"
        $walkFiles = @(Get-FrameworkOwnedFiles -FrameworkRoot $REPO_ROOT | Where-Object { $_.StartsWith($scaffoldPrefix, [System.StringComparison]::OrdinalIgnoreCase) })
        $gitFiles = @(Get-FrameworkOwnedFiles -FrameworkRoot $REPO_ROOT -AtCommit "HEAD" | Where-Object { $_.StartsWith($scaffoldPrefix, [System.StringComparison]::OrdinalIgnoreCase) })
        Assert-Result -Name "scaffold walk count" -Condition ($walkFiles.Count -eq $expectedScaffoldCount) -FailureMessage ("expected " + $expectedScaffoldCount + " scaffold walk files, got " + $walkFiles.Count)
        Assert-Result -Name "scaffold git count" -Condition ($gitFiles.Count -eq $walkFiles.Count) -FailureMessage ("expected scaffold git count " + $walkFiles.Count + ", got " + $gitFiles.Count)
        $diff = @(Compare-Object -ReferenceObject $walkFiles -DifferenceObject $gitFiles)
        Assert-Result -Name "walk and git scaffold files match" -Condition ($null -eq $diff -or $diff.Count -eq 0) -FailureMessage ("scaffold file mismatch between walk and git: " + ($diff | Format-Table | Out-String))
    }

    $results += Run-Test -Name "Fresh install ships scaffold snapshot and self-hosts downstream init" -Body {
        $gen1Root = Join-Path $tempRoot "gen1-adopter"
        $script = Join-Path $REPO_ROOT "powershell/init-project.ps1"
        $output1 = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $script -ProjectRoot $gen1Root -ProjectName "Gen1 Adopter" -Description "Gen1" -Language go -Quiet 2>&1 })
        Assert-Result -Name "gen1 install exit" -Condition ($LASTEXITCODE -eq 0) -FailureMessage ("gen1 install failed: " + ($output1 -join "`n"))

        $snapshotConfigFile = Join-Path $gen1Root ".crucible\templates\project\.crucible\config.yaml"
        Assert-Result -Name "snapshot config.yaml exists" -Condition (Test-Path -LiteralPath $snapshotConfigFile) -FailureMessage "fresh install missing .crucible/templates/project/.crucible/config.yaml"

        $scaffoldSnapshotDir = Join-Path $gen1Root ".crucible\templates\project\.crucible"
        $scaffoldFiles = @(Get-ChildItem -LiteralPath $scaffoldSnapshotDir -Force -Recurse -File)
        Assert-Result -Name "all scaffold files present" -Condition ($scaffoldFiles.Count -eq $expectedScaffoldCount) -FailureMessage ("expected " + $expectedScaffoldCount + " scaffold files in snapshot, got " + $scaffoldFiles.Count)

        # Self-hosting check (Generation 2 from Generation 1's bundled installer)
        $gen2Root = Join-Path $tempRoot "gen2-adopter"
        $gen1InitScript = Join-Path $gen1Root ".crucible\powershell\init-project.ps1"
        $output2 = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $gen1InitScript -ProjectRoot $gen2Root -ProjectName "Gen2 Adopter" -Description "Gen2" -Language go -Quiet 2>&1 })
        Assert-Result -Name "gen2 install exit" -Condition ($LASTEXITCODE -eq 0) -FailureMessage ("gen2 self-hosting install failed: " + ($output2 -join "`n"))

        $gen2Config = Join-Path $gen2Root ".crucible\config.yaml"
        Assert-Result -Name "gen2 config.yaml exists" -Condition (Test-Path -LiteralPath $gen2Config) -FailureMessage "gen2 install missing .crucible/config.yaml"
        $gen2SnapshotConfig = Join-Path $gen2Root ".crucible\templates\project\.crucible\config.yaml"
        Assert-Result -Name "gen2 snapshot config.yaml exists" -Condition (Test-Path -LiteralPath $gen2SnapshotConfig) -FailureMessage "gen2 install missing nested scaffold snapshot"
    }

    $results += Run-Test -Name "Nested .crucible runtime directories remain excluded from shipping" -Body {
        # Seeded in a copy: the real powershell/.crucible/ is not ignored, so junk there
        # is listed by parallel repository scans and can vanish before they read it.
        $framework = New-InstallSourceCopy -Destination (Join-Path $tempRoot "junk-framework")
        $junkDir = Join-Path $framework "powershell\.crucible"
        $junkFile = Join-Path $junkDir "junk.txt"
        New-Item -ItemType Directory -Path $junkDir -Force | Out-Null
        Set-Content -LiteralPath $junkFile -Value "runtime junk" -Encoding UTF8

        $ownedFiles = @(Get-FrameworkOwnedFiles -FrameworkRoot $framework)
        Assert-Result -Name "copy enumerates framework files" -Condition ($ownedFiles -contains "powershell/init-project.ps1") -FailureMessage "the copied framework enumerated no installer, so the exclusion below proves nothing"
        Assert-Result -Name "junk excluded from Get-FrameworkOwnedFiles" -Condition ($ownedFiles -notcontains "powershell/.crucible/junk.txt") -FailureMessage "expected powershell/.crucible/junk.txt to be excluded from framework-owned files"

        $guardInstallRoot = Join-Path $tempRoot "guard-install-check"
        $script = Join-Path $framework "powershell/init-project.ps1"
        $output = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $script -ProjectRoot $guardInstallRoot -ProjectName "Guard Check" -Quiet 2>&1 })
        Assert-Result -Name "guard install exit" -Condition ($LASTEXITCODE -eq 0) -FailureMessage ("guard check install failed: " + ($output -join "`n"))

        $installedJunkPath = Join-Path $guardInstallRoot ".crucible/powershell/.crucible/junk.txt"
        Assert-Result -Name "junk excluded from fresh install" -Condition (-not (Test-Path -LiteralPath $installedJunkPath)) -FailureMessage "expected powershell/.crucible/junk.txt to not be copied during initialization"
    }

    $results += Run-Test -Name "Framework-owned files map to files produced by a fresh install" -Body {
        $installRoot = Join-Path $tempRoot "manifest-install"
        $script = Join-Path $REPO_ROOT "powershell/init-project.ps1"
        $output = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $script -ProjectRoot $installRoot -ProjectName "Manifest Test" -Quiet 2>&1 })
        Assert-Result -Name "install exit" -Condition ($LASTEXITCODE -eq 0) -FailureMessage ("install failed: " + ($output -join "`n"))

        $manifest = Get-InstallManifest -FrameworkRoot $REPO_ROOT
        $ownedFiles = @(Get-FrameworkOwnedFiles -FrameworkRoot $REPO_ROOT)
        Assert-Result -Name "owned files nonempty" -Condition ($ownedFiles.Count -gt 20) -FailureMessage "expected framework-owned files"
        foreach ($sourcePath in $ownedFiles) {
            $adopterPath = Convert-FrameworkPathToAdopter -SourcePath $sourcePath -Manifest $manifest
            $installedPath = Join-Path (Join-Path $installRoot ".crucible") $adopterPath
            Assert-Result -Name "installed $adopterPath" -Condition (Test-Path -LiteralPath $installedPath) -FailureMessage ("fresh install missing mapped file " + $adopterPath)
        }
    }

    $results += Run-Test -Name "Framework-development-only tests are excluded from shipping" -Body {
        # More than one probe, and the second one is the reason. This test named only
        # examples-mirror-sync.tests.ps1, which proves the MECHANISM works but says nothing
        # about any other file's membership: dropping framework-gitignore.tests.ps1 from
        # $devOnlyPaths left this entire suite green, and the only thing that noticed was
        # examples-mirror-sync.tests.ps1 reporting it as mirror drift - a true failure for a
        # misleading reason. A file that ships when it must not should fail the test named
        # after shipping. Add a probe here when a dev-only path would break an adopter.
        $devOnlyProbes = @(
            "powershell/tests/examples-mirror-sync.tests.ps1",
            "scripts/update-test-weights.ps1",
            # Asserts against the framework repo's own .gitignore; in a bundle $REPO_ROOT is
            # the bundle root, so shipping it fails for every adopter. Item 84.
            "powershell/tests/framework-gitignore.tests.ps1"
        )

        $ownedFiles = @(Get-FrameworkOwnedFiles -FrameworkRoot $REPO_ROOT)
        # Get-FrameworkOwnedFiles applies Test-FrameworkDevOnlyFile twice, once per branch: the
        # working-tree walk and the -AtCommit ls-tree. Only the walk was asserted, so deleting the
        # filter from the commit branch alone passed the whole suite - a provenance manifest would
        # have started claiming the framework ships its own dev-only tests. Assert both branches.
        $ownedAtCommit = @(Get-FrameworkOwnedFiles -FrameworkRoot $REPO_ROOT -AtCommit "HEAD")

        foreach ($devOnlyTest in $devOnlyProbes) {
            Assert-Result -Name "excluded from Get-FrameworkOwnedFiles: $devOnlyTest" -Condition ($ownedFiles -notcontains $devOnlyTest) -FailureMessage ("expected " + $devOnlyTest + " to be excluded from framework-owned files")
            Assert-Result -Name "excluded from Get-FrameworkOwnedFiles -AtCommit: $devOnlyTest" -Condition ($ownedAtCommit -notcontains $devOnlyTest) -FailureMessage ("expected " + $devOnlyTest + " to be excluded from framework-owned files at a commit")
        }

        $installRoot = Join-Path $tempRoot "manifest-install-check"
        $script = Join-Path $REPO_ROOT "powershell/init-project.ps1"
        $output = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $script -ProjectRoot $installRoot -ProjectName "Exclusion Check" -Quiet 2>&1 })
        Assert-Result -Name "install exit" -Condition ($LASTEXITCODE -eq 0) -FailureMessage ("install failed: " + ($output -join "`n"))

        foreach ($devOnlyTest in $devOnlyProbes) {
            $installedDevTestPath = Join-Path $installRoot (".crucible/" + $devOnlyTest)
            Assert-Result -Name "excluded from fresh install: $devOnlyTest" -Condition (-not (Test-Path -LiteralPath $installedDevTestPath)) -FailureMessage ("expected " + $devOnlyTest + " to not be copied during initialization")
        }
    }

    $results += Run-Test -Name "Manifest path mapping covers scaffold and copied dirs" -Body {
        $manifest = Get-InstallManifest -FrameworkRoot $REPO_ROOT
        Assert-Result -Name "scaffold mapping" -Condition ((Convert-FrameworkPathToAdopter -SourcePath "templates/project/.crucible/README.md" -Manifest $manifest) -eq "README.md") -FailureMessage "scaffold path did not flatten"
        Assert-Result -Name "root file mapping" -Condition ((Convert-FrameworkPathToAdopter -SourcePath "install-manifest.json" -Manifest $manifest) -eq "install-manifest.json") -FailureMessage "root file path did not map into installed bundle root"
        foreach ($dir in @($manifest.copied_dirs)) {
            $source = ([string]$dir).TrimEnd("/") + "/example.txt"
            $expected = $source
            Assert-Result -Name "copied dir $dir" -Condition ((Convert-FrameworkPathToAdopter -SourcePath $source -Manifest $manifest) -eq $expected) -FailureMessage "copied dir mapping changed"
        }
    }

    $results += Run-Test -Name "Adopter-owned excludes match only protected paths" -Body {
        $manifest = Get-InstallManifest -FrameworkRoot $REPO_ROOT
        foreach ($excluded in @("config.yaml", "backlog/F-001.md", "session/run.log", "research/notes.md", ".gemini/cache", ".private/secret", ".agent-workspaces/wt/file.txt")) {
            Assert-Result -Name "excluded $excluded" -Condition (Test-AdopterOwnedPath -RelativePath $excluded -Manifest $manifest) -FailureMessage "expected adopter-owned match"
        }
        foreach ($included in @("README.md", "docs/updating.md", "powershell/crucible.ps1", "prompts/README.md", "standards/scorecard-TEMPLATE.md")) {
            Assert-Result -Name "included $included" -Condition (-not (Test-AdopterOwnedPath -RelativePath $included -Manifest $manifest)) -FailureMessage "unexpected adopter-owned match"
        }
    }

    $results += Run-Test -Name "Test-ScaffoldTemplateComplete validates scaffold source integrity" -Body {
        $check = Test-ScaffoldTemplateComplete -FrameworkRoot $REPO_ROOT
        Assert-Result -Name "framework repo scaffold is complete" -Condition ($check.IsComplete -eq $true) -FailureMessage ("expected complete scaffold in framework repo, missing: " + ($check.MissingFiles -join ", "))
        Assert-Result -Name "framework repo scaffold is authoritative" -Condition ($check.IsAuthoritative -eq $true) -FailureMessage "expected framework repo scaffold check to be authoritative"
        Assert-Result -Name "framework repo scaffold source is authoritative" -Condition ($check.Source -in @("provenance", "git")) -FailureMessage ("expected framework repo scaffold source to be provenance or git, got " + $check.Source)

        $corruptTemp = Join-Path $tempRoot "corrupt-scaffold"
        New-Item -ItemType Directory -Path (Join-Path $corruptTemp "templates/project/.crucible") -Force | Out-Null
        New-Item -ItemType Directory -Path (Join-Path $corruptTemp "templates/project/.crucible/backlog") -Force | Out-Null
        Copy-Item -LiteralPath (Join-Path $REPO_ROOT "install-manifest.json") -Destination (Join-Path $corruptTemp "install-manifest.json") -Force
        Set-Content -LiteralPath (Join-Path $corruptTemp "templates/project/.crucible/README.md") -Value "only readme" -Encoding UTF8

        $corruptCheck = Test-ScaffoldTemplateComplete -FrameworkRoot $corruptTemp
        Assert-Result -Name "corrupt scaffold reported as non-authoritative" -Condition ($corruptCheck.IsAuthoritative -eq $false) -FailureMessage "expected scaffold in temp directory without git or provenance to be non-authoritative"
        Assert-Result -Name "corrupt scaffold source is disk-walk" -Condition ($corruptCheck.Source -eq "disk-walk") -FailureMessage ("expected source disk-walk, got " + $corruptCheck.Source)

        # A disk walk cannot detect a gutted scaffold: expected is derived from the same
        # directory being tested. Pair the gutted scaffold with a provenance manifest so
        # the file comparison has an independent expectation and must do real work.
        $provTemp = Join-Path $tempRoot "provenance-scaffold"
        New-Item -ItemType Directory -Path (Join-Path $provTemp "templates/project/.crucible/backlog") -Force | Out-Null
        Copy-Item -LiteralPath (Join-Path $REPO_ROOT "install-manifest.json") -Destination (Join-Path $provTemp "install-manifest.json") -Force
        Set-Content -LiteralPath (Join-Path $provTemp "templates/project/.crucible/README.md") -Value "only readme" -Encoding UTF8

        $realManifest = Get-InstallManifest -FrameworkRoot $REPO_ROOT
        $scaffoldPrefix = (([string]$realManifest.scaffold_source).TrimEnd("/")) + "/"
        $realScaffold = @((Get-ExpectedScaffoldFiles -FrameworkRoot $REPO_ROOT -Manifest $realManifest).Files)
        $provFiles = New-Object PSObject
        foreach ($rel in $realScaffold) {
            Add-Member -InputObject $provFiles -MemberType NoteProperty -Name ($scaffoldPrefix + $rel) -Value "0000000000000000000000000000000000000000"
        }
        $provManifest = New-Object PSObject
        Add-Member -InputObject $provManifest -MemberType NoteProperty -Name "files" -Value $provFiles
        Write-ProvenanceManifest -BundleRoot $provTemp -ProvenanceManifest $provManifest | Out-Null

        $provCheck = Test-ScaffoldTemplateComplete -FrameworkRoot $provTemp
        Assert-Result -Name "provenance-backed check uses provenance source" -Condition ($provCheck.Source -eq "provenance") -FailureMessage ("expected source provenance, got " + $provCheck.Source)
        Assert-Result -Name "provenance-backed check is authoritative" -Condition ($provCheck.IsAuthoritative -eq $true) -FailureMessage "expected provenance-backed scaffold check to be authoritative"
        Assert-Result -Name "gutted scaffold detected as incomplete" -Condition ($provCheck.IsComplete -eq $false) -FailureMessage "gutted scaffold with a provenance manifest was reported as complete"
        Assert-Result -Name "gutted scaffold reports missing files" -Condition ($provCheck.MissingFiles.Count -gt 1) -FailureMessage ("expected more than one missing file, got " + $provCheck.MissingFiles.Count)
        Assert-Result -Name "gutted scaffold expected count matches framework scaffold" -Condition ($provCheck.ExpectedCount -eq $realScaffold.Count) -FailureMessage ("expected " + $realScaffold.Count + " expected files, got " + $provCheck.ExpectedCount)
        Assert-Result -Name "gutted scaffold on-disk count is 1" -Condition ($provCheck.OnDiskCount -eq 1) -FailureMessage ("expected 1 file on disk, got " + $provCheck.OnDiskCount)

        # The hardcoded backlog/ directory check is the only guard that survives a pure
        # disk walk, so it needs a fixture that actually omits the directory.
        $noBacklogTemp = Join-Path $tempRoot "no-backlog-scaffold"
        New-Item -ItemType Directory -Path (Join-Path $noBacklogTemp "templates/project/.crucible") -Force | Out-Null
        Copy-Item -LiteralPath (Join-Path $REPO_ROOT "install-manifest.json") -Destination (Join-Path $noBacklogTemp "install-manifest.json") -Force
        Set-Content -LiteralPath (Join-Path $noBacklogTemp "templates/project/.crucible/README.md") -Value "only readme" -Encoding UTF8

        $noBacklogCheck = Test-ScaffoldTemplateComplete -FrameworkRoot $noBacklogTemp
        Assert-Result -Name "missing backlog directory detected as incomplete" -Condition ($noBacklogCheck.IsComplete -eq $false) -FailureMessage "scaffold without a backlog directory was reported as complete"
        Assert-Result -Name "missing backlog directory reported by name" -Condition ($noBacklogCheck.MissingFiles -contains "backlog/") -FailureMessage ("expected backlog/ in MissingFiles, got: " + ($noBacklogCheck.MissingFiles -join ", "))

        # An absent scaffold directory yields no expectation from any source, so it reports
        # "none" rather than claiming a disk walk that never ran.
        $noScaffoldTemp = Join-Path $tempRoot "no-scaffold"
        New-Item -ItemType Directory -Path $noScaffoldTemp -Force | Out-Null
        Copy-Item -LiteralPath (Join-Path $REPO_ROOT "install-manifest.json") -Destination (Join-Path $noScaffoldTemp "install-manifest.json") -Force

        $noScaffoldCheck = Test-ScaffoldTemplateComplete -FrameworkRoot $noScaffoldTemp
        Assert-Result -Name "missing scaffold directory is incomplete" -Condition ($noScaffoldCheck.IsComplete -eq $false) -FailureMessage "missing scaffold directory was reported as complete"
        Assert-Result -Name "missing scaffold directory source is none" -Condition ($noScaffoldCheck.Source -eq "none") -FailureMessage ("expected source none, got " + $noScaffoldCheck.Source)
        Assert-Result -Name "missing scaffold directory is non-authoritative" -Condition ($noScaffoldCheck.IsAuthoritative -eq $false) -FailureMessage "expected missing scaffold directory to be non-authoritative"
    }

    # The shipped manifest happens to produce no colliding adopter paths, so the de-duplication in
    # Get-AdopterBundlePath was dead code: removing the guard, and making its comparer
    # case-sensitive, both left all 221 paths and every test green. The collision is one manifest
    # edit away - the scaffold's README.md already flattens to the bundle root, so adding a
    # framework-root README.md to root_files aims two sources at one destination. Duplicates there
    # would make the mirror copy a file twice and the provenance manifest hash whichever source
    # enumerated last.
    $results += Run-Test -Name "Two sources mapping to one adopter path yield one bundle entry" -Body {
        $fixture = Join-Path $tempRoot "bundle-path-collision"
        foreach ($rel in @("templates/project/.crucible", "docs")) {
            New-Item -ItemType Directory -Path (Join-Path $fixture $rel) -Force | Out-Null
        }
        $utf8 = [System.Text.UTF8Encoding]::new($false)
        [System.IO.File]::WriteAllText((Join-Path $fixture "install-manifest.json"), @'
{
  "scaffold_source": "templates/project/.crucible",
  "root_files": ["README.md"],
  "copied_dirs": ["docs"],
  "renamed_paths": [],
  "adopter_owned_excludes": ["config.yaml"]
}
'@, $utf8)
        [System.IO.File]::WriteAllText((Join-Path $fixture "README.md"), "framework root readme`n", $utf8)
        [System.IO.File]::WriteAllText((Join-Path $fixture "templates/project/.crucible/README.md"), "scaffold readme`n", $utf8)
        [System.IO.File]::WriteAllText((Join-Path $fixture "docs/guide.md"), "guide`n", $utf8)

        $manifest = Get-InstallManifest -FrameworkRoot $fixture
        $entries = @(Get-AdopterBundlePath -FrameworkRoot $fixture -Manifest $manifest)
        $readme = @($entries | Where-Object { $_.AdopterPath -eq "README.md" })
        Assert-Result -Name "collision is actually set up" -Condition ($readme.Count -ge 1) -FailureMessage (
            "the fixture produced no README.md entry, so it does not exercise the collision: " + (($entries | ForEach-Object { $_.AdopterPath }) -join ","))
        Assert-Result -Name "README.md appears once" -Condition ($readme.Count -eq 1) -FailureMessage (
            "two sources mapped to README.md and both were returned: " + (($readme | ForEach-Object { $_.SourcePath }) -join ", "))

        $paths = @($entries | ForEach-Object { $_.AdopterPath })
        $dupes = @($paths | Group-Object | Where-Object { $_.Count -gt 1 } | ForEach-Object { $_.Name })
        Assert-Result -Name "no duplicate adopter paths at all" -Condition ($dupes.Count -eq 0) -FailureMessage (
            "duplicate adopter paths returned: " + ($dupes -join ","))
    }

    $results += Run-Test -Name "Rename map reads the shipped manifest and every destination exists" -Body {
        $manifest = Get-InstallManifest -FrameworkRoot $REPO_ROOT
        $map = Get-SupersededRenameMap -Manifest $manifest
        Assert-Result -Name "map is non-empty" -Condition ($map.Count -gt 0) -FailureMessage "the shipped manifest declares no renames, so nothing below proves anything"
        foreach ($from in $map.Keys) {
            # A destination that does not exist would make the entry unenforceable: the
            # update corroborates the map against HEAD and would silently fall back to
            # review-removal, which is the behaviour the map exists to replace.
            Assert-Result -Name ("destination exists for " + $from) `
                -Condition (Test-Path -LiteralPath (Join-Path $REPO_ROOT $map[$from]) -PathType Leaf) `
                -FailureMessage ("renamed_paths maps " + $from + " to " + $map[$from] + ", which does not exist")
            Assert-Result -Name ("source is gone for " + $from) `
                -Condition (-not (Test-Path -LiteralPath (Join-Path $REPO_ROOT $from) -PathType Leaf)) `
                -FailureMessage ($from + " is still present, so it was not renamed away")
        }
    }

    $results += Run-Test -Name "Rename map treats an absent renamed_paths key as no renames" -Body {
        $manifest = [pscustomobject]@{ scaffold_source = "x"; root_files = @(); copied_dirs = @("docs"); adopter_owned_excludes = @() }
        $map = Get-SupersededRenameMap -Manifest $manifest
        Assert-Result -Name "empty map" -Condition ($map.Count -eq 0) -FailureMessage "a manifest without renamed_paths should yield no renames"
    }

    $results += Run-Test -Name "Rename map rejects malformed entries" -Body {
        $blank = [pscustomobject]@{ renamed_paths = @([pscustomobject]@{ from = "a/b.ps1"; to = "" }) }
        $threwOnBlank = $false
        try { $null = Get-SupersededRenameMap -Manifest $blank } catch { $threwOnBlank = $true }
        Assert-Result -Name "blank destination throws" -Condition $threwOnBlank -FailureMessage "an entry with an empty 'to' was accepted"

        $self = [pscustomobject]@{ renamed_paths = @([pscustomobject]@{ from = "a/b.ps1"; to = "a/b.ps1" }) }
        $threwOnSelf = $false
        try { $null = Get-SupersededRenameMap -Manifest $self } catch { $threwOnSelf = $true }
        Assert-Result -Name "self rename throws" -Condition $threwOnSelf -FailureMessage "an entry renaming a path to itself was accepted"
    }

    # Item 302: the file was placed under the git root by a bare prefix match, so a path in
    # the sibling directory proj2 was asked of proj's ignore rules as 2/<file>.
    $results += Run-Test -Name "A path in a sibling-prefixed directory is not judged by the project's ignore rules" -Body {
        $project = Join-Path $tempRoot "gitignored-sibling/proj"
        $bundle = Join-Path $project ".crucible"
        New-Item -ItemType Directory -Path $bundle, (Join-Path $tempRoot "gitignored-sibling/proj2") -Force | Out-Null
        $null = Invoke-ExternalCommand -AsLines { git init --quiet $project 2>$null }
        [System.IO.File]::WriteAllText((Join-Path $project ".gitignore"), "/2/`n/local/`n", (New-Object System.Text.UTF8Encoding($false)))
        Assert-Result -Name "an ignored path inside the project is reported" -Condition (Test-CrucibleGitIgnored -BundleRoot $bundle -RelativePath "../local/a.txt") -FailureMessage "the fixture's ignore rule did not apply inside the project, so the check below is vacuous"
        Assert-Result -Name "a sibling path is not ignored by the project" -Condition (-not (Test-CrucibleGitIgnored -BundleRoot $bundle -RelativePath "../../proj2/ignored.txt")) -FailureMessage "a path outside the git root was judged against its ignore rules"
    }
} finally {
    Remove-Item -LiteralPath $tempRoot -Recurse -Force -ErrorAction SilentlyContinue
}

$failed = @($results | Where-Object { -not $_ }).Count
if ($failed -gt 0) {
    Write-Host ("`n$failed install manifest test(s) failed.") -ForegroundColor Red
    exit 1
}
Write-Host "`nAll install manifest tests passed." -ForegroundColor Green
exit 0
