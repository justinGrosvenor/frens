package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ---- pure policy ----------------------------------------------------------

func TestAllDone(t *testing.T) {
	if ok, pending := allDone(nil); !ok || len(pending) != 0 {
		t.Fatalf("empty roster should be done, got ok=%v pending=%v", ok, pending)
	}
	members := []Member{
		{Role: "a", Status: "done"},
		{Role: "b", Status: "working"},
		{Role: "c", Status: "blocked"},
	}
	ok, pending := allDone(members)
	if ok {
		t.Fatal("roster with non-done members should not be done")
	}
	if len(pending) != 2 || pending[0] != "b(working)" || pending[1] != "c(blocked)" {
		t.Fatalf("pending = %v, want [b(working) c(blocked)]", pending)
	}
	if ok, _ := allDone([]Member{{Role: "a", Status: "done"}}); !ok {
		t.Fatal("all-done roster should be done")
	}
}

func TestPlanCleanup(t *testing.T) {
	wts := []worktreeMeta{
		{role: "safe"},
		{role: "dirty"},
		{role: "unpushed"},
		{role: "both"},
	}
	risks := map[string]worktreeRisk{
		"safe":     {},
		"dirty":    {dirty: true, reason: "uncommitted changes"},
		"unpushed": {unpushed: true, reason: "2 unpushed commit(s)"},
		"both":     {dirty: true, unpushed: true, reason: "uncommitted changes + 1 unpushed commit(s)"},
	}
	plan := planCleanup(wts, risks)
	want := map[string]bool{"safe": true, "dirty": false, "unpushed": false, "both": false}
	for _, d := range plan {
		if d.remove != want[d.meta.role] {
			t.Errorf("%s: remove=%v, want %v", d.meta.role, d.remove, want[d.meta.role])
		}
		if !d.remove && d.reason == "" {
			t.Errorf("%s: kept worktree has no reason", d.meta.role)
		}
	}
}

// ---- real-git refusal -----------------------------------------------------

// gitRepoWithRemote builds an isolated repo with a bare origin and main pushed,
// returning the repo dir and a runner that executes git with a hermetic env.
func gitRepoWithRemote(t *testing.T) (repo string, git func(args ...string)) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	env := append(os.Environ(),
		"HOME="+home,
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		"GIT_CONFIG_GLOBAL="+filepath.Join(home, "gitconfig"),
		"GIT_CONFIG_SYSTEM=",
	)
	git = func(args ...string) {
		t.Helper()
		c := exec.Command("git", args...)
		c.Env = env
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
	}
	remote := filepath.Join(home, "remote.git")
	git("init", "-q", "--bare", "-b", "main", remote)
	repo = filepath.Join(home, "repo")
	git("init", "-q", "-b", "main", repo)
	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("-C", repo, "add", ".")
	git("-C", repo, "commit", "-q", "-m", "init")
	git("-C", repo, "remote", "add", "origin", remote)
	git("-C", repo, "push", "-q", "-u", "origin", "main")
	git("-C", repo, "fetch", "-q", "origin") // guarantee refs/remotes/origin/main exists
	return repo, git
}

// TestInspectWorktreeClassifies proves the three states cleanup keys on: a clean
// worktree with only pushed history is safe; an uncommitted change makes it
// dirty; a committed-but-unpushed branch is unpushed (the state git's own
// `worktree remove` would NOT protect).
func TestInspectWorktreeClassifies(t *testing.T) {
	repo, git := gitRepoWithRemote(t)
	r := Run{Run: "inspect"}

	mk := func(role string) string {
		path, branch := worktreePlan(root(), r.Run, role)
		if err := createWorktree(repo, path, branch); err != nil {
			t.Fatalf("create %s: %v", role, err)
		}
		return path
	}

	safe := mk("safe")
	if w := inspectWorktree(safe); w.unsafe() {
		t.Fatalf("clean+pushed worktree flagged unsafe: %+v", w)
	}

	dirty := mk("dirty")
	if err := os.WriteFile(filepath.Join(dirty, "wip.txt"), []byte("scratch"), 0o644); err != nil {
		t.Fatal(err)
	}
	if w := inspectWorktree(dirty); !w.dirty || w.unpushed {
		t.Fatalf("uncommitted worktree misclassified: %+v", w)
	}

	unpushed := mk("unpushed")
	if err := os.WriteFile(filepath.Join(unpushed, "committed.txt"), []byte("local only"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("-C", unpushed, "add", ".")
	git("-C", unpushed, "commit", "-q", "-m", "local work")
	if w := inspectWorktree(unpushed); w.dirty || !w.unpushed {
		t.Fatalf("committed-but-unpushed worktree misclassified: %+v", w)
	}

	// A worktree whose directory is gone has nothing to lose.
	if w := inspectWorktree(filepath.Join(repo, "does-not-exist")); w.unsafe() {
		t.Fatalf("missing worktree flagged unsafe: %+v", w)
	}
}

// TestCmdCleanupRefusesUnsafe is the acceptance test: with every fren done,
// `frens cleanup` removes the clean worktree but REFUSES to remove the ones with
// uncommitted or unpushed work — their directories survive — while normal
// teardown of the safe worktree still converges.
func TestCmdCleanupRefusesUnsafe(t *testing.T) {
	repo, git := gitRepoWithRemote(t)
	r := Run{Run: "cleanup"}
	if err := os.MkdirAll(runDir(r.Run), 0o755); err != nil {
		t.Fatal(err)
	}
	saveRun(r)

	mk := func(role string) string {
		path, branch := worktreePlan(root(), r.Run, role)
		if err := createWorktree(repo, path, branch); err != nil {
			t.Fatalf("create %s: %v", role, err)
		}
		recordWorktree(r, role, path, branch, repo)
		return path
	}

	safe := mk("safe")
	dirty := mk("dirty")
	if err := os.WriteFile(filepath.Join(dirty, "wip.txt"), []byte("scratch"), 0o644); err != nil {
		t.Fatal(err)
	}
	unpushed := mk("unpushed")
	if err := os.WriteFile(filepath.Join(unpushed, "c.txt"), []byte("local"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("-C", unpushed, "add", ".")
	git("-C", unpushed, "commit", "-q", "-m", "local work")

	// Every fren done → the done-gate is clear, no --force needed.
	saveRoster(r, []Member{
		{Role: "safe", Status: "done"},
		{Role: "dirty", Status: "done"},
		{Role: "unpushed", Status: "done"},
	})

	cmdCleanup([]string{"--run", r.Run})

	if _, err := os.Stat(safe); !os.IsNotExist(err) {
		t.Fatal("clean worktree should have been removed")
	}
	if _, err := os.Stat(dirty); err != nil {
		t.Fatal("dirty worktree was removed — cleanup must refuse uncommitted work")
	}
	if _, err := os.Stat(unpushed); err != nil {
		t.Fatal("unpushed worktree was removed — cleanup must refuse unpushed work")
	}
	// The safe worktree's index record is cleared; the kept ones remain tracked.
	if _, err := os.Stat(filepath.Join(worktreeIndexDir(r), "safe")); !os.IsNotExist(err) {
		t.Fatal("safe worktree index record should be cleared")
	}
	for _, role := range []string{"dirty", "unpushed"} {
		if _, err := os.Stat(filepath.Join(worktreeIndexDir(r), role)); err != nil {
			t.Fatalf("%s index record should remain so teardown can retry: %v", role, err)
		}
	}
}

// TestCmdCleanupDoneGate proves cleanup removes nothing while a fren is still
// working unless --force --yes is given, so an in-flight run is never torn down.
func TestCmdCleanupDoneGate(t *testing.T) {
	repo, _ := gitRepoWithRemote(t)
	r := Run{Run: "gate"}
	if err := os.MkdirAll(runDir(r.Run), 0o755); err != nil {
		t.Fatal(err)
	}
	saveRun(r)

	path, branch := worktreePlan(root(), r.Run, "safe")
	if err := createWorktree(repo, path, branch); err != nil {
		t.Fatalf("create: %v", err)
	}
	recordWorktree(r, "safe", path, branch, repo)
	saveRoster(r, []Member{
		{Role: "safe", Status: "done"},
		{Role: "busy", Status: "working"},
	})

	// A fren is still working: without --force, remove nothing (even the safe one).
	cmdCleanup([]string{"--run", r.Run})
	if _, err := os.Stat(path); err != nil {
		t.Fatal("done-gate breached: a safe worktree was removed while a fren was still working")
	}

	// --force without --yes is not a confirmation: still remove nothing.
	cmdCleanup([]string{"--run", r.Run, "--force"})
	if _, err := os.Stat(path); err != nil {
		t.Fatal("--force without --yes should not remove anything")
	}

	// --force --yes skips the gate and removes the safe worktree.
	cmdCleanup([]string{"--run", r.Run, "--force", "--yes"})
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("--force --yes should have removed the safe worktree past the gate")
	}
}
