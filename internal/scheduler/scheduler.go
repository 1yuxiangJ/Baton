// Package scheduler coordinates a single machine-wide concurrency budget across
// both jobserver-capable builds (make, ninja, cargo) and capped builds (go,
// gradle, mvn, jest, pytest, npm/pnpm).
//
// Accounting rule:
//   - Every active build reserves `Reserved >= 1` slots from `budget`.
//   - A jobserver build reserves 1 slot (its implicit GNU make slot); remaining
//     unreserved headroom `max(0, budget - used)` is placed in the FIFO pool.
//   - A capped build reserves `min(avail, perCappedLimit)` slots and runs with
//     that exact worker cap injected.
//   - When `used >= budget`, new builds wait in a strict FIFO queue until a
//     running build exits (or budget grows).
package scheduler

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/1yuxiangJ/Baton/internal/adapter"
)

type AcquireRequest struct {
	PID      int
	Cmd      string
	Workdir  string // e.g. "Baton@wt-auth"
	Agent    string // e.g. "claude", "codex", "human"
	Priority int    // higher runs first in queue (FIFO within same priority)
	Mode     adapter.Mode
	MaxJobs  int // 0 = default fair share, 1 = serial
	ForceFG  bool
}

type Active struct {
	PID       int
	Cmd       string
	Workdir   string
	Agent     string
	Priority  int
	Mode      adapter.Mode
	Reserved  int
	ForceFG   bool
	BG        bool
	StartedAt time.Time
}

type QueuedInfo struct {
	PID        int
	Cmd        string
	Workdir    string
	Agent      string
	Priority   int
	Pos        int
	EnqueuedAt time.Time
}

type QueueStatus struct {
	Pos     int
	Ahead   string // summary of who is currently holding slots
	Active  int
	Queued  int
	Waiting time.Duration
}

type Grant struct {
	Reserved int
}

type waiter struct {
	req        AcquireRequest
	ch         chan Grant
	notify     chan QueueStatus
	enqueuedAt time.Time
}

type Scheduler struct {
	mu                sync.Mutex
	budget            int
	used              int
	active            map[int]*Active
	queue             []*waiter
	lastJobserverExit time.Time
	onPoolChange      func(poolTokens int)
}

func New(budget int, onPoolChange func(poolTokens int)) *Scheduler {
	if budget < 1 {
		budget = 1
	}
	return &Scheduler{
		budget:       budget,
		active:       map[int]*Active{},
		onPoolChange: onPoolChange,
	}
}

func (s *Scheduler) Budget() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.budget
}

// PoolBudget returns how many extra tokens belong in the FIFO jobserver pool.
func (s *Scheduler) PoolBudget() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.poolBudgetLocked()
}

func (s *Scheduler) poolBudgetLocked() int {
	return max(0, s.budget-s.used)
}

// ActiveJobservers returns how many jobserver-mode clients are currently running
// and when the most recent jobserver client exited.
func (s *Scheduler) ActiveJobservers() (int, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.active {
		if c.Mode == adapter.ModeJobserver {
			n++
		}
	}
	return n, s.lastJobserverExit
}

// SetBudget updates the total concurrency budget, waking queued builds if
// headroom opened up and notifying the FIFO pool of its new target.
func (s *Scheduler) SetBudget(n int) {
	if n < 1 {
		n = 1
	}
	s.mu.Lock()
	s.budget = n
	s.drainLocked()
	pool := s.poolBudgetLocked()
	s.mu.Unlock()
	s.notifyPool(pool)
}

// Acquire reserves slots for req, blocking in FIFO order until capacity is
// available or ctx is canceled. If the build must wait, onQueued is called
// immediately and again whenever its position changes or every 5s.
func (s *Scheduler) Acquire(ctx context.Context, req AcquireRequest, onQueued func(QueueStatus)) (Grant, error) {
	s.mu.Lock()
	if len(s.queue) == 0 && (s.used < s.budget || s.used == 0) {
		g := s.admitLocked(req)
		pool := s.poolBudgetLocked()
		s.mu.Unlock()
		s.notifyPool(pool)
		return g, nil
	}

	w := &waiter{
		req:        req,
		ch:         make(chan Grant, 1),
		notify:     make(chan QueueStatus, 1),
		enqueuedAt: time.Now(),
	}
	// Insert after the last queued waiter with priority >= req.Priority
	// (priority queue with strict FIFO inside each priority class).
	idx := len(s.queue)
	for i, q := range s.queue {
		if req.Priority > q.req.Priority {
			idx = i
			break
		}
	}
	s.queue = append(s.queue, nil)
	copy(s.queue[idx+1:], s.queue[idx:])
	s.queue[idx] = w
	initial := s.queueStatusLocked(idx+1, w.enqueuedAt)
	if idx < len(s.queue)-1 {
		// Notify only waiters strictly behind w (w already gets `initial`).
		s.notifyWaitersFromLocked(idx + 1)
	}
	s.mu.Unlock()

	if onQueued != nil {
		onQueued(initial)
	}

	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case g := <-w.ch:
			return g, nil
		case st := <-w.notify:
			if onQueued != nil {
				onQueued(st)
			}
		case <-tick.C:
			s.mu.Lock()
			pos := s.indexOfLocked(w)
			var st QueueStatus
			if pos > 0 {
				st = s.queueStatusLocked(pos, w.enqueuedAt)
			}
			s.mu.Unlock()
			if pos > 0 && onQueued != nil {
				onQueued(st)
			}
		case <-ctx.Done():
			s.cancelWaiter(w)
			return Grant{}, ctx.Err()
		}
	}
}

// Release frees the slots held by pid (idempotent) and wakes queued builds.
func (s *Scheduler) Release(pid int) (Active, bool) {
	s.mu.Lock()
	c, ok := s.active[pid]
	if !ok {
		s.mu.Unlock()
		return Active{}, false
	}
	copyC := *c
	s.releaseLocked(pid)
	pool := s.poolBudgetLocked()
	s.mu.Unlock()
	s.notifyPool(pool)
	return copyC, true
}

// SetActiveBG updates the recorded BG flag for pid (or all non-ForceFG active
// clients if pid == 0) and returns the root PIDs to apply QoS to.
func (s *Scheduler) SetBG(pid int, bg bool) []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if pid != 0 {
		if c, ok := s.active[pid]; ok && !c.ForceFG {
			c.BG = bg
			return []int{pid}
		}
		return nil
	}
	var pids []int
	for p, c := range s.active {
		if c.ForceFG {
			continue
		}
		c.BG = bg
		pids = append(pids, p)
	}
	return pids
}

type Snapshot struct {
	Budget int
	Used   int
	Active []Active
	Queued []QueuedInfo
}

func (s *Scheduler) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := Snapshot{
		Budget: s.budget,
		Used:   s.used,
		Active: make([]Active, 0, len(s.active)),
		Queued: make([]QueuedInfo, 0, len(s.queue)),
	}
	for _, c := range s.active {
		snap.Active = append(snap.Active, *c)
	}
	sort.Slice(snap.Active, func(i, j int) bool {
		return snap.Active[i].StartedAt.Before(snap.Active[j].StartedAt)
	})
	for i, w := range s.queue {
		snap.Queued = append(snap.Queued, QueuedInfo{
			PID:        w.req.PID,
			Cmd:        w.req.Cmd,
			Workdir:    w.req.Workdir,
			Agent:      w.req.Agent,
			Priority:   w.req.Priority,
			Pos:        i + 1,
			EnqueuedAt: w.enqueuedAt,
		})
	}
	return snap
}

func (s *Scheduler) admitLocked(req AcquireRequest) Grant {
	reserved := s.allocateLocked(req)
	s.used += reserved
	s.active[req.PID] = &Active{
		PID:       req.PID,
		Cmd:       req.Cmd,
		Workdir:   req.Workdir,
		Agent:     req.Agent,
		Priority:  req.Priority,
		Mode:      req.Mode,
		Reserved:  reserved,
		ForceFG:   req.ForceFG,
		StartedAt: time.Now(),
	}
	return Grant{Reserved: reserved}
}

func (s *Scheduler) allocateLocked(req AcquireRequest) int {
	if req.Mode == adapter.ModeJobserver || req.MaxJobs == 1 {
		return 1
	}
	avail := max(1, s.budget-s.used)
	// Fair share: let one capped build use up to half the budget (rounded up
	// for odd budgets >= 3) so a second parallel agent can start immediately.
	fair := max(1, s.budget/2)
	if s.budget >= 3 && s.budget%2 == 1 {
		fair = (s.budget + 1) / 2
	}
	if req.MaxJobs > 0 && req.MaxJobs < fair {
		fair = req.MaxJobs
	}
	return min(avail, fair)
}

func (s *Scheduler) releaseLocked(pid int) {
	c, ok := s.active[pid]
	if !ok {
		return
	}
	s.used -= c.Reserved
	if s.used < 0 {
		s.used = 0
	}
	if c.Mode == adapter.ModeJobserver {
		s.lastJobserverExit = time.Now()
	}
	delete(s.active, pid)
	s.drainLocked()
}

func (s *Scheduler) drainLocked() {
	admitted := false
	for len(s.queue) > 0 && (s.used < s.budget || s.used == 0) {
		w := s.queue[0]
		s.queue = s.queue[1:]
		g := s.admitLocked(w.req)
		w.ch <- g
		admitted = true
	}
	if admitted {
		s.notifyWaitersLocked()
	}
}

func (s *Scheduler) cancelWaiter(w *waiter) {
	s.mu.Lock()
	removed := false
	for i, q := range s.queue {
		if q == w {
			s.queue = append(s.queue[:i], s.queue[i+1:]...)
			removed = true
			break
		}
	}
	if removed {
		s.notifyWaitersLocked()
		s.mu.Unlock()
		return
	}
	// If w was already popped and granted concurrently with ctx cancellation,
	// release its slot so nothing leaks.
	select {
	case <-w.ch:
		s.releaseLocked(w.req.PID)
		pool := s.poolBudgetLocked()
		s.mu.Unlock()
		s.notifyPool(pool)
	default:
		s.mu.Unlock()
	}
}

func (s *Scheduler) notifyWaitersLocked() {
	s.notifyWaitersFromLocked(0)
}

func (s *Scheduler) notifyWaitersFromLocked(start int) {
	for i := start; i < len(s.queue); i++ {
		w := s.queue[i]
		st := s.queueStatusLocked(i+1, w.enqueuedAt)
		select {
		case w.notify <- st:
		default:
			// Replace stale pending status with fresh one.
			select {
			case <-w.notify:
			default:
			}
			select {
			case w.notify <- st:
			default:
			}
		}
	}
}

func (s *Scheduler) indexOfLocked(w *waiter) int {
	for i, q := range s.queue {
		if q == w {
			return i + 1
		}
	}
	return 0
}

func (s *Scheduler) queueStatusLocked(pos int, enqueuedAt time.Time) QueueStatus {
	return QueueStatus{
		Pos:     pos,
		Ahead:   s.aheadSummaryLocked(),
		Active:  len(s.active),
		Queued:  len(s.queue),
		Waiting: time.Since(enqueuedAt),
	}
}

func (s *Scheduler) aheadSummaryLocked() string {
	var oldest *Active
	for _, c := range s.active {
		if oldest == nil || c.StartedAt.Before(oldest.StartedAt) {
			oldest = c
		}
	}
	if oldest == nil {
		return ""
	}
	label := oldest.Cmd
	if oldest.Agent != "" {
		label = fmt.Sprintf("[%s] %s", oldest.Agent, label)
	}
	if oldest.Workdir != "" {
		label = fmt.Sprintf("%s (%s)", label, oldest.Workdir)
	}
	if len(s.active) > 1 {
		return fmt.Sprintf("%s +%d more", label, len(s.active)-1)
	}
	return label
}

func (s *Scheduler) notifyPool(pool int) {
	if s.onPoolChange != nil {
		s.onPoolChange(pool)
	}
}
