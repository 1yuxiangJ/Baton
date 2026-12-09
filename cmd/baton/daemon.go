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
	"sort"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/1yuxiangJ/Baton/internal/controller"
	"github.com/1yuxiangJ/Baton/internal/ipc"
	"github.com/1yuxiangJ/Baton/internal/jobserver"
	"github.com/1yuxiangJ/Baton/internal/procwatch"
	"github.com/1yuxiangJ/Baton/internal/qos"
	"github.com/1yuxiangJ/Baton/internal/sysmon"
)

func cmdDaemon(args []string) error {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	tokens := fs.Int("tokens", runtime.NumCPU(), "initial pool size (extra slots beyond each client's implicit one)")
	adaptive := fs.Bool("adaptive", false, "resize the pool from memory/thermal pressure (AIMD)")
	minT := fs.Int("min", 1, "adaptive: minimum pool size")
	maxT := fs.Int("max", runtime.NumCPU(), "adaptive: maximum pool size")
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

	initial := *tokens
	if *adaptive {
		initial = *maxT
	}
	js, err := jobserver.New(ipc.FifoPath(), initial)
	if err != nil {
		return err
	}
	defer js.Close()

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
		clients  = map[int]*ipc.ClientInfo{}
	)
	if *adaptive {
		ctrl = controller.New(controller.Config{Min: *minT, Max: *maxT, DecreaseCooldown: 5 * time.Second, IncreaseEvery: 3 * time.Second})
	}
	// Seed initial signals + QoS state before the first build attaches.
	if snap, err := sysmon.Read(); err == nil {
		lastSnap = &snap
		qosPolicy.Eval(snap.UserIdle)
	}

	pw, err := procwatch.New(func(pid int) {
		mu.Lock()
		c, ok := clients[pid]
		delete(clients, pid)
		mu.Unlock()
		if ok && !*quiet {
			logf("client exit pid=%d cmd=%q dur=%v", pid, c.Cmd, time.Since(c.StartedAt).Round(time.Millisecond))
		}
	})
	if err != nil {
		return err
	}
	defer pw.Close()

	// applyQoSToAll applies bg to every active client tree that has not opted out.
	applyQoSToAll := func(bg bool) (roots, procs int) {
		mu.Lock()
		var pids []int
		for p, c := range clients {
			if c.ForceFG {
				continue
			}
			pids = append(pids, p)
			c.BG = bg
		}
		mu.Unlock()
		for _, p := range pids {
			n, _ := qos.SetTreeBackground(p, bg)
			procs += n
		}
		return len(pids), procs
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logf("daemon up: pool=%d adaptive=%v qos=%s(bg=%v)", initial, *adaptive, qosPolicy.Mode(), qosPolicy.BG())
	logf("  MAKEFLAGS=\" -j %s\"", js.Auth())
	logf("  socket=%s", ipc.SocketPath())

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
				line, err := bufio.NewReader(conn).ReadBytes('\n')
				if err != nil {
					return
				}
				var req ipc.Request
				resp := ipc.Response{OK: true, Adaptive: *adaptive}
				if err := json.Unmarshal(line, &req); err != nil {
					resp = ipc.Response{Error: err.Error()}
				} else {
					switch req.Op {
					case "stats":
					case "attach":
						if req.PID > 0 {
							mu.Lock()
							wantBG := !req.ForceFG && qosPolicy.BG()
							watchErr := pw.Watch(req.PID)
							if watchErr == nil {
								clients[req.PID] = &ipc.ClientInfo{
									PID:       req.PID,
									Cmd:       req.Cmd,
									ForceFG:   req.ForceFG,
									BG:        wantBG,
									StartedAt: time.Now(),
								}
							}
							mu.Unlock()
							if watchErr != nil && !errors.Is(watchErr, unix.ESRCH) {
								logf("attach watch pid=%d failed: %v", req.PID, watchErr)
							}
							if watchErr == nil && wantBG {
								// Set BG externally from the daemon (TASK_POLICY_EXTERNAL),
								// not from the shim itself (TASK_POLICY_INTERNAL), so it
								// remains reversible while still inherited by children.
								if err := qos.SetBackground(req.PID, true); err != nil {
									logf("attach pid=%d bg failed: %v", req.PID, err)
								}
							}
						}
					case "qos":
						m, err := qos.ParseMode(req.QoSMode)
						if err != nil {
							resp = ipc.Response{Error: err.Error()}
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
							resp = ipc.Response{Error: "pool is adaptive; restart without --adaptive to resize manually"}
						} else {
							js.Resize(req.N)
							logf("resize -> %d (manual)", req.N)
						}
					default:
						resp = ipc.Response{Error: "unknown op " + req.Op}
					}
				}
				resp.Pool = js.Stats()
				mu.Lock()
				resp.Signals = lastSnap
				resp.QoSMode = string(qosPolicy.Mode())
				resp.QoSBG = qosPolicy.BG()
				resp.Clients = len(clients)
				if len(clients) > 0 {
					resp.ActiveClients = make([]ipc.ClientInfo, 0, len(clients))
					for _, c := range clients {
						resp.ActiveClients = append(resp.ActiveClients, *c)
					}
					sort.Slice(resp.ActiveClients, func(i, j int) bool {
						return resp.ActiveClients[i].StartedAt.Before(resp.ActiveClients[j].StartedAt)
					})
				}
				mu.Unlock()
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
			nClients := len(clients)
			mu.Unlock()

			if qosChanged {
				roots, procs := applyQoSToAll(bg)
				logf("qos -> bg=%v (%s, applied to %d procs / %d roots)", bg, qosWhy, procs, roots)
			}
			if ctrl != nil {
				target, why := ctrl.Step(now, controller.Signals{Mem: snap.MemPressure, Thermal: snap.Thermal})
				if why != "" {
					js.Resize(target)
					logf("resize -> %d (%s)", target, why)
				}
			}
			if !*quiet {
				st := js.Stats()
				logf("pool target=%d cap=%d in_use=%d avail=%d held=%d clients=%d | qos=%s(bg=%v) mem=%s free=%d%% swap=%dM thermal=%s idle=%.1fs",
					st.Target, st.Capacity, st.InUse, st.Available, st.Held, nClients,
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
