package controller

import (
	"testing"
	"time"

	"github.com/1yuxiangJ/Baton/internal/sysmon"
)

var (
	calm = Signals{Mem: sysmon.MemNormal}
	warn = Signals{Mem: sysmon.MemWarn}
	crit = Signals{Mem: sysmon.MemCritical}
	hot  = Signals{Mem: sysmon.MemNormal, Thermal: 2}
)

func cfg() Config {
	return Config{Min: 1, Max: 8, DecreaseCooldown: 5 * time.Second, IncreaseEvery: 3 * time.Second}
}

func TestStartsAtMax(t *testing.T) {
	c := New(cfg())
	if got, _ := c.Step(time.Unix(0, 0), calm); got != 8 {
		t.Fatalf("got %d", got)
	}
}

func TestWarnHalvesWithCooldown(t *testing.T) {
	c := New(cfg())
	t0 := time.Unix(100, 0)
	if got, _ := c.Step(t0, warn); got != 4 {
		t.Fatalf("first warn: %d", got)
	}
	// Still warn 1s later: cooldown prevents another halving.
	if got, _ := c.Step(t0.Add(time.Second), warn); got != 4 {
		t.Fatalf("within cooldown: %d", got)
	}
	if got, _ := c.Step(t0.Add(5*time.Second), warn); got != 2 {
		t.Fatalf("after cooldown: %d", got)
	}
	if got, _ := c.Step(t0.Add(10*time.Second), warn); got != 1 {
		t.Fatalf("again: %d", got)
	}
	if got, _ := c.Step(t0.Add(15*time.Second), warn); got != 1 {
		t.Fatalf("floor: %d", got)
	}
}

func TestCriticalDropsToMin(t *testing.T) {
	for _, s := range []Signals{crit, hot} {
		c := New(cfg())
		if got, why := c.Step(time.Unix(100, 0), s); got != 1 || why == "" {
			t.Fatalf("%+v: got %d %q", s, got, why)
		}
	}
}

func TestAdditiveRecovery(t *testing.T) {
	c := New(cfg())
	t0 := time.Unix(100, 0)
	c.Step(t0, crit) // -> 1
	var got int
	for i := 0; i <= 30; i++ { // 30s of calm, sampled every second
		got, _ = c.Step(t0.Add(time.Duration(i+1)*time.Second), calm)
	}
	// calm starts at t0+1s; +1 every 3s => at most 10 increments by t0+31s,
	// capped at Max.
	if got != 8 {
		t.Fatalf("expected recovery to max, got %d", got)
	}

	c = New(cfg())
	c.Step(t0, crit)
	got, _ = c.Step(t0.Add(1*time.Second), calm) // calm starts
	if got != 1 {
		t.Fatalf("no instant jump: %d", got)
	}
	got, _ = c.Step(t0.Add(4*time.Second), calm)
	if got != 2 {
		t.Fatalf("one step after 3s calm: %d", got)
	}
	// A blip of pressure resets the calm window.
	c.Step(t0.Add(5*time.Second), warn) // cooldown since crit at t0 elapsed => 2/2 = 1
	got, _ = c.Step(t0.Add(6*time.Second), calm)
	if got != 1 {
		t.Fatalf("calm window should restart after pressure: %d", got)
	}
}
