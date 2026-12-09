package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/1yuxiangJ/Baton/internal/adapter"
	"github.com/1yuxiangJ/Baton/internal/caller"
	"github.com/1yuxiangJ/Baton/internal/ipc"
	"github.com/1yuxiangJ/Baton/internal/shim"
)

// cmdExec is the core of the shim: classify the build command, acquire
// admission from the daemon (queuing politely if the machine budget is full),
// rewrite parallelism flags/env, then unix.Exec the real binary in place.
func cmdExec(args []string) error {
	fs := flag.NewFlagSet("exec", flag.ExitOnError)
	fg := fs.Bool("fg", false, "keep normal QoS (do not pin to E cores)")
	noStrip := fs.Bool("no-strip", false, "do not strip -jN style flags on jobserver tools")
	waitTimeout := fs.Duration("wait-timeout", 0, "optional max time to wait in queue (0 = wait forever)")
	fs.Parse(args)
	argv := fs.Args()
	if len(argv) == 0 {
		return errors.New("usage: baton exec [--fg] [--wait-timeout D] -- <cmd> [args...]")
	}
	return runManaged(argv, *fg, *noStrip, *waitTimeout)
}

func runManaged(argv []string, forceFG, noStrip bool, waitTimeout time.Duration) error {
	selfExec, _ := os.Executable()
	path, err := shim.ResolveReal(argv[0], shim.DefaultDir(), os.Getenv("PATH"), selfExec)
	if err != nil {
		// Fall back to standard LookPath for explicit relative/absolute paths.
		path, err = exec.LookPath(argv[0])
		if err != nil {
			return err
		}
	}
	env := os.Environ()

	// Nested invocation (make -> cargo -> make, or pnpm -> go): the outer
	// build already holds its admission slot; queueing again could deadlock.
	if os.Getenv("BATON_ACTIVE") != "" {
		return unix.Exec(path, argv, env)
	}

	plan := adapter.Analyze(argv)
	if plan.Mode == adapter.ModeBypass {
		return unix.Exec(path, argv, env)
	}

	if waitTimeout == 0 {
		if raw := os.Getenv("BATON_WAIT_TIMEOUT"); raw != "" {
			if d, err := time.ParseDuration(raw); err == nil {
				waitTimeout = d
			}
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if waitTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, waitTimeout)
		defer cancel()
	}

	cwd, _ := os.Getwd()
	who := caller.Detect(os.Getpid(), env, cwd)

	waited := false
	ev, err := ipc.Acquire(ctx, ipc.Request{
		PID:      os.Getpid(),
		Cmd:      plan.Label,
		Workdir:  who.Workdir,
		Agent:    who.Agent,
		Priority: who.Priority,
		Mode:     plan.Mode,
		MaxJobs:  plan.MaxJobs,
		ForceFG:  forceFG,
	}, 300*time.Millisecond, func(q ipc.AcquireEvent) {
		waited = true
		behind := q.Ahead
		if behind == "" {
			behind = fmt.Sprintf("%d active build(s)", q.Active)
		}
		if q.WaitSec > 0 {
			fmt.Fprintf(os.Stderr, "[baton] queued #%d behind %s (active=%d queued=%d waited=%ds)\n",
				q.Pos, behind, q.Active, q.Queued, q.WaitSec)
		} else {
			fmt.Fprintf(os.Stderr, "[baton] queued #%d behind %s (active=%d queued=%d)\n",
				q.Pos, behind, q.Active, q.Queued)
		}
	})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			os.Exit(130)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("timed out waiting in build queue after %v", waitTimeout)
		}
		// Fail open: a missing or restarting daemon must never break a build.
		if os.Getenv("BATON_VERBOSE") != "" {
			fmt.Fprintf(os.Stderr, "[baton] daemon unavailable (%v); running unmanaged\n", err)
		}
		return unix.Exec(path, argv, env)
	}

	if waited {
		fmt.Fprintf(os.Stderr, "[baton] admitted: %s (jobs=%d bg=%v)\n", plan.Label, ev.Jobs, ev.BG)
	} else if os.Getenv("BATON_VERBOSE") != "" {
		fmt.Fprintf(os.Stderr, "[baton] exec %q mode=%s jobs=%d bg=%v budget=%d\n", plan.Label, plan.Mode, ev.Jobs, ev.BG, ev.Budget)
	}

	argv, env = adapter.Apply(plan, argv, env, adapter.Grant{FifoPath: ev.FifoPath, Jobs: ev.Jobs}, noStrip)
	env = adapter.SetEnv(env, "BATON_ACTIVE", "1")
	return unix.Exec(path, argv, env)
}
