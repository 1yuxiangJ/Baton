// Command baton is a machine-wide build scheduler for parallel coding agents.
// This is the PoC CLI; see docs/research.md and docs/poc-report.md.
package main

import (
	"fmt"
	"os"
	"path/filepath"
)

var version = "dev"

const usage = `baton - machine-wide build scheduler for parallel coding agents

  baton daemon [--budget N | --adaptive] [--qos auto|bg|fg] run the global scheduler
  baton service install | status | logs | uninstall         manage macOS launchd background service
  baton status [--watch]                                    show live scheduler status
  baton init [zsh|bash|fish]                                install shims & print PATH snippet
  baton shim install | list | uninstall                     manage PATH shims
  baton ctl stats | resize N | qos auto|bg|fg               talk to the daemon (JSON)
  baton exec [--fg] [--wait-timeout D] -- <cmd> [args...]   run a single build through baton
  baton probe [--watch]                                     print macOS system signals
  baton qos set --pid P (--bg|--fg)                         toggle E-core mode on a process tree
  baton qos-bench [--threads N] [--dur D]                   measure P/E placement + fg jitter
  baton version                                             print version

  experiment helpers:
  baton burn --dur D [--threads N] [--log F --name X] [--bg]
  baton analyze [--bucket D] <log>
`

func main() {
	// Transparent PATH shim mode: invoked via symlink (e.g. `go`, `cargo`, `gmake`).
	if inv := filepath.Base(os.Args[0]); inv != "baton" && inv != "" {
		argv := append([]string{inv}, os.Args[1:]...)
		if err := runManaged(argv, false, false, 0); err != nil {
			fmt.Fprintln(os.Stderr, "baton:", err)
			os.Exit(1)
		}
		return
	}

	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	args := os.Args[2:]
	switch os.Args[1] {
	case "daemon":
		err = cmdDaemon(args)
	case "service":
		err = cmdService(args)
	case "status":
		err = cmdStatus(args)
	case "init":
		err = cmdInit(args)
	case "shim":
		err = cmdShim(args)
	case "ctl":
		err = cmdCtl(args)
	case "exec":
		err = cmdExec(args)
	case "probe":
		err = cmdProbe(args)
	case "qos":
		err = cmdQos(args)
	case "qos-bench":
		err = cmdQosBench(args)
	case "burn":
		err = cmdBurn(args)
	case "analyze":
		err = cmdAnalyze(args)
	case "version", "-v", "--version":
		fmt.Printf("baton %s\n", version)
	case "-h", "--help", "help":
		fmt.Print(usage)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "baton:", err)
		os.Exit(1)
	}
}
