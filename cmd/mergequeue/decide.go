package main

// This file is the PURE decision core of the portable merge queue. It has no I/O,
// no clock, and no globals, so it can be exhaustively unit-tested and mechanically
// ported to another language (for example TypeScript, for the AverCare port). The
// imperative gh/git shell that reads live state and executes these actions lands in
// a later change; here we ship only the decision core plus an offline dry-run planner.

// CheckState is the conclusion of the required check on a PR's current head SHA.
type CheckState int

const (
	// CheckNone means no required-check run has reported for the current head SHA yet.
	CheckNone CheckState = iota
	// CheckPending means the required check is queued or running, not concluded.
	CheckPending
	// CheckSuccess means the required check concluded successfully.
	CheckSuccess
	// CheckFailure means the required check concluded unsuccessfully (failure, timed
	// out, or cancelled). A still-running check is CheckPending, never CheckFailure.
	CheckFailure
)

// Mergeable describes whether a PR can merge into base, ignoring up-to-dateness
// (which is tracked separately by State.UpToDate).
type Mergeable int

const (
	// MergeClean means no conflicts and not blocked by branch protection.
	MergeClean Mergeable = iota
	// MergeConflict means the branch conflicts with base and cannot merge until rebased.
	MergeConflict
	// MergeBlocked means branch protection blocks the merge independent of conflicts
	// (for example a missing required review).
	//
	// INVARIANT for the Blocked -> Skip decision (raised by holistic + reviewer): the
	// queue's --check MUST equal branch protection's REQUIRED-check set. In frens that
	// is the single check "ci", so BLOCKED here can only ever mean a real block. In a
	// multi-check repo, point --check at ONE aggregate status that is green only when
	// every sub-check is, and have branch protection require exactly that aggregate.
	// Otherwise, on GitHub, BLOCKED also fires when a required SIBLING check is merely
	// PENDING, and Decide would Skip (de-label) a healthy PR that was only waiting on a
	// sibling. The porting guide states this in Prerequisites.
	MergeBlocked
)

// State is everything Decide needs about ONE candidate PR. It is pure data: the shell
// builds it from live gh/git reads (or a dry-run state file) and Decide never performs
// I/O of its own.
type State struct {
	// Check is the required check's conclusion for the PR's CURRENT head SHA.
	Check CheckState
	// UpToDate reports whether the PR head already contains the current base tip. It
	// MUST be computed for the current head and base, because Decide gates every check
	// decision behind it: a green check on a stale base must never merge.
	UpToDate bool
	// Mergeable reports conflict/blocked status, ignoring up-to-dateness.
	Mergeable Mergeable
	// Attempts is how many ReRequestCheck retries have already been spent on the
	// current head SHA. The shell resets it to 0 whenever the head SHA changes.
	Attempts int
}

// ActionKind is the next step the processor should take for a candidate PR.
type ActionKind int

const (
	// ActSkip removes the queue label and comments the reason, so the PR leaves the
	// queue until a human re-labels it. Used ONLY when the PR itself is at fault
	// (conflict, blocked, a concluded check failure past the retry budget, or a check
	// that never concluded within the WaitCheck timeout). A transient re-converge
	// (base moved, head moved) is NOT a Skip: the shell keeps the label.
	ActSkip ActionKind = iota
	// ActUpdateBranch merges base into the PR head and pushes, starting a required
	// check on the combined state.
	ActUpdateBranch
	// ActWaitCheck polls the required check for the PR's current head SHA.
	ActWaitCheck
	// ActReRequestCheck re-runs the FAILED required check for the current head SHA (a
	// bounded retry for flaky infra). It is distinct from ActUpdateBranch, which is a
	// no-op when the branch is already up to date, and from ActWaitCheck, which would
	// merely re-observe the same failure.
	ActReRequestCheck
	// ActMerge merges the PR with an ordinary merge commit, pinned to the exact head
	// SHA observed green (the shell passes --match-head-commit), and deletes the branch.
	ActMerge
)

// String renders an ActionKind for dry-run output and test failures.
func (k ActionKind) String() string {
	switch k {
	case ActSkip:
		return "Skip"
	case ActUpdateBranch:
		return "UpdateBranch"
	case ActWaitCheck:
		return "WaitCheck"
	case ActReRequestCheck:
		return "ReRequestCheck"
	case ActMerge:
		return "Merge"
	default:
		return "Unknown"
	}
}

// Action is the result of Decide: the step to take plus, for ActSkip, the comment body
// explaining why the PR left the queue.
type Action struct {
	Kind   ActionKind
	Reason string
}

// Config carries the only tunable the decision needs.
type Config struct {
	// Retries is the maximum number of ReRequestCheck retries for a concluded failure
	// before the PR is skipped. The default 0 means "red means red": a concluded
	// failure de-labels immediately.
	Retries int
}

// Decide maps one candidate PR's State to the next Action. It is pure: no I/O, no
// clock, no globals.
//
// Ordering is load-bearing:
//   - Conflict and Blocked are terminal Skips regardless of check state.
//   - !UpToDate is handled BEFORE any check decision, so a check conclusion is only
//     ever acted on for a branch that already contains the current base tip. This is
//     what makes "never act on a check tested against a stale base" hold.
//   - A concluded failure retries while Attempts < Retries, otherwise Skips.
//   - None and Pending wait.
//
// INVARIANT (asserted exhaustively in the tests): Decide returns ActMerge ONLY when
// Check == CheckSuccess && UpToDate && Mergeable == MergeClean. No None, Pending, or
// Failure state, and no !UpToDate or non-clean state, can fall through to a merge.
func Decide(s State, cfg Config) Action {
	switch {
	case s.Mergeable == MergeConflict:
		return Action{ActSkip, "branch conflicts with base; rebase and re-add the queue label"}
	case s.Mergeable == MergeBlocked:
		// Safe to Skip ONLY under the MergeBlocked invariant above (--check equals the
		// required-check set). frens honors it with its single "ci" check.
		return Action{ActSkip, "merge blocked by branch protection; satisfy required reviews or approvals, then re-add the queue label"}
	case !s.UpToDate:
		return Action{Kind: ActUpdateBranch}
	case s.Check == CheckFailure && s.Attempts < cfg.Retries:
		return Action{Kind: ActReRequestCheck}
	case s.Check == CheckFailure:
		return Action{ActSkip, "required check failed on the up-to-date branch"}
	case s.Check == CheckNone, s.Check == CheckPending:
		return Action{Kind: ActWaitCheck}
	case s.Check == CheckSuccess:
		return Action{Kind: ActMerge}
	default:
		// Unreachable: CheckState is exhaustively handled above. Be conservative and
		// wait rather than take any destructive action.
		return Action{Kind: ActWaitCheck}
	}
}
