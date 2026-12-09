// Package ipc holds Baton's runtime paths and the daemon control protocol
// (newline-delimited JSON over a unix socket).
package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/1yuxiangJ/Baton/internal/adapter"
	"github.com/1yuxiangJ/Baton/internal/jobserver"
	"github.com/1yuxiangJ/Baton/internal/sysmon"
)

// RunDir is per-user and lives under $TMPDIR (per-user on macOS already).
func RunDir() string {
	if d := os.Getenv("BATON_RUNDIR"); d != "" {
		return d
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("baton-%d", os.Getuid()))
}

func FifoPath() string   { return filepath.Join(RunDir(), "jobserver.fifo") }
func SocketPath() string { return filepath.Join(RunDir(), "baton.sock") }

type Request struct {
	Op       string       `json:"op"`                 // "stats" | "resize" | "qos" | "acquire"
	N        int          `json:"n,omitempty"`        // for resize (total concurrency budget)
	PID      int          `json:"pid,omitempty"`      // for acquire
	Cmd      string       `json:"cmd,omitempty"`      // for acquire
	Workdir  string       `json:"workdir,omitempty"`  // for acquire (e.g. "Baton@main")
	Agent    string       `json:"agent,omitempty"`    // for acquire (e.g. "claude", "human")
	Priority int          `json:"priority,omitempty"` // for acquire (1 = high/human, 0 = agent)
	Mode     adapter.Mode `json:"mode,omitempty"`     // for acquire
	MaxJobs  int          `json:"max_jobs,omitempty"` // for acquire
	ForceFG  bool         `json:"force_fg,omitempty"` // for acquire: opt out of BG QoS
	QoSMode  string       `json:"qos_mode,omitempty"` // for qos: "auto" | "bg" | "fg"
}

type ClientInfo struct {
	PID       int          `json:"pid"`
	Cmd       string       `json:"cmd"`
	Workdir   string       `json:"workdir,omitempty"`
	Agent     string       `json:"agent,omitempty"`
	Priority  int          `json:"priority,omitempty"`
	Mode      adapter.Mode `json:"mode"`
	Reserved  int          `json:"reserved"`
	ForceFG   bool         `json:"force_fg,omitempty"`
	BG        bool         `json:"bg"`
	StartedAt time.Time    `json:"started_at"`
}

type QueuedClient struct {
	PID        int       `json:"pid"`
	Cmd        string    `json:"cmd"`
	Workdir    string    `json:"workdir,omitempty"`
	Agent      string    `json:"agent,omitempty"`
	Priority   int       `json:"priority,omitempty"`
	Pos        int       `json:"pos"`
	EnqueuedAt time.Time `json:"enqueued_at"`
}

type Response struct {
	OK            bool             `json:"ok"`
	Error         string           `json:"error,omitempty"`
	Budget        int              `json:"budget"`
	Used          int              `json:"used"`
	Pool          jobserver.Stats  `json:"pool"`
	Adaptive      bool             `json:"adaptive"`
	QoSMode       string           `json:"qos_mode"`
	QoSBG         bool             `json:"qos_bg"`
	Clients       int              `json:"clients"`
	Queued        int              `json:"queued"`
	ActiveClients []ClientInfo     `json:"active_clients,omitempty"`
	QueuedClients []QueuedClient   `json:"queued_clients,omitempty"`
	Signals       *sysmon.Snapshot `json:"signals,omitempty"`
}

// AcquireEvent is streamed over the unix socket during an "acquire" call:
// zero or more "queued" updates followed by a final "granted" event.
type AcquireEvent struct {
	OK       bool   `json:"ok"`
	Error    string `json:"error,omitempty"`
	Event    string `json:"event"`              // "queued" | "granted"
	Pos      int    `json:"pos,omitempty"`      // queued
	Ahead    string `json:"ahead,omitempty"`    // queued
	Active   int    `json:"active,omitempty"`   // queued
	Queued   int    `json:"queued,omitempty"`   // queued
	WaitSec  int    `json:"wait_sec,omitempty"` // queued
	FifoPath string `json:"fifo,omitempty"`     // granted
	Jobs     int    `json:"jobs,omitempty"`     // granted
	BG       bool   `json:"bg,omitempty"`       // granted
	Budget   int    `json:"budget,omitempty"`   // granted
}

// Call sends one short request/response control call to the daemon.
func Call(req Request, timeout time.Duration) (Response, error) {
	var resp Response
	conn, err := net.DialTimeout("unix", SocketPath(), timeout)
	if err != nil {
		return resp, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return resp, err
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return resp, err
	}
	if err := json.Unmarshal(line, &resp); err != nil {
		return resp, err
	}
	if !resp.OK {
		return resp, fmt.Errorf("daemon: %s", resp.Error)
	}
	return resp, nil
}

// Acquire requests build admission from the daemon. It streams queue updates to
// onQueued until the slot is granted or ctx is canceled.
func Acquire(ctx context.Context, req Request, dialTimeout time.Duration, onQueued func(AcquireEvent)) (AcquireEvent, error) {
	var zero AcquireEvent
	req.Op = "acquire"

	d := net.Dialer{Timeout: dialTimeout}
	conn, err := d.DialContext(ctx, "unix", SocketPath())
	if err != nil {
		return zero, err
	}
	defer conn.Close()

	// Unblock ReadBytes immediately if ctx is canceled (Ctrl-C / wait-timeout).
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClose()

	if err := json.NewEncoder(conn).Encode(req); err != nil {
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		return zero, err
	}

	br := bufio.NewReader(conn)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			if ctx.Err() != nil {
				return zero, ctx.Err()
			}
			return zero, err
		}
		var ev AcquireEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			return zero, err
		}
		if !ev.OK {
			return zero, errors.New(ev.Error)
		}
		switch ev.Event {
		case "queued":
			if onQueued != nil {
				onQueued(ev)
			}
		case "granted":
			return ev, nil
		default:
			return zero, fmt.Errorf("unexpected acquire event %q", ev.Event)
		}
	}
}
