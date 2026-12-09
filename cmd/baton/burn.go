package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/1yuxiangJ/Baton/internal/qos"
)

// cmdBurn spins CPU for a fixed wall time. With --log it appends start/end
// events so concurrency across many processes can be reconstructed.
func cmdBurn(args []string) error {
	fs := flag.NewFlagSet("burn", flag.ExitOnError)
	dur := fs.Duration("dur", 300*time.Millisecond, "wall time to burn")
	threads := fs.Int("threads", 1, "busy threads")
	logPath := fs.String("log", os.Getenv("BATON_LOG"), "event log (append)")
	name := fs.String("name", "", "job name for the log")
	bg := fs.Bool("bg", false, "put this process into darwin background QoS first")
	fs.Parse(args)

	if *bg {
		if err := qos.SetBackground(0, true); err != nil {
			return err
		}
	}
	isBG, _ := qos.IsBackground(0)
	tool := os.Getenv("BATON_TOOL")
	if tool == "" {
		tool = "-"
	}
	logEvent := func(kind string) {
		if *logPath == "" {
			return
		}
		f, err := os.OpenFile(*logPath, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
		if err != nil {
			return
		}
		defer f.Close()
		bgFlag := 0
		if isBG {
			bgFlag = 1
		}
		// One write per line; O_APPEND makes small writes atomic.
		fmt.Fprintf(f, "%s %d %s %s %d %d\n", kind, time.Now().UnixNano(), tool, *name, bgFlag, os.Getpid())
	}

	logEvent("S")
	var iters atomic.Uint64
	deadline := time.Now().Add(*dur)
	var wg sync.WaitGroup
	for i := 0; i < *threads; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runtime.LockOSThread()
			x := uint64(88172645463325252)
			var n uint64
			for {
				for j := 0; j < 1<<16; j++ { // xorshift: pure ALU work
					x ^= x << 13
					x ^= x >> 7
					x ^= x << 17
				}
				n++
				if time.Now().After(deadline) {
					break
				}
			}
			if x == 42 {
				fmt.Print("")
			}
			iters.Add(n)
		}()
	}
	wg.Wait()
	logEvent("E")
	if *logPath == "" {
		fmt.Printf("iters=%d bg=%v\n", iters.Load(), isBG)
	}
	return nil
}

type event struct {
	t    int64
	kind byte
	tool string
	name string
	bg   bool
}

// cmdAnalyze reconstructs concurrency from a burn log.
func cmdAnalyze(args []string) error {
	fs := flag.NewFlagSet("analyze", flag.ExitOnError)
	bucket := fs.Duration("bucket", 0, "if set, print a concurrency timeline with this resolution")
	fs.Parse(args)
	if fs.NArg() != 1 {
		return errors.New("usage: baton analyze [--bucket D] <log>")
	}
	f, err := os.Open(fs.Arg(0))
	if err != nil {
		return err
	}
	defer f.Close()

	var evs []event
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e event
		var kind string
		var bg, pid int
		if _, err := fmt.Sscanf(sc.Text(), "%s %d %s %s %d %d", &kind, &e.t, &e.tool, &e.name, &bg, &pid); err != nil {
			continue
		}
		e.kind, e.bg = kind[0], bg == 1
		evs = append(evs, e)
	}
	if len(evs) == 0 {
		return errors.New("no events")
	}
	sort.Slice(evs, func(i, j int) bool {
		if evs[i].t != evs[j].t {
			return evs[i].t < evs[j].t
		}
		return evs[i].kind == 'E' // end before start on ties
	})

	t0, t1 := evs[0].t, evs[len(evs)-1].t
	cur, peak := 0, 0
	perTool := map[string]int{}
	peakTool := map[string]int{}
	jobs, bgJobs := 0, 0
	var weighted float64
	last := t0
	for _, e := range evs {
		weighted += float64(cur) * float64(e.t-last)
		last = e.t
		if e.kind == 'S' {
			cur++
			perTool[e.tool]++
			jobs++
			if e.bg {
				bgJobs++
			}
		} else {
			cur--
			perTool[e.tool]--
		}
		peak = max(peak, cur)
		for k, v := range perTool {
			peakTool[k] = max(peakTool[k], v)
		}
	}
	wall := time.Duration(t1 - t0)
	fmt.Printf("jobs=%d wall=%v peak_concurrency=%d avg_concurrency=%.2f bg_jobs=%d/%d\n",
		jobs, wall.Round(time.Millisecond), peak, weighted/float64(t1-t0), bgJobs, jobs)
	if len(peakTool) > 1 || peakTool["-"] == 0 {
		var tools []string
		for k := range peakTool {
			tools = append(tools, k)
		}
		sort.Strings(tools)
		for _, k := range tools {
			fmt.Printf("  %-8s peak=%d\n", k, peakTool[k])
		}
	}

	if *bucket > 0 {
		b := int64(*bucket)
		n := int((t1-t0)/b) + 1
		maxIn := make([]int, n)
		cur = 0
		i := 0
		for k := 0; k < n; k++ {
			end := t0 + int64(k+1)*b
			m := cur
			for i < len(evs) && evs[i].t < end {
				if evs[i].kind == 'S' {
					cur++
				} else {
					cur--
				}
				m = max(m, cur)
				i++
			}
			maxIn[k] = m
		}
		fmt.Println("timeline (max concurrency per bucket):")
		for k, m := range maxIn {
			fmt.Printf("  %6.1fs %2d %s\n", float64(int64(k)*b)/1e9, m, strings.Repeat("█", m))
		}
	}
	return nil
}
