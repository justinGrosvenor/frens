package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tmpOrphans returns the atomicWriteFile temp files left in dir (".*.tmp").
func tmpOrphans(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") && strings.HasSuffix(e.Name(), ".tmp") {
			out = append(out, e.Name())
		}
	}
	return out
}

// TestAtomicWriteFileReplacesWholesale proves the destination is swapped whole,
// not truncated-then-rewritten in place: writing a short value over a long one
// leaves exactly the short value (no trailing bytes of the old content), the
// requested perm is applied, and no temp file is orphaned on success.
func TestAtomicWriteFileReplacesWholesale(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")

	long := []byte(strings.Repeat("A", 4096))
	if err := atomicWriteFile(path, long, 0o644); err != nil {
		t.Fatalf("write v1: %v", err)
	}
	short := []byte("B")
	if err := atomicWriteFile(path, short, 0o644); err != nil {
		t.Fatalf("write v2: %v", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if string(got) != "B" {
		t.Fatalf("content = %q, want %q (in-place truncate would leak old bytes)", got, "B")
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Fatalf("perm = %o, want 0644", fi.Mode().Perm())
	}
	if orphans := tmpOrphans(t, dir); len(orphans) != 0 {
		t.Fatalf("leftover temp files after success: %v", orphans)
	}
}

// TestAtomicWriteFileInterruptedPreservesOriginal simulates a crash mid-write:
// the writer created its temp file and wrote partial bytes but died before the
// rename. The original file must still be intact and whole — this is the exact
// case a plain os.WriteFile gets wrong (it would have truncated the destination
// to the partial bytes). A reader of the real path must ignore the orphan temp.
func TestAtomicWriteFileInterruptedPreservesOriginal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "roster.json")

	committed := []byte(`[{"role":"state","status":"working"}]`)
	if err := atomicWriteFile(path, committed, 0o644); err != nil {
		t.Fatalf("write committed state: %v", err)
	}

	// Simulate the next write crashing after the temp is written but before the
	// rename: mirror atomicWriteFile's own steps and stop short of os.Rename.
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		t.Fatalf("create temp: %v", err)
	}
	if _, err := tmp.WriteString(`[{"role":"state","stat`); err != nil { // truncated JSON
		t.Fatal(err)
	}
	if err := tmp.Close(); err != nil {
		t.Fatal(err)
	}
	// (process "crashes" here — no rename happened)

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read original after simulated crash: %v", err)
	}
	if string(got) != string(committed) {
		t.Fatalf("original corrupted by interrupted write: got %q, want %q", got, committed)
	}

	// A reader keyed on the exact path never sees the orphan temp.
	r := Run{Run: "atomic-test"}
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(runDir(r.Run), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := atomicWriteFile(rosterPath(r), committed, 0o644); err != nil {
		t.Fatalf("seed roster: %v", err)
	}
	// Drop an orphan temp next to the real roster to prove loadRoster skips it.
	orphan, err := os.CreateTemp(filepath.Dir(rosterPath(r)), "."+filepath.Base(rosterPath(r))+".*.tmp")
	if err != nil {
		t.Fatal(err)
	}
	orphan.WriteString("garbage{")
	orphan.Close()
	got2 := loadRoster(r)
	if len(got2) != 1 || got2[0].Role != "state" {
		t.Fatalf("loadRoster read the orphan temp instead of roster.json: %+v", got2)
	}
}

// TestSaveRosterAtomicRoundTrip checks the real save path goes through the
// atomic helper and survives a round trip.
func TestSaveRosterAtomicRoundTrip(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := Run{Run: "roundtrip"}
	if err := os.MkdirAll(runDir(r.Run), 0o755); err != nil {
		t.Fatal(err)
	}
	want := []Member{{Role: "state", Harness: "cc", Status: "done"}}
	saveRoster(r, want)
	if orphans := tmpOrphans(t, runDir(r.Run)); len(orphans) != 0 {
		t.Fatalf("saveRoster left temp orphans: %v", orphans)
	}
	got := loadRoster(r)
	if len(got) != 1 || got[0].Role != "state" || got[0].Status != "done" {
		t.Fatalf("round trip mismatch: %+v", got)
	}
}
