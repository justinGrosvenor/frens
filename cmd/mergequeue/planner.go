package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// prInput is the JSON shape the dry-run planner reads from a state file, and the shape
// the live gh shell will assemble in a later change. It carries the three host-neutral
// fundamentals Decide needs (up-to-dateness, mergeability, the required check
// conclusion) plus identity fields for display and for the commands the plan would run.
//
// Keeping GitHub's enum names OUT of this boundary is deliberate: the port fills the
// same three fundamentals from its own host. The porting guide documents how the shell
// derives them (git merge-base for UpToDate, mergeStateStatus / conflict status for
// Mergeable, the required check's conclusion on the head SHA for Check).
type prInput struct {
	Number      int    `json:"number"`
	HeadRefName string `json:"headRefName"`
	HeadRefOid  string `json:"headRefOid"`
	CreatedAt   string `json:"createdAt"`
	UpToDate    bool   `json:"upToDate"`
	Mergeable   string `json:"mergeable"` // CLEAN | CONFLICT | BLOCKED
	Check       string `json:"check"`     // NONE | PENDING | SUCCESS | FAILURE
	Attempts    int    `json:"attempts"`
}

// parseCheck maps the host-neutral check string to a CheckState.
func parseCheck(s string) (CheckState, error) {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "", "NONE":
		return CheckNone, nil
	case "PENDING":
		return CheckPending, nil
	case "SUCCESS":
		return CheckSuccess, nil
	case "FAILURE":
		return CheckFailure, nil
	default:
		return CheckNone, fmt.Errorf("unknown check %q (want NONE|PENDING|SUCCESS|FAILURE)", s)
	}
}

// parseMergeable maps the host-neutral mergeable string to a Mergeable.
func parseMergeable(s string) (Mergeable, error) {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "", "CLEAN":
		return MergeClean, nil
	case "CONFLICT":
		return MergeConflict, nil
	case "BLOCKED":
		return MergeBlocked, nil
	default:
		return MergeClean, fmt.Errorf("unknown mergeable %q (want CLEAN|CONFLICT|BLOCKED)", s)
	}
}

// toState converts a parsed prInput into the pure State that Decide consumes.
func (p prInput) toState() (State, error) {
	chk, err := parseCheck(p.Check)
	if err != nil {
		return State{}, fmt.Errorf("pr #%d: %w", p.Number, err)
	}
	mrg, err := parseMergeable(p.Mergeable)
	if err != nil {
		return State{}, fmt.Errorf("pr #%d: %w", p.Number, err)
	}
	if p.Attempts < 0 {
		return State{}, fmt.Errorf("pr #%d: attempts must be >= 0", p.Number)
	}
	return State{Check: chk, UpToDate: p.UpToDate, Mergeable: mrg, Attempts: p.Attempts}, nil
}

// parseQueue parses the state-file JSON (an array of PRs) and returns them sorted
// oldest-first by CreatedAt, matching the processor's "take the oldest ready PR" rule.
// CreatedAt is expected in RFC3339 form (for example 2026-12-07T09:00:00Z), which sorts
// lexically in chronological order.
func parseQueue(data []byte) ([]prInput, error) {
	var prs []prInput
	if err := json.Unmarshal(data, &prs); err != nil {
		return nil, fmt.Errorf("parse state file: %w", err)
	}
	sort.SliceStable(prs, func(i, j int) bool { return prs[i].CreatedAt < prs[j].CreatedAt })
	return prs, nil
}

// commandFor returns a human description of the gh/git command the processor WOULD run
// to carry out an action on a PR. It is a string only: dry-run never executes.
func commandFor(cfg runConfig, p prInput, a Action) string {
	switch a.Kind {
	case ActUpdateBranch:
		return fmt.Sprintf("gh pr update-branch %d  (merge %s into head, start the %q check on the combined state)", p.Number, cfg.Base, cfg.Check)
	case ActWaitCheck:
		return fmt.Sprintf("poll the %q check for head %s until it concludes or the timeout fires", cfg.Check, p.HeadRefOid)
	case ActReRequestCheck:
		return fmt.Sprintf("re-run the %q check for head %s (retry %d of %d)", cfg.Check, p.HeadRefOid, p.Attempts+1, cfg.Retries)
	case ActMerge:
		return fmt.Sprintf("gh pr merge %d --merge --delete-branch --match-head-commit %s", p.Number, p.HeadRefOid)
	case ActSkip:
		return fmt.Sprintf("gh pr edit %d --remove-label %q  then  gh pr comment %d --body %q", p.Number, cfg.Label, p.Number, a.Reason)
	default:
		return "(no command)"
	}
}

// planQueue computes the dry-run plan. The queue is serialized and drains one PR at a
// time, re-reading fresh state after each land, so a single snapshot can only drive the
// OLDEST ready PR concretely; the rest are shown as "waits its turn" with the action
// they WOULD take against the current snapshot (their real action is re-decided on
// fresh state once the lands ahead of them complete). It mutates nothing.
func planQueue(cfg runConfig, prs []prInput) ([]string, error) {
	lines := make([]string, 0, len(prs))
	for i, p := range prs {
		st, err := p.toState()
		if err != nil {
			return nil, err
		}
		a := Decide(st, Config{Retries: cfg.Retries})
		if i == 0 {
			lines = append(lines, fmt.Sprintf("PR #%d (%s) [oldest ready] -> %s: %s",
				p.Number, p.HeadRefName, a.Kind, commandFor(cfg, p, a)))
			continue
		}
		lines = append(lines, fmt.Sprintf("PR #%d (%s) -> %s on its turn (queue serialized; re-decided on fresh state after the lands ahead of it)",
			p.Number, p.HeadRefName, a.Kind))
	}
	return lines, nil
}
