package service

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestRenderAndValidatePlist(t *testing.T) {
	t.Setenv("BATON_PLIST_DIR", t.TempDir())

	p, err := WritePlist(Config{
		Binary:  "/opt/homebrew/bin/baton",
		Args:    []string{"daemon", "--adaptive", "--qos", "auto", "--idle-after", "15s", "--quiet"},
		LogPath: "/Users/mac/Library/Logs/baton.log",
		PathEnv: "/opt/homebrew/bin:/usr/bin:/bin",
	})
	if err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{Label, "ProcessType", "Standard", "--adaptive", "RunAtLoad"} {
		if !strings.Contains(text, want) {
			t.Fatalf("plist missing %q:\n%s", want, text)
		}
	}

	// Validate XML syntax using macOS's native plutil if available.
	if plutil, err := exec.LookPath("plutil"); err == nil {
		if out, err := exec.Command(plutil, "-lint", p).CombinedOutput(); err != nil {
			t.Fatalf("plutil -lint failed: %v (%s)", err, string(out))
		}
	}
}
