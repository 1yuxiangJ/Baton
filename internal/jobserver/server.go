// Package jobserver implements a machine-wide GNU make jobserver (fifo style)
// whose capacity can be changed at runtime.
//
// Protocol recap (GNU make 4.4+): clients find "--jobserver-auth=fifo:PATH" in
// MAKEFLAGS, read one byte per extra job slot and write the very same byte back
// when the job finishes. Every client also owns one implicit slot that is never
// represented in the pipe.
//
// Resizing trick: the server can only add tokens by writing to the pipe, and
// can only remove them by reading them back ("eating" them). If all tokens are
// currently borrowed, an eat blocks until a client returns one, so shrinking is
// gradual and never kills anything.
package jobserver

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const tokenByte = '+'

// fionread is _IOR('f', 127, int) from <sys/filio.h>; x/sys/unix does not
// export it for darwin.
const fionread = 0x4004667f

// Stats is a point-in-time view of the pool.
type Stats struct {
	Path      string `json:"path"`
	Target    int    `json:"target"`    // capacity we are converging to
	Capacity  int    `json:"capacity"`  // tokens currently in circulation (minted - held)
	Available int    `json:"available"` // tokens sitting in the fifo right now (FIONREAD)
	InUse     int    `json:"in_use"`    // tokens borrowed by clients
	Held      int    `json:"held"`      // tokens eaten by the server (out of circulation)
	Minted    int    `json:"minted"`
	Recovered int    `json:"recovered"` // leaked tokens reconciled after client crashes
}

type Server struct {
	path string
	// Two fds instead of one O_RDWR fd: on Darwin, FIONREAD on an O_RDWR fifo
	// fd always reports 0, while an O_RDONLY fd reports the real byte count.
	// Holding a writer also guarantees readers never see EOF.
	r *os.File // O_RDONLY|O_NONBLOCK: eat tokens, FIONREAD
	w *os.File // O_WRONLY: put tokens

	mu        sync.Mutex
	target    int
	minted    int
	recovered int
	held      []byte // tokens taken out of circulation, returned verbatim on grow

	wake        chan struct{}
	reconcileCh chan chan int
	done        chan struct{}
	wg          sync.WaitGroup
}

// New creates the fifo at path (replacing a stale one) and fills it with n tokens.
func New(path string, n int) (*Server, error) {
	if n < 0 {
		return nil, errors.New("negative capacity")
	}
	_ = os.Remove(path)
	if err := unix.Mkfifo(path, 0o600); err != nil {
		return nil, fmt.Errorf("mkfifo: %w", err)
	}
	// Open the read side first (non-blocking, so it does not wait for a
	// writer), then the write side (succeeds because a reader exists).
	// Go puts fifo fds into the kqueue poller, so read deadlines work.
	r, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open fifo (r): %w", err)
	}
	w, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		r.Close()
		return nil, fmt.Errorf("open fifo (w): %w", err)
	}
	s := &Server{
		path:        path,
		r:           r,
		w:           w,
		target:      n,
		wake:        make(chan struct{}, 1),
		reconcileCh: make(chan chan int, 1),
		done:        make(chan struct{}),
	}
	s.wg.Add(1)
	go s.loop()
	s.kick()
	return s, nil
}

func (s *Server) Path() string { return s.path }

// Auth returns the MAKEFLAGS fragment clients need.
func (s *Server) Auth() string { return "--jobserver-auth=fifo:" + s.path }

// Resize sets a new target capacity. Growing is immediate; shrinking takes
// effect as clients return tokens.
func (s *Server) Resize(n int) {
	if n < 0 {
		n = 0
	}
	s.mu.Lock()
	s.target = n
	s.mu.Unlock()
	s.kick()
}

func (s *Server) Target() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.target
}

func (s *Server) Stats() Stats {
	s.mu.Lock()
	st := Stats{
		Path:      s.path,
		Target:    s.target,
		Minted:    s.minted,
		Held:      len(s.held),
		Recovered: s.recovered,
	}
	s.mu.Unlock()
	st.Capacity = st.Minted - st.Held
	st.Available = s.available()
	st.InUse = st.Capacity - st.Available
	if st.InUse < 0 { // racy snapshot (write in flight); clamp for display
		st.InUse = 0
	}
	return st
}

// Reconcile checks FIONREAD against expected circulation and heals any leaked
// tokens (e.g. from a client killed via SIGKILL). The caller must ensure no
// jobserver clients are currently active. Returns the number of leaked tokens
// accounted for and healed.
func (s *Server) Reconcile() int {
	reply := make(chan int, 1)
	select {
	case s.reconcileCh <- reply:
		s.kick()
	case <-s.done:
		return 0
	}
	select {
	case n := <-reply:
		return n
	case <-s.done:
		return 0
	}
}

// Close stops the server and removes the fifo. Clients still holding tokens
// will get EPIPE/EOF on their next interaction; well-behaved clients (make,
// cargo, ninja) fall back to serial execution.
func (s *Server) Close() error {
	close(s.done)
	_ = s.r.SetReadDeadline(time.Now())
	s.wg.Wait()
	err := errors.Join(s.r.Close(), s.w.Close())
	_ = os.Remove(s.path)
	return err
}

func (s *Server) kick() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Server) available() int {
	rc, err := s.r.SyscallConn()
	if err != nil {
		return -1
	}
	n := -1
	_ = rc.Control(func(fd uintptr) {
		v, err := unix.IoctlGetInt(int(fd), fionread)
		if err == nil {
			n = v
		}
	})
	return n
}

func (s *Server) doReconcile() int {
	avail := s.available()
	if avail < 0 {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	expected := s.minted - len(s.held)
	if avail >= expected {
		return 0
	}
	leaked := expected - avail
	// Drop the vanished tokens from minted; loop() will immediately converge
	// circulation (avail) back to target on the next iteration.
	s.minted -= leaked
	s.recovered += leaked
	return leaked
}

// loop converges circulation (minted - held) towards target.
func (s *Server) loop() {
	defer s.wg.Done()
	buf := make([]byte, 1)
	for {
		select {
		case <-s.done:
			return
		case reply := <-s.reconcileCh:
			reply <- s.doReconcile()
		default:
		}

		s.mu.Lock()
		capacity := s.minted - len(s.held)
		target := s.target
		s.mu.Unlock()

		switch {
		case capacity < target:
			s.mu.Lock()
			tok := byte(tokenByte)
			if n := len(s.held); n > 0 {
				tok = s.held[n-1]
				s.held = s.held[:n-1]
			} else {
				s.minted++
			}
			s.mu.Unlock()
			if _, err := s.w.Write([]byte{tok}); err != nil {
				return
			}

		case capacity > target:
			// Eat one token. Use a short deadline so a new target, reconcile,
			// or Close is noticed even while every token is borrowed or leaked.
			_ = s.r.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			n, err := s.r.Read(buf)
			if n == 1 {
				s.mu.Lock()
				s.held = append(s.held, buf[0])
				s.mu.Unlock()
			}
			if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) && !errors.Is(err, syscall.EAGAIN) {
				return
			}

		default:
			select {
			case <-s.done:
				return
			case reply := <-s.reconcileCh:
				reply <- s.doReconcile()
			case <-s.wake:
			}
		}
	}
}
