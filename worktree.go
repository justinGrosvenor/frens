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

// worktreeRisk describes work in a worktree that teardown must not silently
// destroy, derived from read-only git queries against the checkout.
type worktreeRisk struct {
	dirty    bool   // uncommitted: tracked modifications or untracked files present
	unpushed bool   // commits reachable from HEAD that are on no remote ref
	reason   string // what would be lost, e.g. "uncommitted changes + 2 unpushed commit(s)"; "" when safe
}

func (w worktreeRisk) unsafe() bool { return w.dirty || w.unpushed }

// inspectWorktree runs read-only git on a checkout and reports whether removing
// it would destroy work. A worktree is unsafe when it has uncommitted changes
// (`git status --porcelain` is non-empty — this includes untracked files) or
// commits reachable from HEAD that are on no remote (`rev-list --count HEAD
// --not --remotes` > 0). The second guard is the one `git worktree remove`
// itself lacks: a committed-but-unpushed branch looks "clean" to git, so a
// forced removal plus `branch -D` would delete it and lose the commits for good
// — the retro incident. A checkout whose directory is already gone is safe
// (nothing to lose). Any git failure is treated as unsafe: refuse rather than
// risk silently destroying work. It never mutates the worktree.
func inspectWorktree(path string) worktreeRisk {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return worktreeRisk{} // already gone; nothing to lose
	}
	var parts []string
	w := worktreeRisk{}
	if out, err := exec.Command("git", "-C", path, "status", "--porcelain").Output(); err != nil {
		return worktreeRisk{dirty: true, unpushed: true, reason: "git status failed — refusing to risk it"}
	} else if strings.TrimSpace(string(out)) != "" {
		w.dirty = true
		parts = append(parts, "uncommitted changes")
	}
	if out, err := exec.Command("git", "-C", path, "rev-list", "--count", "HEAD", "--not", "--remotes").Output(); err != nil {
		return worktreeRisk{dirty: w.dirty, unpushed: true, reason: "git rev-list failed — refusing to risk it"}
	} else if n := strings.TrimSpace(string(out)); n != "" && n != "0" {
		w.unpushed = true
		parts = append(parts, n+" unpushed commit(s)")
	}
	if len(parts) > 0 {
		w.reason = strings.Join(parts, " + ")
	}
	return w
}

// cleanupDecision is the plan for one recorded worktree: whether cleanup may
// remove it, and if not, why it is being kept.
type cleanupDecision struct {
	meta   worktreeMeta
	remove bool
	reason string // why kept, when !remove
}

// planCleanup decides, per recorded worktree, whether cleanup may remove it.
// risks maps role -> worktreeRisk from inspectWorktree. A worktree is removed
// only when it holds no uncommitted or unpushed work; that work-safety guard is
// absolute and is NOT overridable by --force (discarding a whole run's work is
// `frens rm`, a separate deliberate command). Pure, so the policy is unit-tested
// without touching git.
func planCleanup(wts []worktreeMeta, risks map[string]worktreeRisk) []cleanupDecision {
	out := make([]cleanupDecision, 0, len(wts))
	for _, m := range wts {
		if risk := risks[m.role]; risk.unsafe() {
			out = append(out, cleanupDecision{meta: m, remove: false, reason: risk.reason})
		} else {
			out = append(out, cleanupDecision{meta: m, remove: true})
		}
	}
	return out
}

// allDone reports whether every roster member is `done` — the gate cleanup must
// clear before it removes anything without --force. The second return lists the
// not-done members as "role(status)" for the refusal message. An empty roster
// is done (nothing in flight). Pure.
func allDone(members []Member) (bool, []string) {
	var pending []string
	for _, m := range members {
		if m.Status != "done" {
			pending = append(pending, fmt.Sprintf("%s(%s)", m.Role, m.Status))
		}
	}
	return len(pending) == 0, pending
}

// cmdCleanup removes the run's fren worktrees without ever silently destroying
// live or unfinished work. Two independent guards:
//
//	done-gate   : without --force, every fren must be `done`. --force skips the
//	              gate but only together with --yes (the explicit confirmation).
//	work-safety : absolute — a worktree with uncommitted or unpushed work is
//	              always kept and reported, never removed. (Use `frens rm` to
//	              throw a whole run away.)
//
// Before touching anything it prints the plan: the panes whose cwd it will
// remove, and the worktrees it is keeping with the reason each would lose work.
func cmdCleanup(args []string) {
	_, fl := parse(args, "force", "yes")
	mustFlags(fl, "run", "force", "yes")
	r := loadRun(fl["run"])
	force := fl["force"] == "true"
	yes := fl["yes"] == "true"

	wts := readWorktrees(r)
	if len(wts) == 0 {
		fmt.Println("no worktrees to clean up")
		return
	}

	// Guard 1: the done-gate.
	members := loadRoster(r)
	done, pending := allDone(members)
	if !done {
		if !force {
			fmt.Printf("refusing to clean up: %d fren(s) not done: %s\n", len(pending), strings.Join(pending, ", "))
			fmt.Printf("wait for them to finish, or force past the gate:  frens cleanup --run %s --force --yes\n", r.Run)
			return
		}
		if !yes {
			fmt.Printf("--force would clean up with %d fren(s) still not done: %s\n", len(pending), strings.Join(pending, ", "))
			fmt.Printf("re-run with --yes to confirm:  frens cleanup --run %s --force --yes\n", r.Run)
			return
		}
		fmt.Printf("--force --yes: proceeding past the done-gate (%d not done: %s)\n", len(pending), strings.Join(pending, ", "))
	}

	// Guard 2 (absolute): inspect every worktree before removing anything.
	risks := make(map[string]worktreeRisk, len(wts))
	for _, m := range wts {
		risks[m.role] = inspectWorktree(m.path)
	}
	plan := planCleanup(wts, risks)

	blockOf := make(map[string]string, len(members))
	for _, mem := range members {
		blockOf[mem.Role] = mem.Block
	}
	var toRemove, toKeep []cleanupDecision
	for _, d := range plan {
		if d.remove {
			toRemove = append(toRemove, d)
		} else {
			toKeep = append(toKeep, d)
		}
	}

	// Pre-flight: say what will be removed (and which pane's cwd that is) and
	// what is being kept, BEFORE any destructive call.
	if len(toRemove) > 0 {
		fmt.Printf("will remove %d worktree(s) (clean + pushed):\n", len(toRemove))
		for _, d := range toRemove {
			fmt.Printf("  - %s  %s  (pane %s)\n", d.meta.role, d.meta.path, paneLabel(blockOf[d.meta.role]))
		}
	}
	if len(toKeep) > 0 {
		fmt.Printf("keeping %d worktree(s) with work that would be lost:\n", len(toKeep))
		for _, d := range toKeep {
			fmt.Printf("  ! %s  %s  — %s\n", d.meta.role, d.meta.path, d.reason)
		}
	}

	// Execute: remove only the safe worktrees. Never git-force here (safety is
	// enforced above, not by git's own refusal); delete branches only under
	// --force, preserving the prior branch-handling contract.
	removed := 0
	for _, d := range toRemove {
		if err := removeWorktree(d.meta.root, d.meta.path, d.meta.branch, force, false); err != nil {
			fmt.Printf("  ! kept %s (%s): %v\n", d.meta.role, d.meta.path, err)
			continue
		}
		_ = os.Remove(filepath.Join(worktreeIndexDir(r), d.meta.role))
		removed++
	}
	fmt.Printf("removed %d worktree(s); kept %d\n", removed, len(wts)-removed)
	if len(toKeep) > 0 {
		fmt.Printf("kept work is intact on its branch; discard the whole run with:  frens rm %s\n", r.Run)
	}
}

// paneLabel renders a roster Block for the cleanup pre-flight, naming the empty
// case rather than printing a bare "pane ".
func paneLabel(block string) string {
	if block == "" {
		return "none recorded"
	}
	return block
}
