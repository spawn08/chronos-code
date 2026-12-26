package hostshell

import (
	"fmt"
	"os/exec"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A private, non-inherited job handle owns the entire tree, including children
// that do not inherit the shell's stdout/stderr. Create the shell suspended so
// it cannot spawn a child between CreateProcess and job assignment.
type processTree struct{ job windows.Handle }

func (t *processTree) start(cmd *exec.Cmd) error {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return fmt.Errorf("create shell job: %w", err)
	}
	t.job = job
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		t.close()
		return fmt.Errorf("configure shell job: %w", err)
	}
	if err := cmd.Start(); err != nil {
		t.close()
		return err
	}
	if err := t.attach(uint32(cmd.Process.Pid)); err != nil {
		_ = cmd.Process.Kill()
		t.close()
		_ = cmd.Wait()
		return fmt.Errorf("start suspended shell in job: %w", err)
	}
	return nil
}

func (t *processTree) attach(pid uint32) error {
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return fmt.Errorf("open process: %w", err)
	}
	defer windows.CloseHandle(process)
	if err := windows.AssignProcessToJobObject(t.job, process); err != nil {
		return fmt.Errorf("assign process: %w", err)
	}
	// os/exec closes the primary thread handle. The suspended process has
	// not run yet, so recover that thread using the documented Toolhelp API.
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("snapshot threads: %w", err)
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ThreadEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if err != nil {
			return fmt.Errorf("open shell thread: %w", err)
		}
		defer windows.CloseHandle(thread)
		if _, err := windows.ResumeThread(thread); err != nil {
			return fmt.Errorf("resume shell: %w", err)
		}
		return nil
	}
	return fmt.Errorf("find shell thread: %w", err)
}

func (t *processTree) kill(_ *exec.Cmd) {
	_ = windows.TerminateJobObject(t.job, 1)
	t.close()
}

func (t *processTree) close() { _ = windows.CloseHandle(t.job) }
