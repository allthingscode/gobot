param(
    [Parameter(Mandatory=$false)][string]$ConfigPath = ".crucible/config.yaml",
    [Parameter(Mandatory=$false)][switch]$Quiet
)

$ErrorActionPreference = "Stop"
trap {
    [Console]::Error.WriteLine($_.Exception.Message)
    exit 2
}
$errors = @()
$warnings = @()

function Write-Result {
    param(
        [Parameter(Mandatory=$false)][string]$Message = "",
        [string]$ForegroundColor = "White"
    )
    if (-not $Quiet) {
        Write-Host $Message -ForegroundColor $ForegroundColor
    }
}

# Use the runtime's config parser so supported formatting and visible keys agree
# between validation and execution.
. (Join-Path $PSScriptRoot "lib/config-helpers.ps1")

if (-not (Test-Path -LiteralPath $ConfigPath)) {
    Write-Result ("CONFIG VALIDATION FAILED: file not found: " + $ConfigPath) -ForegroundColor Red
    exit 2
}

$ConfigPath = (Resolve-FilesystemPath -Path (Resolve-Path -LiteralPath $ConfigPath))
$content = Get-Content -LiteralPath $ConfigPath -Raw -Encoding UTF8
$entries = @(Get-ConfigEntries -Content $content)

# A warning, not an error: validating an edit before committing it is the normal loop.
# The checks runner is the enforcement point and refuses the same state. Item 254.
$commitState = Get-ConfigCommitState -ProjectRoot (Split-Path -Parent (Split-Path -Parent $ConfigPath)) -ConfigPath $ConfigPath
if ($commitState.Status -ne "committed") {
    $warnings += ("run-isolated-checks.ps1 refuses this config until it is committed: " + $commitState.Message)
}

# A key that is present but unreadable is reported as such. Treating it as absent is
# what let a malformed value pass validation and then read as its default at runtime.
function Read-Value {
    param([Parameter(Mandatory=$true)][string[]]$Path)
    try {
        $value = Get-ConfigBlockValue -Content $script:content -Path $Path -Source $script:ConfigPath
        return [pscustomobject]@{ Ok = $true; Value = $value }
    } catch {
        $script:errors += $_.Exception.Message
        return [pscustomobject]@{ Ok = $false; Value = $null }
    }
}

function Find-Node {
    param([Parameter(Mandatory=$true)][string[]]$Path)
    try {
        return Find-ConfigNode -Entries $script:entries -Path $Path -Source $script:ConfigPath
    } catch {
        $script:errors += $_.Exception.Message
        return $null
    }
}

function Test-RequiredValue {
    param(
        [Parameter(Mandatory=$true)][string[]]$Path,
        [Parameter(Mandatory=$true)][string]$Name
    )
    $result = Read-Value -Path $Path
    if ($result.Ok -and $null -eq $result.Value) {
        $script:errors += "Missing or invalid config field: $Name"
    }
    return $result.Value
}

function Test-RequiredSection {
    param(
        [Parameter(Mandatory=$true)][string[]]$Path,
        [Parameter(Mandatory=$true)][string]$Name
    )
    $node = Find-Node -Path $Path
    if ($null -eq $node) {
        $script:errors += "Missing or invalid config field: $Name"
    }
    return $node
}

$crucibleRootPath = Test-RequiredValue -Path @("crucible_root") -Name "crucible_root"

if (-not [string]::IsNullOrWhiteSpace($crucibleRootPath)) {
    $isRooted = [System.IO.Path]::IsPathRooted($crucibleRootPath) -or $crucibleRootPath -match '^([A-Za-z]:|[\\/])'
    $resolvedCrucibleRoot = Resolve-CrucibleBundleRoot -ProjectRoot (Split-Path -Parent (Split-Path -Parent $ConfigPath)) -CrucibleRoot $crucibleRootPath

    if ($isRooted) {
        $errors += "crucible_root must be a relative path inside the project (e.g. .crucible, .crucible-bundle, tools/crucible)."
    }
    if ($crucibleRootPath -match "^\.\." -or $crucibleRootPath -match "[\\/]\.\.") {
        $errors += "crucible_root must not escape the project root (path contains '..')."
    }
    if (-not (Test-Path -LiteralPath $resolvedCrucibleRoot)) {
        $errors += "crucible_root path does not exist: $crucibleRootPath"
    } else {
        $resolvedPath = (Resolve-FilesystemPath -Path (Resolve-Path -LiteralPath $resolvedCrucibleRoot))
        $docsPath = Join-Path $resolvedPath "docs"
        $promptsPath = Join-Path $resolvedPath "prompts"
        $personasPath = Join-Path $resolvedPath "personas"
        $schemasPath = Join-Path $resolvedPath "schemas"
        $sopsPath = Join-Path $resolvedPath "sops"
        $powershellPath = Join-Path $resolvedPath "powershell"
        if (-not ((Test-Path -LiteralPath $docsPath -PathType Container) -and `
                  (Test-Path -LiteralPath $promptsPath -PathType Container) -and `
                  (Test-Path -LiteralPath $personasPath -PathType Container) -and `
                  (Test-Path -LiteralPath $schemasPath -PathType Container) -and `
                  (Test-Path -LiteralPath $sopsPath -PathType Container) -and `
                  (Test-Path -LiteralPath $powershellPath -PathType Container))) {
            $errors += "crucible_root path is not a complete installed Crucible bundle: $crucibleRootPath (missing docs, prompts, personas, schemas, sops, or powershell directory)"
        }
    }
}

foreach ($section in @("project", "roles", "verification", "project_mandates")) {
    $null = Test-RequiredSection -Path @($section) -Name ($section + " section")
}

foreach ($field in @("name", "description", "default_branch")) {
    $null = Test-RequiredValue -Path @("project", $field) -Name ("project." + $field)
}

$pathsNode = Find-Node -Path @("paths")
if ($null -ne $pathsNode) {
    # Session and framework assets must stay under the bundle directory.
    foreach ($field in @("session", "workspaces", "prompts", "personas", "sops")) {
        $value = Test-RequiredValue -Path @("paths", $field) -Name ("paths." + $field)
        if ((-not [string]::IsNullOrWhiteSpace($value)) -and ($value -notmatch '^\.crucible/.+')) {
            $errors += "Missing or invalid config field: paths." + $field
        }
    }

    # backlog may live anywhere relative to the project root, but it must be non-empty
    # and must not escape.
    $backlogVal = Test-RequiredValue -Path @("paths", "backlog") -Name "paths.backlog"
    if (-not [string]::IsNullOrWhiteSpace($backlogVal)) {
        if ([System.IO.Path]::IsPathRooted($backlogVal) -or $backlogVal -match '^([A-Za-z]:|[\\/])') {
            $errors += "paths.backlog must be a relative path inside the project."
        }
        if ($backlogVal -match "^\.\." -or $backlogVal -match "[\\/]\.\.") {
            $errors += "paths.backlog must not escape the project root (path contains '..')."
        }
    }
}

$manifestNode = Find-Node -Path @("manifest_files")
if ($null -ne $manifestNode) {
    try {
        $null = Get-ConfigBlockList -Content $content -Path @("manifest_files") -Source $ConfigPath
    } catch {
        $errors += "manifest_files must be an array of files (either block or inline format)."
    }
}

# Review keys are optional, but validate every present key, including CI settings,
# so a malformed boolean cannot silently disable the publish gate.
$reviewNode = Find-Node -Path @("review")
if ($null -ne $reviewNode) {
    foreach ($field in @("diff_tool", "editor", "ci_staging_branch_prefix", "ci_required_checks")) {
        $result = Read-Value -Path @("review", $field)
        if ($result.Ok -and $null -ne $result.Value -and [string]::IsNullOrWhiteSpace($result.Value)) {
            $errors += "Missing or invalid config field: review." + $field
        }
    }

    foreach ($field in @("auto_push", "require_green_ci", "ci_post_push_watch")) {
        $result = Read-Value -Path @("review", $field)
        if ($result.Ok -and $null -ne $result.Value -and $result.Value -notmatch '^(true|false)$') {
            $errors += "review." + $field + " must be true or false (got '" + $result.Value + "')."
        }
    }

    foreach ($field in @("ci_timeout_minutes", "ci_queued_grace_minutes", "ci_no_runs_grace_minutes", "ci_poll_seconds")) {
        $result = Read-Value -Path @("review", $field)
        if ($result.Ok -and $null -ne $result.Value) {
            try {
                if ($field -eq "ci_poll_seconds") {
                    $null = ConvertFrom-ReviewSeconds -Value $result.Value -Key $field
                } else {
                    $null = ConvertFrom-ReviewMinutes -Value $result.Value -Key $field
                }
            } catch {
                $errors += $_.Exception.Message
            }
        }
    }
}

# hooks.project_dir is optional. When written, the same accessor the git hooks use
# decides whether it is usable, so a value that validates here is one the hooks accept.
$hooksNode = Find-Node -Path @("hooks")
if ($null -ne $hooksNode) {
    $result = Read-Value -Path @("hooks", "project_dir")
    if ($result.Ok -and $null -ne $result.Value) {
        try {
            $null = Resolve-ProjectHooksDirValue -Value $result.Value -ProjectRoot (Split-Path -Parent (Split-Path -Parent $ConfigPath))
        } catch {
            $errors += $_.Exception.Message
        }
    }
}

# orchestration.approval is optional and may also be set in the gitignored
# config.local.yaml beside this file. The runtime accessor reads both and refuses an
# unrecognized value, so both files are checked with the reader it uses. Item 178.
$approvalFiles = @($ConfigPath)
$localConfigPath = Join-Path (Split-Path -Parent $ConfigPath) "config.local.yaml"
if (Test-Path -LiteralPath $localConfigPath) { $approvalFiles += $localConfigPath }
foreach ($approvalFile in $approvalFiles) {
    try {
        $null = Get-ConfigFileApprovalMode -ConfigPath $approvalFile
    } catch {
        $errors += $_.Exception.Message
    }
}

foreach ($role in @("researcher", "groomer", "architect", "reviewer", "operator")) {
    $null = Test-RequiredSection -Path @("roles", $role) -Name ("roles." + $role)
}

foreach ($tier in @("fast", "high-capability")) {
    if ($content -notmatch ("model_tier:\s+" + [regex]::Escape($tier))) {
        $warnings += "No role currently uses model_tier '$tier'. Confirm this is intentional."
    }
}

$null = Test-RequiredSection -Path @("verification", "quick") -Name "verification.quick"
$null = Test-RequiredSection -Path @("verification", "full") -Name "verification.full"

# The checks are read by the runner's own reader, so a value validated here is the value
# run-isolated-checks.ps1 runs. Item 245.
$verificationChecks = @()
foreach ($mode in @("quick", "full")) {
    $modeChecks = @(Get-VerificationChecks -Content $content -Mode $mode)
    if (@($modeChecks | Where-Object { -not [string]::IsNullOrWhiteSpace([string]$_.Command) }).Count -eq 0) {
        $errors += "Missing or invalid config field: verification.$mode has zero checks"
    }
    $verificationChecks += $modeChecks
}
$errors += @(Get-VerificationCheckIdentityErrors -Content $content)
$hasVerificationCommand = @($verificationChecks | Where-Object { -not [string]::IsNullOrWhiteSpace([string]$_.Command) }).Count -gt 0
if (-not $hasVerificationCommand) {
    $errors += "Missing or invalid config field: verification command"
}

if ($content -match "replace-with-project-") {
    $errors += "Verification commands still contain scaffold placeholder values."
}

# Host-gated checks use the small string schema consumed by run-isolated-checks.ps1.
# Keep accepted condition forms and option names closed so typos cannot silently skip work.
foreach ($check in $verificationChecks) {
    if ($null -ne $check.HostGate) {
        $condition = [string]$check.HostGate
        if ($condition -notmatch '^(cgo|os=(windows|linux|macos)|command=[A-Za-z0-9_.+-]+|env=[A-Za-z_][A-Za-z0-9_]*)$') {
            $errors += "verification host_gate must be cgo, os=windows|linux|macos, command=<name>, or env=<name> (got '$condition')."
        }
    }
    if ($null -ne $check.AlternativeRunner -and [string]::IsNullOrWhiteSpace([string]$check.AlternativeRunner)) {
        $errors += "verification alternative_runner must be a non-empty command."
    }
}

if ($content -match "Replace with project-specific engineering rules") {
    $warnings += "TODO before first task: edit project_mandates in .crucible/config.yaml to add project-specific rules (currently using scaffold placeholder)."
}

# Version metadata: warn (do not error) if missing or unstamped.
$hasVersion = $false
$versionResult = Read-Value -Path @("crucible_version")
if ($versionResult.Ok -and $null -ne $versionResult.Value) {
    if (($versionResult.Value -match '^[0-9]+\.[0-9]+\.[0-9]+') -and ($versionResult.Value -ne "REPLACE_WITH_VERSION")) {
        $hasVersion = $true
    }
}
$hasCommit = $false
$commitResult = Read-Value -Path @("crucible_install_commit")
if ($commitResult.Ok -and $null -ne $commitResult.Value) {
    if ($commitResult.Value -match '^[0-9a-f]{40}$') {
        $hasCommit = $true
    }
}
if (-not ($hasVersion -and $hasCommit)) {
    $warnings += "Crucible version/commit metadata is unstamped or incomplete. Re-run init-project.ps1 from a Crucible source repo to stamp crucible_version + crucible_install_commit."
}

if ($errors.Count -gt 0) {
    Write-Result "CONFIG VALIDATION FAILED:" -ForegroundColor Red
    foreach ($entry in $errors) {
        Write-Result ("  - " + $entry) -ForegroundColor Red
    }
    if ($warnings.Count -gt 0) {
        Write-Result ""
        Write-Result "WARNINGS:" -ForegroundColor Yellow
        foreach ($warning in $warnings) {
            Write-Result ("  - " + $warning) -ForegroundColor Yellow
        }
    }
    exit 2
}

if ($warnings.Count -gt 0) {
    Write-Result "CONFIG VALIDATION PASSED WITH WARNINGS:" -ForegroundColor Yellow
    foreach ($warning in $warnings) {
        Write-Result ("  - " + $warning) -ForegroundColor Yellow
    }
    exit 0
}

Write-Result "CONFIG VALIDATION PASSED" -ForegroundColor Green
exit 0
