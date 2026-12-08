package main

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"
)

// driveProc builds a processor over a fake world with an injected clock (no real sleeping).
func driveProc(w *fakeWorld, retries int, timeout, poll time.Duration) *processor {
	var elapsed time.Duration
	start := time.Unix(0, 0)
	return &processor{
		cfg:   runConfig{Base: w.base, Check: w.checkName, Label: "queue:ready", Retries: retries, Timeout: timeout, Poll: poll},
		run:   w,
		out:   io.Discard,
		sleep: func(d time.Duration) { elapsed += d },
		now:   func() time.Time { return start.Add(elapsed) },
	}
}

func world1(pr *fakePR) *fakeWorld {
	return &fakeWorld{base: "main", baseSHA: "base1", checkName: "ci", prs: []*fakePR{pr}}
}

func TestDriveMergesCleanGreen(t *testing.T) {
	w := world1(&fakePR{number: 1, headRef: "f", headSHA: "h1", merge: "CLEAN", check: CheckSuccess, upToDate: true})
	oc, err := driveProc(w, 0, time.Minute, time.Millisecond).drivePR(prInput{Number: 1, HeadRefName: "f"})
	if err != nil {
		t.Fatal(err)
	}
	if oc != outcomeMerged {
		t.Fatalf("outcome = %v, want merged", oc)
	}
	if !w.hasCall("gh pr merge 1 --merge --delete-branch --match-head-commit h1") {
		t.Errorf("merge not pinned to head SHA; calls: %v", w.calls)
	}
}

func TestDriveUpdatesThenMerges(t *testing.T) {
	pr := &fakePR{number: 1, headRef: "f", headSHA: "h1", merge: "BEHIND", check: CheckSuccess, upToDate: false}
	w := world1(pr)
	w.onUpdate = func(p *fakePR) { p.upToDate = true; p.headSHA = "h2"; p.merge = "CLEAN"; p.check = CheckPending }
	w.onView = func(p *fakePR) {
		if p.check == CheckPending && p.pollCount >= 3 {
			p.check = CheckSuccess
		}
	}
	oc, err := driveProc(w, 0, 10*time.Second, time.Millisecond).drivePR(prInput{Number: 1, HeadRefName: "f"})
	if err != nil {
		t.Fatal(err)
	}
	if oc != outcomeMerged {
		t.Fatalf("outcome = %v, want merged", oc)
	}
	if !w.hasCall("gh pr update-branch 1") {
		t.Error("expected an update-branch before merge")
	}
	if !w.hasCall("gh pr merge 1 --merge --delete-branch --match-head-commit h2") {
		t.Errorf("merge should pin the NEW head SHA h2; calls: %v", w.calls)
	}
}

func TestDriveSkipsOnFailureNoRetry(t *testing.T) {
	w := world1(&fakePR{number: 1, headRef: "f", headSHA: "h1", merge: "CLEAN", check: CheckFailure, upToDate: true})
	oc, err := driveProc(w, 0, time.Minute, time.Millisecond).drivePR(prInput{Number: 1, HeadRefName: "f"})
	if err != nil {
		t.Fatal(err)
	}
	if oc != outcomeSkipped {
		t.Fatalf("outcome = %v, want skipped", oc)
	}
	if len(w.skipped) != 1 || w.skipped[0] != 1 {
		t.Errorf("expected PR 1 skipped, got %v", w.skipped)
	}
	if w.hasCall("gh pr merge") {
		t.Error("a failed check must never merge")
	}
}

func TestDriveRetryThenMerge(t *testing.T) {
	pr := &fakePR{number: 1, headRef: "f", headSHA: "h1", merge: "CLEAN", check: CheckFailure, upToDate: true}
	w := world1(pr)
	// First read is the failure that triggers the retry; after the rerun, the check goes green.
	w.onView = func(p *fakePR) {
		if p.pollCount >= 2 {
			p.check = CheckSuccess
		}
	}
	oc, err := driveProc(w, 1, time.Minute, time.Millisecond).drivePR(prInput{Number: 1, HeadRefName: "f"})
	if err != nil {
		t.Fatal(err)
	}
	if oc != outcomeMerged {
		t.Fatalf("outcome = %v, want merged", oc)
	}
	if !w.hasCall("gh run rerun 999 --failed") {
		t.Errorf("expected a check re-run; calls: %v", w.calls)
	}
}

func TestDriveRetryExhaustedSkips(t *testing.T) {
	// Check stays red across reads; with retries=1 we re-run once, then skip.
	w := world1(&fakePR{number: 1, headRef: "f", headSHA: "h1", merge: "CLEAN", check: CheckFailure, upToDate: true})
	oc, err := driveProc(w, 1, time.Minute, time.Millisecond).drivePR(prInput{Number: 1, HeadRefName: "f"})
	if err != nil {
		t.Fatal(err)
	}
	if oc != outcomeSkipped {
		t.Fatalf("outcome = %v, want skipped", oc)
	}
	reruns := 0
	for _, c := range w.calls {
		if strings.Contains(strings.Join(c, " "), "gh run rerun") {
			reruns++
		}
	}
	if reruns != 1 {
		t.Errorf("expected exactly one re-run before skipping, got %d", reruns)
	}
}

func TestDriveReconvergeOnMergeError(t *testing.T) {
	pr := &fakePR{number: 1, headRef: "f", headSHA: "h1", merge: "CLEAN", check: CheckSuccess, upToDate: true}
	w := world1(pr)
	calls := 0
	w.mergeErr = func(p *fakePR) error {
		calls++
		if calls == 1 {
			return &cmdError{name: "gh", args: []string{"pr", "merge"}, stderr: "Base branch was modified. Review and try the merge again."}
		}
		return nil // second attempt succeeds
	}
	oc, err := driveProc(w, 0, time.Minute, time.Millisecond).drivePR(prInput{Number: 1, HeadRefName: "f"})
	if err != nil {
		t.Fatal(err)
	}
	if oc != outcomeMerged {
		t.Fatalf("outcome = %v, want merged after re-converge", oc)
	}
	if len(w.skipped) != 0 {
		t.Errorf("a transient merge refusal must NOT skip the PR; skipped=%v", w.skipped)
	}
	if calls < 2 {
		t.Errorf("expected a second merge attempt after re-converge, got %d", calls)
	}
}

func TestDriveTimeoutSkips(t *testing.T) {
	// Check never concludes; WaitCheck times out, which must skip, never merge.
	w := world1(&fakePR{number: 1, headRef: "f", headSHA: "h1", merge: "CLEAN", check: CheckPending, upToDate: true})
	oc, err := driveProc(w, 0, 50*time.Millisecond, 10*time.Millisecond).drivePR(prInput{Number: 1, HeadRefName: "f"})
	if err != nil {
		t.Fatal(err)
	}
	if oc != outcomeSkipped {
		t.Fatalf("outcome = %v, want skipped on timeout", oc)
	}
	if w.hasCall("gh pr merge") {
		t.Error("a never-concluding check must never merge")
	}
}

func TestDriveConflictSkips(t *testing.T) {
	w := world1(&fakePR{number: 1, headRef: "f", headSHA: "h1", merge: "DIRTY", check: CheckNone, upToDate: true})
	oc, err := driveProc(w, 0, time.Minute, time.Millisecond).drivePR(prInput{Number: 1, HeadRefName: "f"})
	if err != nil {
		t.Fatal(err)
	}
	if oc != outcomeSkipped {
		t.Fatalf("outcome = %v, want skipped for a conflict", oc)
	}
}

func TestPlanLiveMutatesNothing(t *testing.T) {
	w := &fakeWorld{base: "main", baseSHA: "base1", checkName: "ci", prs: []*fakePR{
		{number: 1, headRef: "a", headSHA: "h1", createdAt: "2026-12-07T09:00:00Z", merge: "CLEAN", check: CheckSuccess, upToDate: true},
		{number: 2, headRef: "b", headSHA: "h2", createdAt: "2026-12-07T10:00:00Z", merge: "BEHIND", check: CheckSuccess, upToDate: false},
	}}
	var out bytes.Buffer
	p := driveProc(w, 0, time.Minute, time.Millisecond)
	p.out = &out
	if err := p.planLive(); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "LIVE PLAN (no mutations") {
		t.Errorf("missing live-plan header: %q", got)
	}
	if !strings.Contains(got, "PR #1 (a) [oldest ready] -> Merge") || !strings.Contains(got, "PR #2 (b) -> UpdateBranch on its turn") {
		t.Errorf("unexpected plan: %q", got)
	}
	if w.hasCall("gh pr merge") || w.hasCall("gh pr update-branch") || w.hasCall("gh pr edit") {
		t.Errorf("plan mode must not mutate; calls: %v", w.calls)
	}
}

func TestDriveDefersOnRetarget(t *testing.T) {
	// Listed with the base matching, then retargeted off base before drivePR read it.
	w := world1(&fakePR{number: 1, headRef: "f", headSHA: "h1", baseRef: "feature-x", merge: "CLEAN", check: CheckSuccess, upToDate: true})
	oc, err := driveProc(w, 0, time.Minute, time.Millisecond).drivePR(prInput{Number: 1, HeadRefName: "f"})
	if err != nil {
		t.Fatal(err)
	}
	if oc != outcomeDeferred {
		t.Fatalf("outcome = %v, want deferred", oc)
	}
	if w.hasCall("gh pr merge") {
		t.Error("a retargeted PR must never merge")
	}
	if len(w.skipped) != 0 {
		t.Errorf("a retarget must NOT de-label the PR; skipped=%v", w.skipped)
	}
}

func TestDrainSkipsDeferredAndMergesRest(t *testing.T) {
	// PR 1 (older) was retargeted off base; PR 2 is a clean, green PR on base.
	w := &fakeWorld{base: "main", baseSHA: "base1", checkName: "ci", prs: []*fakePR{
		{number: 1, headRef: "a", headSHA: "h1", createdAt: "2026-12-07T09:00:00Z", baseRef: "dev", merge: "CLEAN", check: CheckSuccess, upToDate: true},
		{number: 2, headRef: "b", headSHA: "h2", createdAt: "2026-12-07T10:00:00Z", merge: "CLEAN", check: CheckSuccess, upToDate: true},
	}}
	n, err := driveProc(w, 0, time.Minute, time.Millisecond).drain()
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("merged = %d, want 1 (the retargeted PR is deferred, not merged)", n)
	}
	if len(w.merged) != 1 || w.merged[0] != 2 {
		t.Errorf("expected only PR 2 merged, got %v", w.merged)
	}
	if len(w.skipped) != 0 {
		t.Errorf("the deferred PR must keep its label; skipped=%v", w.skipped)
	}
}

func TestDrainMergesAllReady(t *testing.T) {
	w := &fakeWorld{base: "main", baseSHA: "base1", checkName: "ci", prs: []*fakePR{
		{number: 1, headRef: "a", headSHA: "h1", createdAt: "2026-12-07T09:00:00Z", merge: "CLEAN", check: CheckSuccess, upToDate: true},
		{number: 2, headRef: "b", headSHA: "h2", createdAt: "2026-12-07T10:00:00Z", merge: "CLEAN", check: CheckSuccess, upToDate: true},
	}}
	n, err := driveProc(w, 0, time.Minute, time.Millisecond).drain()
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("merged = %d, want 2", n)
	}
	if len(w.merged) != 2 || w.merged[0] != 1 || w.merged[1] != 2 {
		t.Errorf("expected oldest-first merges [1 2], got %v", w.merged)
	}
}
