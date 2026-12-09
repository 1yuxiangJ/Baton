package qos

import (
	"fmt"
	"time"
)

// Mode selects how Baton decides whether managed builds run on E cores only.
type Mode string

const (
	ModeAuto Mode = "auto" // drop to E cores while user is active, full speed when idle
	ModeBG   Mode = "bg"   // always E cores
	ModeFG   Mode = "fg"   // always full P+E cores
)

func ParseMode(s string) (Mode, error) {
	switch Mode(s) {
	case ModeAuto, ModeBG, ModeFG:
		return Mode(s), nil
	default:
		return "", fmt.Errorf("invalid qos mode %q (want auto, bg, or fg)", s)
	}
}

type PolicyConfig struct {
	Mode Mode
	// UserIdle below ActiveThreshold drops builds to E cores immediately.
	ActiveThreshold time.Duration
	// UserIdle at or above IdleThreshold promotes builds back to full cores.
	IdleThreshold time.Duration
}

func DefaultPolicyConfig() PolicyConfig {
	return PolicyConfig{
		Mode:            ModeAuto,
		ActiveThreshold: 2 * time.Second,
		IdleThreshold:   15 * time.Second,
	}
}

// Policy implements a hysteresis state machine for human-first QoS:
//   - fast drop: any fresh keyboard/mouse activity immediately moves builds to E cores
//   - slow release: builds only return to P+E cores after IdleThreshold of inactivity
//
// Between ActiveThreshold and IdleThreshold the previous state is held so short
// pauses between keystrokes do not thrash thread placement.
type Policy struct {
	cfg      PolicyConfig
	bg       bool
	hasPrev  bool
	prevIdle time.Duration
}

func NewPolicy(cfg PolicyConfig) *Policy {
	if cfg.Mode == "" {
		cfg.Mode = ModeAuto
	}
	if cfg.ActiveThreshold <= 0 {
		cfg.ActiveThreshold = 2 * time.Second
	}
	if cfg.IdleThreshold < cfg.ActiveThreshold {
		cfg.IdleThreshold = cfg.ActiveThreshold
	}
	// Start conservatively in BG for auto/bg so the very first build while the
	// user is typing never steals P cores before the first sysmon tick.
	initialBG := cfg.Mode != ModeFG
	return &Policy{cfg: cfg, bg: initialBG}
}

func (p *Policy) Mode() Mode { return p.cfg.Mode }
func (p *Policy) BG() bool   { return p.bg }

// SetMode overrides the operating mode and reports whether the effective BG
// state changed.
func (p *Policy) SetMode(m Mode, lastIdle time.Duration) (bg bool, changed bool, reason string) {
	prev := p.bg
	p.cfg.Mode = m
	switch m {
	case ModeBG:
		p.bg = true
	case ModeFG:
		p.bg = false
	case ModeAuto:
		if p.hasPrev {
			p.bg = lastIdle < p.cfg.IdleThreshold
		}
	}
	if p.bg != prev {
		return p.bg, true, fmt.Sprintf("mode=%s", m)
	}
	return p.bg, false, ""
}

// Eval feeds the latest UserIdle reading and returns the effective BG state
// and whether it changed.
func (p *Policy) Eval(userIdle time.Duration) (bg bool, changed bool, reason string) {
	idleReset := p.hasPrev && userIdle < p.prevIdle
	p.prevIdle = userIdle
	p.hasPrev = true

	if p.cfg.Mode != ModeAuto {
		want := p.cfg.Mode == ModeBG
		changed = want != p.bg
		p.bg = want
		if changed {
			return p.bg, true, fmt.Sprintf("mode=%s", p.cfg.Mode)
		}
		return p.bg, false, ""
	}

	prev := p.bg
	switch {
	case userIdle < p.cfg.ActiveThreshold || idleReset:
		p.bg = true
		if !prev {
			return true, true, fmt.Sprintf("user active (idle=%.1fs)", userIdle.Seconds())
		}
	case userIdle >= p.cfg.IdleThreshold:
		p.bg = false
		if prev {
			return false, true, fmt.Sprintf("user idle (idle=%.1fs >= %.0fs)", userIdle.Seconds(), p.cfg.IdleThreshold.Seconds())
		}
	}
	return p.bg, false, ""
}
