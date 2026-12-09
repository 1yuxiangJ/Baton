package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/1yuxiangJ/Baton/internal/ipc"
)

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	watch := fs.Bool("watch", false, "refresh continuously")
	interval := fs.Duration("interval", 500*time.Millisecond, "refresh interval for --watch")
	fs.Parse(args)

	if !*watch {
		return printStatus(false)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	tick := time.NewTicker(*interval)
	defer tick.Stop()

	for {
		if err := printStatus(true); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

func printStatus(clear bool) error {
	resp, err := ipc.Call(ipc.Request{Op: "stats"}, 500*time.Millisecond)
	if err != nil {
		return fmt.Errorf("daemon not running at %s (start with `baton daemon`)", ipc.SocketPath())
	}

	var b strings.Builder
	if clear {
		b.WriteString("\033[H\033[2J")
	}

	qosDesc := "P+E full"
	if resp.QoSBG {
		qosDesc = "E-cores"
	}
	modeTag := "fixed"
	if resp.Adaptive {
		modeTag = "adaptive"
	}

	fmt.Fprintf(&b, "Baton  %s  budget %d/%d (%s)  fifo %d/%d  qos %s -> %s",
		bar(resp.Used, resp.Budget, 12), resp.Used, resp.Budget, modeTag,
		resp.Pool.InUse, resp.Pool.Capacity, resp.QoSMode, qosDesc)
	if resp.Pool.Recovered > 0 {
		fmt.Fprintf(&b, "  healed=%d", resp.Pool.Recovered)
	}
	b.WriteByte('\n')

	if s := resp.Signals; s != nil {
		fmt.Fprintf(&b, "Host   mem=%s (free %d%%, swap %d/%dM)  thermal=%s  idle=%.1fs  load=%.2f\n",
			s.MemPressure, s.MemFreePct, s.SwapUsedMB, s.SwapTotalMB,
			s.Thermal, s.UserIdle.Seconds(), s.Load1)
	}

	fmt.Fprintf(&b, "\nActive (%d):\n", len(resp.ActiveClients))
	if len(resp.ActiveClients) == 0 {
		b.WriteString("  (none)\n")
	} else {
		fmt.Fprintf(&b, "  %-7s %-11s %-9s %-5s %-4s %-7s %-18s %s\n", "PID", "AGENT", "MODE", "SLOTS", "QOS", "AGE", "REPO@BRANCH", "COMMAND")
		for _, c := range resp.ActiveClients {
			q := "fg"
			if c.BG {
				q = "E"
			} else if c.ForceFG {
				q = "fg!"
			}
			age := time.Since(c.StartedAt).Round(100 * time.Millisecond)
			fmt.Fprintf(&b, "  %-7d %-11s %-9s %-5d %-4s %-7s %-18s %s\n",
				c.PID, trunc(c.Agent, 11), c.Mode, c.Reserved, q, age, trunc(c.Workdir, 18), c.Cmd)
		}
	}

	if len(resp.QueuedClients) > 0 {
		fmt.Fprintf(&b, "\nQueued (%d):\n", len(resp.QueuedClients))
		fmt.Fprintf(&b, "  %-4s %-7s %-11s %-4s %-7s %-18s %s\n", "POS", "PID", "AGENT", "PRIO", "WAIT", "REPO@BRANCH", "COMMAND")
		for _, q := range resp.QueuedClients {
			wait := time.Since(q.EnqueuedAt).Round(100 * time.Millisecond)
			prio := "norm"
			if q.Priority > 0 {
				prio = "high"
			}
			fmt.Fprintf(&b, "  #%-3d %-7d %-11s %-4s %-7s %-18s %s\n",
				q.Pos, q.PID, trunc(q.Agent, 11), prio, wait, trunc(q.Workdir, 18), q.Cmd)
		}
	}

	fmt.Print(b.String())
	return nil
}

func bar(used, total, width int) string {
	if total <= 0 {
		return "[" + strings.Repeat("░", width) + "]"
	}
	filled := used * width / total
	if filled > width {
		filled = width
	}
	if filled < 0 {
		filled = 0
	}
	return "[" + strings.Repeat("█", filled) + strings.Repeat("░", width-filled) + "]"
}

func trunc(s string, n int) string {
	if s == "" {
		return "-"
	}
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}
