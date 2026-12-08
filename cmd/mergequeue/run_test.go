package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestRunRequiresCheck(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"--dry-run", "--state-file", "testdata/queue.json"}, &out); err == nil {
		t.Error("expected an error when --check is missing")
	}
}

// TestRunRefusesLiveMode proves PR1 cannot merge: without --dry-run (or without a state
// file) the command refuses, because live mode is not wired yet.
func TestRunRefusesLiveMode(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"--check", "ci"}, &out); err == nil {
		t.Error("expected live mode to be refused in this build")
	}
	out.Reset()
	if err := run([]string{"--check", "ci", "--dry-run"}, &out); err == nil {
		t.Error("expected dry-run without a state file to be refused in this build")
	}
}

// TestRunDryRunOnFixture is the end-to-end dry-run proof: the decision pipeline runs
// over the committed fixture and prints the expected plan, mutating nothing.
func TestRunDryRunOnFixture(t *testing.T) {
	var out bytes.Buffer
	err := run([]string{"--check", "ci", "--label", "queue:ready", "--dry-run", "--state-file", "testdata/queue.json"}, &out)
	if err != nil {
		t.Fatal(err)
	}
	got := out.String()

	wantContains := []string{
		"DRY RUN (no mutations)",
		// #101 is oldest, clean, up-to-date, green -> a pinned Merge.
		"PR #101 (feat-parser) [oldest ready] -> Merge",
		"--match-head-commit 1111111111111111111111111111111111111111",
		// The rest are serialized follow-ups with their snapshot action.
		"PR #102 (feat-render) -> UpdateBranch on its turn",
		"PR #103 (feat-flaky) -> Skip on its turn",
		"PR #104 (feat-conflict) -> Skip on its turn",
	}
	for _, w := range wantContains {
		if !strings.Contains(got, w) {
			t.Errorf("dry-run output missing %q\n---\n%s", w, got)
		}
	}
}

// TestRunDryRunEmptyQueue reports a drained queue cleanly.
func TestRunDryRunEmptyQueue(t *testing.T) {
	dir := t.TempDir()
	empty := dir + "/empty.json"
	if err := os.WriteFile(empty, []byte("[]"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run([]string{"--check", "ci", "--dry-run", "--state-file", empty}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "queue empty") {
		t.Errorf("expected empty-queue notice, got %q", out.String())
	}
}
