package main

import (
	"fmt"
	"strconv"
	"strings"
)

// fakePR models one PR's live state in the fake world. Actions mutate it so a test can script
// a realistic sequence (update -> check turns green -> merge).
type fakePR struct {
	number    int
	createdAt string
	headRef   string
	headSHA   string
	baseRef   string // target base; empty means the world's base (the common case)
	merge     string // mergeStateStatus: CLEAN | DIRTY | BLOCKED | BEHIND | UNSTABLE
	check     CheckState
	upToDate  bool
	pollCount int
}

// fakeWorld is a scriptable runner standing in for gh + git. It answers reads from the current
// PR state and mutates that state on actions, so the drive loop can be tested end to end.
type fakeWorld struct {
	base      string
	baseSHA   string
	checkName string
	prs       []*fakePR
	calls     [][]string
	merged    []int
	skipped   []int

	// Hooks to evolve state. onUpdate runs on gh pr update-branch; onView runs on every
	// gh pr view (a poll); mergeErr, if set and returning non-nil, fails the merge.
	onUpdate func(*fakePR)
	onView   func(*fakePR)
	mergeErr func(*fakePR) error
}

func (w *fakeWorld) byNumber(n int) *fakePR {
	for _, pr := range w.prs {
		if pr.number == n {
			return pr
		}
	}
	return nil
}

func (w *fakeWorld) remove(n int) {
	out := w.prs[:0]
	for _, pr := range w.prs {
		if pr.number != n {
			out = append(out, pr)
		}
	}
	w.prs = out
}

func (w *fakeWorld) listJSON() string {
	var b strings.Builder
	b.WriteByte('[')
	for i, pr := range w.prs {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"number":%d,"createdAt":%q,"headRefName":%q,"headRefOid":%q}`,
			pr.number, pr.createdAt, pr.headRef, pr.headSHA)
	}
	b.WriteByte(']')
	return b.String()
}

func (w *fakeWorld) viewJSON(pr *fakePR) string {
	rollup := ""
	switch pr.check {
	case CheckPending:
		rollup = fmt.Sprintf(`{"name":%q,"status":"IN_PROGRESS"}`, w.checkName)
	case CheckSuccess:
		rollup = fmt.Sprintf(`{"name":%q,"status":"COMPLETED","conclusion":"SUCCESS"}`, w.checkName)
	case CheckFailure:
		rollup = fmt.Sprintf(`{"name":%q,"status":"COMPLETED","conclusion":"FAILURE"}`, w.checkName)
	case CheckNone:
		rollup = "" // no entry for the required check yet
	}
	baseRef := pr.baseRef
	if baseRef == "" {
		baseRef = w.base
	}
	return fmt.Sprintf(`{"headRefOid":%q,"baseRefName":%q,"mergeStateStatus":%q,"statusCheckRollup":[%s]}`,
		pr.headSHA, baseRef, pr.merge, rollup)
}

func (w *fakeWorld) prByHeadSHA(sha string) *fakePR {
	for _, pr := range w.prs {
		if pr.headSHA == sha {
			return pr
		}
	}
	return nil
}

func (w *fakeWorld) run(name string, args ...string) (string, error) {
	w.calls = append(w.calls, append([]string{name}, args...))
	switch {
	case name == "git" && len(args) > 0 && args[0] == "fetch":
		return "", nil
	case name == "git" && len(args) > 0 && args[0] == "rev-parse":
		return w.baseSHA, nil
	case name == "git" && len(args) > 0 && args[0] == "merge-base":
		// args: merge-base <baseSHA> <headSHA>
		pr := w.prByHeadSHA(args[2])
		if pr != nil && pr.upToDate {
			return w.baseSHA, nil // base is an ancestor of head => up to date
		}
		return "different" + args[2], nil // not equal to baseSHA => behind
	case name == "gh" && args[0] == "pr" && args[1] == "list":
		return w.listJSON(), nil
	case name == "gh" && args[0] == "pr" && args[1] == "view":
		pr := w.byNumber(atoi(args[2]))
		if pr == nil {
			return "", fmt.Errorf("fake: no such pr %s", args[2])
		}
		pr.pollCount++
		if w.onView != nil {
			w.onView(pr)
		}
		return w.viewJSON(pr), nil
	case name == "gh" && args[0] == "pr" && args[1] == "update-branch":
		pr := w.byNumber(atoi(args[2]))
		if w.onUpdate != nil {
			w.onUpdate(pr)
		}
		return "", nil
	case name == "gh" && args[0] == "pr" && args[1] == "merge":
		pr := w.byNumber(atoi(args[2]))
		if w.mergeErr != nil {
			if err := w.mergeErr(pr); err != nil {
				return "", err
			}
		}
		w.merged = append(w.merged, pr.number)
		w.remove(pr.number)
		return "", nil
	case name == "gh" && args[0] == "pr" && args[1] == "edit":
		return "", nil // --remove-label
	case name == "gh" && args[0] == "pr" && args[1] == "comment":
		n := atoi(args[2])
		w.skipped = append(w.skipped, n)
		w.remove(n)
		return "", nil
	case name == "gh" && args[0] == "run" && args[1] == "list":
		return "999", nil
	case name == "gh" && args[0] == "run" && args[1] == "rerun":
		return "", nil
	}
	return "", fmt.Errorf("fake: unexpected command: %s %v", name, args)
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// hasCall reports whether the world saw a command whose joined form contains sub.
func (w *fakeWorld) hasCall(sub string) bool {
	for _, c := range w.calls {
		if strings.Contains(strings.Join(c, " "), sub) {
			return true
		}
	}
	return false
}
