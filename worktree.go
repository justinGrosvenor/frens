package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ---- worktree-per-fren -----------------------------------------------------
//
// `frens add <role> --worktree` gives a fren its own git worktree + branch, so N
// frens can work N branches without colliding in one checkout — the prerequisite
// for each opening its own PR. Worktrees live under the frens-owned tree
// (~/.frens/worktrees/<run>-<role>), never the user's general ~/worktrees, so
// frens never clutters a space meant for deliberate task worktrees. Every one is
// recorded in the run dir so teardown is guaranteed: `frens end` and `frens rm`
// (and `frens cleanup`) remove them, and `rm` force-removes + deletes the branch.
// A worktree is local to this host, so --worktree can't combine with --host.

// worktreePlan is the (path, branch) a --worktree fren gets, under the frens root
// (root()): ~/.frens/worktrees/<run>-<role> on branch frens/<role>. The run id
// makes the path unique across repos and runs. Pure, so it's testable and the
// layout is predictable for cleanup.
func worktreePlan(frensRoot, run, role string) (path, branch string) {
	path = filepath.Join(frensRoot, "worktrees", run+"-"+role)
	branch = "frens/" + role
	return path, branch
}

// repoInfo resolves the git top-level that contains cwd — the repo a worktree is
// added from.
func repoInfo(cwd string) (root string, err error) {
	out, err := exec.Command("git", "-C", cwd, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", fmt.Errorf("%s is not inside a git repo", cwd)
	}
	return strings.TrimSpace(string(out)), nil
}

// createWorktree adds a new worktree at path on a fresh branch, based on the
// repo's current HEAD. It refuses an existing path rather than clobbering it.
func createWorktree(root, path, branch string) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("worktree path already exists: %s", path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if out, err := exec.Command("git", "-C", root, "worktree", "add", "-b", branch, path).CombinedOutput(); err != nil {
		return fmt.Errorf("git worktree add: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// removeWorktree tears one worktree down. force discards uncommitted changes
// (`git worktree remove --force`); without it a dirty worktree is refused and the
// error is returned so the caller can keep it and report. deleteBranch also
// removes the fren's branch. A dir that's already gone is treated as removed (just
// pruned). The branch delete and prune are best-effort so state still converges.
func removeWorktree(root, path, branch string, deleteBranch, force bool) error {
	args := []string{"-C", root, "worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, path)
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
		}
		// Directory already gone — fall through to prune the stale registration.
	}
	if deleteBranch {
		_ = exec.Command("git", "-C", root, "branch", "-D", branch).Run()
	}
	_ = exec.Command("git", "-C", root, "worktree", "prune").Run()
	return nil
}

// worktreeIndexDir holds one record file per --worktree fren (its checkout path,
// branch and repo root). Kept in the run dir, distinct from the checkouts under
// ~/.frens/worktrees, so teardown can find a worktree even if its fren never
// joined.
func worktreeIndexDir(r Run) string { return filepath.Join(runDir(r.Run), "worktree-index") }

type worktreeMeta struct{ role, path, branch, root string }

func recordWorktree(r Run, role, path, branch, root string) {
	_ = os.MkdirAll(worktreeIndexDir(r), 0o755)
	line := strings.Join([]string{path, branch, root}, "\t")
	_ = os.WriteFile(filepath.Join(worktreeIndexDir(r), role), []byte(line), 0o644)
}

func readWorktrees(r Run) []worktreeMeta {
	entries, err := os.ReadDir(worktreeIndexDir(r))
	if err != nil {
		return nil
	}
	var out []worktreeMeta
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(worktreeIndexDir(r), e.Name()))
		if err != nil {
			continue
		}
		f := strings.SplitN(strings.TrimSpace(string(b)), "\t", 3)
		if len(f) != 3 {
			continue
		}
		out = append(out, worktreeMeta{role: e.Name(), path: f[0], branch: f[1], root: f[2]})
	}
	return out
}

// cleanupRunWorktrees removes every worktree a run created and returns a line per
// worktree for the caller to print. force (used by `rm` and `cleanup --force`)
// discards uncommitted changes and deletes the branch; without it (used by `end`)
// a dirty worktree is left in place and reported with the command to force it, so
// uncommitted work is never discarded silently. A removed worktree's record is
// deleted so a second sweep is a no-op.
func cleanupRunWorktrees(r Run, force bool) []string {
	var log []string
	for _, m := range readWorktrees(r) {
		if err := removeWorktree(m.root, m.path, m.branch, force, force); err != nil {
			log = append(log, fmt.Sprintf("  ! kept %s (%s): %v — finish it, or `frens cleanup --run %s --force`", m.role, m.path, err, r.Run))
			continue
		}
		log = append(log, fmt.Sprintf("  - removed worktree %s (%s)", m.role, m.path))
		_ = os.Remove(filepath.Join(worktreeIndexDir(r), m.role))
	}
	return log
}

func cmdCleanup(args []string) {
	_, fl := parse(args, "force")
	mustFlags(fl, "run", "force")
	r := loadRun(fl["run"])
	log := cleanupRunWorktrees(r, fl["force"] == "true")
	if len(log) == 0 {
		fmt.Println("no worktrees to clean up")
		return
	}
	for _, l := range log {
		fmt.Println(l)
	}
}
