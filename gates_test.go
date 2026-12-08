package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGateRecordRoundTrip(t *testing.T) {
	for _, g := range []GateRecord{
		{Role: "gates", Name: "schema-check", Kind: "schema", Created: "2026-12-07T17:00:00Z"},
		{Role: "hub", Name: "rebuild-point", Kind: "rebuild", Created: "2026-12-07T17:01:00Z", Released: true,
			Directive: "scrap the enum approach;\nuse a tagged union instead"},
		{Role: "qa", Name: "plain", Kind: "plain", Created: "2026-12-07T17:02:00Z"},
	} {
		got, err := parseGate(formatGate(g))
		if err != nil {
			t.Fatalf("parseGate(formatGate(%+v)) errored: %v", g, err)
		}
		if got != g {
			t.Errorf("round-trip mismatch:\n got  %+v\n want %+v", got, g)
		}
	}
}

func TestParseGateMalformed(t *testing.T) {
	for _, in := range []string{"", "not a gate", "name: no-role\nkind: schema\n"} {
		if _, err := parseGate(in); err == nil {
			t.Errorf("parseGate(%q) = nil error, want error (no role)", in)
		}
	}
}

func TestStillGated(t *testing.T) {
	if !stillGated(GateRecord{Released: false}) {
		t.Error("a non-released gate should still hold")
	}
	if stillGated(GateRecord{Released: true}) {
		t.Error("a released gate should not hold")
	}
}

// The ping to the PM must be catchable by attention.go's existing matchers with
// no change to that file: the `blocked` matcher keys on "is blocked" and the
// `lead` matcher on the "→ lead:" line shape the hub produces for a say to lead.
// This pins that cross-file contract so a reword of gatePingLine can't silently
// break `frens wait --for blocked`/`lead` on a gate.
func TestGatePingLineMatchesExistingWaiters(t *testing.T) {
	for _, kind := range []string{"schema", "rebuild", "plain"} {
		g := GateRecord{Role: "gates", Name: "schema-check", Kind: kind}
		// The exact channel line the drain writes for `say gates lead <ping>`.
		line := "gates → lead: " + gatePingLine(g)
		if !waitMatch([]string{"blocked"}, line, "lead") {
			t.Errorf("kind %q: gate ping not caught by --for blocked: %q", kind, line)
		}
		if !waitMatch([]string{"lead"}, line, "lead") {
			t.Errorf("kind %q: gate ping not caught by --for lead: %q", kind, line)
		}
	}
}

func TestGateTimeoutNote(t *testing.T) {
	note := gateTimeoutNote("schema-check", 30*time.Second)
	for _, want := range []string{"schema-check", "timed out", "30s"} {
		if !strings.Contains(note, want) {
			t.Errorf("gateTimeoutNote missing %q: %q", want, note)
		}
	}
	// It must satisfy the existing `blocked` matcher once the hub records it as a
	// blocked status ("<role> is blocked: <note>"), so a timed-out gate is still
	// catchable by `frens wait --for blocked`.
	if !waitMatch([]string{"blocked"}, "gates is blocked: "+note, "lead") {
		t.Errorf("timeout note not caught by --for blocked: %q", note)
	}
}

// writeGate must be atomic: a reader never sees a partial record, and no temp
// file is left behind on success. We can at least assert the record reads back
// intact, an overwrite replaces it cleanly, and the gates dir holds only the
// single `<role>.gate` file afterwards (no stray *.tmp).
func TestWriteGateAtomicNoTempLeftover(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := Run{Run: "gate-atomic"}
	first := GateRecord{Role: "gates", Name: "schema-check", Kind: "schema", Created: "t1"}
	if err := writeGate(r, first); err != nil {
		t.Fatal(err)
	}
	second := first
	second.Released = true
	second.Directive = "go"
	if err := writeGate(r, second); err != nil {
		t.Fatal(err)
	}
	got, ok := readGate(r, "gates")
	if !ok || got != second {
		t.Fatalf("after overwrite: ok=%v got=%+v want=%+v", ok, got, second)
	}
	entries, err := os.ReadDir(gatesDir(r))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 1 || names[0] != "gates.gate" {
		t.Errorf("gates dir should hold only gates.gate, has %v", names)
	}
}

func TestGateKind(t *testing.T) {
	for _, tc := range []struct {
		schema, rebuild bool
		want            string
	}{
		{false, false, "plain"},
		{true, false, "schema"},
		{false, true, "rebuild"},
	} {
		if got := gateKind(tc.schema, tc.rebuild); got != tc.want {
			t.Errorf("gateKind(%t, %t) = %q, want %q", tc.schema, tc.rebuild, got, tc.want)
		}
	}
}

func TestAtoiPositive(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int
	}{
		{"", -1}, {"0", 0}, {"42", 42}, {"-3", -1}, {"3x", -1}, {"007", 7},
	} {
		if got := atoiPositive(tc.in); got != tc.want {
			t.Errorf("atoiPositive(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

// waitForRelease returns as soon as the record flips to released. A goroutine
// writing the released record stands in for the PM's `frens release`.
func TestWaitForReleaseObservesRelease(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := Run{Run: "gate-wait"}
	g := GateRecord{Role: "gates", Name: "schema-check", Kind: "schema", Created: "now"}
	if err := writeGate(r, g); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(30 * time.Millisecond)
		g.Released = true
		g.Directive = "ship it"
		_ = writeGate(r, g)
	}()
	got, ok := waitForRelease(gatePath(r, "gates"), time.Now().Add(2*time.Second), 5*time.Millisecond)
	if !ok {
		t.Fatal("waitForRelease timed out before the release landed")
	}
	if got.Directive != "ship it" {
		t.Errorf("released record directive = %q, want %q", got.Directive, "ship it")
	}
}

// A gate still held past its deadline is a timeout, not a release.
func TestWaitForReleaseTimesOut(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := Run{Run: "gate-timeout"}
	if err := writeGate(r, GateRecord{Role: "gates", Name: "n", Kind: "plain", Created: "now"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := waitForRelease(gatePath(r, "gates"), time.Now().Add(20*time.Millisecond), 5*time.Millisecond); ok {
		t.Error("waitForRelease reported a release for a gate that was never released")
	}
}

// End-to-end of the state transitions through the real run-dir helpers (no panes):
// create a gate, confirm it holds, release it, confirm it no longer holds and a
// second release is a no-op.
func TestReadGateReleaseCycle(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := Run{Run: "gate-cycle"}
	if err := writeGate(r, GateRecord{Role: "gates", Name: "schema-check", Kind: "schema", Created: "now"}); err != nil {
		t.Fatal(err)
	}
	g, ok := readGate(r, "gates")
	if !ok || !stillGated(g) {
		t.Fatalf("fresh gate should be present and holding: ok=%v g=%+v", ok, g)
	}
	g.Released = true
	if err := writeGate(r, g); err != nil {
		t.Fatal(err)
	}
	g2, ok := readGate(r, "gates")
	if !ok || stillGated(g2) {
		t.Fatalf("released gate should be present but not holding: ok=%v g=%+v", ok, g2)
	}
	if _, ok := readGate(r, "never-gated"); ok {
		t.Error("readGate for a role with no record should report absent")
	}
	_ = os.Remove(gatePath(r, "gates"))
}

// Full live wiring of the feature in-process, over the real push transport (a
// stubbed `rex` that spools frames to a file) and the real single-writer drain:
// a probe runs `frens gate`, the hub folds the frames (roster → gated:<name>, the
// PM's inbox gets the ping, the channel line is catchable by `frens wait`), then
// `frens release` flips the gate and the blocked `frens gate` returns. This is the
// acceptance e2e minus live panes — same code paths, deterministic in CI.
func TestGateReleaseLiveWiring(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	// Stubbed rex: spool each delivered frame (text + a newline on the enter key)
	// to $WIRE, exactly like TestPushChunkRoundTrip.
	const rex = `#!/bin/sh
case "$1" in
	send) printf '%s' "$4" >> "$WIRE" ;;
	send-key) [ "$4" = enter ] && printf '\n' >> "$WIRE" ;;
	*) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "rex"), []byte(rex), 0o755); err != nil {
		t.Fatal(err)
	}
	wire := filepath.Join(dir, "wire")
	t.Setenv("WIRE", wire)
	t.Setenv("PATH", dir)
	t.Setenv("FRENS_ME", "probe")

	r := Run{Run: "gate-live", HubBlock: "test-hub"}
	// The inbox dir is created by `frens init` (launch.go); mirror that here so the
	// drain's say-to-lead ping lands in the PM's inbox as it would live.
	if err := os.MkdirAll(filepath.Join(runDir(r.Run), "inbox"), 0o755); err != nil {
		t.Fatal(err)
	}
	saveRun(r)
	saveRoster(r, []Member{{Role: "probe", Harness: "sh", Block: "probe-blk", Status: "working"}})

	// The probe gates and BLOCKS; run it off the test goroutine.
	done := make(chan struct{})
	go func() {
		defer close(done)
		cmdGate([]string{"schema-check", "--schema", "--timeout", "10", "--run", r.Run})
	}()

	// Wait for the probe's two frames (status + say-lead) to land on the wire.
	frames := awaitWireLines(t, wire, 2)
	members := loadRoster(r)
	pending := map[string][]pendingMsg{}
	chunks := map[string]*chunkReasm{}
	for _, line := range frames {
		members = drainLine(r, members, pending, chunks, line)
	}

	// Roster status set through the existing status path.
	if got := memberStatus(members, "probe"); got != "gated:schema-check" {
		t.Errorf("roster status = %q, want %q", got, "gated:schema-check")
	}
	// The PM's inbox got the ping.
	leadInbox := readFileString(t, filepath.Join(runDir(r.Run), "inbox", "lead.log"))
	if !strings.Contains(leadInbox, "is blocked at gate") {
		t.Errorf("lead inbox missing the gate ping: %q", leadInbox)
	}
	// The channel line the PM would catch with `frens wait`.
	channel := readFileString(t, channelPath(r))
	var sawCatchable bool
	for _, line := range strings.Split(channel, "\n") {
		if strings.Contains(line, "→ lead:") && waitMatch([]string{"blocked"}, line, "lead") {
			sawCatchable = true
		}
	}
	if !sawCatchable {
		t.Errorf("no channel line catchable by --for blocked:\n%s", channel)
	}

	// The probe must still be blocked until the PM releases it.
	select {
	case <-done:
		t.Fatal("probe returned before release")
	case <-time.After(50 * time.Millisecond):
	}

	// PM releases; the blocked gate call should return promptly.
	cmdRelease([]string{"probe", "schema-check", "--run", r.Run})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("probe did not proceed after release")
	}

	// Release flipped the gate record and pushed a working-status frame.
	if g, ok := readGate(r, "probe"); !ok || stillGated(g) {
		t.Errorf("gate record not released after cmdRelease: ok=%v g=%+v", ok, g)
	}
	rel := awaitWireLines(t, wire, 3)
	members = drainLine(r, members, pending, chunks, rel[2])
	if got := memberStatus(members, "probe"); got != "working" {
		t.Errorf("roster status after release = %q, want working", got)
	}
}

func awaitWireLines(t *testing.T, path string, n int) []string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if data, err := os.ReadFile(path); err == nil {
			if trimmed := strings.TrimRight(string(data), "\n"); trimmed != "" {
				lines := strings.Split(trimmed, "\n")
				if len(lines) >= n {
					return lines
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("wire did not reach %d lines in time", n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func memberStatus(members []Member, role string) string {
	for _, m := range members {
		if m.Role == role {
			return m.Status
		}
	}
	return ""
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return string(data)
}
