<#
.PARAMETER Branch
Only evaluate runs whose head branch and SHA match Branch and Commit.
.PARAMETER Event
Only evaluate runs triggered by this event, such as push.
.PARAMETER FailuresFromAnyBranch
With Branch, report completed red runs for the commit from any branch or event immediately.
Green and required jobs still use the Branch and Event filters.
.PARAMETER RequiredJobs
Comma-separated job names. Each must succeed in at least one run; skipped instances provide no
evidence. Any other conclusion blocks, as do missing or all-skipped jobs. Jobs are from each run's
latest attempt, and failures in separate runs also block.
.OUTPUTS
Exit codes: 0 green; 1 red; 2 pending timeout; 3 no runs; 4 CI not started;
5 missing or unsuccessful required jobs; 6 unavailable or API error (including
unreadable job pages in the final poll); 7 invalid commit.
#>
param(
    [string]$Commit = "",
    [string]$Repo = "",
    [string]$Branch = "",
    [string]$Event = "",
    [switch]$FailuresFromAnyBranch,
    [int]$TimeoutMinutes = 20,
    [string]$CrucibleRoot = "",
    [int]$NoRunsGraceMinutes = 2,
    [int]$QueuedGraceMinutes = 15,
    [int]$PollSeconds = 10,
    [string]$RequiredJobs = ""
)

$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "lib/config-helpers.ps1")

function Get-CurrentCommit {
    param([string]$Root)
    $args = @()
    if (-not [string]::IsNullOrWhiteSpace($Root)) {
        $args += @("-C", $Root)
    }
    try {
        $sha = & git @args rev-parse HEAD 2>$null
    } catch {
        return ""
    }
    if ($LASTEXITCODE -ne 0) {
        return ""
    }
    return ([string]$sha).Trim()
}

function Resolve-FullCommitSha {
    param(
        [string]$CommitSha,
        [string]$Root
    )
    if ([string]::IsNullOrWhiteSpace($CommitSha)) {
        return $CommitSha
    }

    $args = @()
    if (-not [string]::IsNullOrWhiteSpace($Root)) {
        $args += @("-C", $Root)
    }
    try {
        $fullSha = & git @args rev-parse --verify ($CommitSha + "^{commit}") 2>$null
    } catch {
        return $CommitSha
    }
    if ($LASTEXITCODE -ne 0) {
        return $CommitSha
    }
    $fullSha = ([string]$fullSha).Trim()
    if ($fullSha -match '^[0-9a-fA-F]{40}$') {
        return $fullSha
    }
    return $CommitSha
}

function Get-OriginRepoIdentity {
    param([string]$Root)
    $args = @()
    if (-not [string]::IsNullOrWhiteSpace($Root)) {
        $args += @("-C", $Root)
    }
    try {
        $url = & git @args remote get-url origin 2>$null
    } catch {
        return $null
    }
    if ($LASTEXITCODE -ne 0) {
        return $null
    }
    $remote = ([string]$url).Trim()
    if ($remote -match '^https?://(?:[^@/:]+@)?([^/:]+)(?::\d+)?/([^/]+)/([^/]+?)(\.git)?/?$') {
        $owner = $Matches[2]
        $name = $Matches[3]
        return [pscustomobject]@{
            Host  = $Matches[1]
            Owner = $owner
            Name  = $name
            Slug  = "$owner/$name"
        }
    }
    if ($remote -match '^git@([^/:]+):([^/]+)/([^/]+?)(\.git)?/?$') {
        $owner = $Matches[2]
        $name = $Matches[3]
        return [pscustomobject]@{
            Host  = $Matches[1]
            Owner = $owner
            Name  = $name
            Slug  = "$owner/$name"
        }
    }
    if ($remote -match '^ssh://(?:[^@/:]+@)?([^/:]+)(?::\d+)?/([^/]+)/([^/]+?)(\.git)?/?$') {
        $owner = $Matches[2]
        $name = $Matches[3]
        return [pscustomobject]@{
            Host  = $Matches[1]
            Owner = $owner
            Name  = $name
            Slug  = "$owner/$name"
        }
    }
    return $null
}

function Invoke-GhJson {
    param([string[]]$Arguments)
    $output = & gh @Arguments 2>&1
    $exitCode = $LASTEXITCODE
    return [pscustomobject]@{
        ExitCode = $exitCode
        Output = ($output -join "`n")
    }
}

$script:LastGhError = ""
$script:FailedRunConclusions = @('failure', 'timed_out', 'startup_failure')

function Get-GhPages {
    param([string]$Endpoint, [string]$Property, [string]$HostName)
    $items = [System.Collections.Generic.List[object]]::new()
    $ids = [System.Collections.Generic.HashSet[string]]::new()
    $page = 1
    $total = [long]0
    do {
        $argsList = @('api')
        if (-not [string]::IsNullOrWhiteSpace($HostName) -and $HostName -ne 'github.com') {
            $argsList += @('--hostname', $HostName)
        }
        $separator = if ($Endpoint.Contains('?')) { '&' } else { '?' }
        $argsList += "${Endpoint}${separator}per_page=100&page=$page"
        $response = Invoke-GhJson -Arguments $argsList
        $data = $null
        if ($response.ExitCode -eq 0 -and -not [string]::IsNullOrWhiteSpace($response.Output)) {
            try { $data = $response.Output | ConvertFrom-Json -ErrorAction Stop } catch { }
        }
        $count = [long]0
        if ($null -eq $data -or $null -eq $data.PSObject.Properties[$Property] -or
            $data.$Property -isnot [array] -or [string]$data.total_count -notmatch '^\d+$' -or
            -not [long]::TryParse([string]$data.total_count, [ref]$count) -or
            ($page -gt 1 -and $count -ne $total)) {
            $script:LastGhError = "Could not read complete $Property page $page`: $($response.Output)"
            return $null
        }
        if ($page -eq 1) { $total = $count }
        $before = $items.Count
        foreach ($item in $data.$Property) {
            $id = [string]$item.id
            if ([string]::IsNullOrWhiteSpace($id)) {
                $script:LastGhError = "Missing id in $Property page $page"
                return $null
            }
            if ($ids.Add($id)) { $items.Add($item) }
        }
        if ($items.Count -gt $total -or ($items.Count -lt $total -and $items.Count -eq $before)) {
            $script:LastGhError = "Incomplete $Property page $page"
            return $null
        }
        $page++
    } while ($items.Count -lt $total)
    return ,@($items)
}

function Get-RunList {
    param(
        [string]$CommitSha,
        [string]$RepoSlug,
        [string]$HostName = "github.com"
    )
    $script:LastGhError = ""
    $repoPrefix = "repos/$RepoSlug"

    # Step 1: Enumerate workflows for the repository.
    # Query per-workflow runs after enumeration to tolerate private-repo API failures
    # that can affect 'gh run list'.
    $wfData = Get-GhPages -Endpoint "$repoPrefix/actions/workflows" -Property 'workflows' -HostName $HostName
    if ($null -eq $wfData) { return $null }
    $workflows = @($wfData | Where-Object { [string]$_.state -eq "active" })
    if ($workflows.Count -eq 0) {
        return ,@()
    }

    # Step 2: Query runs for each active workflow matching $CommitSha.
    $allRuns = @()
    foreach ($wf in $workflows) {
        $wfId = [string]$wf.id
        $runData = Get-GhPages -Endpoint "$repoPrefix/actions/workflows/$wfId/runs?head_sha=$CommitSha" -Property 'workflow_runs' -HostName $HostName
        if ($null -eq $runData) { return $null }
        if ($null -ne $runData) {
            foreach ($r in @($runData)) {
                $allRuns += [pscustomobject]@{
                    databaseId = $r.id
                    id         = $r.id
                    status     = $r.status
                    conclusion = $r.conclusion
                    name       = $r.name
                    html_url   = $r.html_url
                    head_branch = if ($null -ne $r.head_branch) { $r.head_branch } else { $r.headBranch }
                    head_sha   = $r.head_sha
                    event      = $r.event
                }
            }
        }
    }

    return ,@($allRuns)
}

function Write-FailedJobs {
    param(
        [object[]]$Runs,
        [string]$RepoSlug,
        [string]$HostName = "github.com"
    )
    $badConclusions = @($script:FailedRunConclusions) + @("cancelled")
    $repoPrefix = "repos/$RepoSlug"
    foreach ($run in $Runs) {
        if ($badConclusions -notcontains ([string]$run.conclusion)) {
            continue
        }
        $runId = if ($run.databaseId) { $run.databaseId } else { $run.id }
        $browserUrl = ""
        if (-not [string]::IsNullOrWhiteSpace([string]$run.html_url)) {
            $browserUrl = [string]$run.html_url
        } else {
            $browserHost = if (-not [string]::IsNullOrWhiteSpace($HostName)) { $HostName } else { "github.com" }
            $browserUrl = "https://" + $browserHost + "/" + $RepoSlug + "/actions/runs/" + $runId
        }

        $jobs = Get-GhPages -Endpoint "$repoPrefix/actions/runs/$runId/jobs" -Property 'jobs' -HostName $HostName
        if ($null -eq $jobs) {
            $statusMsg = $script:LastGhError
            if ($statusMsg -match '(HTTP\s+\d+)') { $statusMsg = $Matches[1] }
            Write-Host ("  run " + $runId + ": job details unavailable (GET actions/runs/" + $runId + "/jobs -> " + $statusMsg + ")")
            Write-Host ("  run " + $runId + ": view in browser: " + $browserUrl)
            continue
        }
        foreach ($job in $jobs) {
            if ($badConclusions -contains ([string]$job.conclusion)) {
                Write-Host ("  " + $job.name)
            }
        }
    }
}

if (-not (Get-Command "gh" -ErrorAction SilentlyContinue)) {
    Write-Host "[CI WATCH] STATUS=UNAVAILABLE"
    Write-Host "  gh command not found on PATH"
    exit 6
}

$auth = & gh auth status 2>&1
if ($LASTEXITCODE -ne 0) {
    Write-Host "[CI WATCH] STATUS=UNAVAILABLE"
    $authText = ($auth -join " ").Trim()
    if (-not [string]::IsNullOrWhiteSpace($authText)) {
        Write-Host ("  gh authentication failed: " + $authText)
    } else {
        Write-Host "  gh authentication failed"
    }
    exit 6
}

if ([string]::IsNullOrWhiteSpace($CrucibleRoot)) {
    $CrucibleRoot = Resolve-ConfigProjectRoot
}
if (Test-Path -LiteralPath $CrucibleRoot) {
    $CrucibleRoot = (Resolve-FilesystemPath -Path (Resolve-Path -LiteralPath $CrucibleRoot))
}

$repoIdentity = $null
if (-not [string]::IsNullOrWhiteSpace($Repo)) {
    $trimmedRepo = $Repo.Trim()
    if ($trimmedRepo -match '^([^/:]+)/([^/]+)/([^/]+)$') {
        $repoIdentity = [pscustomobject]@{
            Host  = $Matches[1]
            Owner = $Matches[2]
            Name  = $Matches[3]
            Slug  = "$($Matches[2])/$($Matches[3])"
        }
    } elseif ($trimmedRepo -match '^([^/]+)/([^/]+)$') {
        $repoIdentity = [pscustomobject]@{
            Host  = "github.com"
            Owner = $Matches[1]
            Name  = $Matches[2]
            Slug  = "$($Matches[1])/$($Matches[2])"
        }
    }
}
if ($null -eq $repoIdentity) {
    $repoIdentity = Get-OriginRepoIdentity -Root $CrucibleRoot
}
if ($null -eq $repoIdentity) {
    Write-Host "[CI WATCH] STATUS=UNAVAILABLE"
    Write-Host ("  could not determine the GitHub repository for " + $CrucibleRoot)
    Write-Host "  pass -Repo <owner>/<name>"
    exit 6
}

if ([string]::IsNullOrWhiteSpace($Commit)) {
    $Commit = Get-CurrentCommit -Root $CrucibleRoot
}
# The head_sha= query matches full SHAs only.
$requestedCommit = $Commit
$Commit = Resolve-FullCommitSha -CommitSha $Commit -Root $CrucibleRoot
# Resolve commit prefixes before polling so a typo cannot become advisory NO_RUNS.
# Full SHAs pass through because the commit may exist only remotely. Item 171.
if ($Commit -notmatch '^[0-9a-fA-F]{40}$') {
    Write-Host "[CI WATCH] STATUS=INVALID_COMMIT"
    if ([string]::IsNullOrWhiteSpace($requestedCommit)) {
        Write-Host ("  no -Commit was given and HEAD could not be read in " + $CrucibleRoot)
    } else {
        Write-Host ("  commit: [" + $requestedCommit + "] does not resolve to a commit in " + $CrucibleRoot)
    }
    Write-Host "  pass the full 40-character SHA, or a prefix of a commit in that repository"
    exit 7
}

$noRunsDeadline = (Get-Date).AddMinutes($NoRunsGraceMinutes)
$queuedDeadline = (Get-Date).AddMinutes($QueuedGraceMinutes)
$sawRuns = $false
$sawStarted = $false
$buildDeadline = $null
$lastRuns = @()

while ($true) {
    $unreadableJobs = $false
    $runs = Get-RunList -CommitSha $Commit -RepoSlug $repoIdentity.Slug -HostName $repoIdentity.Host
    if ($null -eq $runs) {
        Write-Host "[CI WATCH] STATUS=API_ERROR"
        Write-Host ("  commit: " + $Commit)
        if (-not [string]::IsNullOrWhiteSpace($script:LastGhError)) {
            Write-Host ("  gh query failed: " + $script:LastGhError)
        } else {
            Write-Host "  could not retrieve workflow runs from GitHub API"
        }
        exit 6
    }
    $lastRuns = @($runs | Where-Object {
        ([string]::IsNullOrWhiteSpace($Branch) -or
            ([string]$_.head_branch -ceq $Branch -and [string]$_.head_sha -eq $Commit)) -and
        ([string]::IsNullOrWhiteSpace($Event) -or [string]$_.event -ceq $Event)
    })

    if ($FailuresFromAnyBranch -and -not [string]::IsNullOrWhiteSpace($Branch)) {
        $redConclusions = $script:FailedRunConclusions
        $redRuns = @($runs | Where-Object {
            [string]$_.head_sha -eq $Commit -and [string]$_.status -eq 'completed' -and
                $redConclusions -contains [string]$_.conclusion
        })
        $ignoredRuns = @($runs | Where-Object {
            [string]$_.head_sha -eq $Commit -and [string]$_.head_branch -cne $Branch -and
                [string]$_.status -eq 'completed' -and [string]$_.conclusion -ne 'success' -and
                $redConclusions -notcontains [string]$_.conclusion
        })
        foreach ($run in $ignoredRuns) {
            Write-Host ("  ignored off-branch run: branch=$($run.head_branch) event=$($run.event) " +
                "conclusion=$($run.conclusion) url=$($run.html_url)")
        }
        if ($redRuns.Count -gt 0) {
            Write-Host "[CI WATCH] STATUS=RED"
            Write-Host ("  commit: " + $Commit)
            foreach ($run in $redRuns) {
                Write-Host ("  red run: branch=$($run.head_branch) event=$($run.event) " +
                    "conclusion=$($run.conclusion) url=$($run.html_url)")
            }
            Write-Host "  failed jobs:"
            Write-FailedJobs -Runs $redRuns -RepoSlug $repoIdentity.Slug -HostName $repoIdentity.Host
            exit 1
        }
    }

    if ($lastRuns.Count -eq 0) {
        # No workflow run is registered for this commit yet. GitHub Actions can take
        # several seconds after a push to create the run, so an initial absence is
        # PENDING, not a verdict: keep polling until a run registers or the grace
        # window elapses. Concluding NO_RUNS on the first empty poll is the push->poll
        # race that lets a require_green_ci gate finalize before CI even exists.
        if (-not $sawRuns -and (Get-Date) -lt $noRunsDeadline) {
            Start-Sleep -Seconds $PollSeconds
            continue
        }
        Write-Host "[CI WATCH] STATUS=NO_RUNS"
        Write-Host ("  commit: " + $Commit)
        exit 3
    }
    $sawRuns = $true

    $allCompleted = $true
    foreach ($run in $lastRuns) {
        if ([string]$run.status -ne "completed") {
            $allCompleted = $false
        }
    }

    if ($allCompleted) {
        $badConclusions = @($script:FailedRunConclusions) + @("cancelled")
        $hasRed = $false
        foreach ($run in $lastRuns) {
            if ($badConclusions -contains ([string]$run.conclusion)) {
                $hasRed = $true
            }
        }
        if ($hasRed) {
            Write-Host "[CI WATCH] STATUS=RED"
            Write-Host ("  commit: " + $Commit)
            Write-Host "  failed jobs:"
            Write-FailedJobs -Runs $lastRuns -RepoSlug $repoIdentity.Slug -HostName $repoIdentity.Host
            exit 1
        }

        if (-not [string]::IsNullOrWhiteSpace($RequiredJobs)) {
            $requiredList = @($RequiredJobs.Split(',') | ForEach-Object { $_.Trim() } | Where-Object { $_ -ne "" })
            if ($requiredList.Count -gt 0) {
                $observedJobs = [System.Collections.Generic.HashSet[string]]::new([System.StringComparer]::OrdinalIgnoreCase)
                $successfulJobs = [System.Collections.Generic.HashSet[string]]::new([System.StringComparer]::OrdinalIgnoreCase)
                $unsuccessfulJobs = @()
                $jobsPending = $false
                $repoPrefix = "repos/" + $repoIdentity.Slug
                foreach ($run in $lastRuns) {
                    $runId = if ($run.databaseId) { $run.databaseId } else { $run.id }
                    $allJobs = Get-GhPages -Endpoint "$repoPrefix/actions/runs/$runId/jobs?filter=latest" -Property 'jobs' -HostName $repoIdentity.Host
                    if ($null -eq $allJobs) {
                        Write-Host ("  could not read jobs for run: " + $runId)
                        $unreadableJobs = $true
                        $jobsPending = $true
                        continue
                    }
                    foreach ($job in $allJobs) {
                        if (-not [string]::IsNullOrWhiteSpace($job.name)) {
                            $jobName = ([string]$job.name).Trim()
                            if ($requiredList -contains $jobName -and
                                $null -ne $job.PSObject.Properties["status"] -and
                                [string]$job.status -ne "completed") {
                                $jobsPending = $true
                            }
                            [void]$observedJobs.Add($jobName)
                            if ([string]$job.conclusion -eq "success") {
                                [void]$successfulJobs.Add($jobName)
                            } elseif ([string]$job.conclusion -ne "skipped") {
                                $unsuccessfulJobs += $job
                            }
                        }
                    }
                }
                if (-not $jobsPending) {
                    $missingRequired = @()
                    $unsuccessfulRequired = @()
                    $missingSet = [System.Collections.Generic.HashSet[string]]::new([System.StringComparer]::OrdinalIgnoreCase)
                    $unsuccessfulSet = [System.Collections.Generic.HashSet[string]]::new([System.StringComparer]::OrdinalIgnoreCase)
                    foreach ($req in $requiredList) {
                        if (-not $observedJobs.Contains($req)) {
                            if ($missingSet.Add($req)) { $missingRequired += $req }
                        } elseif (-not $successfulJobs.Contains($req)) {
                            $hasFailure = @($unsuccessfulJobs | Where-Object {
                                [System.StringComparer]::OrdinalIgnoreCase.Equals(([string]$_.name).Trim(), $req)
                            }).Count -gt 0
                            if (-not $hasFailure -and $unsuccessfulSet.Add("$req (skipped)")) {
                                $unsuccessfulRequired += "$req (skipped)"
                            }
                        }
                        foreach ($job in $unsuccessfulJobs) {
                            if ([System.StringComparer]::OrdinalIgnoreCase.Equals(([string]$job.name).Trim(), $req)) {
                                $conclusion = [string]$job.conclusion
                                if ([string]::IsNullOrWhiteSpace($conclusion)) { $conclusion = "no conclusion" }
                                $entry = "$req ($conclusion)"
                                if ($unsuccessfulSet.Add($entry)) { $unsuccessfulRequired += $entry }
                            }
                        }
                    }
                    if ($missingRequired.Count -gt 0 -or $unsuccessfulRequired.Count -gt 0) {
                        Write-Host "[CI WATCH] STATUS=MISSING_REQUIRED_JOBS"
                        Write-Host ("  commit: " + $Commit)
                        if ($missingRequired.Count -gt 0) {
                            Write-Host ("  missing required jobs: " + ($missingRequired -join ", "))
                        }
                        if ($unsuccessfulRequired.Count -gt 0) {
                            Write-Host ("  unsuccessful required jobs: " + ($unsuccessfulRequired -join ", "))
                        }
                        exit 5
                    }
                }
            }
        }

        if (-not $jobsPending) {
            Write-Host "[CI WATCH] STATUS=GREEN"
            Write-Host ("  commit: " + $Commit)
            exit 0
        }
    }

    # A run still in queued/requested/waiting/pending has not been picked up by a
    # runner yet. Do NOT charge that queue time to the build timeout (F1): the
    # TimeoutMinutes budget is for a RUNNING build, not for GitHub's dispatch queue.
    # The build clock starts only once a job actually leaves the queue. If nothing
    # leaves the queue within QueuedGraceMinutes, that is a runner-availability
    # stall, reported distinctly as CI_NOT_STARTED (F2) rather than masqueraded as a
    # slow build (PENDING_TIMEOUT), so the caller can tell an infra outage from a
    # genuinely long run.
    $anyStarted = $false
    foreach ($run in $lastRuns) {
        $runStatus = [string]$run.status
        if ($runStatus -ne "queued" -and $runStatus -ne "requested" -and $runStatus -ne "waiting" -and $runStatus -ne "pending") {
            $anyStarted = $true
        }
    }
    if ($anyStarted -and -not $sawStarted) {
        $sawStarted = $true
        $buildDeadline = (Get-Date).AddMinutes($TimeoutMinutes)
    }

    if (-not $sawStarted) {
        if ((Get-Date) -ge $queuedDeadline) {
            Write-Host "[CI WATCH] STATUS=CI_NOT_STARTED"
            Write-Host ("  commit: " + $Commit)
            Write-Host ("  no CI job left the queue within " + $QueuedGraceMinutes + "m - likely a runner-availability outage, not a slow build.")
            $browserHost = if (-not [string]::IsNullOrWhiteSpace($repoIdentity.Host)) { $repoIdentity.Host } else { "github.com" }
            Write-Host ("  runs: https://" + $browserHost + "/" + $repoIdentity.Slug + "/actions")
            exit 4
        }
    } elseif ((Get-Date) -ge $buildDeadline) {
        if ($unreadableJobs) {
            Write-Host "[CI WATCH] STATUS=API_ERROR"
            Write-Host ("  commit: " + $Commit)
            exit 6
        }
        Write-Host "[CI WATCH] STATUS=PENDING_TIMEOUT"
        Write-Host ("  commit: " + $Commit)
        $browserHost = if (-not [string]::IsNullOrWhiteSpace($repoIdentity.Host)) { $repoIdentity.Host } else { "github.com" }
        Write-Host ("  runs: https://" + $browserHost + "/" + $repoIdentity.Slug + "/actions")
        exit 2
    }

    Start-Sleep -Seconds $PollSeconds
}
