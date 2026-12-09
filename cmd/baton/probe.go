package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/1yuxiangJ/Baton/internal/qos"
	"github.com/1yuxiangJ/Baton/internal/sysmon"
)

func cmdProbe(args []string) error {
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	watch := fs.Bool("watch", false, "print every second")
	fs.Parse(args)
	topo := sysmon.ReadTopology()
	fmt.Printf("cpu: ncpu=%d P=%d E=%d\n", topo.NCPU, topo.PCores, topo.ECores)
	prev, _ := sysmon.ReadCPUTicks()
	time.Sleep(500 * time.Millisecond) // per-cpu busy needs a sampling window
	for {
		s, err := sysmon.Read()
		if err != nil {
			return err
		}
		fmt.Printf("mem=%s free=%d%% swap=%d/%dM thermal=%s idle=%.1fs load1=%.2f",
			s.MemPressure, s.MemFreePct, s.SwapUsedMB, s.SwapTotalMB, s.Thermal, s.UserIdle.Seconds(), s.Load1)
		if cur, err := sysmon.ReadCPUTicks(); err == nil && prev != nil {
			fmt.Printf(" cpu=%s", formatBusy(sysmon.Busy(prev, cur)))
			prev = cur
		}
		fmt.Println()
		if !*watch {
			return nil
		}
		time.Sleep(time.Second)
	}
}

func formatBusy(b []float64) string {
	parts := make([]string, len(b))
	for i, v := range b {
		parts[i] = fmt.Sprintf("%3.0f", v*100)
	}
	return "[" + strings.Join(parts, " ") + "]"
}

func cmdQos(args []string) error {
	fs := flag.NewFlagSet("qos", flag.ExitOnError)
	pid := fs.Int("pid", 0, "root pid")
	bg := fs.Bool("bg", false, "background (E cores)")
	fgF := fs.Bool("fg", false, "back to normal")
	if len(args) == 0 || args[0] != "set" {
		return errors.New("usage: baton qos set --pid P (--bg|--fg)")
	}
	fs.Parse(args[1:])
	if *pid == 0 || *bg == *fgF {
		return errors.New("need --pid and exactly one of --bg/--fg")
	}
	n, err := qos.SetTreeBackground(*pid, *bg)
	fmt.Printf("updated %d processes\n", n)
	return err
}

// cmdQosBench answers: does darwin background QoS really move build load to
// E cores, and does that make the foreground smoother?
func cmdQosBench(args []string) error {
	fs := flag.NewFlagSet("qos-bench", flag.ExitOnError)
	topo := sysmon.ReadTopology()
	threads := fs.Int("threads", topo.NCPU, "burner threads")
	dur := fs.Duration("dur", 5*time.Second, "duration per phase")
	fs.Parse(args)
	self, err := os.Executable()
	if err != nil {
		return err
	}
	fmt.Printf("topology: ncpu=%d P=%d E=%d (assuming cpu0..%d are E cores)\n", topo.NCPU, topo.PCores, topo.ECores, topo.ECores-1)
	fmt.Printf("burners: %d threads, %v per phase\n\n", *threads, *dur)

	type result struct {
		name                 string
		eBusy, pBusy         float64
		wake50, wake99, wMax time.Duration
		work50, work99       time.Duration
		burnIters            string
	}
	var results []result

	for _, phase := range []string{"idle", "normal", "background"} {
		var cmd *exec.Cmd
		var out strings.Builder
		if phase != "idle" {
			a := []string{"burn", "--threads", fmt.Sprint(*threads), "--dur", (*dur + 500*time.Millisecond).String()}
			if phase == "background" {
				a = append(a, "--bg")
			}
			cmd = exec.Command(self, a...)
			cmd.Stdout = &out
			if err := cmd.Start(); err != nil {
				return err
			}
			time.Sleep(300 * time.Millisecond) // let burners ramp up
		}
		before, _ := sysmon.ReadCPUTicks()
		wakes, works := foregroundProbe(*dur - 300*time.Millisecond)
		after, _ := sysmon.ReadCPUTicks()
		if cmd != nil {
			_ = cmd.Wait()
		}
		busy := sysmon.Busy(before, after)
		r := result{name: phase, burnIters: strings.TrimSpace(out.String())}
		for i, v := range busy {
			if i < topo.ECores {
				r.eBusy += v / float64(topo.ECores)
			} else {
				r.pBusy += v / float64(len(busy)-topo.ECores)
			}
		}
		r.wake50, r.wake99, r.wMax = pct(wakes, 50), pct(wakes, 99), pct(wakes, 100)
		r.work50, r.work99 = pct(works, 50), pct(works, 99)
		results = append(results, r)
		fmt.Printf("%-10s per-cpu busy %s\n", phase, formatBusy(busy))
		time.Sleep(time.Second) // cool down between phases
	}

	fmt.Println()
	fmt.Println("| phase | E-cluster busy | P-cluster busy | fg wake p50 | fg wake p99 | fg wake max | fg 1ms-work p50 | fg 1ms-work p99 | burner |")
	fmt.Println("|---|---|---|---|---|---|---|---|---|")
	for _, r := range results {
		fmt.Printf("| %s | %.0f%% | %.0f%% | %v | %v | %v | %v | %v | %s |\n", r.name, r.eBusy*100, r.pBusy*100,
			r.wake50.Round(time.Microsecond), r.wake99.Round(time.Microsecond), r.wMax.Round(time.Microsecond),
			r.work50.Round(time.Microsecond), r.work99.Round(time.Microsecond), r.burnIters)
	}
	return nil
}

// foregroundProbe simulates an interactive process: wake up every 2ms
// (measuring how late the wakeup is), then do a fixed ~1ms chunk of work
// (measuring how long it actually takes). Both inflate when it competes for
// cores with the burners.
func foregroundProbe(d time.Duration) (wakes, works []time.Duration) {
	// Calibrate a work unit that takes ~1ms on an idle core.
	unit := calibrate()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		t := time.Now()
		time.Sleep(2 * time.Millisecond)
		wakes = append(wakes, time.Since(t)-2*time.Millisecond)
		t = time.Now()
		spin(unit)
		works = append(works, time.Since(t))
	}
	return
}

var calibrated atomic.Int64

func calibrate() int {
	if v := calibrated.Load(); v > 0 {
		return int(v)
	}
	n := 1 << 14
	for {
		t := time.Now()
		spin(n)
		if el := time.Since(t); el >= 500*time.Microsecond {
			n = int(float64(n) * float64(time.Millisecond) / float64(el))
			calibrated.Store(int64(n))
			return n
		}
		n *= 2
	}
}

var sink uint64

func spin(n int) {
	x := uint64(88172645463325252)
	for i := 0; i < n; i++ {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
	}
	sink += x
}

func pct(xs []time.Duration, p int) time.Duration {
	if len(xs) == 0 {
		return 0
	}
	s := append([]time.Duration(nil), xs...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	idx := (len(s) - 1) * p / 100
	return s[idx]
}
