package scheduler

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/1yuxiangJ/Baton/internal/adapter"
)

func TestCappedFairShareAndFIFOQueue(t *testing.T) {
	var lastPool atomic.Int32
	s := New(8, func(n int) { lastPool.Store(int32(n)) })

	// 1st go test: budget=8, fair=4 -> reserved 4, pool=4
	g1, err := s.Acquire(context.Background(), AcquireRequest{PID: 101, Cmd: "go test ./a", Workdir: "wt-a", Mode: adapter.ModeCapped}, nil)
	if err != nil || g1.Reserved != 4 {
		t.Fatalf("g1=%+v err=%v", g1, err)
	}
	if got := lastPool.Load(); got != 4 {
		t.Fatalf("pool after 1st=%d want 4", got)
	}

	// 2nd go test: avail=4, fair=4 -> reserved 4, pool=0
	g2, err := s.Acquire(context.Background(), AcquireRequest{PID: 102, Cmd: "go test ./b", Workdir: "wt-b", Mode: adapter.ModeCapped}, nil)
	if err != nil || g2.Reserved != 4 {
		t.Fatalf("g2=%+v err=%v", g2, err)
	}
	if got := lastPool.Load(); got != 0 {
		t.Fatalf("pool after 2nd=%d want 0", got)
	}

	// 3rd and 4th must queue in strict FIFO order.
	q3 := make(chan QueueStatus, 4)
	done3 := make(chan Grant, 1)
	go func() {
		g, err := s.Acquire(context.Background(), AcquireRequest{PID: 103, Cmd: "go test ./c", Mode: adapter.ModeCapped}, func(st QueueStatus) { q3 <- st })
		if err != nil {
			t.Errorf("3rd err=%v", err)
		}
		done3 <- g
	}()
	st3 := <-q3
	if st3.Pos != 1 || st3.Active != 2 {
		t.Fatalf("3rd initial status=%+v", st3)
	}

	q4 := make(chan QueueStatus, 4)
	done4 := make(chan Grant, 1)
	go func() {
		g, err := s.Acquire(context.Background(), AcquireRequest{PID: 104, Cmd: "go test ./d", Mode: adapter.ModeCapped}, func(st QueueStatus) { q4 <- st })
		if err != nil {
			t.Errorf("4th err=%v", err)
		}
		done4 <- g
	}()
	st4 := <-q4
	if st4.Pos != 2 {
		t.Fatalf("4th initial status=%+v", st4)
	}

	// Release 101 -> 103 wakes immediately, 104 advances to pos 1.
	s.Release(101)
	select {
	case g := <-done3:
		if g.Reserved != 4 {
			t.Fatalf("3rd grant=%+v want 4", g)
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for 3rd")
	}
	select {
	case st := <-q4:
		if st.Pos != 1 {
			t.Fatalf("4th updated pos=%d want 1", st.Pos)
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for 4th pos update")
	}

	// Release 102 -> 104 wakes.
	s.Release(102)
	select {
	case g := <-done4:
		if g.Reserved != 4 {
			t.Fatalf("4th grant=%+v want 4", g)
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for 4th")
	}
}

func TestCancelWhileQueuedDoesNotLeak(t *testing.T) {
	s := New(2, nil)
	s.Acquire(context.Background(), AcquireRequest{PID: 1, Cmd: "make", Mode: adapter.ModeJobserver}, nil)
	s.Acquire(context.Background(), AcquireRequest{PID: 2, Cmd: "cargo", Mode: adapter.ModeJobserver}, nil)

	ctx, cancel := context.WithCancel(context.Background())
	queued := make(chan struct{}, 1)
	errCh := make(chan error, 1)
	go func() {
		_, err := s.Acquire(ctx, AcquireRequest{PID: 3, Cmd: "ninja", Mode: adapter.ModeJobserver}, func(QueueStatus) {
			select {
			case queued <- struct{}{}:
			default:
			}
		})
		errCh <- err
	}()
	<-queued
	cancel()
	if err := <-errCh; err != context.Canceled {
		t.Fatalf("got %v, want context.Canceled", err)
	}
	snap := s.Snapshot()
	if len(snap.Queued) != 0 || snap.Used != 2 {
		t.Fatalf("after cancel: %+v", snap)
	}
}

func TestMixedJobserverAndCappedPoolAccounting(t *testing.T) {
	var pool int
	s := New(8, func(n int) { pool = n })

	s.Acquire(context.Background(), AcquireRequest{PID: 1, Cmd: "make", Mode: adapter.ModeJobserver}, nil)
	if pool != 7 {
		t.Fatalf("1 jobserver: pool=%d want 7", pool)
	}
	s.Acquire(context.Background(), AcquireRequest{PID: 2, Cmd: "cargo", Mode: adapter.ModeJobserver}, nil)
	if pool != 6 {
		t.Fatalf("2 jobservers: pool=%d want 6", pool)
	}
	g, _ := s.Acquire(context.Background(), AcquireRequest{PID: 3, Cmd: "go test", Mode: adapter.ModeCapped}, nil)
	if g.Reserved != 4 || pool != 2 {
		t.Fatalf("after go test: reserved=%d pool=%d want 4, 2", g.Reserved, pool)
	}
	s.Release(3)
	if pool != 6 {
		t.Fatalf("after go test exits: pool=%d want 6", pool)
	}
	// Pressure cuts budget to 3 -> pool shrinks to 1 (3 - 2 active jobservers).
	s.SetBudget(3)
	if pool != 1 {
		t.Fatalf("after SetBudget(3): pool=%d want 1", pool)
	}
}
