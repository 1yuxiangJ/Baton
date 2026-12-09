// Command baton is a machine-wide build scheduler for parallel coding agents.
// This is the PoC CLI; see docs/research.md and docs/poc-report.md.
package main

import (
	"fmt"
	"os"
)

const usage = `baton - machine-wide build scheduler for parallel coding agents (PoC)

  baton daemon [--tokens N | --adaptive] [--qos auto|bg|fg] run the global jobserver
  baton ctl stats | resize N | qos auto|bg|fg              talk to the daemon
  baton exec [--fg] [--no-strip] -- <cmd> [args...]        run a build through the pool
  baton probe [--watch]                                    print macOS signals
  baton qos set --pid P (--bg|--fg)                        toggle E-core mode on a process tree
  baton qos-bench [--threads N] [--dur D]                  measure P/E placement + foreground jitter

  experiment helpers:
  baton burn --dur D [--threads N] [--log F --name X] [--bg]
  baton analyze [--bucket D] <log>
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	args := os.Args[2:]
	switch os.Args[1] {
	case "daemon":
		err = cmdDaemon(args)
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
