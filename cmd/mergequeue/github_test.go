package main

import (
	"errors"
	"testing"
)

func TestMapMergeable(t *testing.T) {
	cases := map[string]Mergeable{
		"DIRTY":    MergeConflict,
		"BLOCKED":  MergeBlocked,
		"CLEAN":    MergeClean,
		"UNSTABLE": MergeClean,
		"BEHIND":   MergeClean, // up-to-dateness is computed from merge-base, not from here
		"UNKNOWN":  MergeClean,
		"":         MergeClean,
	}
	for in, want := range cases {
		if got := mapMergeable(in); got != want {
			t.Errorf("mapMergeable(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestCheckStateFor(t *testing.T) {
	rollup := []rollupEntry{
		{Name: "lint", Status: "COMPLETED", Conclusion: "SUCCESS"},
		{Context: "legacy", State: "PENDING"},
		{Name: "ci", Status: "IN_PROGRESS"},
	}
	if got := checkStateFor(rollup, "ci"); got != CheckPending {
		t.Errorf("ci in progress: got %v, want Pending", got)
	}
	if got := checkStateFor(rollup, "lint"); got != CheckSuccess {
		t.Errorf("lint success: got %v, want Success", got)
	}
	if got := checkStateFor(rollup, "legacy"); got != CheckPending {
		t.Errorf("legacy status pending: got %v, want Pending", got)
	}
	if got := checkStateFor(rollup, "absent"); got != CheckNone {
		t.Errorf("absent check: got %v, want None", got)
	}
}

func TestCheckStateMapping(t *testing.T) {
	cases := []struct {
		e    rollupEntry
		want CheckState
	}{
		{rollupEntry{Status: "COMPLETED", Conclusion: "SUCCESS"}, CheckSuccess},
		{rollupEntry{Status: "COMPLETED", Conclusion: "NEUTRAL"}, CheckSuccess},
		{rollupEntry{Status: "COMPLETED", Conclusion: "SKIPPED"}, CheckSuccess},
		{rollupEntry{Status: "COMPLETED", Conclusion: "FAILURE"}, CheckFailure},
		{rollupEntry{Status: "COMPLETED", Conclusion: "TIMED_OUT"}, CheckFailure},
		{rollupEntry{Status: "COMPLETED", Conclusion: "CANCELLED"}, CheckFailure},
		{rollupEntry{Status: "COMPLETED", Conclusion: ""}, CheckPending},
		{rollupEntry{Status: "QUEUED"}, CheckPending},
		{rollupEntry{Status: "IN_PROGRESS"}, CheckPending},
		{rollupEntry{State: "SUCCESS"}, CheckSuccess},
		{rollupEntry{State: "FAILURE"}, CheckFailure},
		{rollupEntry{State: "ERROR"}, CheckFailure},
		{rollupEntry{State: "PENDING"}, CheckPending},
	}
	for _, c := range cases {
		if got := c.e.checkState(); got != c.want {
			t.Errorf("checkState(%+v) = %v, want %v", c.e, got, c.want)
		}
	}
}

func newProc(w *fakeWorld) *processor {
	return &processor{
		cfg: runConfig{Base: w.base, Check: w.checkName, Label: "queue:ready", Retries: 0},
		run: w,
	}
}

func TestReadState(t *testing.T) {
	w := &fakeWorld{base: "main", baseSHA: "base1", checkName: "ci"}
	pr := &fakePR{number: 7, headRef: "feat", headSHA: "head1", merge: "CLEAN", check: CheckSuccess, upToDate: true}
	w.prs = []*fakePR{pr}
	st, sha, baseRef, err := newProc(w).readState(prInput{Number: 7, HeadRefName: "feat"})
	if err != nil {
		t.Fatal(err)
	}
	if sha != "head1" {
		t.Errorf("headSHA = %q, want head1", sha)
	}
	if baseRef != "main" {
		t.Errorf("baseRef = %q, want main", baseRef)
	}
	want := State{Check: CheckSuccess, UpToDate: true, Mergeable: MergeClean}
	if st != want {
		t.Errorf("readState = %+v, want %+v", st, want)
	}
}

func TestReadStateBehind(t *testing.T) {
	w := &fakeWorld{base: "main", baseSHA: "base1", checkName: "ci"}
	pr := &fakePR{number: 7, headRef: "feat", headSHA: "head1", merge: "BEHIND", check: CheckSuccess, upToDate: false}
	w.prs = []*fakePR{pr}
	st, _, _, err := newProc(w).readState(prInput{Number: 7, HeadRefName: "feat"})
	if err != nil {
		t.Fatal(err)
	}
	if st.UpToDate {
		t.Error("expected UpToDate=false for a behind PR (computed from merge-base)")
	}
	if st.Mergeable != MergeClean {
		t.Errorf("BEHIND should map to Clean mergeable, got %v", st.Mergeable)
	}
}

func TestReadyPRsFiltersBase(t *testing.T) {
	w := &fakeWorld{base: "main", baseSHA: "base1", checkName: "ci"}
	w.prs = []*fakePR{{number: 5, createdAt: "2026-12-07T09:00:00Z", headRef: "f", headSHA: "h"}}
	prs, err := newProc(w).readyPRs()
	if err != nil {
		t.Fatal(err)
	}
	if len(prs) != 1 || prs[0].Number != 5 {
		t.Fatalf("expected the one ready PR, got %v", prs)
	}
	if !w.hasCall("gh pr list --base main") {
		t.Errorf("readyPRs must filter selection by base; calls: %v", w.calls)
	}
}

func TestActionCommands(t *testing.T) {
	w := &fakeWorld{base: "main", baseSHA: "base1", checkName: "ci"}
	w.prs = []*fakePR{{number: 42, headRef: "feat", headSHA: "deadbeef"}}
	p := newProc(w)
	pr := prInput{Number: 42, HeadRefName: "feat", HeadRefOid: "deadbeef"}

	if err := p.updateBranch(pr); err != nil {
		t.Fatal(err)
	}
	if !w.hasCall("gh pr update-branch 42") {
		t.Error("updateBranch should call gh pr update-branch 42")
	}
	if err := p.merge(pr, "deadbeef"); err != nil {
		t.Fatal(err)
	}
	if !w.hasCall("gh pr merge 42 --merge --delete-branch --match-head-commit deadbeef") {
		t.Errorf("merge should pin --match-head-commit; calls: %v", w.calls)
	}
}

func TestSkipRemovesLabelThenComments(t *testing.T) {
	w := &fakeWorld{base: "main", baseSHA: "base1", checkName: "ci"}
	w.prs = []*fakePR{{number: 42, headRef: "feat", headSHA: "h"}}
	p := newProc(w)
	if err := p.skip(prInput{Number: 42}, "because reasons"); err != nil {
		t.Fatal(err)
	}
	if !w.hasCall("gh pr edit 42 --remove-label queue:ready") {
		t.Error("skip should remove the label")
	}
	if !w.hasCall("gh pr comment 42 --body because reasons") {
		t.Errorf("skip should comment the reason; calls: %v", w.calls)
	}
}

func TestIsReconverge(t *testing.T) {
	reconverge := []string{
		"Pull request is not mergeable",
		"Base branch was modified. Review and try the merge again.",
		"the head sha did not match",
		"required status check is expected",
	}
	for _, msg := range reconverge {
		err := &cmdError{name: "gh", args: []string{"pr", "merge"}, stderr: msg}
		if !isReconverge(err) {
			t.Errorf("expected reconverge for %q", msg)
		}
	}
	// A generic error (for example auth) must NOT be treated as reconverge.
	if isReconverge(&cmdError{name: "gh", stderr: "HTTP 401: Bad credentials"}) {
		t.Error("auth failure must not be classified as reconverge")
	}
	if isReconverge(errors.New("plain error")) {
		t.Error("a non-cmdError must not be classified as reconverge")
	}
}
