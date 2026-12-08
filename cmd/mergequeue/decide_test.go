package main

import "testing"

// The decision core is small and safety-critical, so the tests drive it over the FULL
// State cross-product rather than a few hand-picked cases.
var (
	allChecks     = []CheckState{CheckNone, CheckPending, CheckSuccess, CheckFailure}
	allMergeables = []Mergeable{MergeClean, MergeConflict, MergeBlocked}
	allUpToDate   = []bool{false, true}
	allAttempts   = []int{0, 1, 2}
	allRetries    = []int{0, 1, 2}
)

// expected is an INDEPENDENT reference implementation of the decision table from the
// design, used to cross-check Decide over every State. If this and Decide ever
// disagree, one of them is wrong.
func expected(s State, cfg Config) ActionKind {
	switch {
	case s.Mergeable == MergeConflict:
		return ActSkip
	case s.Mergeable == MergeBlocked:
		return ActSkip
	case !s.UpToDate:
		return ActUpdateBranch
	case s.Check == CheckFailure && s.Attempts < cfg.Retries:
		return ActReRequestCheck
	case s.Check == CheckFailure:
		return ActSkip
	case s.Check == CheckNone || s.Check == CheckPending:
		return ActWaitCheck
	default: // CheckSuccess
		return ActMerge
	}
}

func forEachState(fn func(s State, cfg Config)) {
	for _, chk := range allChecks {
		for _, mrg := range allMergeables {
			for _, utd := range allUpToDate {
				for _, att := range allAttempts {
					for _, ret := range allRetries {
						fn(State{Check: chk, Mergeable: mrg, UpToDate: utd, Attempts: att}, Config{Retries: ret})
					}
				}
			}
		}
	}
}

// TestDecideMatchesTable checks Decide against the independent reference over the full
// cross-product.
func TestDecideMatchesTable(t *testing.T) {
	forEachState(func(s State, cfg Config) {
		if got, want := Decide(s, cfg).Kind, expected(s, cfg); got != want {
			t.Errorf("Decide(%+v, %+v).Kind = %v, want %v", s, cfg, got, want)
		}
	})
}

// TestMergeOnlyOnSuccess is the core safety invariant: a merge is decided ONLY for a
// clean, up-to-date PR whose required check concluded success. No None/Pending/Failure
// state, and no !UpToDate or non-clean state, may yield a merge.
func TestMergeOnlyOnSuccess(t *testing.T) {
	forEachState(func(s State, cfg Config) {
		if Decide(s, cfg).Kind == ActMerge {
			if !(s.Check == CheckSuccess && s.UpToDate && s.Mergeable == MergeClean) {
				t.Errorf("Decide(%+v, %+v) returned Merge for a non-(success+uptodate+clean) state", s, cfg)
			}
		}
	})
}

// TestSuccessCleanUpToDateAlwaysMerges is the converse: whenever the PR is clean,
// up-to-date, and green, Decide merges, regardless of Attempts or Retries.
func TestSuccessCleanUpToDateAlwaysMerges(t *testing.T) {
	for _, att := range allAttempts {
		for _, ret := range allRetries {
			s := State{Check: CheckSuccess, UpToDate: true, Mergeable: MergeClean, Attempts: att}
			if got := Decide(s, Config{Retries: ret}).Kind; got != ActMerge {
				t.Errorf("Decide(%+v, retries=%d) = %v, want Merge", s, ret, got)
			}
		}
	}
}

// TestNoneAndPendingBothWait: a clean, up-to-date PR with no conclusion yet must wait,
// whether the check has not reported (None) or is still running (Pending). Neither may
// fall through to Merge.
func TestNoneAndPendingBothWait(t *testing.T) {
	for _, chk := range []CheckState{CheckNone, CheckPending} {
		s := State{Check: chk, UpToDate: true, Mergeable: MergeClean}
		if got := Decide(s, Config{}).Kind; got != ActWaitCheck {
			t.Errorf("Decide(check=%v) = %v, want WaitCheck", chk, got)
		}
	}
}

// TestFailureRetryBudget: an up-to-date clean PR whose check concluded failure
// re-requests the check while Attempts < Retries, then skips once the budget is spent.
// The retry is ReRequestCheck, never UpdateBranch (a no-op when already up to date) and
// never WaitCheck (which would just re-observe the same failure).
func TestFailureRetryBudget(t *testing.T) {
	base := State{Check: CheckFailure, UpToDate: true, Mergeable: MergeClean}

	// Default (Retries 0): a real red skips immediately, no retry.
	if got := Decide(base, Config{Retries: 0}).Kind; got != ActSkip {
		t.Errorf("failure with retries=0: got %v, want Skip", got)
	}

	// Retries 2: attempts 0 and 1 re-request; attempt 2 (budget spent) skips.
	want := map[int]ActionKind{0: ActReRequestCheck, 1: ActReRequestCheck, 2: ActSkip}
	for att, exp := range want {
		s := base
		s.Attempts = att
		if got := Decide(s, Config{Retries: 2}).Kind; got != exp {
			t.Errorf("failure retries=2 attempts=%d: got %v, want %v", att, got, exp)
		}
	}
}

// TestUpdateBeforeCheck: a behind PR is updated before ANY check decision, even when
// its (stale) check already shows success or failure. A green check on a stale base
// must never shortcut to Merge.
func TestUpdateBeforeCheck(t *testing.T) {
	for _, chk := range allChecks {
		s := State{Check: chk, UpToDate: false, Mergeable: MergeClean}
		if got := Decide(s, Config{Retries: 2}).Kind; got != ActUpdateBranch {
			t.Errorf("behind PR with check=%v: got %v, want UpdateBranch", chk, got)
		}
	}
}

// TestConflictSkipsWithReason: a conflicting branch is a terminal Skip regardless of
// check or up-to-dateness, and the Skip carries a comment reason.
func TestConflictSkipsWithReason(t *testing.T) {
	for _, chk := range allChecks {
		for _, utd := range allUpToDate {
			s := State{Check: chk, Mergeable: MergeConflict, UpToDate: utd}
			got := Decide(s, Config{Retries: 2})
			if got.Kind != ActSkip {
				t.Errorf("conflict check=%v uptodate=%v: got %v, want Skip", chk, utd, got.Kind)
			}
			if got.Reason == "" {
				t.Error("conflict Skip must carry a reason")
			}
		}
	}
}

// TestBlockedSkipAssumesAggregateGate documents and pins the Blocked -> Skip decision
// AND its assumption. Blocked -> Skip is correct ONLY under the invariant that the
// queue's --check equals branch protection's required-check set (frens: the single
// "ci"; a multi-check repo: one aggregate gate). Under that invariant BLOCKED can only
// mean a real block (missing review), so de-labeling is the right call. If a porter
// instead points --check at one of several required contexts, BLOCKED would also fire
// for a required sibling merely PENDING and this Skip would wrongly evict a healthy PR.
// That failure mode lives in the porting guide's Prerequisites, not in this core.
func TestBlockedSkipAssumesAggregateGate(t *testing.T) {
	for _, chk := range allChecks {
		for _, utd := range allUpToDate {
			s := State{Check: chk, Mergeable: MergeBlocked, UpToDate: utd}
			got := Decide(s, Config{Retries: 2})
			if got.Kind != ActSkip {
				t.Errorf("blocked check=%v uptodate=%v: got %v, want Skip", chk, utd, got.Kind)
			}
			if got.Reason == "" {
				t.Error("blocked Skip must carry a reason")
			}
		}
	}
}

// TestActionKindString guards the human-facing names used in dry-run output.
func TestActionKindString(t *testing.T) {
	want := map[ActionKind]string{
		ActSkip:           "Skip",
		ActUpdateBranch:   "UpdateBranch",
		ActWaitCheck:      "WaitCheck",
		ActReRequestCheck: "ReRequestCheck",
		ActMerge:          "Merge",
	}
	for k, s := range want {
		if got := k.String(); got != s {
			t.Errorf("ActionKind(%d).String() = %q, want %q", k, got, s)
		}
	}
}
