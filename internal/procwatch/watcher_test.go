package procwatch

import (
	"errors"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestWatchNormalExit(t *testing.T) {
	exited := make(chan int, 4)
	w, err := New(func(pid int) { exited <- pid })
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	cmd := exec.Command("/bin/sleep", "0.15")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	if err := w.Watch(pid); err != nil {
		t.Fatalf("Watch(%d): %v", pid, err)
	}
	go cmd.Wait()

	select {
	case got := <-exited:
		if got != pid {
			t.Fatalf("got pid %d, want %d", got, pid)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for NOTE_EXIT")
	}
}

func TestWatchKilledProcess(t *testing.T) {
	exited := make(chan int, 4)
	w, err := New(func(pid int) { exited <- pid })
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	cmd := exec.Command("/bin/sleep", "10")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	if err := w.Watch(pid); err != nil {
		t.Fatal(err)
	}

	t0 := time.Now()
	_ = cmd.Process.Kill()
	go cmd.Wait()

	select {
	case got := <-exited:
		if got != pid {
			t.Fatalf("got pid %d, want %d", got, pid)
		}
		if d := time.Since(t0); d > 500*time.Millisecond {
			t.Fatalf("NOTE_EXIT took too long: %v", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for killed process exit")
	}
}

func TestWatchAlreadyExitedReturnsESRCH(t *testing.T) {
	w, err := New(func(int) {})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	cmd := exec.Command("/usr/bin/true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	err = w.Watch(cmd.Process.Pid)
	if !errors.Is(err, unix.ESRCH) {
		t.Fatalf("expected ESRCH, got %v", err)
	}
}
