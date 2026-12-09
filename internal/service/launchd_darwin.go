// Package service manages Baton's per-user macOS launchd LaunchAgent
// (no sudo, installed under ~/Library/LaunchAgents).
package service

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const Label = "io.baton.daemon"

type Config struct {
	Binary  string
	Args    []string
	LogPath string
	PathEnv string
}

func PlistDir() string {
	if d := os.Getenv("BATON_PLIST_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "baton-launchagents")
	}
	return filepath.Join(home, "Library", "LaunchAgents")
}

func PlistPath() string {
	return filepath.Join(PlistDir(), Label+".plist")
}

func DefaultLogPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "baton.log")
	}
	return filepath.Join(home, "Library", "Logs", "baton.log")
}

func domainTarget() string {
	return fmt.Sprintf("gui/%d", os.Getuid())
}

func serviceTarget() string {
	return fmt.Sprintf("gui/%d/%s", os.Getuid(), Label)
}

// RenderPlist returns a well-formed macOS launchd property list XML document.
func RenderPlist(cfg Config) ([]byte, error) {
	if cfg.Binary == "" {
		return nil, errors.New("empty binary path")
	}
	if cfg.LogPath == "" {
		cfg.LogPath = DefaultLogPath()
	}

	var b bytes.Buffer
	esc := func(s string) string {
		var tmp bytes.Buffer
		_ = xml.EscapeText(&tmp, []byte(s))
		return tmp.String()
	}

	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n<dict>\n")
	fmt.Fprintf(&b, "  <key>Label</key>\n  <string>%s</string>\n", esc(Label))

	b.WriteString("  <key>ProgramArguments</key>\n  <array>\n")
	fmt.Fprintf(&b, "    <string>%s</string>\n", esc(cfg.Binary))
	for _, a := range cfg.Args {
		fmt.Fprintf(&b, "    <string>%s</string>\n", esc(a))
	}
	b.WriteString("  </array>\n")

	// Keep the daemon responsive (not throttled to Background QoS itself);
	// only governed build trees receive external PRIO_DARWIN_BG.
	b.WriteString("  <key>ProcessType</key>\n  <string>Standard</string>\n")
	b.WriteString("  <key>RunAtLoad</key>\n  <true/>\n")
	b.WriteString("  <key>KeepAlive</key>\n  <true/>\n")
	b.WriteString("  <key>ThrottleInterval</key>\n  <integer>5</integer>\n")
	fmt.Fprintf(&b, "  <key>StandardOutPath</key>\n  <string>%s</string>\n", esc(cfg.LogPath))
	fmt.Fprintf(&b, "  <key>StandardErrorPath</key>\n  <string>%s</string>\n", esc(cfg.LogPath))

	if cfg.PathEnv != "" {
		b.WriteString("  <key>EnvironmentVariables</key>\n  <dict>\n")
		fmt.Fprintf(&b, "    <key>PATH</key>\n    <string>%s</string>\n", esc(cfg.PathEnv))
		b.WriteString("  </dict>\n")
	}

	b.WriteString("</dict>\n</plist>\n")
	return b.Bytes(), nil
}

// WritePlist writes the plist file without invoking launchctl (useful for dry-runs/tests).
func WritePlist(cfg Config) (string, error) {
	data, err := RenderPlist(cfg)
	if err != nil {
		return "", err
	}
	p := PlistPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	if cfg.LogPath != "" {
		_ = os.MkdirAll(filepath.Dir(cfg.LogPath), 0o755)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		return "", err
	}
	return p, nil
}

// Install writes the LaunchAgent plist and loads it with launchctl bootstrap.
func Install(cfg Config) (string, error) {
	p, err := WritePlist(cfg)
	if err != nil {
		return "", err
	}
	// Unload any previous instance first (ignore error if not loaded).
	_ = exec.Command("launchctl", "bootout", domainTarget(), p).Run()

	out, err := exec.Command("launchctl", "bootstrap", domainTarget(), p).CombinedOutput()
	if err != nil {
		return p, fmt.Errorf("launchctl bootstrap: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return p, nil
}

// Uninstall unloads the LaunchAgent and removes its plist file.
func Uninstall() error {
	p := PlistPath()
	_ = exec.Command("launchctl", "bootout", domainTarget(), p).Run()
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Loaded reports whether the LaunchAgent is currently registered with launchd.
func Loaded() bool {
	return exec.Command("launchctl", "print", serviceTarget()).Run() == nil
}
