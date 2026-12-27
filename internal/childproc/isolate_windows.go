//go:build windows

package childproc

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Isolate puts the command in a job that kills all of its processes when it is closed. The process starts suspended, so
// that nothing it starts is outside the job: the first function puts it in and lets it run, the second closes the job.
func Isolate(cmd *exec.Cmd) (func() error, func()) {
	job, failed := killOnClose()
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}
	closed := false
	kill := func() {
		if failed == nil && !closed {
			closed = true
			// Closing the last handle is what kills; there is nothing to do when it cannot be closed.
			_ = windows.CloseHandle(job)
		}
	}
	cmd.Cancel = func() error {
		if failed != nil {
			return cmd.Process.Kill()
		}
		return windows.TerminateJobObject(job, 1)
	}
	started := func() error {
		if failed != nil {
			return failed
		}
		pid := uint32(cmd.Process.Pid) //nolint:gosec // A process id is not negative.
		process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
		if err != nil {
			return fmt.Errorf("childproc: the process of the program cannot be opened: %w", err)
		}
		err = windows.AssignProcessToJobObject(job, process)
		if err = errors.Join(err, windows.CloseHandle(process)); err != nil {
			return fmt.Errorf("childproc: the program cannot be put in a job: %w", err)
		}
		return resume(pid)
	}
	return started, kill
}

// killOnClose is a new job whose processes end when its handle is closed.
func killOnClose() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("childproc: no job can be made for the program: %w", err)
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return 0, errors.Join(fmt.Errorf("childproc: the job of the program cannot be limited: %w", err),
			windows.CloseHandle(job))
	}
	return job, nil
}

// resume lets the threads of a process that was started suspended run.
func resume(pid uint32) (err error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("childproc: the threads of the program cannot be listed: %w", err)
	}
	defer func() { err = errors.Join(err, windows.CloseHandle(snapshot)) }()
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	resumed := false
	for next := windows.Thread32First(snapshot, &entry); next == nil; next = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		if failed := resumeThread(entry.ThreadID); failed != nil {
			return failed
		}
		resumed = true
	}
	if !resumed {
		return errors.New("childproc: the program has no thread to resume")
	}
	return nil
}

func resumeThread(id uint32) error {
	thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, id)
	if err != nil {
		return fmt.Errorf("childproc: a thread of the program cannot be opened: %w", err)
	}
	_, err = windows.ResumeThread(thread)
	if err = errors.Join(err, windows.CloseHandle(thread)); err != nil {
		return fmt.Errorf("childproc: the program cannot be resumed: %w", err)
	}
	return nil
}
