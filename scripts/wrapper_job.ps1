# Windows job retained by the wrapper until its process exits.
function Initialize-WrapperJob {
    param(
        [string]$WrapperPath,
        [switch]$DedicatedProcess,
        [switch]$ForceChildAssignment
    )
    $selfAssign = [bool]$DedicatedProcess
    if (-not $selfAssign -and $WrapperPath) {
        $argsList = [Environment]::GetCommandLineArgs()
        for ($i = 1; $i -lt $argsList.Length; $i++) {
            if ($argsList[$i] -ieq '-Command' -or $argsList[$i] -ieq '-c') { break }
            if ($argsList[$i] -ieq '-File' -and $i + 1 -lt $argsList.Length) {
                try {
                    $selfAssign = [string]::Equals(
                        [IO.Path]::GetFullPath($argsList[$i + 1]),
                        [IO.Path]::GetFullPath($WrapperPath),
                        [StringComparison]::OrdinalIgnoreCase)
                } catch { $selfAssign = $false }
                break
            }
        }
    }
    try {
        if (-not ('GobotWrapperJob' -as [type])) {
            Add-Type -TypeDefinition @'
using System;
using System.ComponentModel;
using System.Runtime.InteropServices;
using Microsoft.Win32.SafeHandles;

public static class GobotWrapperJob {
    [StructLayout(LayoutKind.Sequential)]
    struct BasicLimits {
        public long PerProcessUserTimeLimit, PerJobUserTimeLimit;
        public uint LimitFlags;
        public UIntPtr MinimumWorkingSetSize, MaximumWorkingSetSize;
        public uint ActiveProcessLimit;
        public UIntPtr Affinity;
        public uint PriorityClass, SchedulingClass;
    }
    [StructLayout(LayoutKind.Sequential)]
    struct IoCounters {
        public ulong ReadOperationCount, WriteOperationCount, OtherOperationCount;
        public ulong ReadTransferCount, WriteTransferCount, OtherTransferCount;
    }
    [StructLayout(LayoutKind.Sequential)]
    struct ExtendedLimits {
        public BasicLimits BasicLimitInformation;
        public IoCounters IoInfo;
        public UIntPtr ProcessMemoryLimit, JobMemoryLimit, PeakProcessMemoryUsed, PeakJobMemoryUsed;
    }
    [DllImport("kernel32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
    static extern SafeFileHandle CreateJobObject(IntPtr attributes, string name);
    [DllImport("kernel32.dll", SetLastError = true)]
    static extern bool SetInformationJobObject(SafeFileHandle job, int infoClass, ref ExtendedLimits info, uint length);
    [DllImport("kernel32.dll", SetLastError = true)]
    static extern bool AssignProcessToJobObject(SafeFileHandle job, IntPtr process);
    [DllImport("kernel32.dll")]
    static extern IntPtr GetCurrentProcess();
    [DllImport("kernel32.dll", SetLastError = true)]
    static extern IntPtr OpenProcess(uint access, bool inherit, int pid);
    [DllImport("kernel32.dll")]
    static extern bool CloseHandle(IntPtr handle);

    public static SafeFileHandle Create() {
        var job = CreateJobObject(IntPtr.Zero, null); // Default security attributes are not inheritable.
        if (job.IsInvalid) throw new Win32Exception(Marshal.GetLastWin32Error());
        var info = new ExtendedLimits();
        info.BasicLimitInformation.LimitFlags = 0x2000;
        if (!SetInformationJobObject(job, 9, ref info, (uint)Marshal.SizeOf(typeof(ExtendedLimits)))) {
            int error = Marshal.GetLastWin32Error();
            job.Dispose();
            throw new Win32Exception(error);
        }
        return job;
    }
    public static void AssignCurrent(SafeFileHandle job) {
        if (!AssignProcessToJobObject(job, GetCurrentProcess())) throw new Win32Exception(Marshal.GetLastWin32Error());
    }
    public static void AssignChild(SafeFileHandle job, int pid) {
        IntPtr process = OpenProcess(0x0100 | 0x0001, false, pid);
        if (process == IntPtr.Zero) throw new Win32Exception(Marshal.GetLastWin32Error());
        try {
            if (!AssignProcessToJobObject(job, process)) throw new Win32Exception(Marshal.GetLastWin32Error());
        } finally { CloseHandle(process); }
    }
}
'@
        }
        $job = [GobotWrapperJob]::Create()
    } catch {
        Write-Warning "Could not create wrapper job; children may survive wrapper termination: $($_.Exception.Message)"
        Write-Host "Wrapper job mode: unavailable; continuing without job assignment. (child processes may survive)"
        return [pscustomobject]@{ Handle = $null; AssignChildren = $false }
    }
    if (-not $selfAssign) {
        Write-Host 'Wrapper job mode: per-child assignment.'
        return [pscustomobject]@{ Handle = $job; AssignChildren = $true }
    }
    try {
        if ($ForceChildAssignment) { throw 'Simulated wrapper assignment failure' }
        [GobotWrapperJob]::AssignCurrent($job)
        Write-Host 'Wrapper job mode: self-assignment.'
        return [pscustomobject]@{ Handle = $job; AssignChildren = $false }
    } catch {
        Write-Warning "Could not assign wrapper to job; assigning children after start: $($_.Exception.Message)"
        Write-Host 'Wrapper job mode: per-child assignment.'
        return [pscustomobject]@{ Handle = $job; AssignChildren = $true }
    }
}

function Add-WrapperJobChild {
    param($Job, [int]$ProcessId)
    if ($Job.Handle -and $Job.AssignChildren) {
        try { [GobotWrapperJob]::AssignChild($Job.Handle, $ProcessId) }
        catch { Write-Warning "Could not assign child $ProcessId to wrapper job; it may survive wrapper termination: $($_.Exception.Message)" }
    }
}
