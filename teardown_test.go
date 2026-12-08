package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestCleanupPending proves the done-gate is keyed on the worktrees being
// removed, and that a worktree whose owner has no roster row (recorded by
// cmdAdd before its async join) counts as pending rather than silently passing.
func TestCleanupPending(t *testing.T) {
	wts := []worktreeMeta{{role: "a"}, {role: "b"}, {role: "ghost"}}
	members := []Member{{Role: "a", Status: "done"}, {Role: "b", Status: "working"}}
	pending := cleanupPending(wts, members)
	if len(pending) != 2 {
		t.Fatalf("pending = %v, want 2 entries (b working, ghost no row)", pending)
	}
	if pending[0] != "b(working)" || pending[1] != "ghost(no roster row)" {
		t.Fatalf("pending = %v, want [b(working) ghost(no roster row)]", pending)
	}
	// Every owner done → gate clear.
	if p := cleanupPending([]worktreeMeta{{role: "a"}}, members); len(p) != 0 {
		t.Fatalf("all-done owners should clear the gate, got %v", p)
	}
	// No worktrees → nothing pending even with a busy roster.
	if p := cleanupPending(nil, members); len(p) != 0 {
		t.Fatalf("no worktrees should be nothing pending, got %v", p)
	}
}

// TestOrphanOwners proves the whole-run union gate flags worktrees whose owner
// never joined the roster, and only those (members with rows are allDone's job).
func TestOrphanOwners(t *testing.T) {
	wts := []worktreeMeta{{role: "a"}, {role: "b"}, {role: "ghost"}}
	members := []Member{{Role: "a", Status: "done"}, {Role: "b", Status: "working"}}
	orphans := orphanOwners(wts, members)
	if len(orphans) != 1 || orphans[0] != "ghost(no roster row)" {
		t.Fatalf("orphans = %v, want [ghost(no roster row)]", orphans)
	}
	if o := orphanOwners([]worktreeMeta{{role: "a"}}, members); len(o) != 0 {
		t.Fatalf("a worktree with a roster row is not an orphan, got %v", o)
	}
}

// TestCmdCleanupUnknownOwnerGated proves normal cleanup refuses a worktree whose
// owner has not joined the roster yet (so the README claim "waits for the owner"
// holds), and that --force --yes can still reclaim it once an operator confirms.
func TestCmdCleanupUnknownOwnerGated(t *testing.T) {
	repo, _ := gitRepoWithRemote(t)
	r := Run{Run: "orphan"}
	if err := os.MkdirAll(runDir(r.Run), 0o755); err != nil {
		t.Fatal(err)
	}
	saveRun(r)

	path, branch := worktreePlan(root(), r.Run, "launching")
	if err := createWorktree(repo, path, branch); err != nil {
		t.Fatalf("create: %v", err)
	}
	recordWorktree(r, "launching", path, branch, repo)
	// Deliberately NO saveRoster: the fren was recorded but has not joined.

	// Normal cleanup must treat the unknown owner as pending and remove nothing.
	cmdCleanup([]string{"--run", r.Run})
	if _, err := os.Stat(path); err != nil {
		t.Fatal("cleanup swept a worktree whose owner had not joined — unknown ownership must gate")
	}

	// Scoped reclaim of the un-joined fren must also refuse (the add→join window
	// bug: record exists, no roster row, fresh clean+pushed checkout).
	cmdCleanup([]string{"--run", r.Run, "--role", "launching"})
	if _, err := os.Stat(path); err != nil {
		t.Fatal("cleanup --role swept a fresh checkout during the add→join window")
	}

	// An operator can still reclaim it explicitly past the gate (it is clean+pushed).
	cmdCleanup([]string{"--run", r.Run, "--force", "--yes"})
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("--force --yes should reclaim the clean+pushed worktree past the gate")
	}
}

// TestCmdCleanupRole proves per-owner reclamation: `frens cleanup --role X`
// frees only X's worktree and scopes the done-gate to X, so a finished fren is
// reclaimed while other frens are still working — no blind all-or-nothing sweep.
func TestCmdCleanupRole(t *testing.T) {
	repo, _ := gitRepoWithRemote(t)
	r := Run{Run: "role"}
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
	ready := mk("ready")
	busy := mk("busy")
	saveRoster(r, []Member{
		{Role: "ready", Status: "done"},
		{Role: "busy", Status: "working"},
	})

	// Scoped to a NOT-done fren → refuse, remove nothing (its own gate blocks it).
	cmdCleanup([]string{"--run", r.Run, "--role", "busy"})
	if _, err := os.Stat(busy); err != nil {
		t.Fatal("busy worktree removed despite its owner still working")
	}

	// Scoped to the finished fren → reclaim it, even though busy is still working.
	cmdCleanup([]string{"--run", r.Run, "--role", "ready"})
	if _, err := os.Stat(ready); !os.IsNotExist(err) {
		t.Fatal("ready worktree should have been reclaimed")
	}
	if _, err := os.Stat(busy); err != nil {
		t.Fatal("per-owner reclaim of ready must not touch busy")
	}
	if _, err := os.Stat(filepath.Join(worktreeIndexDir(r), "ready")); !os.IsNotExist(err) {
		t.Fatal("ready index record should be cleared")
	}
	if _, err := os.Stat(filepath.Join(worktreeIndexDir(r), "busy")); err != nil {
		t.Fatal("busy index record should remain")
	}

	// Unknown role → clear message, nothing removed.
	cmdCleanup([]string{"--run", r.Run, "--role", "ghost"})
	if _, err := os.Stat(busy); err != nil {
		t.Fatal("unknown --role must not remove anything")
	}
}

// TestCmdEndFinalAcksGate proves run-close waits for every fren's final ack:
// `frens end` refuses to close the tab while a fren is not `done`, and --force
// overrides. We assert via the `current` pointer, which end clears only when it
// actually closes.
func TestCmdEndFinalAcksGate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	r := Run{Run: "endgate"} // no Window → no rex call
	if err := os.MkdirAll(runDir(r.Run), 0o755); err != nil {
		t.Fatal(err)
	}
	saveRun(r)
	if err := os.WriteFile(currentPath(), []byte(r.Run), 0o644); err != nil {
		t.Fatal(err)
	}
	saveRoster(r, []Member{
		{Role: "a", Status: "done"},
		{Role: "b", Status: "working"},
	})

	// A fren is still working: end must NOT close (current pointer stays).
	cmdEnd([]string{"--run", r.Run})
	if _, err := os.Stat(currentPath()); err != nil {
		t.Fatal("end closed the tab with a fren still working — final-acks gate breached")
	}

	// Everyone acked done: end closes (clears the current pointer).
	saveRoster(r, []Member{
		{Role: "a", Status: "done"},
		{Role: "b", Status: "done"},
	})
	cmdEnd([]string{"--run", r.Run})
	if _, err := os.Stat(currentPath()); !os.IsNotExist(err) {
		t.Fatal("end should have closed once every fren was done")
	}
}

// TestCmdEndForce proves --force closes past pending acks.
func TestCmdEndForce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	r := Run{Run: "endforce"}
	if err := os.MkdirAll(runDir(r.Run), 0o755); err != nil {
		t.Fatal(err)
	}
	saveRun(r)
	if err := os.WriteFile(currentPath(), []byte(r.Run), 0o644); err != nil {
		t.Fatal(err)
	}
	saveRoster(r, []Member{{Role: "a", Status: "working"}})

	cmdEnd([]string{"--run", r.Run, "--force"})
	if _, err := os.Stat(currentPath()); !os.IsNotExist(err) {
		t.Fatal("--force should close the tab despite pending acks")
	}
}
