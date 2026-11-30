# Offline fixtures: native calls are intercepted; Gobot never runs.
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
. "$PSScriptRoot/check_selected_binary.ps1"
$nativeAdapter = ${function:Invoke-BinaryNative}
$nativeResult = & $nativeAdapter 'git' @('--version')
if ($nativeResult.Code -ne 0) { throw 'Native adapter did not capture successful inspection' }
$nativeResult = & $nativeAdapter 'missing-binary-fixture-command' @()
if ($nativeResult.Code -eq 0) { throw 'Native adapter did not preserve missing tool failure' }
$fixture = Join-Path ([IO.Path]::GetTempPath()) ('selected binary fixture ' + [guid]::NewGuid())
New-Item -ItemType Directory -Path (Join-Path $fixture 'bin') -Force | Out-Null
$original = Get-Location
$script:selected = Join-Path $fixture 'bin/gobot.exe'
$rootBinary = Join-Path $fixture 'gobot.exe'
$script:revision = '1234567890123456789012345678901234567890'
$script:baseMetadata = @(
    ($script:selected + ': go1.26.9'),
    "path`tgithub.com/allthingscode/gobot/cmd/gobot",
    "mod`tgithub.com/allthingscode/gobot`t(devel)",
    "dep`texample.org/library`tv1.0.0`thash",
    "build`tGOOS=windows", "build`tGOARCH=amd64", "build`tCGO_ENABLED=0",
    "build`tvcs=git", "build`tvcs.revision=$script:revision",
    "build`tvcs.time=2026-10-10T12:00:00Z", "build`tvcs.modified=false",
    "build`t-ldflags=-X main.commitHash=$script:revision -X main.buildDirty=false"
)
$script:baseGraph = '{"Path":"github.com/allthingscode/gobot","Main":true}' + "`n" + '{"Path":"example.org/library","Version":"v1.0.0"}'
function Assert-Binary($condition, $message) { if (-not $condition) { throw $message } }
function Invoke-BinaryNative {
    param([string]$Command, [string[]]$Arguments)
    Assert-Binary ($Command -eq 'go' -or $Command -eq 'git') 'Selected executable used as command!'
    $script:calls += ,@($Command, $Arguments)
    if ($Arguments[0] -eq 'version') {
        Assert-Binary ($Arguments.Count -eq 3 -and $Arguments[1] -eq '-m' -and $Arguments[2] -eq $script:selected) 'Wrong metadata input'
        if ($script:case -eq 'native throw') { throw 'go missing' }
        return [pscustomobject]@{ Code=$script:metadataCode; Output=$script:metadata }
    }
    if ($Command -eq 'git') { return [pscustomobject]@{ Code=$script:headCode; Output=@($script:revision) } }
    if ($Arguments[0] -eq 'env') { return [pscustomobject]@{ Code=$script:goCode; Output=@('go1.26.9') } }
    Assert-Binary (($Arguments -join ' ') -eq 'list -mod=readonly -m -json all') 'Graph must be readonly'
    return [pscustomobject]@{ Code=$script:graphCode; Output=@($script:graph) }
}
function Invoke-SecurityNative {
    param([string]$Command, [string[]]$Arguments)
    if ($Arguments[0] -eq 'version') {
        return [pscustomobject]@{ Code=0; Output=@('path golang.org/x/vuln/cmd/govulncheck', 'mod golang.org/x/vuln v1.8.0') }
    }
    Assert-Binary ($Command -ne $script:selected) 'Selected executable used as scanner!'
    Assert-Binary ($Arguments.Count -eq 2 -and $Arguments[0] -eq '-mode=binary' -and $Arguments[1] -eq $script:selected) 'Wrong scan input'
    $script:scans++
    return [pscustomobject]@{ Code=$script:scanCode; Output=@('fixture retained-symbol result') }
}
function Get-Command {
    param($Name, $CommandType, $ErrorAction)
    if ($Name -eq 'govulncheck') { return [pscustomobject]@{ Source=(Join-Path $fixture 'scanner.exe') } }
    Microsoft.PowerShell.Core\Get-Command @PSBoundParameters
}
try {
    Set-Content -LiteralPath (Join-Path $fixture 'go.mod') -Value "module github.com/allthingscode/gobot`ngo 1.26.9"
    Set-Content -LiteralPath $script:selected -Value 'inspection input only'
    Set-Content -LiteralPath $rootBinary -Value 'inspection input only'
    Set-Location $env:TEMP
    $callerLocation = (Get-Location).Path
    Assert-Binary ((Resolve-SelectedBinary $fixture) -eq $script:selected) 'bin preference/caller location'
    Set-Location $fixture
    Assert-Binary ((Resolve-SelectedBinary '.') -eq $script:selected) 'Relative root must use caller location'
    Set-Location $callerLocation
    Remove-Item -LiteralPath $script:selected
    Assert-Binary ((Resolve-SelectedBinary $fixture) -eq $rootBinary) 'root fallback'
    Remove-Item -LiteralPath $rootBinary
    foreach ($selection in @('missing', 'non-file bin', 'non-file root')) {
        if ($selection -eq 'non-file bin') { New-Item -ItemType Directory -Path $script:selected | Out-Null }
        if ($selection -eq 'non-file root') { New-Item -ItemType Directory -Path $rootBinary | Out-Null }
        $failed = $false
        try { Resolve-SelectedBinary $fixture | Out-Null } catch { $failed = $true }
        Assert-Binary $failed $selection
        if ($selection -eq 'non-file bin') { Remove-Item -LiteralPath $script:selected }
        if ($selection -eq 'non-file root') { Remove-Item -LiteralPath $rootBinary }
    }
    Set-Content -LiteralPath $script:selected -Value 'inspection input only'
    $script:scans=0
    Remove-Item -LiteralPath $script:selected
    $missingReport=@(Invoke-SelectedBinaryCheck -ProjectRoot $fixture 6>&1)
    Assert-Binary ($missingReport[-1] -ne 0 -and ($missingReport -join ' ') -match 'Missing gobot.exe') 'Missing binary preflight status'
    New-Item -ItemType Directory -Path $script:selected | Out-Null
    Set-Content -LiteralPath $rootBinary -Value 'fallback must not hide invalid preferred candidate'
    $invalidReport=@(Invoke-SelectedBinaryCheck -ProjectRoot $fixture 6>&1)
    Assert-Binary ($invalidReport[-1] -ne 0 -and ($invalidReport -join ' ') -match 'not a file') 'Non-file preferred binary status'
    Assert-Binary ($script:scans -eq 0) 'Invalid binary reached scanner'
    Remove-Item -LiteralPath $script:selected
    Set-Content -LiteralPath $script:selected -Value 'inspection input only'
    $cases = @('clean', 'dirty', 'revision', 'toolchain', 'dependency', 'replacement', 'replacement clean', 'replacement original', 'local replacement', 'omitted setting', 'omitted path', 'malformed', 'native error', 'native throw', 'finding', 'database', 'git error', 'go error', 'graph error', 'graph malformed', 'graph duplicate', 'wrong main', 'wrong module', 'wrong OS', 'wrong CGO', 'missing flags', 'missing commit', 'missing dirty', 'duplicate commit', 'duplicate dirty', 'bad commit', 'bad dirty', 'quoted flags', 'malformed quote', 'absent vcs', 'misleading vcs', 'main replacement')
    foreach ($case in $cases) {
        $script:case=$case; $script:metadata=@($script:baseMetadata); $script:graph=$script:baseGraph
        $script:metadataCode=0; $script:scanCode=0; $script:headCode=0; $script:goCode=0; $script:graphCode=0
        $script:scans=0; $script:calls=@()
        $expected=1; $expectedScans=1
        switch ($case) {
            'clean' { $expected=0 }
            'dirty' { $script:metadata=$script:metadata -replace 'main.buildDirty=false','main.buildDirty=true' }
            'revision' { $script:metadata=$script:metadata -replace $script:revision,('a' * 40) }
            'toolchain' { $script:metadata=$script:metadata -replace 'go1.26.9','go1.26.4' }
            'dependency' { $script:graph=$script:graph -replace 'v1.0.0','v1.1.0' }
            'replacement' { $script:metadata = @($script:metadata[0..3]) + @("=>`texample.org/fork`tv2.0.0") + @($script:metadata[4..11]) }
            'replacement clean' {
                $script:metadata = @($script:metadata[0..3]) + @("=>`texample.org/fork`tv2.0.0") + @($script:metadata[4..11])
                $script:graph=$script:graph -replace '"Version":"v1.0.0"','"Version":"v1.0.0","Replace":{"Path":"example.org/fork","Version":"v2.0.0"}'
                $expected=0
            }
            'replacement original' { $script:graph=$script:graph -replace '"Version":"v1.0.0"','"Version":"v1.0.0","Replace":{"Path":"example.org/fork","Version":"v2.0.0"}' }
            'local replacement' {
                $script:metadata = @($script:metadata[0..3]) + @("=>`t../local`t(devel)") + @($script:metadata[4..11])
                $script:graph=$script:graph -replace '"Version":"v1.0.0"','"Version":"v1.0.0","Replace":{"Path":"../local"}'
            }
            'omitted setting' { $script:metadata=@($script:metadata | Where-Object { $_ -notmatch 'GOARCH=' }) }
            'omitted path' { $script:metadata=@($script:metadata | Where-Object { $_ -notmatch '^path' }); $expectedScans=0 }
            'malformed' { $script:metadata+= 'build broken'; $expectedScans=0 }
            'native error' { $script:metadataCode=2; $expectedScans=0 }
            'native throw' { $expectedScans=0 }
            'finding' { $script:scanCode=3; $expected=3 }
            'database' { $script:scanCode=2; $expected=2 }
            'git error' { $script:headCode=1 }
            'go error' { $script:goCode=1 }
            'graph error' { $script:graphCode=1 }
            'graph malformed' { $script:graph='{"Path":' }
            'graph duplicate' { $script:graph += $script:graph }
            'wrong main' { $script:metadata=$script:metadata -replace '/cmd/gobot','/cmd/other' }
            'wrong module' { $script:metadata=$script:metadata -replace 'mod\s+github.com/allthingscode/gobot',"mod`twrong.org/module" }
            'wrong OS' { $script:metadata=$script:metadata -replace 'GOOS=windows','GOOS=linux' }
            'wrong CGO' { $script:metadata=$script:metadata -replace 'CGO_ENABLED=0','CGO_ENABLED=1' }
            'missing flags' { $script:metadata=@($script:metadata | Where-Object { $_ -notmatch '^-?build\s+-ldflags=' }) }
            'missing commit' { $script:metadata=$script:metadata -replace "-X main.commitHash=$script:revision ",'' }
            'missing dirty' { $script:metadata=$script:metadata -replace ' -X main.buildDirty=false','' }
            'duplicate commit' { $script:metadata=$script:metadata -replace ' -X main.buildDirty='," -X main.commitHash=$script:revision -X main.buildDirty=" }
            'duplicate dirty' { $script:metadata=$script:metadata -replace 'main.buildDirty=false','main.buildDirty=false -X main.buildDirty=false' }
            'bad commit' { $script:metadata=$script:metadata -replace "main.commitHash=$script:revision",'main.commitHash=123' }
            'bad dirty' { $script:metadata=$script:metadata -replace 'main.buildDirty=false','main.buildDirty==false' }
            'quoted flags' { $script:metadata=$script:metadata -replace '-ldflags=(.*)$','-ldflags="-s  $1"'; $expected=0 }
            'malformed quote' { $script:metadata=$script:metadata -replace '-ldflags=', '-ldflags="' }
            'absent vcs' { $script:metadata=@($script:metadata | Where-Object { $_ -notmatch '^build\s+vcs(?:\.|=)' }); $expected=0 }
            'misleading vcs' { $script:metadata=$script:metadata -replace 'vcs.modified=false','vcs.modified=true' -replace "vcs.revision=$script:revision",('vcs.revision=' + ('a' * 40)); $expected=0 }
            'main replacement' { $script:metadata = @($script:metadata[0..2]) + @("=>`t../main`t(devel)") + @($script:metadata[3..11]) }
        }
        $report=@(Invoke-SelectedBinaryCheck -ProjectRoot $fixture 6>&1)
        $result=$report[-1]
        $reportText=($report -join "`n")
        if ($case -in @('missing flags','missing commit','duplicate commit','bad commit')) { Assert-Binary ($reportText -match 'commit identity') "$case did not identify commit problem" }
        if ($case -in @('missing dirty','duplicate dirty','bad dirty')) { Assert-Binary ($reportText -match 'dirty marker') "$case did not identify dirty marker problem" }
        if ($case -eq 'dirty') { Assert-Binary ($reportText -match 'Dirty build') 'Dirty reason missing' }
        if ($case -eq 'revision') { Assert-Binary ($reportText -match 'Revision mismatch') 'Revision reason missing' }
        if ($case -eq 'git error') { Assert-Binary ($reportText -match 'git HEAD unavailable') 'Git failure reason missing' }
        if ($expected -ne 0) {
            Assert-Binary ($reportText -match 'Rebuild:.*build.ps1' -and $reportText -match 'Recheck:.*check_selected_binary.ps1') 'Missing recovery instructions'
        }
        if ($case -eq 'toolchain') { Assert-Binary ($reportText -match 'Go toolchain mismatch' -and $reportText -match 'below go.mod') 'Independent toolchain/minimum reports' }
        if ($expectedScans -eq 0) { Assert-Binary ($reportText -match 'scan not performed') 'Unreadable evidence scan status missing' }
        Assert-Binary ($result -eq $expected) "$case status: $result expected $expected"
        Assert-Binary ($script:scans -eq $expectedScans) "$case scans: $script:scans"
        Assert-Binary ((Get-Location).Path -eq $callerLocation) 'Location not restored'
        Write-Host "PASS: $case"
    }
    # Explicit literal selection must reach both inspections and never fall back.
    $explicitRelative = 'scratch space/binary[1].exe'
    $explicitPath = Join-Path $fixture $explicitRelative
    New-Item -ItemType Directory -Path (Split-Path $explicitPath -Parent) -Force | Out-Null
    Set-Content -LiteralPath $explicitPath -Value 'inspection input only'
    $script:selected = $explicitPath
    $script:case='clean'; $script:metadata=@($script:baseMetadata); $script:graph=$script:baseGraph
    $script:metadataCode=0; $script:scanCode=0; $script:headCode=0; $script:goCode=0; $script:graphCode=0; $script:scans=0; $script:calls=@()
    $report=@(Invoke-SelectedBinaryCheck -ProjectRoot $fixture -Binary $explicitRelative 6>&1)
    Assert-Binary ($report[-1] -eq 0 -and $script:scans -eq 1) 'Explicit selection did not reach both inspections'
    foreach ($invalid in @('missing[1].exe', 'scratch space')) {
        $script:calls=@(); $script:scans=0
        $report=@(Invoke-SelectedBinaryCheck -ProjectRoot $fixture -Binary $invalid 6>&1)
        Assert-Binary ($report[-1] -ne 0 -and $script:scans -eq 0 -and $script:calls.Count -eq 0) 'Invalid explicit selection reached inspection'
        Assert-Binary (($report -join ' ') -match '-Output' -and ($report -join ' ') -match '-Binary') 'Explicit recovery paths missing'
    }
    Assert-Binary ((Get-Location).Path -eq $callerLocation) 'Explicit selection did not restore location'
    # Preserve the actual early branch in a temporary launcher. A sentinel makes
    # every later runtime action fail; the fixture helper returns only a status.
    $launcherRoot=Join-Path $fixture 'launcher'
    New-Item -ItemType Directory -Path (Join-Path $launcherRoot 'scripts') -Force | Out-Null
    $launcher=Get-Content -LiteralPath (Join-Path (Split-Path $PSScriptRoot -Parent) 'start_gobot.ps1') -Raw
    $marker=$launcher.IndexOf('[Console]')
    Assert-Binary ($marker -gt 0) 'Launcher branch absent'
    $prefix=$launcher.Substring(0,$marker)
    Set-Content -LiteralPath (Join-Path $launcherRoot 'start_gobot.ps1') -Value ($prefix + "throw 'Runtime action reached'")
    foreach ($code in @(0, 3)) {
        $stub='function Invoke-SelectedBinaryCheck { param($ProjectRoot); if ($ProjectRoot -ne (Split-Path $PSScriptRoot -Parent)) { throw ''wrong project root'' }; return ' + $code + ' }'
        Set-Content -LiteralPath (Join-Path $launcherRoot 'scripts/check_selected_binary.ps1') -Value $stub
        $hostPath=(Get-Process -Id $PID).Path
        & $hostPath -NoProfile -File (Join-Path $launcherRoot 'start_gobot.ps1') -CheckBinaryOnly
        Assert-Binary ($LASTEXITCODE -eq $code) 'CheckBinaryOnly status/early exit'
    }
    # Exercise build environment restoration with fake Go/git commands. No real
    # compilation, resources, binary or service operations are performed.
    Copy-Item -LiteralPath (Join-Path $PSScriptRoot 'build.ps1') -Destination (Join-Path $launcherRoot 'scripts/build.ps1')
    $buildHarness = @'
$ErrorActionPreference = 'Stop'
function git {
    $global:LASTEXITCODE=0
    if ($args[0] -eq $script:failGit) { $global:LASTEXITCODE=1; return }
    if ($args[0] -eq 'rev-parse') { return ('a' * 40) }
    if ($args[0] -eq 'describe') { return 'fixture' }
}
function go {
    if ($args[0] -eq 'build') { $script:buildArgs = @($args) }
    if ($env:CGO_ENABLED -ne '0') { throw 'Build enabled CGO' }
    if ($script:failBuild) { throw 'fixture build failure' }
    $global:LASTEXITCODE=0
}
function Get-Command { if ($script:generateResource) { return 'goversioninfo' }; return $null }
function goversioninfo { Set-Content -LiteralPath (Join-Path $PSScriptRoot 'resource.syso') -Value 'generated' }
$script:generateResource=$true
$script:failGit=''
$env:CGO_ENABLED='1'
$script:failBuild=$false
$before=(Get-Location).Path
. (Join-Path $PSScriptRoot 'scripts/build.ps1') -Output 'scratch space/binary[1].exe'
$expectedOutput=Join-Path $PSScriptRoot 'scratch space/binary[1].exe'
if (Test-Path -LiteralPath (Join-Path $PSScriptRoot 'resource.syso')) { throw 'Generated resource retained after success' }
if ($script:buildArgs[-2] -ne $expectedOutput -or (Test-Path -LiteralPath (Join-Path $PSScriptRoot 'bin'))) { throw 'Explicit build destination incorrect' }
if ($env:CGO_ENABLED -ne '1' -or (Get-Location).Path -ne $before) { throw 'Build environment/location not restored' }
[Environment]::SetEnvironmentVariable('CGO_ENABLED', $null, 'Process')
. (Join-Path $PSScriptRoot 'scripts/build.ps1')
if ($env:CGO_ENABLED -or $script:buildArgs[-2] -ne (Join-Path $PSScriptRoot 'bin/gobot.exe')) { throw 'Default build or absent CGO environment not restored' }
Set-Content -LiteralPath (Join-Path $PSScriptRoot 'resource.syso') -Value 'existing'
. (Join-Path $PSScriptRoot 'scripts/build.ps1')
if ((Get-Content -LiteralPath (Join-Path $PSScriptRoot 'resource.syso')) -ne 'existing') { throw 'Pre-existing resource changed' }
Remove-Item -LiteralPath (Join-Path $PSScriptRoot 'resource.syso')
$env:CGO_ENABLED='1'
$script:failBuild=$true
$failed=$false
try { . (Join-Path $PSScriptRoot 'scripts/build.ps1') } catch { $failed=$true }
if (Test-Path -LiteralPath (Join-Path $PSScriptRoot 'resource.syso')) { throw 'Generated resource retained after failure' }
if (-not $failed -or $env:CGO_ENABLED -ne '1' -or (Get-Location).Path -ne $before) { throw 'Failed build environment/location not restored' }
$script:failBuild=$false
foreach ($failure in @('rev-parse', 'status')) {
    $script:failGit=$failure; $script:buildArgs=@(); $failed=$false
    try { . (Join-Path $PSScriptRoot 'scripts/build.ps1') } catch { $failed=$true }
    if (-not $failed -or $script:buildArgs.Count -ne 0) { throw "Git $failure failure permitted a build" }
}
'@
    Set-Content -LiteralPath (Join-Path $launcherRoot 'build_harness.ps1') -Value $buildHarness
    & $hostPath -NoProfile -File (Join-Path $launcherRoot 'build_harness.ps1')
    Assert-Binary ($LASTEXITCODE -eq 0) 'Pure-Go build fixture failed'
    # Build actual offline Go binaries in an outer repository and a linked nested
    # worktree with different HEADs. Only metadata and a stub scanner inspect them.
    $realHarness = @'
param($Source, $Fixture)
$ErrorActionPreference = 'Stop'
$env:GOPROXY = 'off'; $env:GOSUMDB = 'off'; $env:GOOS = 'windows'; $env:CGO_ENABLED = '0'
$repo = Join-Path $Fixture 'real-repo'
New-Item -ItemType Directory -Force (Join-Path $repo 'scripts'), (Join-Path $repo 'cmd/gobot') | Out-Null
foreach ($name in @('build.ps1','check_selected_binary.ps1','check_security.ps1')) { Copy-Item -LiteralPath (Join-Path $Source $name) -Destination (Join-Path $repo 'scripts') }
[IO.File]::WriteAllText((Join-Path $repo '.gitignore'), "nested/`n")
[IO.File]::WriteAllText((Join-Path $repo 'go.mod'), "module github.com/allthingscode/gobot`n`ngo 1.26.0`n")
[IO.File]::WriteAllText((Join-Path $repo 'cmd/gobot/main.go'), 'package main' + "`n" + 'var version, commitHash, buildDirty, buildTime string' + "`n" + 'func main() { println(version, commitHash, buildDirty, buildTime) }' + "`n")
git -C $repo init -q
git -C $repo config core.autocrlf false
git -C $repo config user.name Fixture
git -C $repo config user.email fixture@example.invalid
git -C $repo add .
git -C $repo commit -qm first
$taskHead = (git -C $repo rev-parse HEAD)
[IO.File]::WriteAllText((Join-Path $repo 'outer.txt'), 'outer')
git -C $repo add outer.txt
git -C $repo commit -qm outer
$outerHead = (git -C $repo rev-parse HEAD)
$worktree = Join-Path $repo 'nested/task'
git -C $repo worktree add --detach $worktree $taskHead
if ($LASTEXITCODE -ne 0 -or $taskHead -eq $outerHead) { throw 'Fixture worktree setup failed' }
$old = Join-Path $Fixture 'old.exe'
Push-Location $worktree
try { go build -ldflags "-X main.commitHash=$taskHead" -o $old ./cmd/gobot } finally { Pop-Location }
if ($LASTEXITCODE -ne 0 -or ((go version -m $old) -join ' ') -notmatch "vcs.revision=$outerHead") { throw 'Pre-fix nested revision mismatch not reproduced' }
function Test-RealBuild($root, $head, $dirty, $label) {
    . (Join-Path $root 'scripts/check_selected_binary.ps1')
    function Invoke-SecurityCheck { param($ToolDirectory, $BinaryPath); return 0 }
    function Get-Command { param($Name, $ErrorAction); if ($Name -ne 'goversioninfo') { Microsoft.PowerShell.Core\Get-Command @PSBoundParameters } }
    $binary = Join-Path $Fixture ($label + '.exe')
    & (Join-Path $root 'scripts/build.ps1') -Output $binary
    if ($LASTEXITCODE -ne 0) { throw "$label build failed" }
    $metadata = (go version -m $binary) -join ' '
    if ($metadata -notmatch "main.commitHash=$head" -or $metadata -notmatch "main.buildDirty=$dirty" -or $metadata -match 'vcs.revision=') { throw "$label identity incorrect: $metadata" }
    $result = Invoke-SelectedBinaryCheck -ProjectRoot $root -Binary $binary
    if (($dirty -eq 'false' -and $result -ne 0) -or ($dirty -eq 'true' -and $result -eq 0)) { throw "$label checker status $result" }
}
Test-RealBuild $worktree $taskHead 'false' 'linked-clean'
Test-RealBuild $repo $outerHead 'false' 'main-clean'
[IO.File]::AppendAllText((Join-Path $worktree 'go.mod'), "`n")
Test-RealBuild $worktree $taskHead 'true' 'tracked-dirty'
git -C $worktree checkout -- go.mod
[IO.File]::WriteAllText((Join-Path $worktree 'untracked.txt'), 'dirty')
Test-RealBuild $worktree $taskHead 'true' 'untracked-dirty'
'@
    $realHarnessPath = Join-Path $fixture 'real-harness.ps1'
    [IO.File]::WriteAllText($realHarnessPath, $realHarness, [Text.UTF8Encoding]::new($false))
    & $hostPath -NoProfile -File $realHarnessPath -Source $PSScriptRoot -Fixture $fixture
    Assert-Binary ($LASTEXITCODE -eq 0) 'Real linked-worktree fixture failed'
} finally {
    Set-Location $original
    $resolved=[IO.Path]::GetFullPath($fixture)
    if (-not $resolved.StartsWith([IO.Path]::GetFullPath([IO.Path]::GetTempPath()), [StringComparison]::OrdinalIgnoreCase)) { throw 'Unsafe fixture cleanup' }
    Remove-Item -LiteralPath $resolved -Recurse -Force
}
Write-Host 'All selected-binary offline cases passed.'
