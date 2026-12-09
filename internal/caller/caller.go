// Package caller identifies who invoked a build (coding agent vs human
// terminal) and which Git repo/branch/worktree it belongs to, using zero
// subprocess forks.
package caller

import (
	"os"
	"path/filepath"
	"strings"
)

const (
	PriorityNormal = 0 // background / coding agent builds
	PriorityHigh   = 1 // interactive human terminal builds
)

type Info struct {
	Agent    string // "claude", "codex", "cursor", "antigravity", "aider", "human", ...
	Priority int
	Workdir  string // e.g. "Baton@main" or directory basename
}

// Detect inspects pid, environment, and cwd to label the caller.
func Detect(pid int, env []string, cwd string) Info {
	agent, prio := DetectAgent(pid, env)
	return Info{
		Agent:    agent,
		Priority: prio,
		Workdir:  DetectWorkdir(cwd),
	}
}

// DetectAgent identifies the invoking coding agent from environment variables
// first, then ancestor process names. Unmatched callers default to "human"
// with PriorityHigh so interactive builds jump ahead of queued agent builds.
func DetectAgent(pid int, env []string) (agent string, priority int) {
	envMap := parseEnv(env)

	if v := strings.TrimSpace(envMap["BATON_AGENT"]); v != "" {
		agent = v
	}
	if agent == "" {
		agent = agentFromEnv(envMap)
	}
	if agent == "" && pid > 0 {
		agent = agentFromAncestors(pid)
	}

	if agent == "" || agent == "human" {
		agent = "human"
		priority = PriorityHigh
	} else {
		priority = PriorityNormal
	}

	switch strings.ToLower(strings.TrimSpace(envMap["BATON_PRIORITY"])) {
	case "high", "1":
		priority = PriorityHigh
	case "normal", "low", "0":
		priority = PriorityNormal
	}
	return agent, priority
}

// agentFromEnv checks known coding agent env vars in deterministic order
// (more specific CLI agents first, outer IDE hosts last).
func agentFromEnv(env map[string]string) string {
	has := func(k string) bool { return env[k] != "" }
	hasPrefix := func(p string) bool {
		for k, v := range env {
			if v != "" && strings.HasPrefix(k, p) {
				return true
			}
		}
		return false
	}
	switch {
	case has("CLAUDECODE") || hasPrefix("CLAUDE_CODE_"):
		return "claude"
	case has("CODEX_CI") || has("CODEX_SANDBOX") || hasPrefix("CODEX_THREAD") || hasPrefix("CODEX_SESSION"):
		return "codex"
	case hasPrefix("AIDER_"):
		return "aider"
	case has("OPENCODE") || hasPrefix("OPENCODE_"):
		return "opencode"
	case has("GEMINI_CLI") || hasPrefix("GEMINI_CLI_"):
		return "gemini"
	case has("CURSOR_AGENT") || has("CURSOR_TRACE_ID"):
		return "cursor"
	case has("WINDSURF_AGENT"):
		return "windsurf"
	case hasPrefix("ANTIGRAVITY_"):
		return "antigravity"
	}
	return ""
}

func matchProcessName(comm string) string {
	name := strings.ToLower(strings.TrimSpace(comm))
	switch {
	case name == "claude" || strings.HasPrefix(name, "claude-code"):
		return "claude"
	case name == "codex" || strings.HasPrefix(name, "codex-"):
		return "codex"
	case name == "aider":
		return "aider"
	case name == "cursor-agent":
		return "cursor"
	case name == "opencode":
		return "opencode"
	case name == "gemini":
		return "gemini"
	case name == "goose":
		return "goose"
	}
	return ""
}

// DetectWorkdir returns "repo@branch" when cwd is inside a Git repository or
// linked worktree (by reading .git files directly, no `git` subprocess),
// falling back to filepath.Base(cwd).
func DetectWorkdir(cwd string) string {
	if cwd == "" {
		return ""
	}
	dir := filepath.Clean(cwd)
	for {
		gitPath := filepath.Join(dir, ".git")
		fi, err := os.Stat(gitPath)
		if err == nil {
			repo := filepath.Base(dir)
			gitDir := gitPath
			if !fi.IsDir() {
				// Linked Git worktree: .git is a file containing "gitdir: <path>".
				if resolved, commonRepo := parseWorktreeGitFile(dir, gitPath); resolved != "" {
					gitDir = resolved
					if commonRepo != "" {
						repo = commonRepo
					}
				}
			}
			if branch := readHeadBranch(gitDir); branch != "" {
				return repo + "@" + branch
			}
			return repo
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return filepath.Base(cwd)
}

func parseWorktreeGitFile(worktreeRoot, gitFile string) (gitDir, repo string) {
	b, err := os.ReadFile(gitFile)
	if err != nil {
		return "", ""
	}
	line := strings.TrimSpace(string(b))
	if !strings.HasPrefix(line, "gitdir:") {
		return "", ""
	}
	p := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if !filepath.IsAbs(p) {
		p = filepath.Join(worktreeRoot, p)
	}
	gitDir = filepath.Clean(p)

	// Derive the main repository name via commondir (typically "../..").
	if cb, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		c := strings.TrimSpace(string(cb))
		if !filepath.IsAbs(c) {
			c = filepath.Join(gitDir, c)
		}
		c = filepath.Clean(c)
		if filepath.Base(c) == ".git" {
			repo = filepath.Base(filepath.Dir(c))
		}
	}
	return gitDir, repo
}

func readHeadBranch(gitDir string) string {
	b, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return ""
	}
	head := strings.TrimSpace(string(b))
	if strings.HasPrefix(head, "ref:") {
		ref := strings.TrimSpace(strings.TrimPrefix(head, "ref:"))
		ref = strings.TrimPrefix(ref, "refs/heads/")
		ref = strings.TrimPrefix(ref, "refs/tags/")
		return ref
	}
	if len(head) >= 7 {
		return head[:7]
	}
	return head
}

func parseEnv(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, e := range env {
		if k, v, ok := strings.Cut(e, "="); ok {
			m[k] = v
		}
	}
	return m
}
