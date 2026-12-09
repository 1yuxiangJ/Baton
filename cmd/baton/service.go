package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/1yuxiangJ/Baton/internal/ipc"
	"github.com/1yuxiangJ/Baton/internal/qos"
	"github.com/1yuxiangJ/Baton/internal/service"
)

func cmdService(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: baton service install | status | logs | uninstall")
	}
	sub := args[0]
	fs := flag.NewFlagSet("service "+sub, flag.ExitOnError)

	switch sub {
	case "install":
		adaptive := fs.Bool("adaptive", true, "adjust budget from memory/thermal pressure (AIMD)")
		budget := fs.Int("budget", 0, "fixed concurrency budget (implies --adaptive=false when > 0)")
		qosMode := fs.String("qos", "auto", "QoS mode: auto|bg|fg")
		idleAfter := fs.Duration("idle-after", 15*time.Second, "auto-qos idle threshold")
		fs.Parse(args[1:])

		if _, err := qos.ParseMode(*qosMode); err != nil {
			return err
		}
		self, err := os.Executable()
		if err != nil {
			return err
		}
		if resolved, err := filepath.EvalSymlinks(self); err == nil {
			self = resolved
		}

		dArgs := []string{"daemon", "--quiet", "--qos", *qosMode, "--idle-after", idleAfter.String()}
		if *budget > 0 {
			dArgs = append(dArgs, "--budget", fmt.Sprint(*budget))
		} else if *adaptive {
			dArgs = append(dArgs, "--adaptive")
		}

		logPath := service.DefaultLogPath()
		plist, err := service.Install(service.Config{
			Binary:  self,
			Args:    dArgs,
			LogPath: logPath,
			PathEnv: os.Getenv("PATH"),
		})
		if err != nil {
			return err
		}
		fmt.Printf("installed and started %s\n", service.Label)
		fmt.Printf("  plist: %s\n", plist)
		fmt.Printf("  logs:  %s\n", logPath)
		return nil

	case "uninstall":
		if err := service.Uninstall(); err != nil {
			return err
		}
		fmt.Printf("stopped and removed %s\n", service.Label)
		return nil

	case "status":
		plist := service.PlistPath()
		_, statErr := os.Stat(plist)
		installed := statErr == nil
		loaded := service.Loaded()
		fmt.Printf("service: %s\n", service.Label)
		fmt.Printf("  plist:     %s (installed=%v)\n", plist, installed)
		fmt.Printf("  launchd:   loaded=%v\n", loaded)
		fmt.Printf("  logs:      %s\n", service.DefaultLogPath())
		if resp, err := ipc.Call(ipc.Request{Op: "stats"}, 300*time.Millisecond); err == nil {
			fmt.Printf("  daemon:    running (budget=%d/%d qos=%s bg=%v)\n", resp.Used, resp.Budget, resp.QoSMode, resp.QoSBG)
		} else {
			fmt.Printf("  daemon:    not reachable (%v)\n", err)
		}
		return nil

	case "logs":
		n := fs.Int("n", 40, "number of trailing lines to show")
		fs.Parse(args[1:])
		return tailFile(service.DefaultLogPath(), *n)

	default:
		return errors.New("usage: baton service install | status | logs | uninstall")
	}
}

func tailFile(path string, n int) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if err := sc.Err(); err != nil {
		return err
	}
	start := max(0, len(lines)-n)
	for _, l := range lines[start:] {
		fmt.Println(l)
	}
	return nil
}
