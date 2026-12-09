package shim

import (
	"os"
	"path/filepath"
	"testing"
)

func makeExec(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestInstallResolveUninstall(t *testing.T) {
	tmp := t.TempDir()
	realBin := filepath.Join(tmp, "realbin")
	shimDir := filepath.Join(tmp, "shims")
	if err := os.MkdirAll(realBin, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeBaton := makeExec(t, tmp, "baton")
	realGo := makeExec(t, realBin, "go")
	realCargo := makeExec(t, realBin, "cargo")

	// PATH has shimDir FIRST, then realBin.
	pathEnv := shimDir + string(os.PathListSeparator) + realBin

	entries, err := Install(shimDir, fakeBaton, pathEnv, []string{"go", "cargo", "gradle"})
	if err != nil {
		t.Fatal(err)
	}
	// gradle does not exist in realBin, so only go and cargo should be shimmed.
	if len(entries) != 2 {
		t.Fatalf("installed=%+v, want 2 entries", entries)
	}
	if _, err := os.Lstat(filepath.Join(shimDir, "gradle")); !os.IsNotExist(err) {
		t.Fatal("gradle should not be shimmed when not installed")
	}

	// ResolveReal must skip shimDir and return the real binaries.
	gotGo, err := ResolveReal("go", shimDir, pathEnv, fakeBaton)
	if err != nil || gotGo != realGo {
		t.Fatalf("ResolveReal(go) = %q (%v), want %q", gotGo, err, realGo)
	}
	gotCargo, err := ResolveReal("cargo", shimDir, pathEnv, fakeBaton)
	if err != nil || gotCargo != realCargo {
		t.Fatalf("ResolveReal(cargo) = %q (%v), want %q", gotCargo, err, realCargo)
	}

	// Even if shimDir wasn't passed, SameFile check against fakeBaton prevents recursion.
	gotGo2, err := ResolveReal("go", "", pathEnv, fakeBaton)
	if err != nil || gotGo2 != realGo {
		t.Fatalf("ResolveReal without shimDir = %q (%v), want %q", gotGo2, err, realGo)
	}

	listed, err := List(shimDir, fakeBaton, pathEnv)
	if err != nil || len(listed) != 2 {
		t.Fatalf("List=%+v err=%v", listed, err)
	}

	if err := Uninstall(shimDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(shimDir); !os.IsNotExist(err) {
		t.Fatal("shimDir should be removed after Uninstall")
	}
}
