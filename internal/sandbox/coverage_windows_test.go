//go:build windows

//nolint:testpackage // covers package-private Windows helpers
package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestApplyJobLimitsCPU(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		seconds  float64
		wantTime int64
		wantCPU  bool
	}{{"zero", 0, 0, false}, {"nonzero", 2, 20000000, true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertJobCPULimits(t, tc.seconds, tc.wantTime, tc.wantCPU)
		})
	}
}

func assertJobCPULimits(t *testing.T, seconds float64, wantTime int64, wantCPU bool) {
	t.Helper()
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = windows.CloseHandle(job) })
	if err := applyJobLimits(job, Config{MaxCPUSec: seconds}); err != nil {
		t.Fatal(err)
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	if err := windows.QueryInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
		t.Fatal(err)
	}
	flags := info.BasicLimitInformation.LimitFlags
	if got := flags&windows.JOB_OBJECT_LIMIT_PROCESS_TIME != 0; got != wantCPU {
		t.Errorf("process time flag = %v, want %v", got, wantCPU)
	}
	if flags&windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE == 0 {
		t.Error("kill-on-close flag missing")
	}
	if got := info.BasicLimitInformation.PerProcessUserTimeLimit; got != wantTime {
		t.Errorf("process time = %d, want %d", got, wantTime)
	}
}

func TestApplyJobLimitsWithMemoryAndCPU(t *testing.T) {
	t.Parallel()

	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatalf("CreateJobObject: %v", err)
	}
	t.Cleanup(func() { _ = windows.CloseHandle(job) })

	if err := applyJobLimits(job, Config{MaxMemoryMB: 64, MaxCPUSec: 2}); err != nil {
		t.Fatalf("applyJobLimits: %v", err)
	}
}

func TestResumeThreadInvalidID(t *testing.T) {
	t.Parallel()

	if err := resumeThread(^uint32(0)); err == nil {
		t.Fatal("expected invalid thread id error")
	}
}

func TestFindFirstThreadForPIDReportsMissingPID(t *testing.T) {
	t.Parallel()

	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		t.Fatalf("CreateToolhelp32Snapshot: %v", err)
	}
	t.Cleanup(func() { _ = windows.CloseHandle(snap) })

	_, err = findFirstThreadForPID(snap, ^uint32(0))
	if err == nil {
		t.Fatal("expected missing thread error")
	}
	if !strings.Contains(err.Error(), "no thread found for PID") {
		t.Fatalf("expected missing PID error, got %v", err)
	}
}

func TestExecutorInvalidSandboxRoot(t *testing.T) {
	t.Parallel()

	rootFile := filepath.Join(t.TempDir(), "root-file")
	if err := os.WriteFile(rootFile, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	exec := New(Config{SandboxRoot: filepath.Join(rootFile, "child")})
	_, err := exec.Run(context.Background(), "cmd", []string{"/c", "echo unreachable"})
	if err == nil {
		t.Fatal("expected sandbox root mkdir error")
	}
	if !strings.Contains(err.Error(), "sandbox: mkdir") {
		t.Fatalf("expected mkdir error, got %v", err)
	}
}
