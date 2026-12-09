package jobserver

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func newServer(t *testing.T, n int) *Server {
	t.Helper()
	// Keep the path short: sockets/fifos in deep t.TempDir() paths are fine,
	// but short paths make debugging output readable.
	dir, err := os.MkdirTemp("", "bjs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	s, err := New(filepath.Join(dir, "fifo"), n)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// client simulates a jobserver client with its own fd, like make/cargo do.
type client struct{ f *os.File }

func openClient(t *testing.T, s *Server) *client {
	// O_NONBLOCK makes Go register the fd with kqueue so read deadlines work;
	// without it the read is a plain blocking syscall.
	f, err := os.OpenFile(s.Path(), os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return &client{f}
}

func (c *client) acquire(t *testing.T) byte {
	b := make([]byte, 1)
	c.f.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.f.Read(b); err != nil {
		t.Fatalf("acquire: %v", err)
	}
	return b[0]
}

func (c *client) tryAcquire(d time.Duration) bool {
	b := make([]byte, 1)
	c.f.SetReadDeadline(time.Now().Add(d))
	n, _ := c.f.Read(b)
	return n == 1
}

func (c *client) release(t *testing.T, tok byte) {
	if _, err := c.f.Write([]byte{tok}); err != nil {
		t.Fatal(err)
	}
}

func TestFillAndBorrow(t *testing.T) {
	s := newServer(t, 4)
	waitFor(t, "4 available", func() bool { return s.Stats().Available == 4 })

	c := openClient(t, s)
	a, b := c.acquire(t), c.acquire(t)
	st := s.Stats()
	if st.InUse != 2 || st.Available != 2 {
		t.Fatalf("after borrowing 2: %+v", st)
	}
	c.release(t, a)
	c.release(t, b)
	waitFor(t, "all returned", func() bool { return s.Stats().InUse == 0 })
}

func TestShrinkIsGradual(t *testing.T) {
	s := newServer(t, 4)
	waitFor(t, "filled", func() bool { return s.Stats().Available == 4 })

	c := openClient(t, s)
	held := []byte{c.acquire(t), c.acquire(t), c.acquire(t)} // 3 borrowed, 1 free

	s.Resize(1)
	// Server can only eat the single free token right now.
	waitFor(t, "ate free token", func() bool { st := s.Stats(); return st.Held == 1 && st.Available == 0 })
	if st := s.Stats(); st.Capacity != 3 {
		t.Fatalf("capacity should still be 3 while tokens are borrowed: %+v", st)
	}

	// Returning tokens lets the server finish shrinking.
	c.release(t, held[0])
	c.release(t, held[1])
	waitFor(t, "shrunk to 1", func() bool { st := s.Stats(); return st.Capacity == 1 && st.Held == 3 })
	// The one remaining borrowed token is the only one; nothing else to take.
	if c.tryAcquire(300 * time.Millisecond) {
		t.Fatal("pool should be empty while the last token is borrowed")
	}
	c.release(t, held[2])
	waitFor(t, "1 available", func() bool { return s.Stats().Available == 1 })
}

func TestGrowReusesHeldTokens(t *testing.T) {
	s := newServer(t, 3)
	waitFor(t, "filled", func() bool { return s.Stats().Available == 3 })
	s.Resize(0)
	waitFor(t, "drained", func() bool { st := s.Stats(); return st.Held == 3 && st.Available == 0 })
	s.Resize(5)
	waitFor(t, "grown", func() bool { st := s.Stats(); return st.Available == 5 })
	if st := s.Stats(); st.Minted != 5 || st.Held != 0 {
		t.Fatalf("expected 3 recycled + 2 minted: %+v", st)
	}
}

func TestReconcileHealsLeakedTokens(t *testing.T) {
	s := newServer(t, 4)
	waitFor(t, "filled", func() bool { return s.Stats().Available == 4 })

	// Simulate a client that borrows 3 tokens and gets SIGKILL'd without returning them.
	c := openClient(t, s)
	_ = c.acquire(t)
	_ = c.acquire(t)
	_ = c.acquire(t)
	if st := s.Stats(); st.Available != 1 || st.InUse != 3 {
		t.Fatalf("before reconcile: %+v", st)
	}

	// Reconcile heals all 3 leaked tokens and refills the FIFO back to 4.
	if got := s.Reconcile(); got != 3 {
		t.Fatalf("Reconcile() = %d, want 3", got)
	}
	waitFor(t, "healed to 4", func() bool {
		st := s.Stats()
		return st.Available == 4 && st.Capacity == 4 && st.InUse == 0 && st.Recovered == 3
	})
}

func TestReconcileUnblocksShrinkAfterLeak(t *testing.T) {
	s := newServer(t, 5)
	waitFor(t, "filled", func() bool { return s.Stats().Available == 5 })

	// Client borrows 4 tokens and crashes; server is simultaneously asked to shrink to 2.
	c := openClient(t, s)
	for i := 0; i < 4; i++ {
		_ = c.acquire(t)
	}
	s.Resize(2)

	// Reconcile drops the 4 vanished tokens; server should then mint 1 to reach target=2.
	if got := s.Reconcile(); got != 4 {
		t.Fatalf("Reconcile() = %d, want 4", got)
	}
	waitFor(t, "converged to 2", func() bool {
		st := s.Stats()
		return st.Available == 2 && st.Capacity == 2 && st.InUse == 0
	})
}
