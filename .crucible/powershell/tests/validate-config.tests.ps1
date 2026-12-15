# Smoke tests for powershell/validate-config.ps1.

$ErrorActionPreference = "Stop"
$REPO_ROOT = (Resolve-Path -Path "$PSScriptRoot/../..").Path
. (Join-Path $PSScriptRoot '_harness.ps1')
. (Join-Path $REPO_ROOT "powershell/lib/platform.ps1")
$INIT_SCRIPT = Join-Path $REPO_ROOT "powershell/init-project.ps1"
$VALIDATE_SCRIPT = Join-Path $REPO_ROOT "powershell/validate-config.ps1"
$pwshCmd = Get-PwshCommand
$results = @()







$tempRoot = New-TestFixtureRoot -NameHint "config-test"

try {
    $projectRoot = Join-Path $tempRoot "app"
    $null = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $INIT_SCRIPT -ProjectRoot $projectRoot -ProjectName "Config Test" -Quiet 2>&1 })
    $configPath = Join-Path $projectRoot ".crucible/config.yaml"

    $results += Run-Test -Name "Template config fails until placeholders are replaced" -Body {
        $previousPreference = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        try {
            $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $configPath 2>&1 })
            $exitCode = $LASTEXITCODE
        } finally {
            $ErrorActionPreference = $previousPreference
        }
        $output = $outputLines -join "`n"
        Assert-Result -Name "placeholder exit" -Condition ($exitCode -eq 2) -FailureMessage ("expected exit 2, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "placeholder message" -Condition ($output -match "placeholder") -FailureMessage ("expected placeholder warning. Output: " + $output)
    }

    $results += Run-Test -Name "Configured config passes" -Body {
        $config = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8
        $config = $config.Replace("replace-with-project-quick-test-command", "go test ./...")
        $config = $config.Replace("replace-with-project-full-test-command", "go test ./...")
        $config = $config.Replace("Replace with project-specific engineering rules.", "Keep project-specific mandates current.")
        $config | Out-File -LiteralPath $configPath -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $configPath 2>&1 })
        $output = $outputLines -join "`n"
        Assert-Result -Name "configured exit" -Condition ($LASTEXITCODE -eq 0) -FailureMessage ("expected exit 0, got " + $LASTEXITCODE + ". Output: " + $output)
        Assert-Result -Name "configured message" -Condition ($output -match "CONFIG VALIDATION PASSED") -FailureMessage ("missing pass message. Output: " + $output)
    }

    $results += Run-Test -Name "Missing crucible_root fails" -Body {
        $config = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8
        $configWithoutRoot = $config -replace '(?m)^crucible_root:.+$', ''
        $testPath = Join-Path $projectRoot ".crucible/config-no-root.yaml"
        $configWithoutRoot | Out-File -LiteralPath $testPath -Encoding UTF8

        $previousPreference = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        try {
            $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $testPath 2>&1 })
            $exitCode = $LASTEXITCODE
        } finally {
            $ErrorActionPreference = $previousPreference
        }
        $output = $outputLines -join "`n"
        Assert-Result -Name "no-root exit" -Condition ($exitCode -eq 2) -FailureMessage ("expected exit 2, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "no-root message" -Condition ($output -match "Missing or invalid config field: crucible_root") -FailureMessage ("missing missing-crucible_root message. Output: " + $output)
    }

    $results += Run-Test -Name "Non-existent crucible_root fails" -Body {
        $config = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8
        $badPath = Join-Path $projectRoot "nonexistent-dir-12345"
        $configBadRoot = $config -replace '(?m)^crucible_root:.+$', "crucible_root: `"$badPath`""
        $testPath = Join-Path $projectRoot ".crucible/config-bad-root.yaml"
        $configBadRoot | Out-File -LiteralPath $testPath -Encoding UTF8

        $previousPreference = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        try {
            $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $testPath 2>&1 })
            $exitCode = $LASTEXITCODE
        } finally {
            $ErrorActionPreference = $previousPreference
        }
        $output = $outputLines -join "`n"
        Assert-Result -Name "bad-root exit" -Condition ($exitCode -eq 2) -FailureMessage ("expected exit 2, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "bad-root message" -Condition ($output -match "crucible_root path does not exist") -FailureMessage ("missing non-existent crucible_root message. Output: " + $output)
    }

    $results += Run-Test -Name "Invalid crucible_root structure fails" -Body {
        $config = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8
        $configInvalidRoot = $config -replace '(?m)^crucible_root:.+$', "crucible_root: `"$projectRoot`""
        $testPath = Join-Path $projectRoot ".crucible/config-invalid-root.yaml"
        $configInvalidRoot | Out-File -LiteralPath $testPath -Encoding UTF8

        $previousPreference = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        try {
            $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $testPath 2>&1 })
            $exitCode = $LASTEXITCODE
        } finally {
            $ErrorActionPreference = $previousPreference
        }
        $output = $outputLines -join "`n"
        Assert-Result -Name "invalid-root exit" -Condition ($exitCode -eq 2) -FailureMessage ("expected exit 2, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "invalid-root message" -Condition ($output -match "is not a complete installed Crucible bundle") -FailureMessage ("missing invalid-crucible_root message. Output: " + $output)
    }

    $results += Run-Test -Name "Non-.crucible bundle name is accepted when bundle structure exists" -Body {
        # Copy the installed .crucible bundle to a differently-named directory (.crucible-bundle)
        $altBundleRoot = Join-Path $projectRoot ".crucible-bundle"
        Copy-Item -LiteralPath (Join-Path $projectRoot ".crucible") -Destination $altBundleRoot -Recurse -Force

        $config = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8
        $configAltBundle = $config -replace '(?m)^crucible_root:.+$', 'crucible_root: ".crucible-bundle"'
        $testPath = Join-Path $projectRoot ".crucible/config-alt-bundle.yaml"
        $configAltBundle | Out-File -LiteralPath $testPath -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $testPath 2>&1 })
        $output = $outputLines -join "`n"
        Assert-Result -Name "alt-bundle exit" -Condition ($LASTEXITCODE -eq 0) -FailureMessage ("expected exit 0, got " + $LASTEXITCODE + ". Output: " + $output)
        Assert-Result -Name "alt-bundle message" -Condition ($output -match "CONFIG VALIDATION PASSED") -FailureMessage ("missing pass message. Output: " + $output)
    }

    $results += Run-Test -Name "Non-.crucible bundle name without bundle structure fails" -Body {
        $emptyRoot = Join-Path $projectRoot ".my-bundle"
        New-Item -ItemType Directory -Path $emptyRoot -Force | Out-Null

        $config = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8
        $configEmptyRoot = $config -replace '(?m)^crucible_root:.+$', 'crucible_root: ".my-bundle"'
        $testPath = Join-Path $projectRoot ".crucible/config-empty-bundle.yaml"
        $configEmptyRoot | Out-File -LiteralPath $testPath -Encoding UTF8

        $previousPreference = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        try {
            $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $testPath 2>&1 })
            $exitCode = $LASTEXITCODE
        } finally {
            $ErrorActionPreference = $previousPreference
        }
        $output = $outputLines -join "`n"
        Assert-Result -Name "empty-bundle exit" -Condition ($exitCode -eq 2) -FailureMessage ("expected exit 2, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "empty-bundle message" -Condition ($output -match "is not a complete installed Crucible bundle") -FailureMessage ("missing bundle-structure message. Output: " + $output)
    }

    $results += Run-Test -Name "Missing config fails" -Body {
        $missingPath = Join-Path $projectRoot ".crucible/missing.yaml"
        $previousPreference = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        try {
            $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $missingPath 2>&1 })
            $exitCode = $LASTEXITCODE
        } finally {
            $ErrorActionPreference = $previousPreference
        }
        $output = $outputLines -join "`n"
        Assert-Result -Name "missing exit" -Condition ($exitCode -eq 2) -FailureMessage ("expected exit 2, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "missing message" -Condition ($output -match "file not found") -FailureMessage ("missing file-not-found message. Output: " + $output)
    }

    $results += Run-Test -Name "Config passes when paths section is completely omitted" -Body {
        $config = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8
        # Ensure it has NO paths: block
        $configNoPaths = $config -replace '(?ms)^paths:\s*\r?\n(\s{2}.*\r?\n)*', ''
        $testPath = Join-Path $projectRoot ".crucible/config-no-paths.yaml"
        $configNoPaths | Out-File -LiteralPath $testPath -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $testPath 2>&1 })
        $output = $outputLines -join "`n"
        Assert-Result -Name "no-paths exit" -Condition ($LASTEXITCODE -eq 0) -FailureMessage ("expected exit 0, got " + $LASTEXITCODE + ". Output: " + $output)
        Assert-Result -Name "no-paths message" -Condition ($output -match "CONFIG VALIDATION PASSED") -FailureMessage ("expected pass message. Output: " + $output)
    }

    $results += Run-Test -Name "Config fails when paths section is present but incomplete" -Body {
        $config = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8
        # Add an incomplete paths section (only backlog)
        $incompletePaths = "`r`npaths:`r`n  backlog: .crucible/backlog`r`n"
        $configBadPaths = $config + $incompletePaths
        $testPath = Join-Path $projectRoot ".crucible/config-bad-paths.yaml"
        $configBadPaths | Out-File -LiteralPath $testPath -Encoding UTF8

        $previousPreference = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        try {
            $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $testPath 2>&1 })
            $exitCode = $LASTEXITCODE
        } finally {
            $ErrorActionPreference = $previousPreference
        }
        $output = $outputLines -join "`n"
        Assert-Result -Name "bad-paths exit" -Condition ($exitCode -eq 2) -FailureMessage ("expected exit 2, got " + $exitCode + ". Output: " + $output)
        Assert-Result -Name "bad-paths message" -Condition ($output -match "Missing or invalid config field: paths.session") -FailureMessage ("missing missing-paths message. Output: " + $output)
    }

    $results += Run-Test -Name "Config passes when paths section contains a custom relative backlog path" -Body {
        $config = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8
        # Replace the paths block with a valid custom relative backlog path
        $customPaths = "`r`npaths:`r`n  backlog: custom/backlog`r`n  session: .crucible/session`r`n  workspaces: .crucible/.agent-workspaces`r`n  prompts: .crucible/prompts`r`n  personas: .crucible/personas`r`n  sops: .crucible/sops`r`n"
        $configCustomPaths = ($config -replace '(?ms)^paths:\s*\r?\n(\s{2}.*\r?\n)*', '') + $customPaths
        $testPath = Join-Path $projectRoot ".crucible/config-custom-paths.yaml"
        $configCustomPaths | Out-File -LiteralPath $testPath -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $testPath 2>&1 })
        $output = $outputLines -join "`n"
        Assert-Result -Name "custom-paths exit" -Condition ($LASTEXITCODE -eq 0) -FailureMessage ("expected exit 0, got " + $LASTEXITCODE + ". Output: " + $output)
        Assert-Result -Name "custom-paths message" -Condition ($output -match "CONFIG VALIDATION PASSED") -FailureMessage ("expected pass message. Output: " + $output)
    }

    $results += Run-Test -Name "Config fails when backlog path is absolute or escapes project root" -Body {
        $config = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8
        
        # 1. Test Absolute backlog path
        $absolutePath = "`r`npaths:`r`n  backlog: C:\Absolute\Path`r`n  session: .crucible/session`r`n  workspaces: .crucible/.agent-workspaces`r`n  prompts: .crucible/prompts`r`n  personas: .crucible/personas`r`n  sops: .crucible/sops`r`n"
        $configAbsPaths = ($config -replace '(?ms)^paths:\s*\r?\n(\s{2}.*\r?\n)*', '') + $absolutePath
        $testPathAbs = Join-Path $projectRoot ".crucible/config-abs-paths.yaml"
        $configAbsPaths | Out-File -LiteralPath $testPathAbs -Encoding UTF8

        $previousPreference = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        try {
            $outputLinesAbs = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $testPathAbs 2>&1 })
            $exitCodeAbs = $LASTEXITCODE
        } finally {
            $ErrorActionPreference = $previousPreference
        }
        $outputAbs = $outputLinesAbs -join "`n"
        Assert-Result -Name "abs-paths exit" -Condition ($exitCodeAbs -eq 2) -FailureMessage ("expected exit 2, got " + $exitCodeAbs + ". Output: " + $outputAbs)
        Assert-Result -Name "abs-paths message" -Condition ($outputAbs -match "paths.backlog must be a relative path") -FailureMessage ("expected relative path error message. Output: " + $outputAbs)

        # 2. Test escaping backlog path
        $escapingPath = "`r`npaths:`r`n  backlog: ../escaped`r`n  session: .crucible/session`r`n  workspaces: .crucible/.agent-workspaces`r`n  prompts: .crucible/prompts`r`n  personas: .crucible/personas`r`n  sops: .crucible/sops`r`n"
        $configEscPaths = ($config -replace '(?ms)^paths:\s*\r?\n(\s{2}.*\r?\n)*', '') + $escapingPath
        $testPathEsc = Join-Path $projectRoot ".crucible/config-esc-paths.yaml"
        $configEscPaths | Out-File -LiteralPath $testPathEsc -Encoding UTF8

        $ErrorActionPreference = "Continue"
        try {
            $outputLinesEsc = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $testPathEsc 2>&1 })
            $exitCodeEsc = $LASTEXITCODE
        } finally {
            $ErrorActionPreference = $previousPreference
        }
        $outputEsc = $outputLinesEsc -join "`n"
        Assert-Result -Name "esc-paths exit" -Condition ($exitCodeEsc -eq 2) -FailureMessage ("expected exit 2, got " + $exitCodeEsc + ". Output: " + $outputEsc)
        Assert-Result -Name "esc-paths message" -Condition ($outputEsc -match "paths.backlog must not escape the project root") -FailureMessage ("expected escaping error message. Output: " + $outputEsc)
    }

    $results += Run-Test -Name "Nested custom crucible_root (e.g. tools/crucible) is accepted when bundle structure exists" -Body {
        $toolsCrucibleRoot = Join-Path $projectRoot "tools/crucible"
        New-Item -ItemType Directory -Path (Split-Path -Parent $toolsCrucibleRoot) -Force | Out-Null
        Copy-Item -LiteralPath (Join-Path $projectRoot ".crucible") -Destination $toolsCrucibleRoot -Recurse -Force

        $config = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8
        $configToolsCrucible = $config -replace '(?m)^crucible_root:.+$', 'crucible_root: "tools/crucible"'
        $testPath = Join-Path $projectRoot ".crucible/config-tools-crucible.yaml"
        $configToolsCrucible | Out-File -LiteralPath $testPath -Encoding UTF8

        $outputLines = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $testPath 2>&1 })
        $output = $outputLines -join "`n"
        Assert-Result -Name "tools-crucible exit" -Condition ($LASTEXITCODE -eq 0) -FailureMessage ("expected exit 0, got " + $LASTEXITCODE + ". Output: " + $output)
        Assert-Result -Name "tools-crucible message" -Condition ($output -match "CONFIG VALIDATION PASSED") -FailureMessage ("missing pass message. Output: " + $output)
    }

    $results += Run-Test -Name "Escaping or absolute crucible_root fails" -Body {
        $config = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8

        # 1. Escaping path
        $configEsc = $config -replace '(?m)^crucible_root:.+$', 'crucible_root: "../escaped"'
        $testPathEsc = Join-Path $projectRoot ".crucible/config-esc-root.yaml"
        $configEsc | Out-File -LiteralPath $testPathEsc -Encoding UTF8

        $previousPreference = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        try {
            $outputLinesEsc = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $testPathEsc 2>&1 })
            $exitCodeEsc = $LASTEXITCODE
        } finally {
            $ErrorActionPreference = $previousPreference
        }
        $outputEsc = $outputLinesEsc -join "`n"
        Assert-Result -Name "esc-root exit" -Condition ($exitCodeEsc -eq 2) -FailureMessage ("expected exit 2, got " + $exitCodeEsc + ". Output: " + $outputEsc)
        Assert-Result -Name "esc-root message" -Condition ($outputEsc -match "crucible_root must not escape the project root") -FailureMessage ("expected escaping error message. Output: " + $outputEsc)

        # 2. Windows drive-rooted path
        $configWin = $config -replace '(?m)^crucible_root:.+$', 'crucible_root: "C:\some\path"'
        $testPathWin = Join-Path $projectRoot ".crucible/config-win-root.yaml"
        $configWin | Out-File -LiteralPath $testPathWin -Encoding UTF8

        $ErrorActionPreference = "Continue"
        try {
            $outputLinesWin = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $testPathWin 2>&1 })
            $exitCodeWin = $LASTEXITCODE
        } finally {
            $ErrorActionPreference = $previousPreference
        }
        $outputWin = $outputLinesWin -join "`n"
        Assert-Result -Name "win-root exit" -Condition ($exitCodeWin -eq 2) -FailureMessage ("expected exit 2, got " + $exitCodeWin + ". Output: " + $outputWin)
        Assert-Result -Name "win-root message" -Condition ($outputWin -match "crucible_root must be a relative path") -FailureMessage ("expected relative path error message. Output: " + $outputWin)

        # 3. Unix absolute path
        $configUnix = $config -replace '(?m)^crucible_root:.+$', 'crucible_root: "/tmp/crucible"'
        $testPathUnix = Join-Path $projectRoot ".crucible/config-unix-root.yaml"
        $configUnix | Out-File -LiteralPath $testPathUnix -Encoding UTF8

        $ErrorActionPreference = "Continue"
        try {
            $outputLinesUnix = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $testPathUnix 2>&1 })
            $exitCodeUnix = $LASTEXITCODE
        } finally {
            $ErrorActionPreference = $previousPreference
        }
        $outputUnix = $outputLinesUnix -join "`n"
        Assert-Result -Name "unix-root exit" -Condition ($exitCodeUnix -eq 2) -FailureMessage ("expected exit 2, got " + $exitCodeUnix + ". Output: " + $outputUnix)
        Assert-Result -Name "unix-root message" -Condition ($outputUnix -match "crucible_root must be a relative path") -FailureMessage ("expected relative path error message. Output: " + $outputUnix)
    }

    $results += Run-Test -Name "Config with manifest_files validates correctly" -Body {
        $config = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8
        
        # 1. Valid config with manifest_files block syntax
        $configWithManifest = $config + "`nmanifest_files:`n  - go.mod`n  - go.sum`n"
        $testPathWith = Join-Path $projectRoot ".crucible/config-with-manifest.yaml"
        $configWithManifest | Out-File -LiteralPath $testPathWith -Encoding UTF8

        $outputLinesWith = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $testPathWith 2>&1 })
        $exitCodeWith = $LASTEXITCODE
        $outputWith = $outputLinesWith -join "`n"
        Assert-Result -Name "valid manifest exit" -Condition ($exitCodeWith -eq 0) -FailureMessage ("expected exit 0 for valid manifest_files config, got " + $exitCodeWith + ". Output: " + $outputWith)

        # 2. Invalid config with malformed manifest_files scalar syntax
        $configBadManifest = $config + "`nmanifest_files: go.mod`n"
        $testPathBad = Join-Path $projectRoot ".crucible/config-bad-manifest.yaml"
        $configBadManifest | Out-File -LiteralPath $testPathBad -Encoding UTF8

        $previousPreference = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        try {
            $outputLinesBad = @(Invoke-ExternalCommand -AsLines { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $testPathBad 2>&1 })
            $exitCodeBad = $LASTEXITCODE
        } finally {
            $ErrorActionPreference = $previousPreference
        }
        $outputBad = $outputLinesBad -join "`n"
        Assert-Result -Name "bad manifest exit" -Condition ($exitCodeBad -eq 2) -FailureMessage ("expected exit 2 for invalid manifest_files, got " + $exitCodeBad + ". Output: " + $outputBad)
        Assert-Result -Name "bad manifest message" -Condition ($outputBad -match "manifest_files must be an array") -FailureMessage ("expected array validation error message. Output: " + $outputBad)
    }

    # The review block was validated three keys deep - diff_tool, editor, auto_push -
    # and everything the CI publish gate reads went unchecked. A malformed value there
    # validated clean and then read as its default at runtime, which for
    # require_green_ci means the gate is off in a file that says it is on.
    $goodReview = @"

review:
  diff_tool: zed
  editor: zed
  auto_push: false
  require_green_ci: true
  ci_post_push_watch: false
  ci_timeout_minutes: 20
  ci_queued_grace_minutes: 15
  ci_no_runs_grace_minutes: 2
  ci_poll_seconds: 10
  ci_staging_branch_prefix: staging/
  ci_required_checks: build
"@

    function New-ReviewConfig {
        param([string]$Name, [string]$Review)
        $base = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8
        $path = Join-Path $projectRoot (".crucible/config-" + $Name + ".yaml")
        [System.IO.File]::WriteAllText($path, ($base + $Review), (New-Object System.Text.UTF8Encoding($false)))
        return $path
    }

    $results += Run-Test -Name "A well-formed review block passes" -Body {
        $path = New-ReviewConfig -Name "review-good" -Review $goodReview
        $cmd = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $path }
        Assert-Result -Name "good review exit" -Condition ($cmd.ExitCode -eq 0) -FailureMessage ("expected exit 0, got " + $cmd.ExitCode + ". Output: " + $cmd.Output)
    }

    $results += Run-Test -Name "A non-boolean review CI flag fails validation" -Body {
        $path = New-ReviewConfig -Name "review-bad-bool" -Review ($goodReview -replace "require_green_ci: true", "require_green_ci: yes")
        $cmd = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $path }
        Assert-Result -Name "bad bool exit" -Condition ($cmd.ExitCode -eq 2) -FailureMessage ("expected exit 2 for require_green_ci: yes, got " + $cmd.ExitCode + ". Output: " + $cmd.Output)
        Assert-Result -Name "bad bool message" -Condition ($cmd.Output -match "review\.require_green_ci must be true or false") -FailureMessage ("expected the boolean message. Output: " + $cmd.Output)
    }

    $results += Run-Test -Name "A non-numeric review CI timeout fails validation" -Body {
        $path = New-ReviewConfig -Name "review-bad-timeout" -Review ($goodReview -replace "ci_timeout_minutes: 20", "ci_timeout_minutes: soon")
        $cmd = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $path }
        Assert-Result -Name "bad timeout exit" -Condition ($cmd.ExitCode -eq 2) -FailureMessage ("expected exit 2 for ci_timeout_minutes: soon, got " + $cmd.ExitCode + ". Output: " + $cmd.Output)
        Assert-Result -Name "bad timeout message" -Condition ($cmd.Output -match "review\.ci_timeout_minutes must be a non-negative integer") -FailureMessage ("expected the numeric message. Output: " + $cmd.Output)
    }

    foreach ($key in @("ci_timeout_minutes", "ci_queued_grace_minutes", "ci_no_runs_grace_minutes", "ci_poll_seconds")) {
        $results += Run-Test -Name "Validator checks review.$key numeric values" -Body {
            foreach ($value in @("twenty", "-5", "1.5", "2147483648", "0", "1")) {
                $review = $goodReview -replace ("${key}: [0-9]+"), "${key}: $value"
                $path = New-ReviewConfig -Name "numeric-review" -Review $review
                $cmd = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -File $VALIDATE_SCRIPT -ConfigPath $path }
                $expected = if ($value -eq "1" -or ($value -eq "0" -and $key -ne "ci_poll_seconds")) { 0 } else { 2 }
                Assert-Result -Name "review.$key value $value verdict" -Condition ($cmd.ExitCode -eq $expected) -FailureMessage ($cmd.Output -join "`n")
                if ($expected -ne 0) {
                    $expectedMessage = if ($key -eq "ci_poll_seconds") { "positive integer of seconds" } else { "non-negative integer of minutes" }
                    Assert-Result -Name "review.$key invalid value is named" -Condition (($cmd.Output -join "`n").Contains("review.$key must be a $expectedMessage")) -FailureMessage ($cmd.Output -join "`n")
                }
            }
        }
    }

    $results += Run-Test -Name "A review key present but valueless is reported, not treated as absent" -Body {
        $path = New-ReviewConfig -Name "review-valueless" -Review ($goodReview -replace "require_green_ci: true", "require_green_ci:")
        $cmd = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $path }
        Assert-Result -Name "valueless exit" -Condition ($cmd.ExitCode -eq 2) -FailureMessage ("expected exit 2 for a valueless require_green_ci, got " + $cmd.ExitCode + ". Output: " + $cmd.Output)
        Assert-Result -Name "valueless message" -Condition ($cmd.Output -match "present but carries no value") -FailureMessage ("expected the unreadable-key message. Output: " + $cmd.Output)
    }

    # hooks.project_dir is validated by the accessor the git hooks call, so a value that
    # passes here is one the hooks accept. Item 150.
    $results += Run-Test -Name "hooks.project_dir passes when it names a project directory and fails otherwise" -Body {
        New-Item -ItemType Directory -Path (Join-Path $projectRoot "scripts/hooks") -Force | Out-Null
        $good = New-ReviewConfig -Name "hooks-good" -Review "`nhooks:`n  project_dir: scripts/hooks`n"
        $cmd = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $good }
        Assert-Result -Name "good hooks exit" -Condition ($cmd.ExitCode -eq 0) -FailureMessage ("expected exit 0, got " + $cmd.ExitCode + ". Output: " + $cmd.Output)

        $cases = @(
            @{ Value = "scripts/missing"; Message = "does not exist" },
            @{ Value = "../hooks"; Message = "must not escape the project root" },
            @{ Value = ".crucible/scripts/hooks"; Message = "not a directory under \.crucible" }
        )
        foreach ($case in $cases) {
            $path = New-ReviewConfig -Name ("hooks-bad-" + [guid]::NewGuid().ToString("N").Substring(0, 6)) -Review ("`nhooks:`n  project_dir: " + $case.Value + "`n")
            $bad = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $path }
            Assert-Result -Name ("bad hooks exit: " + $case.Value) -Condition ($bad.ExitCode -eq 2) -FailureMessage ("expected exit 2 for project_dir " + $case.Value + ", got " + $bad.ExitCode + ". Output: " + $bad.Output)
            Assert-Result -Name ("bad hooks message: " + $case.Value) -Condition ($bad.Output -match $case.Message) -FailureMessage ("expected '" + $case.Message + "' for " + $case.Value + ". Output: " + $bad.Output)
        }
    }

    # Item 178: orchestration.approval is checked in config.yaml and in the local file beside it.
    $results += Run-Test -Name "orchestration.approval accepts the two modes and refuses others, in either file" -Body {
        $good = New-ReviewConfig -Name "approval-good" -Review "`norchestration:`n  approval: to-gate`n"
        $cmd = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $good }
        Assert-Result -Name "good approval exit" -Condition ($cmd.ExitCode -eq 0) -FailureMessage ("expected exit 0, got " + $cmd.ExitCode + ". Output: " + $cmd.Output)

        $bad = New-ReviewConfig -Name "approval-bad" -Review "`norchestration:`n  approval: always`n"
        $cmd = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $bad }
        Assert-Result -Name "bad approval exit" -Condition ($cmd.ExitCode -eq 2) -FailureMessage ("expected exit 2 for approval: always, got " + $cmd.ExitCode + ". Output: " + $cmd.Output)
        Assert-Result -Name "bad approval message" -Condition ($cmd.Output -match "must be one of: per-phase, to-gate") -FailureMessage ("expected the allowed values. Output: " + $cmd.Output)

        $localPath = Join-Path $projectRoot ".crucible/config.local.yaml"
        try {
            [System.IO.File]::WriteAllText($localPath, "orchestration:`n  approval: sometimes`n", (New-Object System.Text.UTF8Encoding($false)))
            $cmd = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $good }
            Assert-Result -Name "bad local exit" -Condition ($cmd.ExitCode -eq 2) -FailureMessage ("expected exit 2 for a bad config.local.yaml, got " + $cmd.ExitCode + ". Output: " + $cmd.Output)
            Assert-Result -Name "bad local names the file" -Condition ($cmd.Output -match "config\.local\.yaml") -FailureMessage ("expected the local file to be named. Output: " + $cmd.Output)
        } finally {
            Remove-Item -LiteralPath $localPath -Force -ErrorAction SilentlyContinue
        }
    }

    $results += Run-Test -Name "Indent width does not change the verdict" -Body {
        # The runtime reads this file indent-agnostically. A validator that only
        # understands two spaces disagrees with it about the same config, and reports
        # fields as missing that the runtime reads without trouble.
        $base = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8
        $widened = (($base + $goodReview) -split "`r?`n" | ForEach-Object {
            if ($_ -match '^( +)(.*)$') { (" " * ($Matches[1].Length * 2)) + $Matches[2] } else { $_ }
        }) -join "`n"
        $widened = $widened.Replace("go test ./...", "Write-Output wide-check-executed")
        $path = Join-Path $projectRoot ".crucible/config-wide-indent.yaml"
        [System.IO.File]::WriteAllText($path, $widened, (New-Object System.Text.UTF8Encoding($false)))

        $cmd = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $path }
        Assert-Result -Name "wide indent exit" -Condition ($cmd.ExitCode -eq 0) -FailureMessage ("expected a 4-space config to validate the same as a 2-space one, got exit " + $cmd.ExitCode + ". Output: " + $cmd.Output)
        $runnerRoot = Join-Path $tempRoot "wide-runner"
        New-Item -ItemType Directory -Path (Join-Path $runnerRoot ".crucible") -Force | Out-Null
        [IO.File]::WriteAllText((Join-Path $runnerRoot ".crucible/config.yaml"), $widened)
        . (Join-Path $REPO_ROOT "powershell/lib/config-helpers.ps1")
        $primaryBranch = Get-ConfigBlockValue -Content $widened -Path @("project", "default_branch") -Source "fixture"
        git -C $runnerRoot init --initial-branch=$primaryBranch --quiet
        git -C $runnerRoot config user.name Test
        git -C $runnerRoot config user.email test@example.com
        git -C $runnerRoot config commit.gpgSign false
        git -C $runnerRoot add .crucible/config.yaml
        git -C $runnerRoot -c core.hooksPath= commit -m fixture --quiet
        foreach ($mode in @("quick", "full")) {
            $checks = @(Get-VerificationChecks -Content $widened -Mode $mode)
            Assert-Result -Name "wide $mode check count" -Condition ($checks.Count -eq 1) -FailureMessage "Expected one configured check"
            $output = Invoke-Expression $checks[0].Command
            Assert-Result -Name "wide $mode check executes" -Condition ($output -eq "wide-check-executed") -FailureMessage "Configured check did not execute"
            $run = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -File (Join-Path $REPO_ROOT "powershell/run-isolated-checks.ps1") -ProjectRoot $runnerRoot -TaskId R-256 -Mode $mode -Commit HEAD }
            Assert-Result -Name "wide $mode runner executes checks" -Condition ($run.ExitCode -eq 0 -and ($run.Output -join "`n").Contains("wide-check-executed")) -FailureMessage ($run.Output -join "`n")
        }
    }

    $results += Run-Test -Name "Schema config.schema.json pattern regression test" -Body {
        $schemaPath = Join-Path $REPO_ROOT "schemas/config.schema.json"
        Assert-Result -Name "schema exists" -Condition (Test-Path -LiteralPath $schemaPath) -FailureMessage "config.schema.json not found"
        $schemaContent = Get-Content -LiteralPath $schemaPath -Raw -Encoding UTF8

        $obsoletePatternString = '"pattern": "^\\.crucible($|[\\\\/])"'
        Assert-Result -Name "obsolete pattern gone" -Condition (-not $schemaContent.Contains($obsoletePatternString)) -FailureMessage "config.schema.json still contains the obsolete crucible_root pattern string"

        $newPatternString = '"pattern": "^(?![A-Za-z]:)(?![\\\\/])(?!.*(^|[\\\\/])\\.\\.($|[\\\\/])).+"'
        Assert-Result -Name "new pattern present" -Condition ($schemaContent.Contains($newPatternString)) -FailureMessage "config.schema.json does not contain the new pattern string"
    }

    $results += Run-Test -Name "Verification host_gate and alternative_runner values are validated" -Body {
        $base = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8
        $hostGateConfig = [regex]::Replace($base, '(?m)(^\s{6}command:.*$)', '$1' + [Environment]::NewLine + '      host_gate: gpu', 1)
        $hostGatePath = Join-Path $projectRoot ".crucible/config-bad-host-gate.yaml"
        [System.IO.File]::WriteAllText($hostGatePath, $hostGateConfig, (New-Object System.Text.UTF8Encoding($false)))
        $hostGate = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $hostGatePath }
        Assert-Result -Name "unsupported host_gate exit" -Condition ($hostGate.ExitCode -eq 2) -FailureMessage ("expected exit 2, got " + $hostGate.ExitCode + ". Output: " + $hostGate.Output)
        Assert-Result -Name "unsupported host_gate message" -Condition ($hostGate.Output -match 'verification host_gate must be cgo, os=windows\|linux\|macos, command=<name>, or env=<name> \(got ''gpu''\)\.') -FailureMessage $hostGate.Output

        $runnerConfig = [regex]::Replace($base, '(?m)(^\s{6}command:.*$)', '$1' + [Environment]::NewLine + '      alternative_runner: ""', 1)
        $runnerPath = Join-Path $projectRoot ".crucible/config-empty-alternative-runner.yaml"
        [System.IO.File]::WriteAllText($runnerPath, $runnerConfig, (New-Object System.Text.UTF8Encoding($false)))
        $runner = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $runnerPath }
        Assert-Result -Name "empty alternative_runner exit" -Condition ($runner.ExitCode -eq 2) -FailureMessage ("expected exit 2, got " + $runner.ExitCode + ". Output: " + $runner.Output)
        Assert-Result -Name "empty alternative_runner message" -Condition ($runner.Output -match 'verification alternative_runner must be a non-empty command\.') -FailureMessage $runner.Output
    }

    $identityCases = @(
        @{ Label = 'same mode'; Name = 'unit'; First = 'go test -race ./...'; Second = 'go test ./...'; Block = "  quick:`n    - name: unit`n      command: go test -race ./...`n      host_gate: cgo`n    - name: unit`n      command: go test ./...`n  full: []" },
        @{ Label = 'across modes'; Name = 'unit'; First = 'go test -race ./...'; Second = 'go test ./...'; Block = "  quick:`n    - name: unit`n      command: go test -race ./...`n  full:`n    - name: unit`n      command: go test ./..." },
        @{ Label = 'config check'; Name = 'unit'; First = 'go test -race ./...'; Second = 'go test ./...'; Block = "  quick:`n    - name: unit`n      command: go test -race ./...`n  full: []`n  config_check:`n    name: unit`n    command: go test ./..." },
        @{ Label = 'case and whitespace'; Name = 'UNIT'; First = 'go test -race ./...'; Second = 'go test ./...'; Block = "  quick:`n    - name: unit`n      command: go test -race ./...`n  full:`n    - name: ' UNIT '`n      command: go test ./..." }
    )
    foreach ($builtIn in @('Encoding guard (BOM/mojibake)', 'Encoding guard (whitespace)', 'Project pre-push hook', 'verification.quick checks', 'verification.full checks')) {
        $identityCases += @{ Label = $builtIn; Name = $builtIn; First = 'built-in'; Second = 'go test ./...'; Block = "  quick:`n    - name: $builtIn`n      command: go test ./...`n  full: []" }
    }
    foreach ($case in $identityCases) {
        $results += Run-Test -Name ("Ambiguous check identities fail validation: " + $case.Label) -Body {
            $base = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8
            $candidate = [regex]::Replace($base, '(?ms)^verification:.*?(?=^\S|\z)', "verification:`n" + $case.Block + "`n`n")
            $candidatePath = Join-Path $projectRoot '.crucible/config-duplicate.yaml'
            [IO.File]::WriteAllText($candidatePath, $candidate, [Text.UTF8Encoding]::new($false))
            $res = Invoke-ExternalCommand { & $pwshCmd -NoProfile -File $VALIDATE_SCRIPT -ConfigPath $candidatePath }
            $out = $res.Output -join "`n"
            Assert-Result -Name ("validator refuses duplicate identity: " + $case.Label) -Condition ($res.ExitCode -eq 2 -and $out.Contains('Duplicate verification check name') -and $out.Contains($case.Name) -and $out.Contains($case.First) -and $out.Contains($case.Second)) -FailureMessage $out
        }
    }

    # Item 245: the validator read host_gate with the config scalar reader, which drops a
    # trailing comment, and the runner read it without, so a commented gate validated and
    # then threw at run time. Both now ask Get-VerificationChecks.
    $results += Run-Test -Name "A host_gate the runner cannot read fails validation" -Body {
        $base = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8
        $commented = [regex]::Replace($base, '(?m)(^\s{6}command:.*$)', '$1' + [Environment]::NewLine + '      host_gate: cgo  # race detector', 1)
        $commentedPath = Join-Path $projectRoot ".crucible/config-commented-host-gate.yaml"
        [System.IO.File]::WriteAllText($commentedPath, $commented, (New-Object System.Text.UTF8Encoding($false)))
        $res = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $commentedPath }
        Assert-Result -Name "commented host_gate exit" -Condition ($res.ExitCode -eq 2) -FailureMessage ("expected exit 2, got " + $res.ExitCode + ". Output: " + $res.Output)
        Assert-Result -Name "commented host_gate names the value the runner reads" -Condition ($res.Output -match [regex]::Escape("(got 'cgo  # race detector')")) -FailureMessage $res.Output

        $elsewhere = $base.TrimEnd() + [Environment]::NewLine + "unrelated:" + [Environment]::NewLine + "  block:" + [Environment]::NewLine + "    entry:" + [Environment]::NewLine + "      host_gate: gpu" + [Environment]::NewLine
        $elsewherePath = Join-Path $projectRoot ".crucible/config-host-gate-elsewhere.yaml"
        [System.IO.File]::WriteAllText($elsewherePath, $elsewhere, (New-Object System.Text.UTF8Encoding($false)))
        $outside = Invoke-ExternalCommand { & (Get-PwshCommand) -NoProfile -ExecutionPolicy Bypass -File $VALIDATE_SCRIPT -ConfigPath $elsewherePath }
        Assert-Result -Name "host_gate outside verification is not a check" -Condition ($outside.Output -notmatch 'verification host_gate must be') -FailureMessage $outside.Output
    }

    # Item 254: the validator reports the state the checks runner refuses. A warning, so
    # validating an edit before committing it still exits 0. Last test: it commits the file.
    $results += Run-Test -Name "The validator warns when config.yaml differs from HEAD and is silent once committed (item 254)" -Body {
        $null = Invoke-ExternalCommand { git -C $projectRoot init --quiet }
        $null = Invoke-ExternalCommand { git -C $projectRoot add -- .crucible/config.yaml }
        $null = Invoke-ExternalCommand { git -C $projectRoot -c user.name=Test -c user.email=test@example.com -c commit.gpgSign=false commit --quiet -m config }
        $clean = Invoke-ExternalCommand { & $pwshCmd -NoProfile -File $VALIDATE_SCRIPT -ConfigPath $configPath }
        $cleanOut = $clean.Output -join "`n"
        Assert-Result -Name "a committed config draws no commit warning" -Condition ($clean.ExitCode -eq 0 -and -not $cleanOut.Contains("refuses this config until it is committed")) -FailureMessage $cleanOut

        [IO.File]::AppendAllText($configPath, "# uncommitted edit`n", [Text.UTF8Encoding]::new($false))
        $dirty = Invoke-ExternalCommand { & $pwshCmd -NoProfile -File $VALIDATE_SCRIPT -ConfigPath $configPath }
        $dirtyOut = $dirty.Output -join "`n"
        Assert-Result -Name "an uncommitted edit is reported with the file and the remedy" -Condition ($dirty.ExitCode -eq 0 -and $dirtyOut.Contains("refuses this config until it is committed") -and $dirtyOut.Contains("uncommitted changes") -and $dirtyOut.Contains("Remedy:")) -FailureMessage $dirtyOut
    }
}
finally {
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
