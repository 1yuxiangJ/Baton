// Package procwatch tracks process exits on macOS using kqueue (EVFILT_PROC /
// NOTE_EXIT) instead of polling kill(pid, 0).
package procwatch

import (
	"errors"
	"fmt"
	"sync"

	"golang.org/x/sys/unix"
)

const wakeIdent = 1

// Watcher invokes onExit(pid) as soon as a watched process terminates.
type Watcher struct {
	kq     int
	onExit func(pid int)

	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

func New(onExit func(pid int)) (*Watcher, error) {
	kq, err := unix.Kqueue()
	if err != nil {
		return nil, fmt.Errorf("kqueue: %w", err)
	}
	// Register a user event so Close() can wake kevent() without closing the
	// kq fd out from under it.
	ev := unix.Kevent_t{
		Ident:  wakeIdent,
		Filter: unix.EVFILT_USER,
		Flags:  unix.EV_ADD | unix.EV_CLEAR,
	}
	if _, err := unix.Kevent(kq, []unix.Kevent_t{ev}, nil, nil); err != nil {
		_ = unix.Close(kq)
		return nil, fmt.Errorf("register wake event: %w", err)
	}

	w := &Watcher{kq: kq, onExit: onExit}
	w.wg.Add(1)
	go w.loop()
	return w, nil
}

// Watch registers pid for exit notification. Returns unix.ESRCH if pid has
// already exited (in which case onExit is NOT called).
func (w *Watcher) Watch(pid int) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return errors.New("watcher closed")
	}
	ev := unix.Kevent_t{
		Ident:  uint64(pid),
		Filter: unix.EVFILT_PROC,
		Flags:  unix.EV_ADD | unix.EV_ONESHOT,
		Fflags: unix.NOTE_EXIT,
	}
	_, err := unix.Kevent(w.kq, []unix.Kevent_t{ev}, nil, nil)
	return err
}

func (w *Watcher) Close() error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	ev := unix.Kevent_t{
		Ident:  wakeIdent,
		Filter: unix.EVFILT_USER,
		Fflags: unix.NOTE_TRIGGER,
	}
	_, _ = unix.Kevent(w.kq, []unix.Kevent_t{ev}, nil, nil)
	w.mu.Unlock()

	w.wg.Wait()
	return unix.Close(w.kq)
}

func (w *Watcher) loop() {
	defer w.wg.Done()
	events := make([]unix.Kevent_t, 32)
	for {
		n, err := unix.Kevent(w.kq, nil, events, nil)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return
		}
		for i := 0; i < n; i++ {
			ev := events[i]
			if ev.Filter == unix.EVFILT_USER && ev.Ident == wakeIdent {
				return
			}
			if ev.Filter == unix.EVFILT_PROC && ev.Fflags&unix.NOTE_EXIT != 0 {
				if w.onExit != nil {
					w.onExit(int(ev.Ident))
				}
			}
		}
	}
}
