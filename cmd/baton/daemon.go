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

	"github.com/1yuxiangJ/Baton/internal/controller"
	"github.com/1yuxiangJ/Baton/internal/ipc"
	"github.com/1yuxiangJ/Baton/internal/jobserver"
	"github.com/1yuxiangJ/Baton/internal/qos"
	"github.com/1yuxiangJ/Baton/internal/sysmon"
)

func cmdDaemon(args []string) error {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	tokens := fs.Int("tokens", runtime.NumCPU(), "initial pool size (extra slots beyond each client's implicit one)")
	adaptive := fs.Bool("adaptive", false, "resize the pool from memory/thermal pressure (AIMD)")
	minT := fs.Int("min", 1, "adaptive: minimum pool size")
	maxT := fs.Int("max", runtime.NumCPU(), "adaptive: maximum pool size")
	interval := fs.Duration("interval", time.Second, "sampling / status interval")
	quiet := fs.Bool("quiet", false, "only log changes")
	fs.Parse(args)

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

	var (
		mu       sync.Mutex
		ctrl     *controller.Controller
		lastSnap *sysmon.Snapshot
		clients  = map[int]struct{}{} // attached root build PIDs
	)
	if *adaptive {
		ctrl = controller.New(controller.Config{Min: *minT, Max: *maxT, DecreaseCooldown: 5 * time.Second, IncreaseEvery: 3 * time.Second})
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logf("daemon up: pool=%d adaptive=%v", initial, *adaptive)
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
							clients[req.PID] = struct{}{}
							mu.Unlock()
							if req.BG {
								// Set BG externally from the daemon (TASK_POLICY_EXTERNAL),
								// not from the shim itself (TASK_POLICY_INTERNAL), so it
								// remains reversible while still inherited by children.
								if err := qos.SetBackground(req.PID, true); err != nil {
									logf("attach pid=%d bg failed: %v", req.PID, err)
								}
							}
						}
					case "qos":
						mu.Lock()
						pids := make([]int, 0, len(clients))
						for p := range clients {
							pids = append(pids, p)
						}
						mu.Unlock()
						total := 0
						for _, p := range pids {
							n, _ := qos.SetTreeBackground(p, req.BG)
							total += n
						}
						logf("qos bg=%v applied to %d processes (%d roots)", req.BG, total, len(pids))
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
				resp.Clients = len(clients)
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
			for p := range clients {
				if err := syscall.Kill(p, 0); errors.Is(err, syscall.ESRCH) {
					delete(clients, p)
				}
			}
			mu.Unlock()
			if ctrl != nil {
				target, why := ctrl.Step(now, controller.Signals{Mem: snap.MemPressure, Thermal: snap.Thermal})
				if why != "" {
					js.Resize(target)
					logf("resize -> %d (%s)", target, why)
				}
			}
			if !*quiet {
				st := js.Stats()
				logf("pool target=%d cap=%d in_use=%d avail=%d held=%d | mem=%s free=%d%% swap=%dM thermal=%s idle=%.1fs",
					st.Target, st.Capacity, st.InUse, st.Available, st.Held,
					snap.MemPressure, snap.MemFreePct, snap.SwapUsedMB, snap.Thermal, snap.UserIdle.Seconds())
			}
		}
	}
}

func cmdCtl(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: baton ctl stats | resize N | qos bg|fg")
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
		if len(args) != 2 || (args[1] != "bg" && args[1] != "fg") {
			return errors.New("usage: baton ctl qos bg|fg")
		}
		req.BG = args[1] == "bg"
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
