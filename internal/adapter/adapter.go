// Package adapter classifies build invocations and rewrites flags/env to keep
// each tool within the concurrency budget granted by the Baton daemon.
package adapter

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

type Mode string

const (
	// ModeBypass is for fast, non-build commands (e.g. `go version`, `npm -v`)
	// that should run immediately without contacting the daemon.
	ModeBypass Mode = "bypass"
	// ModeJobserver is for tools that attach to GNU make's fifo jobserver.
	ModeJobserver Mode = "jobserver"
	// ModeCapped is for tools that do not speak jobserver; Baton reserves a
	// fixed number of slots and injects a parallelism cap flag/env.
	ModeCapped Mode = "capped"
)

// Plan describes how Baton should schedule and rewrite one command.
type Plan struct {
	Tool    string
	Mode    Mode
	MaxJobs int    // upper bound of slots this tool can usefully use (0 = daemon default, 1 = serial tool)
	Label   string // short human-readable summary for queue messages
}

// Grant carries the daemon's admission decision.
type Grant struct {
	FifoPath string
	Jobs     int // granted worker count (used by ModeCapped)
}

// Analyze inspects argv and decides how to handle it.
func Analyze(argv []string) Plan {
	if len(argv) == 0 {
		return Plan{Mode: ModeBypass}
	}
	tool := filepath.Base(argv[0])
	label := shortLabel(argv)

	switch tool {
	case "make", "gmake", "ninja":
		if hasAnyFlag(argv[1:], "-v", "-V", "--version", "-h", "--help", "-n", "--dry-run", "--just-print") {
			return Plan{Tool: tool, Mode: ModeBypass, Label: label}
		}
		return Plan{Tool: tool, Mode: ModeJobserver, MaxJobs: 1, Label: label}

	case "cargo":
		sub := firstSubcommand(argv[1:])
		switch sub {
		case "build", "b", "test", "t", "check", "c", "clippy", "doc", "run", "r", "bench", "install", "rustc":
			return Plan{Tool: tool, Mode: ModeJobserver, MaxJobs: 1, Label: label}
		default:
			return Plan{Tool: tool, Mode: ModeBypass, Label: label}
		}

	case "go":
		sub := firstSubcommand(argv[1:])
		switch sub {
		case "build", "test", "install", "run", "vet":
			return Plan{Tool: tool, Mode: ModeCapped, Label: label}
		default:
			return Plan{Tool: tool, Mode: ModeBypass, Label: label}
		}

	case "gradle", "gradlew":
		if hasAnyFlag(argv[1:], "-v", "--version", "-h", "--help") {
			return Plan{Tool: tool, Mode: ModeBypass, Label: label}
		}
		return Plan{Tool: tool, Mode: ModeCapped, Label: label}

	case "mvn", "mvnw":
		if hasAnyFlag(argv[1:], "-v", "--version", "-h", "--help") {
			return Plan{Tool: tool, Mode: ModeBypass, Label: label}
		}
		// Maven is single-threaded unless -T / --threads is passed.
		maxJobs := 1
		if hasThreadsFlag(argv[1:]) {
			maxJobs = 0
		}
		return Plan{Tool: tool, Mode: ModeCapped, MaxJobs: maxJobs, Label: label}

	case "jest", "vitest":
		if hasAnyFlag(argv[1:], "-v", "--version", "-h", "--help") {
			return Plan{Tool: tool, Mode: ModeBypass, Label: label}
		}
		return Plan{Tool: tool, Mode: ModeCapped, Label: label}

	case "pytest":
		if hasAnyFlag(argv[1:], "-V", "--version", "-h", "--help", "--co", "--collect-only") {
			return Plan{Tool: tool, Mode: ModeBypass, Label: label}
		}
		// Plain pytest without -n (pytest-xdist) is single-threaded.
		maxJobs := 1
		if hasPytestWorkers(argv[1:]) {
			maxJobs = 0
		}
		return Plan{Tool: tool, Mode: ModeCapped, MaxJobs: maxJobs, Label: label}

	case "npm", "pnpm", "yarn":
		sub := firstSubcommand(argv[1:])
		switch sub {
		case "install", "i", "ci", "add", "update", "up", "build", "test", "t", "run", "exec", "dlx":
			return Plan{Tool: tool, Mode: ModeCapped, MaxJobs: 2, Label: label}
		default:
			return Plan{Tool: tool, Mode: ModeBypass, Label: label}
		}

	case "xcodebuild":
		if hasAnyFlag(argv[1:], "-version", "-list", "-showsdks", "-help") {
			return Plan{Tool: tool, Mode: ModeBypass, Label: label}
		}
		return Plan{Tool: tool, Mode: ModeCapped, Label: label}

	default:
		// Unknown tool passed explicitly via `baton exec -- <cmd>`: queue it as
		// a single-slot capped job so explicit invocations are still governed.
		return Plan{Tool: tool, Mode: ModeCapped, MaxJobs: 1, Label: label}
	}
}

// Apply rewrites argv and env according to the plan and daemon grant.
// When noStrip is true, explicit parallelism flags on jobserver tools are left untouched.
func Apply(plan Plan, argv, env []string, grant Grant, noStrip bool) ([]string, []string) {
	outArgv := append([]string(nil), argv...)
	outEnv := append([]string(nil), env...)

	switch plan.Mode {
	case ModeJobserver:
		if !noStrip {
			outArgv = stripJobs(plan.Tool, outArgv)
		}
		if grant.FifoPath != "" {
			outEnv = SetEnv(outEnv, "MAKEFLAGS", MergeMakeflags(getEnv(outEnv, "MAKEFLAGS"), grant.FifoPath))
		}

	case ModeCapped:
		jobs := max(1, grant.Jobs)
		switch plan.Tool {
		case "go":
			outArgv = rewriteGo(outArgv, jobs)
			outEnv = SetEnv(outEnv, "GOMAXPROCS", strconv.Itoa(jobs))
		case "gradle", "gradlew":
			outArgv = rewriteFlagEquals(outArgv, "--max-workers", strconv.Itoa(jobs))
		case "mvn", "mvnw":
			if hasThreadsFlag(outArgv[1:]) {
				outArgv = rewriteMavenThreads(outArgv, jobs)
			}
		case "jest", "vitest":
			outArgv = rewriteFlagEquals(outArgv, "--maxWorkers", strconv.Itoa(jobs))
		case "pytest":
			if hasPytestWorkers(outArgv[1:]) {
				outArgv = rewritePytestWorkers(outArgv, jobs)
			}
		case "xcodebuild":
			outArgv = rewriteSeparateFlag(outArgv, "-jobs", strconv.Itoa(jobs))
		}
		// Also export MAKEFLAGS if a fifo is available, in case a script (e.g.
		// npm build or go generate) spawns make/cargo underneath.
		if grant.FifoPath != "" && getEnv(outEnv, "MAKEFLAGS") == "" {
			outEnv = SetEnv(outEnv, "MAKEFLAGS", MergeMakeflags("", grant.FifoPath))
		}
	}

	return outArgv, outEnv
}

// MergeMakeflags drops any existing jobserver / -j settings and appends ours.
func MergeMakeflags(old, fifo string) string {
	var keep []string
	for _, f := range strings.Fields(old) {
		if strings.HasPrefix(f, "--jobserver-auth=") || strings.HasPrefix(f, "--jobserver-fds=") || isJobsFlag(f) {
			continue
		}
		keep = append(keep, f)
	}
	keep = append(keep, "-j", "--jobserver-auth=fifo:"+fifo)
	return " " + strings.Join(keep, " ")
}

func SetEnv(env []string, k, v string) []string {
	prefix := k + "="
	out := make([]string, 0, len(env)+1)
	for _, e := range env {
		if !strings.HasPrefix(e, prefix) {
			out = append(out, e)
		}
	}
	return append(out, prefix+v)
}

func getEnv(env []string, k string) string {
	prefix := k + "="
	for _, e := range env {
		if strings.HasPrefix(e, prefix) {
			return e[len(prefix):]
		}
	}
	return ""
}

func stripJobs(tool string, argv []string) []string {
	switch tool {
	case "make", "gmake", "ninja", "cargo":
	default:
		return argv
	}
	out := []string{argv[0]}
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			out = append(out, argv[i:]...)
			break
		}
		if a == "-j" || a == "--jobs" {
			if i+1 < len(argv) && isNumber(argv[i+1]) {
				i++
			}
			continue
		}
		if isJobsFlag(a) {
			continue
		}
		out = append(out, a)
	}
	return out
}

// rewriteGo strips any existing -p flag before `--` and inserts `-p N` right
// after the go subcommand (argv[1]).
func rewriteGo(argv []string, jobs int) []string {
	if len(argv) < 2 {
		return argv
	}
	out := []string{argv[0], argv[1], "-p", strconv.Itoa(jobs)}
	for i := 2; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			out = append(out, argv[i:]...)
			break
		}
		if a == "-p" {
			if i+1 < len(argv) && isNumber(argv[i+1]) {
				i++
			}
			continue
		}
		if strings.HasPrefix(a, "-p=") {
			continue
		}
		out = append(out, a)
	}
	return out
}

func rewriteFlagEquals(argv []string, flagName, val string) []string {
	out := []string{argv[0]}
	prefix := flagName + "="
	inserted := false
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			if !inserted {
				out = append(out, prefix+val)
				inserted = true
			}
			out = append(out, argv[i:]...)
			break
		}
		if a == flagName {
			if i+1 < len(argv) {
				i++
			}
			continue
		}
		if strings.HasPrefix(a, prefix) {
			continue
		}
		out = append(out, a)
	}
	if !inserted {
		out = append(out, prefix+val)
	}
	return out
}

func rewriteSeparateFlag(argv []string, flagName, val string) []string {
	out := []string{argv[0]}
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if a == flagName && i+1 < len(argv) {
			i++
			continue
		}
		out = append(out, a)
	}
	return append(out, flagName, val)
}

func rewriteMavenThreads(argv []string, jobs int) []string {
	out := []string{argv[0]}
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if a == "-T" || a == "--threads" {
			if i+1 < len(argv) {
				i++
			}
			continue
		}
		if strings.HasPrefix(a, "-T") || strings.HasPrefix(a, "--threads=") {
			continue
		}
		out = append(out, a)
	}
	return append(out, "-T", strconv.Itoa(jobs))
}

func rewritePytestWorkers(argv []string, jobs int) []string {
	out := []string{argv[0]}
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			out = append(out, "-n", strconv.Itoa(jobs))
			out = append(out, argv[i:]...)
			return out
		}
		if a == "-n" || a == "--numprocesses" {
			if i+1 < len(argv) {
				i++
			}
			continue
		}
		if strings.HasPrefix(a, "-n") || strings.HasPrefix(a, "--numprocesses=") {
			continue
		}
		out = append(out, a)
	}
	return append(out, "-n", strconv.Itoa(jobs))
}

func firstSubcommand(args []string) string {
	for _, a := range args {
		if a == "--" {
			return ""
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		return a
	}
	return ""
}

func hasAnyFlag(args []string, flags ...string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		for _, f := range flags {
			if a == f {
				return true
			}
		}
	}
	return false
}

func hasThreadsFlag(args []string) bool {
	for _, a := range args {
		if a == "-T" || a == "--threads" || strings.HasPrefix(a, "-T") || strings.HasPrefix(a, "--threads=") {
			return true
		}
	}
	return false
}

func hasPytestWorkers(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "-n" || a == "--numprocesses" || strings.HasPrefix(a, "--numprocesses=") {
			return true
		}
		if len(a) > 2 && strings.HasPrefix(a, "-n") && (a[2:] == "auto" || isNumber(a[2:])) {
			return true
		}
	}
	return false
}

func isJobsFlag(f string) bool {
	if f == "-j" || f == "--jobs" || strings.HasPrefix(f, "--jobs=") {
		return true
	}
	if strings.HasPrefix(f, "-j") {
		return isNumber(f[2:])
	}
	return false
}

func isNumber(s string) bool {
	if s == "" {
		return false
	}
	_, err := strconv.Atoi(s)
	return err == nil
}

func shortLabel(argv []string) string {
	parts := append([]string{filepath.Base(argv[0])}, argv[1:]...)
	s := strings.Join(parts, " ")
	if len(s) > 64 {
		return fmt.Sprintf("%s...", s[:61])
	}
	return s
}
