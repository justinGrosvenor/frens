package main

import (
	"strings"
	"testing"
)

func TestParseQueueSortsOldestFirst(t *testing.T) {
	data := []byte(`[
	  {"number":2,"headRefName":"b","createdAt":"2026-12-07T11:00:00Z","upToDate":true,"mergeable":"CLEAN","check":"SUCCESS"},
	  {"number":1,"headRefName":"a","createdAt":"2026-12-07T10:00:00Z","upToDate":true,"mergeable":"CLEAN","check":"PENDING"}
	]`)
	prs, err := parseQueue(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(prs) != 2 || prs[0].Number != 1 || prs[1].Number != 2 {
		t.Fatalf("expected oldest-first [1,2], got %+v", prs)
	}
}

func TestToStateMapping(t *testing.T) {
	cases := []struct {
		in   prInput
		want State
	}{
		{prInput{Check: "SUCCESS", UpToDate: true, Mergeable: "CLEAN"}, State{Check: CheckSuccess, UpToDate: true, Mergeable: MergeClean}},
		{prInput{Check: "pending", Mergeable: "conflict", Attempts: 3}, State{Check: CheckPending, UpToDate: false, Mergeable: MergeConflict, Attempts: 3}},
		{prInput{Check: "", Mergeable: ""}, State{Check: CheckNone, Mergeable: MergeClean}},
		{prInput{Check: "FAILURE", Mergeable: "BLOCKED", UpToDate: true}, State{Check: CheckFailure, UpToDate: true, Mergeable: MergeBlocked}},
	}
	for _, c := range cases {
		got, err := c.in.toState()
		if err != nil {
			t.Fatalf("toState(%+v): %v", c.in, err)
		}
		if got != c.want {
			t.Errorf("toState(%+v) = %+v, want %+v", c.in, got, c.want)
		}
	}
}

func TestToStateRejectsUnknown(t *testing.T) {
	if _, err := (prInput{Number: 5, Check: "greenish", Mergeable: "CLEAN"}).toState(); err == nil {
		t.Error("expected error for unknown check value")
	}
	if _, err := (prInput{Number: 6, Check: "SUCCESS", Mergeable: "weird"}).toState(); err == nil {
		t.Error("expected error for unknown mergeable value")
	}
	if _, err := (prInput{Number: 7, Check: "SUCCESS", Mergeable: "CLEAN", Attempts: -1}).toState(); err == nil {
		t.Error("expected error for negative attempts")
	}
}

// TestPlanQueueDrivesOldestOnly checks that the oldest ready PR gets a concrete, pinned
// action and command, and that the rest are shown as serialized follow-ups.
func TestPlanQueueDrivesOldestOnly(t *testing.T) {
	cfg := runConfig{Base: "main", Check: "ci", Label: "queue:ready"}
	prs := []prInput{
		{Number: 1, HeadRefName: "a", HeadRefOid: "aaa", CreatedAt: "2026-12-07T10:00:00Z", UpToDate: true, Mergeable: "CLEAN", Check: "SUCCESS"},
		{Number: 2, HeadRefName: "b", HeadRefOid: "bbb", CreatedAt: "2026-12-07T11:00:00Z", UpToDate: true, Mergeable: "CLEAN", Check: "PENDING"},
	}
	plan, err := planQueue(cfg, prs)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan) != 2 {
		t.Fatalf("want 2 plan lines, got %d: %v", len(plan), plan)
	}
	if !strings.Contains(plan[0], "Merge") || !strings.Contains(plan[0], "gh pr merge 1 --merge --delete-branch --match-head-commit aaa") {
		t.Errorf("oldest PR line should drive a pinned Merge, got %q", plan[0])
	}
	if !strings.Contains(plan[1], "serialized") {
		t.Errorf("second PR line should note serialization, got %q", plan[1])
	}
}

// TestPlanQueuePropagatesParseError ensures a malformed PR aborts planning with an error
// rather than silently planning a wrong action.
func TestPlanQueuePropagatesParseError(t *testing.T) {
	cfg := runConfig{Base: "main", Check: "ci", Label: "queue:ready"}
	prs := []prInput{{Number: 9, Check: "bogus", Mergeable: "CLEAN"}}
	if _, err := planQueue(cfg, prs); err == nil {
		t.Error("expected planQueue to propagate a parse error for an unknown check")
	}
}
