param(
    [Parameter(Mandatory = $true)]
    [string]$HandoffFile,

    [string]$SchemaPath = ""
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"
# Exit 1 reports validation findings; exit 2 reports an internal failure.
trap {
    [Console]::Error.WriteLine("validate-handoff.ps1 crashed: " + $_.Exception.Message)
    exit 2
}
. (Join-Path $PSScriptRoot "lib/crucible-core.ps1")
$helpersPath = Join-Path $PSScriptRoot "lib/config-helpers.ps1"
if (-not (Test-Path -LiteralPath $helpersPath)) {
    [Console]::Error.WriteLine("Required helper script not found at $helpersPath; your Crucible bundle is incomplete. Please see docs/updating.md to sync your bundle from the source repository.")
    exit 1
}
. $helpersPath
. (Join-Path $PSScriptRoot "lib/file-lock.ps1")
$pipelineDagPath = Join-Path $PSScriptRoot "lib/pipeline-dag.ps1"
if (-not (Test-Path -LiteralPath $pipelineDagPath)) {
    [Console]::Error.WriteLine("Required helper script not found at $pipelineDagPath; your Crucible bundle is incomplete. Please see docs/updating.md to sync your bundle from the source repository.")
    exit 1
}
. $pipelineDagPath
. (Join-Path $PSScriptRoot "lib/platform.ps1")
. (Join-Path $PSScriptRoot "lib/backlog-io.ps1")
. (Join-Path (Join-Path $PSScriptRoot "lib") "no-code-closure.ps1")

# Default schema location: framework's own schemas/ directory (one level up from powershell/).
if ([string]::IsNullOrWhiteSpace($SchemaPath)) {
    $SchemaPath = Join-Path (Split-Path -Parent $PSScriptRoot) "schemas/handoff.schema.json"
}

function Write-ValidationResult {
    param(
        [Parameter(Mandatory = $true)][bool]$Ok,
        [string]$ReasonCode = "",
        [string]$Message = "",
        [hashtable]$Details = @{}
    )

    $result = [ordered]@{
        ok          = $Ok
        reason_code = $ReasonCode
        message     = $Message
        details     = $Details
    }

    $result | ConvertTo-Json -Compress
    if ($Ok) { exit 0 } else { exit 1 }
}

function Test-RequiredField {
    param(
        [Parameter(Mandatory = $true)]$Handoff,
        [Parameter(Mandatory = $true)][string]$FieldName
    )

    if ($null -eq $Handoff.PSObject.Properties[$FieldName]) {
        return $false
    }

    $value = $Handoff.$FieldName
    if ($null -eq $value) {
        if ($FieldName -eq "suspicious_content") {
            return $true
        }
        return $false
    }

    if ($value -is [string]) {
        return -not [string]::IsNullOrWhiteSpace($value)
    }

    return $true
}

if (-not (Test-Path -LiteralPath $HandoffFile)) {
    Write-ValidationResult -Ok $false `
        -ReasonCode "invalid_json" `
        -Message "Handoff file not found." `
        -Details @{ field = "handoff_file"; handoff_file = $HandoffFile }
}

if (-not (Test-Path -LiteralPath $SchemaPath)) {
    Write-ValidationResult -Ok $false `
        -ReasonCode "invalid_json" `
        -Message "Handoff schema not found." `
        -Details @{ field = "schema_path"; schema_path = $SchemaPath }
}

try {
    $handoffRaw = Get-Content -LiteralPath $HandoffFile -Raw
    $handoff = $handoffRaw | ConvertFrom-Json
} catch {
    Write-ValidationResult -Ok $false `
        -ReasonCode "invalid_json" `
        -Message "Handoff JSON is invalid and could not be parsed." `
        -Details @{ handoff_file = $HandoffFile }
}

try {
    $schemaRaw = Get-Content -LiteralPath $SchemaPath -Raw
    $schema = $schemaRaw | ConvertFrom-Json
} catch {
    Write-ValidationResult -Ok $false `
        -ReasonCode "missing_required_field" `
        -Message "Handoff schema JSON is invalid and could not be parsed." `
        -Details @{ schema_path = $SchemaPath }
}

# Provenance verification (Part B)
if ($null -eq $handoff.PSObject.Properties["generated_by"] -or $handoff.generated_by -ne "new-handoff.ps1") {
    Write-ValidationResult -Ok $false `
        -ReasonCode "handoff_not_tool_generated" `
        -Message "Handoff must be generated using new-handoff.ps1. Direct hand-authoring is forbidden." `
        -Details @{ handoff_file = $HandoffFile }
}
$allowedToolVersions = @("1.0.0")
if ($null -eq $handoff.PSObject.Properties["tool_version"] -or $allowedToolVersions -notcontains $handoff.tool_version) {
    Write-ValidationResult -Ok $false `
        -ReasonCode "handoff_not_tool_generated" `
        -Message ("Handoff tool_version '" + $handoff.tool_version + "' is not recognized. Allowed versions: " + ($allowedToolVersions -join ", ")) `
        -Details @{ handoff_file = $HandoffFile; tool_version = $handoff.tool_version }
}

$requiredFields = @()
if ($schema.PSObject.Properties["required"] -and $null -ne $schema.required) {
    $requiredFields = @($schema.required)
}

foreach ($field in $requiredFields) {
    if (-not (Test-RequiredField -Handoff $handoff -FieldName $field)) {
        Write-ValidationResult -Ok $false `
            -ReasonCode "missing_required_field" `
            -Message ("Missing required field: " + $field) `
            -Details @{ field = $field; handoff_file = $HandoffFile }
    }
}

$resolvedProjectRoot = Resolve-ConfigProjectRoot

$sessionDir = Get-ConfiguredPath -Key "session" -ProjectRoot $resolvedProjectRoot
$isRework = Test-DeploymentReworkReentry -Handoff $handoff -SessionDir $sessionDir
$validTransitions = Get-PipelineValidTransitions -DeploymentRework $isRework

$source = ([string]$handoff.source_phase).Trim().ToLowerInvariant()
$target = ([string]$handoff.target_phase).Trim().ToLowerInvariant()
$validPhases = @($script:CRUCIBLE_PHASES)

if ($validPhases -notcontains $source -or
    ($validPhases -notcontains $target -and $target -ne "done") -or
    -not $validTransitions.ContainsKey($source) -or
    -not ($validTransitions[$source] -contains $target)) {
    Write-ValidationResult -Ok $false `
        -ReasonCode "invalid_transition" `
        -Message ("Invalid phase transition: " + $source + " -> " + $target) `
        -Details @{ source_phase = $source; target_phase = $target; handoff_file = $HandoffFile }
}

# Phase-specific transition required fields check (Part C)
if ($source -eq "research") {
    if (-not (Test-RequiredField -Handoff $handoff -FieldName "human_decisions")) {
        Write-ValidationResult -Ok $false -ReasonCode "missing_required_field" -Message "Research handoff requires human_decisions." -Details @{ field = "human_decisions"; handoff_file = $HandoffFile }
    }
    if (-not (Test-RequiredField -Handoff $handoff -FieldName "artifacts")) {
        Write-ValidationResult -Ok $false -ReasonCode "missing_required_field" -Message "Research handoff requires artifacts." -Details @{ field = "artifacts"; handoff_file = $HandoffFile }
    }
    if ($null -ne $handoff.PSObject.Properties["reviewer_checks_passed"]) {
        Write-ValidationResult -Ok $false -ReasonCode "invalid_field" -Message "Research handoff must not contain reviewer_checks_passed." -Details @{ field = "reviewer_checks_passed"; handoff_file = $HandoffFile }
    }
}
elseif ($source -eq "grooming") {
    if (-not (Test-RequiredField -Handoff $handoff -FieldName "artifacts")) {
        Write-ValidationResult -Ok $false -ReasonCode "missing_required_field" -Message "Grooming handoff requires artifacts." -Details @{ field = "artifacts"; handoff_file = $HandoffFile }
    }
    if ($target -eq "implementation") {
        if (-not (Test-RequiredField -Handoff $handoff -FieldName "file_affinity")) {
            Write-ValidationResult -Ok $false -ReasonCode "missing_required_field" -Message "Grooming to implementation handoff requires file_affinity." -Details @{ field = "file_affinity"; handoff_file = $HandoffFile }
        }
    }
    elseif ($target -eq "verification") {
        if (-not (Test-RequiredField -Handoff $handoff -FieldName "stub_specs_created")) {
            Write-ValidationResult -Ok $false -ReasonCode "missing_required_field" -Message "Grooming shortcut to verification requires stub_specs_created." -Details @{ field = "stub_specs_created"; handoff_file = $HandoffFile }
        }
    }
    if ($null -ne $handoff.PSObject.Properties["reviewer_checks_passed"]) {
        Write-ValidationResult -Ok $false -ReasonCode "invalid_field" -Message "Grooming handoff must not contain reviewer_checks_passed." -Details @{ field = "reviewer_checks_passed"; handoff_file = $HandoffFile }
    }
    if ($null -ne $handoff.PSObject.Properties["human_decisions"]) {
        Write-ValidationResult -Ok $false -ReasonCode "invalid_field" -Message "Grooming handoff must not contain human_decisions." -Details @{ field = "human_decisions"; handoff_file = $HandoffFile }
    }
}
elseif ($source -eq "implementation") {
    if (-not (Test-RequiredField -Handoff $handoff -FieldName "session_cycle_id")) {
        Write-ValidationResult -Ok $false -ReasonCode "missing_required_field" -Message "Implementation handoff requires session_cycle_id." -Details @{ field = "session_cycle_id"; handoff_file = $HandoffFile }
    }
    if (-not (Test-RequiredField -Handoff $handoff -FieldName "artifacts")) {
        Write-ValidationResult -Ok $false -ReasonCode "missing_required_field" -Message "Implementation handoff requires artifacts." -Details @{ field = "artifacts"; handoff_file = $HandoffFile }
    }
    if ($null -ne $handoff.PSObject.Properties["reviewer_checks_passed"]) {
        Write-ValidationResult -Ok $false -ReasonCode "invalid_field" -Message "Implementation handoff must not contain reviewer_checks_passed." -Details @{ field = "reviewer_checks_passed"; handoff_file = $HandoffFile }
    }
    if ($null -ne $handoff.PSObject.Properties["human_decisions"]) {
        Write-ValidationResult -Ok $false -ReasonCode "invalid_field" -Message "Implementation handoff must not contain human_decisions." -Details @{ field = "human_decisions"; handoff_file = $HandoffFile }
    }
}
elseif ($source -eq "verification") {
    if (-not (Test-RequiredField -Handoff $handoff -FieldName "session_cycle_id")) {
        Write-ValidationResult -Ok $false -ReasonCode "missing_required_field" -Message "Verification handoff requires session_cycle_id." -Details @{ field = "session_cycle_id"; handoff_file = $HandoffFile }
    }
    if (-not (Test-RequiredField -Handoff $handoff -FieldName "artifacts")) {
        Write-ValidationResult -Ok $false -ReasonCode "missing_required_field" -Message "Verification handoff requires artifacts." -Details @{ field = "artifacts"; handoff_file = $HandoffFile }
    }
    if ($target -eq "deployment") {
        if (-not (Test-RequiredField -Handoff $handoff -FieldName "reviewer_checks_passed")) {
            Write-ValidationResult -Ok $false -ReasonCode "reviewer_contract_failed" -Message "Verification approval handoff requires reviewer_checks_passed." -Details @{ field = "reviewer_checks_passed"; handoff_file = $HandoffFile }
        }
    }
    if ($null -ne $handoff.PSObject.Properties["human_decisions"]) {
        Write-ValidationResult -Ok $false -ReasonCode "invalid_field" -Message "Verification handoff must not contain human_decisions." -Details @{ field = "human_decisions"; handoff_file = $HandoffFile }
    }
}
elseif ($source -eq "deployment") {
    if (-not (Test-RequiredField -Handoff $handoff -FieldName "session_cycle_id")) {
        Write-ValidationResult -Ok $false -ReasonCode "missing_required_field" -Message "Deployment handoff requires session_cycle_id." -Details @{ field = "session_cycle_id"; handoff_file = $HandoffFile }
    }
    if (-not (Test-RequiredField -Handoff $handoff -FieldName "artifacts")) {
        Write-ValidationResult -Ok $false -ReasonCode "missing_required_field" -Message "Deployment handoff requires artifacts." -Details @{ field = "artifacts"; handoff_file = $HandoffFile }
    }
    if ($target -eq "done" -and -not (Test-RequiredField -Handoff $handoff -FieldName "commit_hash")) {
        # A No-Code Closure has no merge commit. Use the merge-verification gate's
        # shared predicate and evidence so both accept the same closure shape.
        $noCodeClosureTaskId = if ($handoff.PSObject.Properties["task_id"]) { ([string]$handoff.task_id).Trim() } else { "" }
        if (-not (Test-NoCodeClosure -TaskId $noCodeClosureTaskId -ProjectRoot $resolvedProjectRoot)) {
            Write-ValidationResult -Ok $false -ReasonCode "missing_required_field" -Message "Deployment completed handoff requires commit_hash unless the task is a No-Code Closure: a research or grooming spec with no task/<task_id> branch." -Details @{ field = "commit_hash"; handoff_file = $HandoffFile }
        }
    }
    if ($null -ne $handoff.PSObject.Properties["reviewer_checks_passed"]) {
        Write-ValidationResult -Ok $false -ReasonCode "invalid_field" -Message "Deployment handoff must not contain reviewer_checks_passed." -Details @{ field = "reviewer_checks_passed"; handoff_file = $HandoffFile }
    }
    if ($null -ne $handoff.PSObject.Properties["human_decisions"]) {
        Write-ValidationResult -Ok $false -ReasonCode "invalid_field" -Message "Deployment handoff must not contain human_decisions." -Details @{ field = "human_decisions"; handoff_file = $HandoffFile }
    }
}

$taskId = ([string]$handoff.task_id).Trim()
$handoffBudgetTier = ""
if ($handoff.PSObject.Properties["budget_tier"] -and $null -ne $handoff.budget_tier) {
    $handoffBudgetTier = ([string]$handoff.budget_tier).Trim().ToLowerInvariant()
}

if (-not [string]::IsNullOrWhiteSpace($handoffBudgetTier) -and -not (Test-BudgetTier -BudgetTier $handoffBudgetTier)) {
    Write-ValidationResult -Ok $false `
        -ReasonCode "invalid_budget_tier" `
        -Message ("Invalid budget_tier: " + $handoffBudgetTier + ". Allowed values: " + ((Get-BudgetTierList) -join ", ")) `
        -Details @{
            handoff_file = $HandoffFile
            task_id = $taskId
            handoff_budget_tier = $handoffBudgetTier
            allowed_budget_tiers = Get-BudgetTierList
        }
}

if (-not [string]::IsNullOrWhiteSpace($taskId) -and -not [string]::IsNullOrWhiteSpace($handoffBudgetTier)) {
    $specBudget = Get-SpecBudgetTier -Task $taskId -ProjectRoot $resolvedProjectRoot -IncludePath
    $specBudgetTier = [string]$specBudget.Tier
    if (-not [string]::IsNullOrWhiteSpace($specBudgetTier) -and $specBudgetTier -ne $handoffBudgetTier -and
        -not (Test-RecordedGroomingBudgetRaise -Handoff $handoff -HandoffFile $HandoffFile -SpecTier $specBudgetTier -ProjectRoot $resolvedProjectRoot)) {
        Write-ValidationResult -Ok $false `
            -ReasonCode "budget_tier_mismatch" `
            -Message ("budget_tier mismatch: handoff=" + $handoffBudgetTier + ", spec=" + $specBudgetTier) `
            -Details @{
                handoff_file = $HandoffFile
                spec_file = [string]$specBudget.Path
                task_id = $taskId
                handoff_budget_tier = $handoffBudgetTier
                spec_budget_tier = $specBudgetTier
            }
    }
}

if ($handoff.PSObject.Properties["artifacts"] -and $null -ne $handoff.artifacts) {
    foreach ($artifact in @($handoff.artifacts)) {
        if ([string]::IsNullOrWhiteSpace([string]$artifact)) {
            Write-ValidationResult -Ok $false `
                -ReasonCode "missing_artifact" `
                -Message "Artifact path is empty." `
                -Details @{ artifact = $artifact; handoff_file = $HandoffFile }
        }
    }
}

if ($handoff.PSObject.Properties["reviewer_checks_passed"] -and $null -ne $handoff.reviewer_checks_passed) {
    $expectedChecks = @()
    if ($schema.PSObject.Properties["properties"] -and
        $schema.properties.PSObject.Properties["reviewer_checks_passed"] -and
        $schema.properties.reviewer_checks_passed.PSObject.Properties["items"] -and
        $schema.properties.reviewer_checks_passed.items.PSObject.Properties["enum"]) {
        $expectedChecks = @($schema.properties.reviewer_checks_passed.items.enum | ForEach-Object { [string]$_ })
    }

    if ($expectedChecks.Count -eq 0) {
        Write-ValidationResult -Ok $false `
            -ReasonCode "reviewer_contract_failed" `
            -Message "Schema reviewer_checks_passed enum is missing." `
            -Details @{ field = "reviewer_checks_passed"; schema_path = $SchemaPath }
    }

    $checks = @($handoff.reviewer_checks_passed | ForEach-Object { [string]$_ })
    $unknownChecks = @($checks | Where-Object { $expectedChecks -cnotcontains $_ })
    if ($unknownChecks.Count -gt 0) {
        Write-ValidationResult -Ok $false `
            -ReasonCode "reviewer_contract_failed" `
            -Message ("reviewer_checks_passed holds a value outside the allowed checks: '" + ($unknownChecks -join "', '") + "'. Each check must be its own array item, one of: " + ($expectedChecks -join ", ")) `
            -Details @{ field = "reviewer_checks_passed"; invalid_checks = $unknownChecks; handoff_file = $HandoffFile }
    }

    if ($source -eq "verification" -and $target -eq "deployment") {
        $missingChecks = @($expectedChecks | Where-Object { $checks -cnotcontains $_ })
        if ($missingChecks.Count -gt 0) {
            Write-ValidationResult -Ok $false `
                -ReasonCode "reviewer_contract_failed" `
                -Message ("Verification approval handoff is missing reviewer checks: " + ($missingChecks -join ", ")) `
                -Details @{ field = "reviewer_checks_passed"; missing_checks = $missingChecks; handoff_file = $HandoffFile }
        }
    }
}

# The checks above give the common mistakes a specific reason; the schema itself is the
# full contract (types, minimums, enums, per-transition rules). Item 184.
if (-not (Test-Json -Json $handoffRaw -SchemaFile $SchemaPath -ErrorAction SilentlyContinue)) {
    # Test-Json's messages include failures inside if, not and contains branches that
    # passed overall, so they cannot be reported as they are. The schema without its
    # transition rules has no such branches: each of its messages is a real violation.
    # A transition rule that fails is named whole.
    $baseSchema = $schemaRaw | ConvertFrom-Json -AsHashtable
    $rules = @($baseSchema["allOf"])
    $baseSchema.Remove("allOf")
    $baseErrors = $null
    $null = Test-Json -Json $handoffRaw -Schema ($baseSchema | ConvertTo-Json -Depth 32) -ErrorAction SilentlyContinue -ErrorVariable baseErrors
    $violations = @($baseErrors | ForEach-Object { ([string]$_.Exception.Message) -replace '^The JSON is not valid with the schema: ', '' } | Select-Object -Unique)
    if ($violations.Count -eq 0) {
        foreach ($rule in $rules) {
            $applies = $true
            foreach ($key in @("source_phase", "target_phase")) {
                $cond = $rule["if"]["properties"][$key]
                $actual = if ($key -eq "source_phase") { $source } else { $target }
                if ($null -ne $cond -and [string]$cond["const"] -ne $actual) { $applies = $false }
            }
            if (-not $applies) { continue }
            $ruleJson = $rule["then"] | ConvertTo-Json -Depth 32 -Compress
            if (-not (Test-Json -Json $handoffRaw -Schema $ruleJson -ErrorAction SilentlyContinue)) {
                $violations += ("the " + $source + " -> " + $target + " rule " + $ruleJson)
            }
        }
    }
    if ($violations.Count -eq 0) { $violations = @("the handoff does not match the schema") }
    Write-ValidationResult -Ok $false `
        -ReasonCode "schema_violation" `
        -Message ("Handoff does not match " + $SchemaPath + ": " + ($violations -join "; ")) `
        -Details @{ violations = $violations; handoff_file = $HandoffFile }
}

Write-ValidationResult -Ok $true -Message "Preflight validation passed."
