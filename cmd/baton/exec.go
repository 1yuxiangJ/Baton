package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/1yuxiangJ/Baton/internal/ipc"
)

// cmdExec is the core of the future shim: attach a build tool to the global
// jobserver, drop it to background QoS, then exec it (no wrapper process left).
func cmdExec(args []string) error {
	fs := flag.NewFlagSet("exec", flag.ExitOnError)
	fg := fs.Bool("fg", false, "keep normal QoS (do not pin to E cores)")
	noStrip := fs.Bool("no-strip", false, "do not remove -jN style flags")
	fs.Parse(args)
	argv := fs.Args()
	if len(argv) == 0 {
		return errors.New("usage: baton exec [--fg] -- <cmd> [args...]")
	}
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return err
	}
	env := os.Environ()

	// Nested invocation (make -> cargo -> make): the outer layer already
	// attached the tree to the pool; touching it again could deadlock later
	// when we add command-level queueing.
	if os.Getenv("BATON_ACTIVE") != "" {
		return unix.Exec(path, argv, env)
	}

	tool := filepath.Base(argv[0])
	label := strings.Join(argv, " ")
	if len(label) > 80 {
		label = label[:77] + "..."
	}
	resp, err := ipc.Call(ipc.Request{Op: "attach", PID: os.Getpid(), Cmd: label, ForceFG: *fg}, 300*time.Millisecond)
	if err != nil {
		// Fail open: a missing daemon must never break the user's build.
		fmt.Fprintf(os.Stderr, "[baton] daemon unavailable (%v); running unmanaged\n", err)
		return unix.Exec(path, argv, env)
	}

	if !*noStrip {
		argv = stripJobs(tool, argv)
	}
	env = setEnv(env, "MAKEFLAGS", mergeMakeflags(os.Getenv("MAKEFLAGS"), resp.Pool.Path))
	env = setEnv(env, "BATON_ACTIVE", "1")

	if os.Getenv("BATON_VERBOSE") != "" {
		fmt.Fprintf(os.Stderr, "[baton] exec %q qos=%s(bg=%v) pool=%d in_use=%d\n", argv, resp.QoSMode, resp.QoSBG && !*fg, resp.Pool.Capacity, resp.Pool.InUse)
	}
	return unix.Exec(path, argv, env)
}

// mergeMakeflags drops any existing jobserver / -j settings and appends ours.
// " -j" without a number mirrors what a top-level make exports; the actual
// limit comes from the pool.
func mergeMakeflags(old, fifo string) string {
	var keep []string
	for _, f := range strings.Fields(old) {
		if strings.HasPrefix(f, "--jobserver-auth=") || strings.HasPrefix(f, "--jobserver-fds=") || isJobsFlag(f) {
			continue
		}
		keep = append(keep, f)
	}
	keep = append(keep, "-j", "--jobserver-auth=fifo:"+fifo)
	return " " + strings.Join(keep, " ")
}

func isJobsFlag(f string) bool {
	if f == "-j" || f == "--jobs" || strings.HasPrefix(f, "--jobs=") {
		return true
	}
	if strings.HasPrefix(f, "-j") {
		_, err := fmt.Sscanf(f[2:], "%d", new(int))
		return err == nil
	}
	return false
}

// stripJobs removes explicit parallelism flags that would make a tool leave
// the shared pool. Which tools need this is what the PoC measures.
func stripJobs(tool string, argv []string) []string {
	switch tool {
	case "make", "gmake", "ninja", "cargo":
	default:
		return argv
	}
	out := []string{argv[0]}
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if a == "--" { // everything after belongs to the inner program
			out = append(out, argv[i:]...)
			break
		}
		switch {
		case a == "-j" || a == "--jobs":
			// "-j N" form: also drop the following number if there is one.
			if i+1 < len(argv) && isNumber(argv[i+1]) {
				i++
			}
			continue
		case isJobsFlag(a):
			continue
		}
		out = append(out, a)
	}
	return out
}

func isNumber(s string) bool {
	_, err := fmt.Sscanf(s, "%d", new(int))
	return err == nil
}

func setEnv(env []string, k, v string) []string {
	prefix := k + "="
	out := env[:0:0]
	for _, e := range env {
		if !strings.HasPrefix(e, prefix) {
			out = append(out, e)
		}
	}
	return append(out, prefix+v)
}
