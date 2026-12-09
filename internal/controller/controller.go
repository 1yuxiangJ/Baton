// Package controller turns system signals into a jobserver capacity using
// AIMD (additive increase, multiplicative decrease), the same idea as TCP
// congestion control or Netflix's concurrency-limits library.
package controller

import (
	"time"

	"github.com/1yuxiangJ/Baton/internal/sysmon"
)

type Config struct {
	Min, Max int
	// Minimum time between two multiplicative decreases, so one pressure
	// episode does not collapse the pool to Min before it can react.
	DecreaseCooldown time.Duration
	// How long the system must be calm before each +1.
	IncreaseEvery time.Duration
}

func DefaultConfig(ncpu int) Config {
	return Config{Min: 1, Max: ncpu, DecreaseCooldown: 5 * time.Second, IncreaseEvery: 3 * time.Second}
}

type Signals struct {
	Mem     sysmon.MemPressure
	Thermal sysmon.Thermal
}

type Controller struct {
	cfg          Config
	target       int
	lastDecrease time.Time
	lastIncrease time.Time
	calmSince    time.Time
}

func New(cfg Config) *Controller {
	if cfg.Min < 0 {
		cfg.Min = 0
	}
	if cfg.Max < cfg.Min {
		cfg.Max = cfg.Min
	}
	return &Controller{cfg: cfg, target: cfg.Max}
}

func (c *Controller) Target() int { return c.target }

// Step feeds one observation and returns the new target and why it changed
// ("" when unchanged).
func (c *Controller) Step(now time.Time, s Signals) (int, string) {
	switch {
	case s.Mem >= sysmon.MemCritical || s.Thermal >= 2:
		c.calmSince = time.Time{}
		if c.target != c.cfg.Min {
			c.target = c.cfg.Min
			c.lastDecrease = now
			return c.target, "critical: mem=" + s.Mem.String() + " thermal=" + s.Thermal.String()
		}
		return c.target, ""

	case s.Mem >= sysmon.MemWarn || s.Thermal >= 1:
		c.calmSince = time.Time{}
		if now.Sub(c.lastDecrease) >= c.cfg.DecreaseCooldown && c.target > c.cfg.Min {
			c.target = max(c.cfg.Min, c.target/2)
			c.lastDecrease = now
			return c.target, "pressure: mem=" + s.Mem.String() + " thermal=" + s.Thermal.String()
		}
		return c.target, ""

	default:
		if c.calmSince.IsZero() {
			c.calmSince = now
		}
		if c.target < c.cfg.Max &&
			now.Sub(c.calmSince) >= c.cfg.IncreaseEvery &&
			now.Sub(c.lastIncrease) >= c.cfg.IncreaseEvery {
			c.target++
			c.lastIncrease = now
			return c.target, "calm"
		}
		return c.target, ""
	}
}
