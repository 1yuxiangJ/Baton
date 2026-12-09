package qos

import (
	"testing"
	"time"
)

func TestAutoPolicyHysteresis(t *testing.T) {
	p := NewPolicy(PolicyConfig{
		Mode:            ModeAuto,
		ActiveThreshold: 2 * time.Second,
		IdleThreshold:   15 * time.Second,
	})
	if !p.BG() {
		t.Fatal("auto should start conservatively in BG")
	}

	// User is typing -> stays BG, no transition.
	if bg, changed, _ := p.Eval(500 * time.Millisecond); !bg || changed {
		t.Fatalf("typing: bg=%v changed=%v", bg, changed)
	}

	// Deadband (5s) -> still BG.
	if bg, changed, _ := p.Eval(5 * time.Second); !bg || changed {
		t.Fatalf("deadband: bg=%v changed=%v", bg, changed)
	}

	// Idle >= 15s -> promotes to FG.
	if bg, changed, why := p.Eval(15 * time.Second); bg || !changed || why == "" {
		t.Fatalf("idle promote: bg=%v changed=%v why=%q", bg, changed, why)
	}

	// Still idle at 20s -> stays FG.
	if bg, changed, _ := p.Eval(20 * time.Second); bg || changed {
		t.Fatalf("still idle: bg=%v changed=%v", bg, changed)
	}

	// User hits a key (idle drops below 2s) -> immediately back to BG.
	if bg, changed, why := p.Eval(300 * time.Millisecond); !bg || !changed || why == "" {
		t.Fatalf("active drop: bg=%v changed=%v why=%q", bg, changed, why)
	}
}

func TestAutoPolicyDetectsIdleResetInDeadband(t *testing.T) {
	p := NewPolicy(PolicyConfig{
		Mode:            ModeAuto,
		ActiveThreshold: 2 * time.Second,
		IdleThreshold:   15 * time.Second,
	})
	p.Eval(20 * time.Second) // now FG
	if p.BG() {
		t.Fatal("expected FG")
	}
	// Even if a sample lands at 4s (inside deadband), idle decreased from 20s -> 4s,
	// proving fresh input happened since the last tick.
	if bg, changed, _ := p.Eval(4 * time.Second); !bg || !changed {
		t.Fatalf("expected immediate drop on idle reset: bg=%v changed=%v", bg, changed)
	}
}

func TestManualOverridesIgnoreIdle(t *testing.T) {
	p := NewPolicy(DefaultPolicyConfig())

	// Pin to FG even when user is actively typing.
	if bg, changed, _ := p.SetMode(ModeFG, 0); bg || !changed {
		t.Fatalf("set fg: bg=%v changed=%v", bg, changed)
	}
	if bg, changed, _ := p.Eval(100 * time.Millisecond); bg || changed {
		t.Fatalf("pinned fg should stay fg: bg=%v changed=%v", bg, changed)
	}

	// Pin to BG even when user has been idle for an hour.
	if bg, changed, _ := p.SetMode(ModeBG, time.Hour); !bg || !changed {
		t.Fatalf("set bg: bg=%v changed=%v", bg, changed)
	}
	if bg, changed, _ := p.Eval(time.Hour); !bg || changed {
		t.Fatalf("pinned bg should stay bg: bg=%v changed=%v", bg, changed)
	}

	// Return to auto while still idle -> switches back to FG.
	if bg, changed, _ := p.SetMode(ModeAuto, time.Hour); bg || !changed {
		t.Fatalf("back to auto while idle: bg=%v changed=%v", bg, changed)
	}
}
