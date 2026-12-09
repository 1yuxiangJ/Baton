package caller

import (
	"bytes"

	"golang.org/x/sys/unix"
)

func agentFromAncestors(pid int) string {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return ""
	}
	type procInfo struct {
		ppid int
		comm string
	}
	byPID := make(map[int]procInfo, len(procs))
	for _, p := range procs {
		raw := p.Proc.P_comm[:]
		if i := bytes.IndexByte(raw, 0); i >= 0 {
			raw = raw[:i]
		}
		byPID[int(p.Proc.P_pid)] = procInfo{
			ppid: int(p.Eproc.Ppid),
			comm: string(raw),
		}
	}

	cur := pid
	for hops := 0; hops < 16 && cur > 1; hops++ {
		info, ok := byPID[cur]
		if !ok {
			break
		}
		if a := matchProcessName(info.comm); a != "" {
			return a
		}
		if info.ppid == cur {
			break
		}
		cur = info.ppid
	}
	return ""
}
