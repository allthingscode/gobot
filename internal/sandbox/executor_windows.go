//go:build windows

package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// New creates an Executor backed by Windows Job Objects.
func New(cfg Config) Executor {
	return &winExecutor{cfg: cfg}
}

type winExecutor struct {
	cfg         Config
	sys         winSyscalls
	processPID  func(*os.Process) int
	withTimeout func(context.Context, time.Duration) (context.Context, context.CancelFunc)
}

type winSyscalls struct {
	createJobObject          func(*windows.SecurityAttributes, *uint16) (windows.Handle, error)
	setInformationJobObject  func(windows.Handle, uint32, uintptr, uint32) (int, error)
	openProcess              func(uint32, bool, uint32) (windows.Handle, error)
	assignProcessToJobObject func(windows.Handle, windows.Handle) error
	createToolhelp32Snapshot func(uint32, uint32) (windows.Handle, error)
	thread32First            func(windows.Handle, *windows.ThreadEntry32) error
	thread32Next             func(windows.Handle, *windows.ThreadEntry32) error
	openThread               func(uint32, bool, uint32) (windows.Handle, error)
	resumeThread             func(windows.Handle) (uint32, error)
	closeHandle              func(windows.Handle) error
	terminateJobObject       func(windows.Handle, uint32) error
}

func (s winSyscalls) defaults() winSyscalls {
	if s.createJobObject == nil {
		s.createJobObject = windows.CreateJobObject
	}
	if s.setInformationJobObject == nil {
		s.setInformationJobObject = windows.SetInformationJobObject
	}
	if s.openProcess == nil {
		s.openProcess = windows.OpenProcess
	}
	if s.assignProcessToJobObject == nil {
		s.assignProcessToJobObject = windows.AssignProcessToJobObject
	}
	if s.createToolhelp32Snapshot == nil {
		s.createToolhelp32Snapshot = windows.CreateToolhelp32Snapshot
	}
	return s.threadDefaults()
}

func (s winSyscalls) threadDefaults() winSyscalls {
	if s.thread32First == nil {
		s.thread32First = windows.Thread32First
	}
	if s.thread32Next == nil {
		s.thread32Next = windows.Thread32Next
	}
	if s.openThread == nil {
		s.openThread = windows.OpenThread
	}
	if s.resumeThread == nil {
		s.resumeThread = windows.ResumeThread
	}
	if s.closeHandle == nil {
		s.closeHandle = windows.CloseHandle
	}
	if s.terminateJobObject == nil {
		s.terminateJobObject = windows.TerminateJobObject
	}
	return s
}

// Run starts name with args inside a Windows Job Object with the configured limits.
// The child process runs with SandboxRoot as its working directory.
// CREATE_SUSPENDED ensures the process is assigned to the Job Object before it executes.
func (e *winExecutor) Run(ctx context.Context, name string, args []string) (string, error) {
	if e.cfg.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = e.timeoutContext(ctx)
		defer cancel()
	}

	sandboxDir, err := sandboxDirectory(e.cfg.SandboxRoot)
	if err != nil {
		return "", err
	}

	sys := e.sys.defaults()

	// Create the Job Object that will contain the child process.
	job, err := sys.createJobObject(nil, nil)
	if err != nil {
		return "", fmt.Errorf("sandbox: CreateJobObject: %w", err)
	}
	defer func() { _ = sys.closeHandle(job) }()

	if err := sys.applyJobLimits(job, e.cfg); err != nil {
		return "", fmt.Errorf("sandbox: applyJobLimits: %w", err)
	}

	// Start the process SUSPENDED so we can assign it to the Job Object
	// before it executes any user code.
	//nolint:gosec // intentional for sandbox executor
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = sandboxDir
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_SUSPENDED | windows.CREATE_NEW_PROCESS_GROUP,
	}
	var outBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &outBuf

	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("sandbox: start: %w", err)
	}

	// F-102: Start a monitor goroutine to ensure the Job Object is terminated
	// if the context is cancelled. exec.CommandContext kills the direct child,
	// but on Windows, cmd.Wait() will hang forever if grandchildren keep pipes
	// open. Terminating the Job Object kills the whole tree and closes the pipes.
	done := make(chan struct{})
	defer close(done)
	go func() {
		monitorJob(ctx, done, sys, job)
	}()

	// Open a handle to the child process by PID and assign it to the Job Object.
	pid := e.pid(cmd.Process)
	if pid < 0 {
		_ = cmd.Process.Kill()
		return "", fmt.Errorf("sandbox: invalid PID: %d", pid)
	}
	ph, err := sys.openProcess(windows.PROCESS_ALL_ACCESS, false, uint32(pid)) //nolint:gosec // G115: PID is validated above
	if err != nil {
		_ = cmd.Process.Kill()
		return "", fmt.Errorf("sandbox: OpenProcess: %w", err)
	}
	defer func() { _ = sys.closeHandle(ph) }()

	if err := sys.assignAndResume(job, ph, uint32(pid)); err != nil { //nolint:gosec // G115: PID is validated above
		_ = cmd.Process.Kill()
		return "", err
	}

	if err := cmd.Wait(); err != nil {
		// Return any captured output alongside the error for diagnostics.
		return outBuf.String(), fmt.Errorf("sandbox: wait: %w", err)
	}
	return outBuf.String(), nil
}

func monitorJob(ctx context.Context, done <-chan struct{}, sys winSyscalls, job windows.Handle) {
	select {
	case <-ctx.Done():
		_ = sys.terminateJobObject(job, 1)
	case <-done:
	}
}

func sandboxDirectory(dir string) (string, error) {
	if dir == "" {
		dir = os.TempDir()
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("sandbox: mkdir %s: %w", dir, err)
	}
	return dir, nil
}

func (sys winSyscalls) assignAndResume(job, process windows.Handle, pid uint32) error {
	if err := sys.assignProcessToJobObject(job, process); err != nil {
		return fmt.Errorf("sandbox: AssignProcessToJobObject: %w", err)
	}
	if err := sys.resumeMainThread(pid); err != nil {
		return fmt.Errorf("sandbox: resumeMainThread: %w", err)
	}
	return nil
}

// applyJobLimits sets resource limits on job using JOBOBJECT_EXTENDED_LIMIT_INFORMATION.
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE is always set so child processes are killed
// when the Job Object handle is closed (deferred in Run).
func applyJobLimits(job windows.Handle, cfg Config) error {
	return (winSyscalls{}).defaults().applyJobLimits(job, cfg)
}

func (sys winSyscalls) applyJobLimits(job windows.Handle, cfg Config) error {
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	var flags uint32 = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE

	if cfg.MaxMemoryMB > 0 {
		info.ProcessMemoryLimit = uintptr(cfg.MaxMemoryMB * 1024 * 1024)
		flags |= windows.JOB_OBJECT_LIMIT_PROCESS_MEMORY
	}
	if cfg.MaxCPUSec > 0 {
		// PerProcessUserTimeLimit is in 100-nanosecond intervals.
		info.BasicLimitInformation.PerProcessUserTimeLimit = int64(cfg.MaxCPUSec * 1e7)
		flags |= windows.JOB_OBJECT_LIMIT_PROCESS_TIME
	}
	info.BasicLimitInformation.LimitFlags = flags

	_, err := sys.setInformationJobObject(
		job,
		uint32(windows.JobObjectExtendedLimitInformation),
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	)
	if err != nil {
		return fmt.Errorf("SetInformationJobObject: %w", err)
	}
	return nil
}

// resumeMainThread enumerates all system threads to find the first thread belonging
// to pid, then calls ResumeThread on it.
func (sys winSyscalls) resumeMainThread(pid uint32) error {
	snap, err := sys.createToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("CreateToolhelp32Snapshot: %w", err)
	}
	defer func() { _ = sys.closeHandle(snap) }()

	threadID, err := sys.findFirstThreadForPID(snap, pid)
	if err != nil {
		return fmt.Errorf("find main thread: %w", err)
	}

	return sys.resumeThreadByID(threadID)
}

func findFirstThreadForPID(snap windows.Handle, pid uint32) (uint32, error) {
	return (winSyscalls{}).defaults().findFirstThreadForPID(snap, pid)
}

func (sys winSyscalls) findFirstThreadForPID(snap windows.Handle, pid uint32) (uint32, error) {
	var te windows.ThreadEntry32
	te.Size = uint32(unsafe.Sizeof(te))
	if err := sys.thread32First(snap, &te); err != nil {
		return 0, fmt.Errorf("Thread32First: %w", err)
	}

	for {
		if te.OwnerProcessID == pid {
			return te.ThreadID, nil
		}
		if err := sys.thread32Next(snap, &te); err != nil {
			if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				break
			}
			return 0, fmt.Errorf("Thread32Next: %w", err)
		}
	}
	return 0, fmt.Errorf("no thread found for PID %d", pid)
}

func resumeThread(threadID uint32) error {
	return (winSyscalls{}).defaults().resumeThreadByID(threadID)
}

func (sys winSyscalls) resumeThreadByID(threadID uint32) error {
	th, err := sys.openThread(windows.THREAD_SUSPEND_RESUME, false, threadID)
	if err != nil {
		return fmt.Errorf("OpenThread: %w", err)
	}
	defer func() { _ = sys.closeHandle(th) }()

	if _, err := sys.resumeThread(th); err != nil {
		return fmt.Errorf("ResumeThread: %w", err)
	}
	return nil
}

func (e *winExecutor) timeoutContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if e.withTimeout != nil {
		return e.withTimeout(ctx, e.cfg.Timeout)
	}
	return context.WithTimeout(ctx, e.cfg.Timeout)
}

func (e *winExecutor) pid(process *os.Process) int {
	if e.processPID != nil {
		return e.processPID(process)
	}
	return process.Pid
}
