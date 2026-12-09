// Package ipc holds Baton's runtime paths and the daemon control protocol
// (newline-delimited JSON over a unix socket).
package ipc

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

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
	Op      string `json:"op"`                 // "stats" | "resize" | "attach" | "qos"
	N       int    `json:"n,omitempty"`        // for resize
	PID     int    `json:"pid,omitempty"`      // for attach
	Cmd     string `json:"cmd,omitempty"`      // for attach
	ForceFG bool   `json:"force_fg,omitempty"` // for attach: opt out of BG QoS
	QoSMode string `json:"qos_mode,omitempty"` // for qos: "auto" | "bg" | "fg"
}

type ClientInfo struct {
	PID       int       `json:"pid"`
	Cmd       string    `json:"cmd"`
	ForceFG   bool      `json:"force_fg,omitempty"`
	BG        bool      `json:"bg"`
	StartedAt time.Time `json:"started_at"`
}

type Response struct {
	OK            bool             `json:"ok"`
	Error         string           `json:"error,omitempty"`
	Pool          jobserver.Stats  `json:"pool"`
	Adaptive      bool             `json:"adaptive"`
	QoSMode       string           `json:"qos_mode"`
	QoSBG         bool             `json:"qos_bg"`
	Clients       int              `json:"clients"`
	ActiveClients []ClientInfo     `json:"active_clients,omitempty"`
	Signals       *sysmon.Snapshot `json:"signals,omitempty"`
}

// Call sends one request to the daemon.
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
