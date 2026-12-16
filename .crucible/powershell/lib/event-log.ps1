if (-not (Test-Path -LiteralPath Function:Resolve-FilesystemPath)) { . (Join-Path $PSScriptRoot "config-helpers.ps1") }

# Read every pipeline log object through one normalizer, including archived logs.
# Missing fields are safe under strict mode; malformed and non-object lines are ignored.
# Gate scans request invalid markers to retain their fail-closed history counts.
function Read-PipelineLog {
    param([string]$LogPath, [int]$Tail = 0, [switch]$IncludeInvalid)
    if ([string]::IsNullOrWhiteSpace($LogPath) -or -not (Test-Path -LiteralPath $LogPath)) { return }
    $options = @{ LiteralPath = $LogPath; Encoding = "UTF8"; ErrorAction = "Stop" }
    if ($Tail -gt 0) { $options.Tail = $Tail }
    $styles = [System.Globalization.DateTimeStyles]::AdjustToUniversal -bor [System.Globalization.DateTimeStyles]::AssumeUniversal
    foreach ($line in @(Get-Content @options)) {
        $cleanedLine = $line -replace "^$([char]0xFEFF)", ""
        if ([string]::IsNullOrWhiteSpace($cleanedLine)) { continue }
        $entry = $null
        if ($cleanedLine -match '^\s*\{') {
            try { $entry = $cleanedLine | ConvertFrom-Json -ErrorAction Stop } catch { }
        }
        if ($entry -isnot [System.Management.Automation.PSCustomObject]) {
            if ($IncludeInvalid) { [PSCustomObject]@{ PipelineLogInvalid = $true } }
            continue
        }
        $entry | Add-Member -NotePropertyName PipelineLogInvalid -NotePropertyValue $false -Force
        foreach ($name in @("event", "task_id", "phase", "specialist", "outcome", "notes", "kind")) {
            $property = $entry.PSObject.Properties[$name]
            $value = if ($null -ne $property -and $null -ne $property.Value) { [string]$property.Value } else { "" }
            if ($null -eq $property) { $entry | Add-Member -NotePropertyName $name -NotePropertyValue $value } else { $property.Value = $value }
        }
        if ($entry.phase -eq "") { $entry.phase = $entry.specialist }
        foreach ($name in @("timestamp", "metrics", "duration_seconds", "handoff_count", "cycle_id")) {
            if ($null -eq $entry.PSObject.Properties[$name]) { $entry | Add-Member -NotePropertyName $name -NotePropertyValue $null }
        }
        $timestampUtc = $null
        if ($entry.timestamp -is [datetime]) { $timestampUtc = $entry.timestamp.ToUniversalTime() }
        elseif ($null -ne $entry.timestamp) {
            $ts = [datetime]::MinValue
            if ([datetime]::TryParse([string]$entry.timestamp, [System.Globalization.CultureInfo]::InvariantCulture, $styles, [ref]$ts)) { $timestampUtc = $ts }
        }
        $entry | Add-Member -NotePropertyName TimestampUtc -NotePropertyValue $timestampUtc -Force
        $entry
    }
}

function Write-EventLog {
    param(
        [Parameter(Mandatory=$true)][string]$Event,
        [Parameter(Mandatory=$true)][string]$TaskId,
        [Alias("Specialist")]
        [Parameter(Mandatory=$true)][string]$Phase,
        [string]$Outcome = $null,
        [string]$Kind = $null,
        [string]$Notes = $null,
        [int]$DurationSeconds = 0,
        [int]$HandoffCount = 0,
        [string]$CycleId = $env:CRUCIBLE_CYCLE_ID,
        [hashtable]$Metrics = $null,
        # Require explicit destinations: ambient defaults resolve through the caller's
        # dynamic scope and can silently select a different valid log. Item 16.
        # Require CircuitBreakerHistoryFile for every call because Event decides whether
        # it is needed; late validation would fail on the critical breaker path.
        [Parameter(Mandatory=$true)][string]$LogFile,
        [Parameter(Mandatory=$true)][string]$CircuitBreakerHistoryFile
    )

    # A closure cannot see functions loaded in a caller-local scope.
    $LogFile = Resolve-FilesystemPath -Path $LogFile
    $timestamp = Get-UtcTimestamp
    
    $eventObj = [ordered]@{
        event = $Event
        task_id = $TaskId
        phase = $Phase
        timestamp = $timestamp
    }

    if ($DurationSeconds -gt 0) { $eventObj.duration_seconds = $DurationSeconds }
    if ($HandoffCount -gt 0) { $eventObj.handoff_count = $HandoffCount }
    if (-not [string]::IsNullOrEmpty($Outcome)) { $eventObj.outcome = $Outcome }
    if (-not [string]::IsNullOrEmpty($Kind)) { $eventObj.kind = $Kind }
    if (-not [string]::IsNullOrEmpty($Notes)) { $eventObj.notes = $Notes }
    if (-not [string]::IsNullOrEmpty($CycleId)) { $eventObj.cycle_id = $CycleId }
    if ($null -ne $Metrics) { $eventObj.metrics = $Metrics }

    $json = $eventObj | ConvertTo-Json -Compress

    $parentDir = Split-Path -Parent $LogFile
    if (-not (Test-Path -LiteralPath $parentDir)) {
        New-Item -ItemType Directory -Path $parentDir -Force | Out-Null
    }
    
    Invoke-FileLock -LockPath "$LogFile.lock" -TimeoutMs 5000 -TimeoutMessage "[EVENT LOG] Lock timeout reached (5000 ms). Waiting for the exclusive lock holder." -ScriptBlock {
        $parentDir = Split-Path -Parent $LogFile
        if (-not (Test-Path -LiteralPath $parentDir)) {
            New-Item -ItemType Directory -Path $parentDir -Force | Out-Null
        }
        [System.IO.File]::AppendAllText($LogFile, $json + "`n", (New-Object System.Text.UTF8Encoding $false))
    }.GetNewClosure()

    if ($Event -eq "circuit_breaker") {
        $CircuitBreakerHistoryFile = Resolve-FilesystemPath -Path $CircuitBreakerHistoryFile
        $parentCB = Split-Path -Parent $CircuitBreakerHistoryFile
        if (-not (Test-Path -LiteralPath $parentCB)) {
            New-Item -ItemType Directory -Path $parentCB -Force | Out-Null
        }

        Invoke-FileLock -LockPath "$CircuitBreakerHistoryFile.lock" -TimeoutMs 5000 -TimeoutMessage "[EVENT LOG] Circuit breaker history lock timeout reached (5000 ms). Waiting for the exclusive lock holder." -ScriptBlock {
            $parentCB = Split-Path -Parent $CircuitBreakerHistoryFile
            if (-not (Test-Path -LiteralPath $parentCB)) {
                New-Item -ItemType Directory -Path $parentCB -Force | Out-Null
            }
            [System.IO.File]::AppendAllText($CircuitBreakerHistoryFile, $json + "`n", (New-Object System.Text.UTF8Encoding $false))
        }.GetNewClosure()
    }
    
    Write-Quiet "[EVENT LOG] $($Event) for $($TaskId) logged." -ForegroundColor DarkGray
}

function ConvertTo-CanonicalPhase {
    param($Phase)
    # Archived logs are never rewritten. Accept "factory" permanently and canonicalise
    # on read so old and current gate events share one phase.
    if ($Phase -eq "factory") { return "crucible" }
    return $Phase
}

function Get-EntryPhase {
    param($Entry)
    if ($null -eq $Entry) { return $null }
    # Falls back to the legacy specialist field, then canonicalises the value, so a
    # caller never has to know which of the two renames produced the entry it holds.
    $raw = if ($Entry.PSObject.Properties["phase"]) { $Entry.phase } else { $Entry.specialist }
    return (ConvertTo-CanonicalPhase $raw)
}

function Get-LastEntry {
    param(
        [string]$TaskId,
        [Alias("Specialist")]
        [string]$Phase,
        [string]$Event,
        [Parameter(Mandatory=$true)][string]$LogFile
    )
    if (-not (Test-Path $LogFile)) { return $null }
    $wantedPhase = ConvertTo-CanonicalPhase $Phase
    
    # Use a wider tail window so matching start events are still found in noisy task logs.
    $entries = @(Read-PipelineLog -LogPath $LogFile -Tail 200)
    for ($i = $entries.Length - 1; $i -ge 0; $i--) {
        $entry = $entries[$i]
        $logPhase = Get-EntryPhase $entry
        if ($entry.task_id -eq $TaskId -and $logPhase -eq $wantedPhase -and ($null -eq $Event -or $entry.event -eq $Event)) { return $entry }
    }
    return $null
}

# Wall time from phase open to handoff is not worked time. The pipeline logs a start and
# an end and nothing in between, so an overnight pause is indistinguishable from work.
# Spans over two hours are recorded separately from duration averages. Item 63.
# This matches the concurrent-Groomer staleness bound; summing short gaps between
# task events adds complexity without changing attribution at this limit.
$script:PhaseWallAttributionLimitSeconds = 7200

function Get-PhaseDurationMetrics {
    param(
        [Parameter(Mandatory=$true)][int]$ElapsedSeconds,
        [string]$Anomaly = $null,
        [int]$AttributionLimitSeconds = $script:PhaseWallAttributionLimitSeconds
    )

    $metrics = [ordered]@{}
    if ($ElapsedSeconds -gt $AttributionLimitSeconds) {
        # Deliberately a different key, not a null phase_wall_seconds. A consumer that
        # reads the field it knows gets nothing to average, and the observation is still
        # on the record for anyone who asks for elapsed time by that name.
        $metrics.phase_elapsed_seconds = $ElapsedSeconds
    } else {
        $metrics.phase_wall_seconds = $ElapsedSeconds
    }
    if ($Anomaly) { $metrics.duration_anomaly = $Anomaly }
    return $metrics
}