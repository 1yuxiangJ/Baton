package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"runtime"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/1yuxiangJ/Baton/internal/adapter"
	"github.com/1yuxiangJ/Baton/internal/controller"
	"github.com/1yuxiangJ/Baton/internal/ipc"
	"github.com/1yuxiangJ/Baton/internal/jobserver"
	"github.com/1yuxiangJ/Baton/internal/procwatch"
	"github.com/1yuxiangJ/Baton/internal/qos"
	"github.com/1yuxiangJ/Baton/internal/scheduler"
	"github.com/1yuxiangJ/Baton/internal/sysmon"
)

func cmdDaemon(args []string) error {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	budget := fs.Int("budget", runtime.NumCPU(), "total machine-wide build concurrency budget")
	tokens := fs.Int("tokens", 0, "alias for --budget (deprecated)")
	adaptive := fs.Bool("adaptive", false, "adjust budget from memory/thermal pressure (AIMD)")
	minB := fs.Int("min", 1, "adaptive: minimum concurrency budget")
	maxB := fs.Int("max", runtime.NumCPU(), "adaptive: maximum concurrency budget")
	qosFlag := fs.String("qos", "auto", "QoS mode: auto (human-first), bg (always E cores), fg (always full cores)")
	idleAfter := fs.Duration("idle-after", 15*time.Second, "auto-qos: promote builds to P+E cores after this much inactivity")
	activeUnder := fs.Duration("active-under", 2*time.Second, "auto-qos: drop builds to E cores immediately when idle < this")
	interval := fs.Duration("interval", time.Second, "sampling / status interval")
	quiet := fs.Bool("quiet", false, "only log changes")
	fs.Parse(args)

	mode, err := qos.ParseMode(*qosFlag)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(ipc.RunDir(), 0o700); err != nil {
		return err
	}
	if _, err := ipc.Call(ipc.Request{Op: "stats"}, 200*time.Millisecond); err == nil {
		return errors.New("a daemon is already running at " + ipc.SocketPath())
	}

	initial := *budget
	if *tokens > 0 {
		initial = *tokens
	}
	if *adaptive {
		initial = *maxB
	}
	js, err := jobserver.New(ipc.FifoPath(), initial)
	if err != nil {
		return err
	}
	defer js.Close()

	sched := scheduler.New(initial, func(pool int) {
		js.Resize(pool)
	})

	_ = os.Remove(ipc.SocketPath())
	ln, err := net.Listen("unix", ipc.SocketPath())
	if err != nil {
		return err
	}
	defer os.Remove(ipc.SocketPath())

	qosPolicy := qos.NewPolicy(qos.PolicyConfig{
		Mode:            mode,
		ActiveThreshold: *activeUnder,
		IdleThreshold:   *idleAfter,
	})

	var (
		mu       sync.Mutex
		ctrl     *controller.Controller
		lastSnap *sysmon.Snapshot
	)
	if *adaptive {
		ctrl = controller.New(controller.Config{Min: *minB, Max: *maxB, DecreaseCooldown: 5 * time.Second, IncreaseEvery: 3 * time.Second})
	}
	// Seed initial signals + QoS state before the first build arrives.
	if snap, err := sysmon.Read(); err == nil {
		lastSnap = &snap
		qosPolicy.Eval(snap.UserIdle)
	}

	pw, err := procwatch.New(func(pid int) {
		if c, ok := sched.Release(pid); ok && !*quiet {
			logf("exit pid=%d cmd=%q slots=%d dur=%v", pid, c.Cmd, c.Reserved, time.Since(c.StartedAt).Round(time.Millisecond))
		}
	})
	if err != nil {
		return err
	}
	defer pw.Close()

	applyQoSToAll := func(bg bool) (roots, procs int) {
		pids := sched.SetBG(0, bg)
		for _, p := range pids {
			n, _ := qos.SetTreeBackground(p, bg)
			procs += n
		}
		return len(pids), procs
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logf("daemon up: budget=%d adaptive=%v qos=%s(bg=%v)", initial, *adaptive, qosPolicy.Mode(), qosPolicy.BG())
	logf("  MAKEFLAGS=\" -j %s\"", js.Auth())
	logf("  socket=%s", ipc.SocketPath())

	buildStats := func() ipc.Response {
		sSnap := sched.Snapshot()
		mu.Lock()
		sig := lastSnap
		qMode := string(qosPolicy.Mode())
		qBG := qosPolicy.BG()
		mu.Unlock()

		resp := ipc.Response{
			OK:       true,
			Budget:   sSnap.Budget,
			Used:     sSnap.Used,
			Pool:     js.Stats(),
			Adaptive: *adaptive,
			QoSMode:  qMode,
			QoSBG:    qBG,
			Clients:  len(sSnap.Active),
			Queued:   len(sSnap.Queued),
			Signals:  sig,
		}
		for _, c := range sSnap.Active {
			resp.ActiveClients = append(resp.ActiveClients, ipc.ClientInfo{
				PID:       c.PID,
				Cmd:       c.Cmd,
				Workdir:   c.Workdir,
				Agent:     c.Agent,
				Priority:  c.Priority,
				Mode:      c.Mode,
				Reserved:  c.Reserved,
				ForceFG:   c.ForceFG,
				BG:        c.BG,
				StartedAt: c.StartedAt,
			})
		}
		for _, q := range sSnap.Queued {
			resp.QueuedClients = append(resp.QueuedClients, ipc.QueuedClient{
				PID:        q.PID,
				Cmd:        q.Cmd,
				Workdir:    q.Workdir,
				Agent:      q.Agent,
				Priority:   q.Priority,
				Pos:        q.Pos,
				EnqueuedAt: q.EnqueuedAt,
			})
		}
		return resp
	}

	handleAcquire := func(conn net.Conn, br *bufio.Reader, req ipc.Request) {
		// Clear initial read deadline: queued builds may wait arbitrarily long.
		_ = conn.SetDeadline(time.Time{})
		enc := json.NewEncoder(conn)

		if req.PID <= 0 {
			_ = enc.Encode(ipc.AcquireEvent{OK: false, Error: "missing pid"})
			return
		}
		if req.Mode == "" {
			req.Mode = adapter.ModeCapped
		}

		// Cancel admission if the client disconnects (Ctrl-C) or daemon exits.
		waitCtx, cancelWait := context.WithCancel(ctx)
		defer cancelWait()
		go func() {
			var b [1]byte
			_, _ = br.Read(b[:])
			cancelWait()
		}()

		grant, err := sched.Acquire(waitCtx, scheduler.AcquireRequest{
			PID:      req.PID,
			Cmd:      req.Cmd,
			Workdir:  req.Workdir,
			Agent:    req.Agent,
			Priority: req.Priority,
			Mode:     req.Mode,
			MaxJobs:  req.MaxJobs,
			ForceFG:  req.ForceFG,
		}, func(st scheduler.QueueStatus) {
			_ = enc.Encode(ipc.AcquireEvent{
				OK:      true,
				Event:   "queued",
				Pos:     st.Pos,
				Ahead:   st.Ahead,
				Active:  st.Active,
				Queued:  st.Queued,
				WaitSec: int(st.Waiting.Seconds()),
			})
		})
		if err != nil {
			if ctx.Err() != nil {
				_ = enc.Encode(ipc.AcquireEvent{OK: false, Error: "daemon shutting down"})
			}
			return
		}

		// Register NOTE_EXIT before replying granted. Since sched.Acquire
		// already inserted req.PID into active, any exit after Watch is
		// guaranteed to release the slot cleanly.
		if err := pw.Watch(req.PID); err != nil {
			sched.Release(req.PID)
			if !errors.Is(err, unix.ESRCH) {
				logf("acquire watch pid=%d failed: %v", req.PID, err)
			}
			return
		}

		mu.Lock()
		wantBG := !req.ForceFG && qosPolicy.BG()
		mu.Unlock()
		if wantBG {
			sched.SetBG(req.PID, true)
			// External BG (TASK_POLICY_EXTERNAL): inherited by children and
			// reversible later when the user goes idle.
			if err := qos.SetBackground(req.PID, true); err != nil {
				logf("acquire pid=%d bg failed: %v", req.PID, err)
			}
		}

		if !*quiet {
			logf("grant pid=%d agent=%s cmd=%q mode=%s slots=%d bg=%v", req.PID, req.Agent, req.Cmd, req.Mode, grant.Reserved, wantBG)
		}
		_ = enc.Encode(ipc.AcquireEvent{
			OK:       true,
			Event:    "granted",
			FifoPath: js.Path(),
			Jobs:     grant.Reserved,
			BG:       wantBG,
			Budget:   sched.Budget(),
		})
	}

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
				br := bufio.NewReader(conn)
				line, err := br.ReadBytes('\n')
				if err != nil {
					return
				}
				var req ipc.Request
				if err := json.Unmarshal(line, &req); err != nil {
					_ = json.NewEncoder(conn).Encode(ipc.Response{Error: err.Error()})
					return
				}
				if req.Op == "acquire" {
					handleAcquire(conn, br, req)
					return
				}

				var opErr string
				switch req.Op {
				case "stats":
				case "qos":
					m, err := qos.ParseMode(req.QoSMode)
					if err != nil {
						opErr = err.Error()
					} else {
						mu.Lock()
						var lastIdle time.Duration
						if lastSnap != nil {
							lastIdle = lastSnap.UserIdle
						}
						bg, _, _ := qosPolicy.SetMode(m, lastIdle)
						mu.Unlock()
						roots, procs := applyQoSToAll(bg)
						logf("qos mode=%s bg=%v applied to %d processes (%d roots)", m, bg, procs, roots)
					}
				case "resize":
					if *adaptive {
						opErr = "budget is adaptive; restart without --adaptive to resize manually"
					} else {
						sched.SetBudget(req.N)
						logf("budget -> %d (manual, fifo=%d)", sched.Budget(), sched.PoolBudget())
					}
				default:
					opErr = "unknown op " + req.Op
				}
				resp := buildStats()
				if opErr != "" {
					resp.OK = false
					resp.Error = opErr
				}
				_ = json.NewEncoder(conn).Encode(resp)
			}()
		}
	}()

	tick := time.NewTicker(*interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			logf("shutting down")
			ln.Close()
			return nil
		case now := <-tick.C:
			snap, err := sysmon.Read()
			if err != nil {
				logf("sysmon: %v", err)
				continue
			}
			mu.Lock()
			lastSnap = &snap
			bg, qosChanged, qosWhy := qosPolicy.Eval(snap.UserIdle)
			qosMode := qosPolicy.Mode()
			mu.Unlock()

			if qosChanged {
				roots, procs := applyQoSToAll(bg)
				logf("qos -> bg=%v (%s, applied to %d procs / %d roots)", bg, qosWhy, procs, roots)
			}
			if ctrl != nil {
				target, why := ctrl.Step(now, controller.Signals{Mem: snap.MemPressure, Thermal: snap.Thermal})
				if why != "" {
					sched.SetBudget(target)
					logf("budget -> %d (%s, fifo=%d)", target, why, sched.PoolBudget())
				}
			}
			// Self-heal leaked FIFO tokens once no jobserver client is active
			// (after a 1s grace period to avoid racing with a dying grandchild).
			if activeJS, lastExit := sched.ActiveJobservers(); activeJS == 0 && (lastExit.IsZero() || now.Sub(lastExit) >= time.Second) {
				if healed := js.Reconcile(); healed > 0 {
					logf("jobserver reconciled: healed %d leaked token(s)", healed)
				}
			}
			if !*quiet {
				st := js.Stats()
				ss := sched.Snapshot()
				logf("budget=%d used=%d fifo=%d/%d active=%d queued=%d | qos=%s(bg=%v) mem=%s free=%d%% swap=%dM thermal=%s idle=%.1fs",
					ss.Budget, ss.Used, st.InUse, st.Capacity, len(ss.Active), len(ss.Queued),
					qosMode, bg, snap.MemPressure, snap.MemFreePct, snap.SwapUsedMB, snap.Thermal, snap.UserIdle.Seconds())
			}
		}
	}
}

func cmdCtl(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: baton ctl stats | resize N | qos auto|bg|fg")
	}
	req := ipc.Request{Op: args[0]}
	switch args[0] {
	case "resize":
		if len(args) != 2 {
			return errors.New("usage: baton ctl resize N")
		}
		if _, err := fmt.Sscan(args[1], &req.N); err != nil {
			return err
		}
	case "qos":
		if len(args) != 2 {
			return errors.New("usage: baton ctl qos auto|bg|fg")
		}
		if _, err := qos.ParseMode(args[1]); err != nil {
			return err
		}
		req.QoSMode = args[1]
	}
	resp, err := ipc.Call(req, time.Second)
	if err != nil {
		return err
	}
	out, _ := json.MarshalIndent(resp, "", "  ")
	fmt.Println(string(out))
	return nil
}

func logf(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "%s %s\n", time.Now().Format("15:04:05.000"), fmt.Sprintf(format, a...))
}
