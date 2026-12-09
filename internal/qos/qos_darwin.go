// Package qos controls Darwin background scheduling (PRIO_DARWIN_BG).
//
// A process in the darwin "background" state gets lower CPU priority and
// throttled I/O, and on Apple Silicon its threads only run on E cores. The
// state is inherited by children created after it is set.
package qos

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

const (
	prioDarwinProcess = 4      // PRIO_DARWIN_PROCESS: who = pid
	prioDarwinBG      = 0x1000 // PRIO_DARWIN_BG
)

// SetBackground puts pid (0 = self) into or out of the darwin background state.
func SetBackground(pid int, on bool) error {
	v := 0
	if on {
		v = prioDarwinBG
	}
	if err := unix.Setpriority(prioDarwinProcess, pid, v); err != nil {
		return fmt.Errorf("setpriority(PRIO_DARWIN_PROCESS, %d, %#x): %w", pid, v, err)
	}
	return nil
}

// IsBackground reports whether pid (0 = self) has Darwin background state set.
// Note XNU's split semantics: when querying self (pid == 0 or os.Getpid()),
// getpriority returns int_darwinbg; when querying another process, it returns
// ext_darwinbg (the policy set externally by the Baton daemon).
func IsBackground(pid int) (bool, error) {
	v, err := unix.Getpriority(prioDarwinProcess, pid)
	if err != nil {
		return false, err
	}
	return v != 0, nil
}

// Descendants returns pid and all of its live descendants.
func Descendants(root int) ([]int, error) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	children := map[int][]int{}
	for _, p := range procs {
		children[int(p.Eproc.Ppid)] = append(children[int(p.Eproc.Ppid)], int(p.Proc.P_pid))
	}
	out := []int{root}
	for i := 0; i < len(out); i++ {
		out = append(out, children[out[i]]...)
	}
	return out, nil
}

// SetTreeBackground applies SetBackground to root and every descendant.
// Processes that exit mid-walk (ESRCH) are ignored.
func SetTreeBackground(root int, on bool) (n int, err error) {
	pids, err := Descendants(root)
	if err != nil {
		return 0, err
	}
	var errs []error
	for _, pid := range pids {
		if e := SetBackground(pid, on); e != nil {
			if errors.Is(e, unix.ESRCH) {
				continue
			}
			errs = append(errs, e)
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}
