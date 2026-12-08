package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorktreePlan(t *testing.T) {
	path, branch := worktreePlan("/home/u/.frens", "1207-1539-abc", "parser")
	wantPath := filepath.Join("/home/u/.frens", "worktrees", "1207-1539-abc-parser")
	if path != wantPath {
		t.Errorf("path = %q, want %q", path, wantPath)
	}
	if branch != "frens/parser" {
		t.Errorf("branch = %q, want frens/parser", branch)
	}
}

// TestWorktreeLifecycle proves the whole point of "cleanup is mandatory": after
// removeWorktree, the directory is gone, git no longer registers the worktree,
// and the branch is deleted. It runs against a real throwaway git repo.
func TestWorktreeLifecycle(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	root := t.TempDir()
	gitEnv := append(os.Environ(),
		"HOME="+root,
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
	)
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", root}, args...)...)
		c.Env = gitEnv
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
	}
	git("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(root, "f.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "init")

	wt := filepath.Join(t.TempDir(), "wt-parser")
	const branch = "frens/parser"

	if err := createWorktree(root, wt, branch); err != nil {
		t.Fatalf("createWorktree: %v", err)
	}
	if _, err := os.Stat(wt); err != nil {
		t.Fatalf("worktree dir missing after create: %v", err)
	}
	if out, _ := exec.Command("git", "-C", root, "branch", "--list", branch).Output(); strings.TrimSpace(string(out)) == "" {
		t.Fatal("branch not created")
	}

	// Leave an uncommitted change so only a forced removal succeeds (mirrors a
	// fren that didn't commit) — mandatory cleanup must still fully converge.
	if err := os.WriteFile(filepath.Join(wt, "dirty.txt"), []byte("wip"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := removeWorktree(root, wt, branch, true, true); err != nil {
		t.Fatalf("removeWorktree: %v", err)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatal("worktree dir still present after cleanup")
	}
	if out, _ := exec.Command("git", "-C", root, "worktree", "list").Output(); strings.Contains(string(out), wt) {
		t.Fatalf("git still registers the worktree: %s", out)
	}
	if out, _ := exec.Command("git", "-C", root, "branch", "--list", branch).Output(); strings.TrimSpace(string(out)) != "" {
		t.Fatalf("branch not deleted: %s", out)
	}
}

// TestCleanupRunWorktrees checks the run-level sweep: recorded worktrees are
// removed and their records cleared, so a second sweep is a no-op.
func TestCleanupRunWorktrees(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	repoDir := filepath.Join(home, "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitEnv := append(os.Environ(),
		"HOME="+home,
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
	)
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		c.Env = gitEnv
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
	}
	git("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "f.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "init")

	r := Run{Run: "testrun"}
	if err := os.MkdirAll(runDir(r.Run), 0o755); err != nil {
		t.Fatal(err)
	}
	wt, branch := worktreePlan(root(), r.Run, "parser")
	if err := createWorktree(repoDir, wt, branch); err != nil {
		t.Fatalf("create: %v", err)
	}
	recordWorktree(r, "parser", wt, branch, repoDir)

	log := cleanupRunWorktrees(r, true)
	if len(log) != 1 {
		t.Fatalf("expected 1 cleanup line, got %d: %v", len(log), log)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatal("worktree not removed by sweep")
	}
	if again := cleanupRunWorktrees(r, true); len(again) != 0 {
		t.Fatalf("second sweep should be a no-op, got %v", again)
	}
}
