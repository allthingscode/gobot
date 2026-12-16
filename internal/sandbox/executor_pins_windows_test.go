//go:build windows

//nolint:testpackage // exercises the private per-executor syscall seam
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"github.com/allthingscode/gobot/internal/testutil"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

const pinExhausted = "exhausted"

type pinCalls struct {
	fail     string
	sentinel error
	calls    []string
	pid      uint32
	child    windows.Handle
	childErr error
}

func (p *pinCalls) call(name string) error {
	p.calls = append(p.calls, name)
	if p.fail == name {
		return p.sentinel
	}
	return nil
}

func (p *pinCalls) syscalls() winSyscalls {
	return winSyscalls{
		createJobObject:         func(*windows.SecurityAttributes, *uint16) (windows.Handle, error) { return 11, p.call("create") },
		setInformationJobObject: func(windows.Handle, uint32, uintptr, uint32) (int, error) { return 0, p.call("limits") },
		openProcess: func(_ uint32, _ bool, pid uint32) (windows.Handle, error) {
			p.pid = pid
			p.child, p.childErr = windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, pid)
			return 12, p.call("process")
		},
		assignProcessToJobObject: func(windows.Handle, windows.Handle) error { return p.call("assign") },
		createToolhelp32Snapshot: func(uint32, uint32) (windows.Handle, error) { return 13, p.call("snapshot") },
		thread32First: func(_ windows.Handle, entry *windows.ThreadEntry32) error {
			entry.OwnerProcessID = p.pid
			if p.fail == "next" || p.fail == pinExhausted {
				entry.OwnerProcessID = 0
			}
			entry.ThreadID = 42
			return p.call("first")
		},
		thread32Next: func(windows.Handle, *windows.ThreadEntry32) error {
			if p.fail == pinExhausted {
				p.calls = append(p.calls, "next")
				return windows.ERROR_NO_MORE_FILES
			}
			return p.call("next")
		},
		openThread:         func(uint32, bool, uint32) (windows.Handle, error) { return 14, p.call("thread") },
		resumeThread:       func(windows.Handle) (uint32, error) { return 0, p.call("resume") },
		closeHandle:        func(h windows.Handle) error { p.calls = append(p.calls, fmt.Sprintf("close%d", h)); return nil },
		terminateJobObject: func(windows.Handle, uint32) error { return p.call("terminate") },
	}
}

//nolint:paralleltest // marks the inherited subprocess environment
func TestRunSyscallFailures(t *testing.T) {
	t.Setenv(testutil.HelperProcessEnv, "1")
	cases := []struct{ name, calls string }{
		{"create", "create"},
		{"limits", "create,limits,close11"},
		{"process", "create,limits,process,close11"},
		{"assign", "create,limits,process,assign,close12,close11"},
		{"snapshot", "create,limits,process,assign,snapshot,close12,close11"},
		{"first", "create,limits,process,assign,snapshot,first,close13,close12,close11"},
		{"next", "create,limits,process,assign,snapshot,first,next,close13,close12,close11"},
		{pinExhausted, "create,limits,process,assign,snapshot,first,next,close13,close12,close11"},
		{"thread", "create,limits,process,assign,snapshot,first,thread,close13,close12,close11"},
		{"resume", "create,limits,process,assign,snapshot,first,thread,resume,close14,close13,close12,close11"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { //nolint:paralleltest // inherits the serial parent environment
			runSyscallFailureCase(t, tc.name, tc.calls)
		})
	}
}

func runSyscallFailureCase(t *testing.T, name, calls string) {
	t.Helper()
	pin := &pinCalls{fail: name, sentinel: errors.New("injected failure")}
	runner := &winExecutor{cfg: Config{SandboxRoot: t.TempDir()}, sys: pin.syscalls()}
	result := make(chan error, 1)
	go func() { _, err := runner.Run(context.Background(), os.Args[0], nil); result <- err }()
	var err error
	select {
	case err = <-result:
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return")
	}
	if name == pinExhausted {
		if err == nil || !strings.Contains(err.Error(), "no thread found") {
			t.Errorf("error = %v, want missing thread", err)
		}
	} else if !errors.Is(err, pin.sentinel) {
		t.Errorf("error = %v, want injected failure", err)
	}
	if want := strings.Split(calls, ","); !reflect.DeepEqual(pin.calls, want) {
		t.Errorf("calls = %v, want %v", pin.calls, want)
	}
	if pin.pid != 0 && pin.childErr != nil {
		t.Fatalf("open child for termination check: %v", pin.childErr)
	}
	assertPinChildStopped(t, pin.child)
}

func assertPinChildStopped(t *testing.T, child windows.Handle) {
	t.Helper()
	if child == 0 {
		return
	}
	t.Cleanup(func() { _ = windows.CloseHandle(child) })
	stopped := make(chan struct{}, 1)
	go func() { _, _ = windows.WaitForSingleObject(child, windows.INFINITE); stopped <- struct{}{} }()
	select {
	case <-stopped:
	case <-time.After(15 * time.Second):
		_ = windows.TerminateProcess(child, 1)
		t.Error("child still running after failure")
	}
}

func TestRunStartFailure(t *testing.T) {
	t.Parallel()
	pin := &pinCalls{sentinel: errors.New("injected failure")}
	runner := &winExecutor{cfg: Config{SandboxRoot: t.TempDir()}, sys: pin.syscalls()}
	_, err := runner.Run(context.Background(), `Z:\missing-gobot-c411-executable.exe`, nil)
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) || !strings.Contains(err.Error(), "sandbox: start:") {
		t.Errorf("start error = %v", err)
	}
	want := []string{"create", "limits", "close11"}
	if !reflect.DeepEqual(pin.calls, want) {
		t.Errorf("calls = %v, want %v", pin.calls, want)
	}
}

func TestRunInvalidPID(t *testing.T) {
	t.Setenv(testutil.HelperProcessEnv, "1")
	pin := &pinCalls{}
	runner := &winExecutor{cfg: Config{SandboxRoot: t.TempDir()}, sys: pin.syscalls()}
	runner.processPID = func(process *os.Process) int {
		pin.pid = uint32(process.Pid) //nolint:gosec // G115: PID of a live child process
		pin.child, pin.childErr = windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, pin.pid)
		return -1
	}
	_, err := runner.Run(context.Background(), os.Args[0], nil)
	if err == nil || !strings.Contains(err.Error(), "sandbox: invalid PID: -1") {
		t.Errorf("error = %v, want invalid PID", err)
	}
	if pin.childErr != nil {
		t.Fatalf("open child for termination check: %v", pin.childErr)
	}
	if want := []string{"create", "limits", "close11"}; !reflect.DeepEqual(pin.calls, want) {
		t.Errorf("calls = %v, want %v", pin.calls, want)
	}
	assertPinChildStopped(t, pin.child)
}

func TestRunTerminatesJobOnCancel(t *testing.T) {
	t.Setenv(testutil.HelperProcessEnv, "1")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	pin := &pinCalls{sentinel: errors.New("stop after cancellation")}
	sys := pin.syscalls()
	terminated := make(chan struct{})
	sys.terminateJobObject = func(windows.Handle, uint32) error { close(terminated); return nil }
	sys.resumeThread = func(windows.Handle) (uint32, error) {
		cancel()
		select {
		case <-terminated:
		case <-time.After(10 * time.Second):
			t.Error("job termination was not called after cancellation")
		}
		return 0, pin.sentinel
	}
	runner := &winExecutor{cfg: Config{SandboxRoot: t.TempDir()}, sys: sys}
	_, err := runner.Run(ctx, os.Args[0], nil)
	if !errors.Is(err, pin.sentinel) {
		t.Errorf("error = %v, want injected failure", err)
	}
	if pin.childErr != nil {
		t.Fatalf("open child for termination check: %v", pin.childErr)
	}
	assertPinChildStopped(t, pin.child)
}

func TestRunStartsChildSuspended(t *testing.T) {
	t.Setenv(testutil.HelperProcessEnv, "1")
	var previous []uint32
	sys := winSyscalls{resumeThread: func(h windows.Handle) (uint32, error) {
		count, err := windows.ResumeThread(h)
		previous = append(previous, count)
		return count, err
	}}
	runner := &winExecutor{cfg: Config{SandboxRoot: t.TempDir()}, sys: sys}
	if _, err := runner.Run(context.Background(), os.Args[0], []string{"-test.run=^$"}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []uint32{1}; !reflect.DeepEqual(previous, want) {
		t.Errorf("suspend counts before resume = %v, want %v (child must start suspended)", previous, want)
	}
}
