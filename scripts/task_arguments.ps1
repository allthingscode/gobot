function Get-GobotTaskArguments {
    param([string]$ScriptPath, [string]$EnvPrefix)
    $escapedPath = $ScriptPath -replace "'", "''"
    return "-NonInteractive -WindowStyle Hidden -ExecutionPolicy Bypass -Command `"$EnvPrefix& '$escapedPath' -DedicatedProcess`""
}
