// Package shim manages Baton's PATH shim directory and resolves real
// underlying binaries without recursive self-invocation.
package shim

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// DefaultTools are the build/test tools Baton knows how to govern.
// Install only creates shims for tools that actually exist on PATH, so
// `command -v <tool>` probes never see false positives.
var DefaultTools = []string{
	"make", "gmake", "ninja", "cargo",
	"go", "gradle", "mvn",
	"npm", "pnpm", "yarn",
	"jest", "vitest", "pytest",
	"xcodebuild",
}

// DefaultDir returns the per-user shim directory (~/.local/share/baton/shims).
func DefaultDir() string {
	if d := os.Getenv("BATON_SHIM_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), fmt.Sprintf("baton-shims-%d", os.Getuid()))
	}
	return filepath.Join(home, ".local", "share", "baton", "shims")
}

// ResolveReal finds the next executable named `tool` in pathEnv that is NOT
// inside shimDir and does NOT resolve to selfExec.
func ResolveReal(tool, shimDir, pathEnv, selfExec string) (string, error) {
	if strings.ContainsRune(tool, os.PathSeparator) {
		return tool, nil
	}
	var selfInfo os.FileInfo
	if selfExec != "" {
		if resolved, err := filepath.EvalSymlinks(selfExec); err == nil {
			selfExec = resolved
		}
		selfInfo, _ = os.Stat(selfExec)
	}
	cleanShim := ""
	if shimDir != "" {
		if resolved, err := filepath.EvalSymlinks(shimDir); err == nil {
			cleanShim = filepath.Clean(resolved)
		} else {
			cleanShim = filepath.Clean(shimDir)
		}
	}

	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			continue
		}
		resolvedDir := filepath.Clean(dir)
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			resolvedDir = filepath.Clean(r)
		}
		if cleanShim != "" && resolvedDir == cleanShim {
			continue
		}
		cand := filepath.Join(dir, tool)
		info, err := os.Stat(cand)
		if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			continue
		}
		if selfInfo != nil && os.SameFile(selfInfo, info) {
			continue
		}
		return cand, nil
	}
	return "", fmt.Errorf("executable %q not found in PATH (outside %s)", tool, shimDir)
}

type Entry struct {
	Tool   string
	Shim   string
	Target string // resolved real binary
}

// Install creates symlinks in shimDir pointing to selfExec for every tool in
// `tools` that exists in pathEnv. Returns the installed entries.
func Install(shimDir, selfExec, pathEnv string, tools []string) ([]Entry, error) {
	if shimDir == "" {
		return nil, errors.New("empty shim dir")
	}
	absSelf, err := filepath.Abs(selfExec)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(shimDir, 0o755); err != nil {
		return nil, err
	}
	if len(tools) == 0 {
		tools = DefaultTools
	}

	want := map[string]bool{}
	var installed []Entry
	for _, t := range tools {
		realPath, err := ResolveReal(t, shimDir, pathEnv, absSelf)
		if err != nil {
			continue
		}
		want[t] = true
		link := filepath.Join(shimDir, t)
		_ = os.Remove(link)
		if err := os.Symlink(absSelf, link); err != nil {
			return nil, fmt.Errorf("symlink %s: %w", link, err)
		}
		installed = append(installed, Entry{Tool: t, Shim: link, Target: realPath})
	}

	// Remove stale baton symlinks that are no longer requested or installed.
	if dirEntries, err := os.ReadDir(shimDir); err == nil {
		for _, de := range dirEntries {
			if want[de.Name()] {
				continue
			}
			p := filepath.Join(shimDir, de.Name())
			if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink != 0 {
				_ = os.Remove(p)
			}
		}
	}

	sort.Slice(installed, func(i, j int) bool { return installed[i].Tool < installed[j].Tool })
	return installed, nil
}

// List inspects existing symlinks in shimDir and resolves their real targets.
func List(shimDir, selfExec, pathEnv string) ([]Entry, error) {
	dirEntries, err := os.ReadDir(shimDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []Entry
	for _, de := range dirEntries {
		p := filepath.Join(shimDir, de.Name())
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			continue
		}
		target, err := ResolveReal(de.Name(), shimDir, pathEnv, selfExec)
		if err != nil {
			target = "(not found in PATH)"
		}
		out = append(out, Entry{Tool: de.Name(), Shim: p, Target: target})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Tool < out[j].Tool })
	return out, nil
}

// Uninstall removes all symlinks inside shimDir and deletes the directory if empty.
func Uninstall(shimDir string) error {
	dirEntries, err := os.ReadDir(shimDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, de := range dirEntries {
		p := filepath.Join(shimDir, de.Name())
		if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			_ = os.Remove(p)
		}
	}
	_ = os.Remove(shimDir) // succeeds only if empty
	return nil
}

// ShellSnippet prints an idempotent shell snippet for `eval "$(baton init <shell>)"`.
func ShellSnippet(shell, shimDir string) (string, error) {
	switch shell {
	case "zsh", "bash", "sh", "":
		return fmt.Sprintf("case \":$PATH:\" in *\":%s:\"*) ;; *) export PATH=%q ;; esac\n", shimDir, shimDir+":$PATH"), nil
	case "fish":
		return fmt.Sprintf("fish_add_path -p %q\n", shimDir), nil
	default:
		return "", fmt.Errorf("unsupported shell %q (want zsh, bash, or fish)", shell)
	}
}
