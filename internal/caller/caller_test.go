package caller

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDetectAgentFromEnv(t *testing.T) {
	cases := []struct {
		env   []string
		agent string
		prio  int
	}{
		{[]string{"CLAUDECODE=1"}, "claude", PriorityNormal},
		{[]string{"CODEX_SANDBOX=seatbelt"}, "codex", PriorityNormal},
		{[]string{"CURSOR_AGENT=1"}, "cursor", PriorityNormal},
		{[]string{"ANTIGRAVITY_AGENT=1"}, "antigravity", PriorityNormal},
		{[]string{"BATON_AGENT=custom"}, "custom", PriorityNormal},
		{[]string{"CLAUDECODE=1", "BATON_PRIORITY=high"}, "claude", PriorityHigh},
		{[]string{"HOME=/Users/mac"}, "human", PriorityHigh},
		{[]string{"BATON_PRIORITY=normal"}, "human", PriorityNormal},
	}
	for _, tc := range cases {
		a, p := DetectAgent(0, tc.env)
		if a != tc.agent || p != tc.prio {
			t.Errorf("DetectAgent(%v) = (%q, %d), want (%q, %d)", tc.env, a, p, tc.agent, tc.prio)
		}
	}
}

func TestDetectWorkdirNormalAndWorktree(t *testing.T) {
	tmp := t.TempDir()

	// 1. Regular repo with nested subdir
	repo := filepath.Join(tmp, "myrepo")
	sub := filepath.Join(repo, "cmd", "app")
	os.MkdirAll(filepath.Join(repo, ".git"), 0o755)
	os.MkdirAll(sub, 0o755)
	os.WriteFile(filepath.Join(repo, ".git", "HEAD"), []byte("ref: refs/heads/feat/qos\n"), 0o644)

	if got := DetectWorkdir(sub); got != "myrepo@feat/qos" {
		t.Fatalf("normal repo subdir = %q, want myrepo@feat/qos", got)
	}

	// 2. Linked worktree (.git is a file pointing to main/.git/worktrees/wt-auth)
	wtGitDir := filepath.Join(repo, ".git", "worktrees", "wt-auth")
	os.MkdirAll(wtGitDir, 0o755)
	os.WriteFile(filepath.Join(wtGitDir, "HEAD"), []byte("ref: refs/heads/wt-auth\n"), 0o644)
	os.WriteFile(filepath.Join(wtGitDir, "commondir"), []byte("../..\n"), 0o644)

	wtRoot := filepath.Join(tmp, "wt-auth-dir")
	os.MkdirAll(wtRoot, 0o755)
	os.WriteFile(filepath.Join(wtRoot, ".git"), []byte("gitdir: "+wtGitDir+"\n"), 0o644)

	if got := DetectWorkdir(wtRoot); got != "myrepo@wt-auth" {
		t.Fatalf("worktree = %q, want myrepo@wt-auth", got)
	}

	// 3. Detached HEAD
	os.WriteFile(filepath.Join(repo, ".git", "HEAD"), []byte("abcdef1234567890\n"), 0o644)
	if got := DetectWorkdir(repo); got != "myrepo@abcdef1" {
		t.Fatalf("detached = %q, want myrepo@abcdef1", got)
	}

	// 4. Non-git directory
	plain := filepath.Join(tmp, "plain-dir")
	os.MkdirAll(plain, 0o755)
	if got := DetectWorkdir(plain); got != "plain-dir" {
		t.Fatalf("plain = %q, want plain-dir", got)
	}
}
