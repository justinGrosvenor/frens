package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// listEntry is the subset of `gh pr list --json` output the processor reads.
type listEntry struct {
	Number      int    `json:"number"`
	CreatedAt   string `json:"createdAt"`
	HeadRefName string `json:"headRefName"`
	HeadRefOid  string `json:"headRefOid"`
}

// readyPRs lists the open PRs carrying the queue label AND targeting the configured base,
// oldest-first. The --base filter is a hardening, not a nicety: gh pr merge honors each PR's
// OWN target branch and upToDate is computed against cfg.Base, so a labeled PR targeting a
// different base would otherwise be evaluated against the wrong base and could merge into the
// wrong branch. Filtering here aligns selection, up-to-dateness, and the merge to one base.
// It returns identity fields only; the full State for a PR is read separately by readState,
// immediately before each decision, so it is never stale.
func (p *processor) readyPRs() ([]prInput, error) {
	out, err := p.run.run("gh", "pr", "list",
		"--base", p.cfg.Base,
		"--label", p.cfg.Label, "--state", "open",
		"--json", "number,createdAt,headRefName,headRefOid",
		"--jq", "sort_by(.createdAt)")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(out) == "" {
		return nil, nil
	}
	var entries []listEntry
	if err := json.Unmarshal([]byte(out), &entries); err != nil {
		return nil, fmt.Errorf("parse pr list: %w", err)
	}
	prs := make([]prInput, len(entries))
	for i, e := range entries {
		prs[i] = prInput{Number: e.Number, CreatedAt: e.CreatedAt, HeadRefName: e.HeadRefName, HeadRefOid: e.HeadRefOid}
	}
	return prs, nil
}

// rollupEntry is one entry of gh's statusCheckRollup. A CheckRun uses Status + Conclusion;
// a legacy StatusContext uses Context + State. We read both shapes.
type rollupEntry struct {
	Name       string `json:"name"`
	Context    string `json:"context"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	State      string `json:"state"`
}

// checkState maps one rollup entry to a CheckState.
func (e rollupEntry) checkState() CheckState {
	if e.Status != "" { // CheckRun
		if !strings.EqualFold(e.Status, "COMPLETED") {
			return CheckPending // QUEUED, IN_PROGRESS, WAITING, PENDING, REQUESTED
		}
		switch strings.ToUpper(e.Conclusion) {
		case "SUCCESS", "NEUTRAL", "SKIPPED":
			return CheckSuccess
		case "":
			return CheckPending // completed with no conclusion yet: treat as not-done
		default: // FAILURE, TIMED_OUT, CANCELLED, ACTION_REQUIRED, STARTUP_FAILURE, STALE
			return CheckFailure
		}
	}
	switch strings.ToUpper(e.State) { // StatusContext
	case "SUCCESS":
		return CheckSuccess
	case "PENDING", "EXPECTED":
		return CheckPending
	case "FAILURE", "ERROR":
		return CheckFailure
	default:
		return CheckPending
	}
}

// checkStateFor finds the required check by name (CheckRun name or StatusContext context)
// and returns its CheckState, or CheckNone if it has not reported for the head yet.
func checkStateFor(rollup []rollupEntry, want string) CheckState {
	for _, e := range rollup {
		name := e.Name
		if name == "" {
			name = e.Context
		}
		if name == want {
			return e.checkState()
		}
	}
	return CheckNone
}

// mapMergeable maps GitHub's mergeStateStatus to a Mergeable. Up-to-dateness is deliberately
// NOT read from here (BEHIND maps to Clean): it is computed from git merge-base in upToDate,
// so the decision never relies on a stale merge-state value.
func mapMergeable(status string) Mergeable {
	switch strings.ToUpper(status) {
	case "DIRTY":
		return MergeConflict
	case "BLOCKED":
		return MergeBlocked
	default: // CLEAN, UNSTABLE, HAS_HOOKS, BEHIND, UNKNOWN
		return MergeClean
	}
}

// prView is the subset of `gh pr view --json` output the processor reads.
type prView struct {
	HeadRefOid        string        `json:"headRefOid"`
	BaseRefName       string        `json:"baseRefName"`
	MergeStateStatus  string        `json:"mergeStateStatus"`
	StatusCheckRollup []rollupEntry `json:"statusCheckRollup"`
}

// readState builds the pure State for one PR from a FRESH read, and returns the current head
// SHA and the PR's current target base alongside it. The SHA-binding rule lives here: Check is
// read for whatever head the PR has right now, and UpToDate is computed from git merge-base
// against the live base tip, never a cached or stale value. The base ref is returned so the
// caller can detect a PR retargeted off cfg.Base AFTER it was listed (readyPRs filters by base,
// but a PR can be retargeted in the window between listing and this read) and defer it without
// touching the label. Attempts is tracked by the caller (keyed to the head SHA), not read from
// GitHub.
func (p *processor) readState(pr prInput) (State, string, string, error) {
	n := strconv.Itoa(pr.Number)
	// Make the base tip and the PR head available locally for merge-base.
	if _, err := p.run.run("git", "fetch", "--quiet", "origin", p.cfg.Base, pr.HeadRefName); err != nil {
		return State{}, "", "", err
	}
	out, err := p.run.run("gh", "pr", "view", n, "--json", "headRefOid,baseRefName,mergeStateStatus,statusCheckRollup")
	if err != nil {
		return State{}, "", "", err
	}
	var v prView
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return State{}, "", "", fmt.Errorf("pr #%d: parse view: %w", pr.Number, err)
	}
	headSHA := v.HeadRefOid
	utd, err := p.upToDate(headSHA)
	if err != nil {
		return State{}, "", "", err
	}
	st := State{
		Check:     checkStateFor(v.StatusCheckRollup, p.cfg.Check),
		UpToDate:  utd,
		Mergeable: mapMergeable(v.MergeStateStatus),
	}
	return st, headSHA, v.BaseRefName, nil
}

// upToDate reports whether the base tip is an ancestor of the PR head, computed with
// git merge-base (not GitHub's merge-state), so it binds to the exact current commits.
func (p *processor) upToDate(headSHA string) (bool, error) {
	baseSHA, err := p.run.run("git", "rev-parse", "origin/"+p.cfg.Base)
	if err != nil {
		return false, err
	}
	mb, err := p.run.run("git", "merge-base", baseSHA, headSHA)
	if err != nil {
		return false, err
	}
	return mb == baseSHA, nil
}

// updateBranch merges the base into the PR head (no force-push), starting the required check
// on the combined state.
func (p *processor) updateBranch(pr prInput) error {
	_, err := p.run.run("gh", "pr", "update-branch", strconv.Itoa(pr.Number))
	return err
}

// reRequest re-runs the required check for the current head. It assumes the required check is
// a GitHub Actions run (true for frens and AverCare); for a non-Actions status, keep --retries
// at 0 so this path is never taken.
func (p *processor) reRequest(pr prInput, headSHA string) error {
	runID, err := p.run.run("gh", "run", "list", "--commit", headSHA, "--limit", "1", "--json", "databaseId", "--jq", ".[0].databaseId")
	if err != nil {
		return err
	}
	if strings.TrimSpace(runID) == "" {
		return fmt.Errorf("pr #%d: no workflow run found for head %s to re-run", pr.Number, headSHA)
	}
	_, err = p.run.run("gh", "run", "rerun", runID, "--failed")
	return err
}

// merge lands the PR with an ordinary merge commit, pinned to the exact head SHA observed
// green. --match-head-commit aborts the merge if the head moved; the base-move race is closed
// by the strict-up-to-date or exclusive-writer prerequisite (see docs/merge-queue.md), not here.
// gh pr merge merges into the PR's OWN target branch and has no expected-base argument, so the
// alignment to cfg.Base comes from readyPRs' --base filter plus drivePR's per-round base-ref
// recheck; a retarget in the small window between that final read and this call is the one
// residual it cannot catch.
func (p *processor) merge(pr prInput, headSHA string) error {
	_, err := p.run.run("gh", "pr", "merge", strconv.Itoa(pr.Number),
		"--merge", "--delete-branch", "--match-head-commit", headSHA)
	return err
}

// skip removes the queue label and comments the reason, so a PR at fault leaves the queue.
func (p *processor) skip(pr prInput, reason string) error {
	if _, err := p.run.run("gh", "pr", "edit", strconv.Itoa(pr.Number), "--remove-label", p.cfg.Label); err != nil {
		return err
	}
	_, err := p.run.run("gh", "pr", "comment", strconv.Itoa(pr.Number), "--body", reason)
	return err
}

// isReconverge reports whether a failed merge is a transient "base or head moved" result that
// must RE-CONVERGE (keep the label, re-update, re-test) rather than de-label the PR. The
// patterns are heuristic and may need tuning per gh version; with the strict-up-to-date
// prerequisite the dominant case is a behind branch being refused at merge time.
func isReconverge(err error) bool {
	var ce *cmdError
	if !errors.As(err, &ce) {
		return false
	}
	s := strings.ToLower(ce.stderr)
	for _, pat := range []string{
		"not mergeable",
		"not up to date",
		"base branch was modified",
		"head branch was modified",
		"head sha",
		"changed since",
		"required status check",
	} {
		if strings.Contains(s, pat) {
			return true
		}
	}
	return false
}
