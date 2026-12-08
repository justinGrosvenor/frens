package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestRunRequiresCheck(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"--state-file", "testdata/queue.json"}, &out); err == nil {
		t.Error("expected an error when --check is missing")
	}
}

// TestRunRejectsExecuteWithStateFile: the offline state file cannot be combined with --execute.
func TestRunRejectsExecuteWithStateFile(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"--check", "ci", "--state-file", "testdata/queue.json", "--execute"}, &out); err == nil {
		t.Error("expected --execute + --state-file to be rejected")
	}
}

// TestRunOfflinePlanOnFixture is the offline dry-run proof: the decision pipeline runs over the
// committed fixture and prints the expected plan, mutating nothing and making no network calls.
func TestRunOfflinePlanOnFixture(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"--check", "ci", "--label", "queue:ready", "--state-file", "testdata/queue.json"}, &out); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	wantContains := []string{
		"DRY RUN (offline, no mutations)",
		"PR #101 (feat-parser) [oldest ready] -> Merge",
		"--match-head-commit 1111111111111111111111111111111111111111",
		"PR #102 (feat-render) -> UpdateBranch on its turn",
		"PR #103 (feat-flaky) -> Skip on its turn",
		"PR #104 (feat-conflict) -> Skip on its turn",
	}
	for _, w := range wantContains {
		if !strings.Contains(got, w) {
			t.Errorf("offline plan output missing %q\n---\n%s", w, got)
		}
	}
}

func TestRunOfflineEmptyQueue(t *testing.T) {
	dir := t.TempDir()
	empty := dir + "/empty.json"
	if err := os.WriteFile(empty, []byte("[]"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run([]string{"--check", "ci", "--state-file", empty}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "queue empty") {
		t.Errorf("expected empty-queue notice, got %q", out.String())
	}
}
