package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

// stamp_test.go owns the dated-channel-stamp contract: the ONE parser
// (splitStamp), the date-aware recency check (withinWindow/recentMatch), the
// exact recent-scan/block-loop boundary (completeLen), and the mixed-file +
// timezone safety floors. It proves the two README caveats the stamp slice
// kills: the >24h same-time-of-day false-recent on a multiday run (dead by
// construction, now that the stamp carries a date and recency is now.Sub(t)),
// and that a half-written trailing record cannot be matched twice or dropped at
// the scan/loop handoff. The cross-invocation "re-see across repeated --recent"
// is an inherent property of a one-shot look-back and is handled in the docs,
// not here (team ruling: keep --recent stateless, reword honestly).

// TestSplitStamp pins the one parser every channel.log reader routes through.
// A well-formed dated record yields its instant and body; anything that is not a
// stampLayout instant in brackets -- a bare body, the stamp-less "[done:x]"
// marker, or a legacy time-only line left by an older binary in a mixed file --
// degrades to (zero, whole-line, false) with no slice/parse panic. That safe
// miss path is the whole-tree backward-compatibility floor reviewer and holistic
// required.
func TestSplitStamp(t *testing.T) {
	when := time.Date(2026, 12, 7, 12, 34, 56, 0, time.Local)
	cases := []struct {
		name     string
		line     string
		wantOK   bool
		wantBody string
	}{
		{"dated stamp", "[2026-12-07T12:34:56] coms → lead: hi", true, "coms → lead: hi"},
		{"dated stamp, done body kept whole", "[2026-12-07T12:34:56] [done:coms] shipped", true, "[done:coms] shipped"},
		{"no stamp at all", "coms → lead: hi", false, "coms → lead: hi"},
		{"bare done marker is not a stamp", "[done:coms] shipped", false, "[done:coms] shipped"},
		{"legacy time-only line (mixed file)", "[12:34:56] coms → lead: hi", false, "[12:34:56] coms → lead: hi"},
		{"bracketed non-time", "[not-a-time] body", false, "[not-a-time] body"},
		{"empty brackets", "[] body", false, "[] body"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotT, gotBody, gotOK := splitStamp(tc.line)
			if gotOK != tc.wantOK {
				t.Fatalf("ok = %v, want %v", gotOK, tc.wantOK)
			}
			if gotBody != tc.wantBody {
				t.Errorf("body = %q, want %q", gotBody, tc.wantBody)
			}
			if tc.wantOK && !gotT.Equal(when) {
				t.Errorf("time = %v, want %v", gotT, when)
			}
			if !tc.wantOK && !gotT.IsZero() {
				t.Errorf("miss path must return the zero time, got %v", gotT)
			}
		})
	}
}

// TestWithinWindow proves the >24h caveat is dead BY CONSTRUCTION. Because the
// stamp is a full date-time, a record from a prior day is ~24h old and never
// recent -- the old time-of-day stamp read a prior-day same-second line as "0s
// ago". It also keeps the two guards the old code had: a zero (unparseable)
// stamp is never recent, and a future stamp (clock jitter) is not recent.
func TestWithinWindow(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 5, 0, time.Local)
	cases := []struct {
		name  string
		stamp time.Time
		win   int
		want  bool
	}{
		{"2s ago", now.Add(-2 * time.Second), 5, true},
		{"exactly at the window edge", now.Add(-5 * time.Second), 5, true},
		{"just past the window", now.Add(-6 * time.Second), 5, false},
		{"right now", now, 5, true},
		{"future stamp (clock jitter) is not recent", now.Add(3 * time.Second), 5, false},
		{"zero stamp (unparseable) is never recent", time.Time{}, 5, false},
		{"prior-day, same time-of-day, is NOT recent", now.AddDate(0, 0, -1), 5, false},
		{"two days ago, same time-of-day, is NOT recent", now.AddDate(0, 0, -2), 5, false},
	}
	for _, tc := range cases {
		if got := withinWindow(tc.stamp, now, tc.win); got != tc.want {
			t.Errorf("%s: withinWindow = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// stampLine formats a record the way channelAppend does, for the scan tests.
func stampLine(at time.Time, body string) string {
	return "[" + at.Format(stampLayout) + "] " + body
}

// TestRecentMatch is the "recent" half of recent-then-wait over dated records:
// it returns the earliest chronological in-window waitMatch for the caller,
// skips stale (out-of-window) records and the caller's own echo, and -- the
// caveat killer at the scan level -- never surfaces a prior-day record whose
// time-of-day equals a recent one.
func TestRecentMatch(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 5, 0, time.Local)
	at := func(sec int) time.Time { return now.Add(time.Duration(sec) * time.Second) }
	data := []byte(strings.Join([]string{
		stampLine(at(-15), "state → lead: stale, outside the window"),
		stampLine(at(-4), "[done:other] shipped early"),
		stampLine(at(-3), "state → lead: earliest recent to lead"),
		stampLine(at(-2), "coms → lead: my own echo, must be skipped"),
		stampLine(at(-1), "state → lead: a later recent to lead"),
		"",
	}, "\n"))

	if line, ok := recentMatch(data, []string{"lead"}, "coms", now, 5); !ok || !strings.Contains(line, "earliest recent to lead") {
		t.Errorf("recentMatch(--for lead, me=coms) = (%q, %v), want the earliest recent lead line", line, ok)
	}
	if line, ok := recentMatch(data, []string{"done"}, "coms", now, 5); !ok || !strings.Contains(line, "shipped early") {
		t.Errorf("recentMatch(--for done) = (%q, %v), want the early done", line, ok)
	}

	// The stale line is the only lead line in a tight window => no match.
	staleOnly := []byte(stampLine(at(-15), "state → lead: stale") + "\n" + stampLine(at(-1), "qa noted x: y") + "\n")
	if line, ok := recentMatch(staleOnly, []string{"lead"}, "coms", now, 5); ok {
		t.Errorf("recentMatch returned a stale/out-of-window line: %q", line)
	}

	// The caller's own recent line is skipped; another caller sees it (self-skip,
	// not a matcher failure).
	ownOnly := []byte(stampLine(at(-1), "coms → lead: just me") + "\n")
	if line, ok := recentMatch(ownOnly, []string{"lead"}, "coms", now, 5); ok {
		t.Errorf("recentMatch returned the caller's own recent line: %q", line)
	}
	if _, ok := recentMatch(ownOnly, []string{"lead"}, "state", now, 5); !ok {
		t.Error("recentMatch excluded a line not authored by the caller")
	}

	// A prior-day record with the SAME wall-clock time as a recent one is NOT
	// recent: the dated stamp makes the multiday false-recent impossible.
	priorDay := []byte(stampLine(now.AddDate(0, 0, -1), "state → lead: yesterday, same clock time") + "\n")
	if line, ok := recentMatch(priorDay, []string{"lead"}, "coms", now, 5); ok {
		t.Errorf("recentMatch surfaced a >24h-old same-time-of-day line as recent: %q", line)
	}
}

// TestCompleteLen pins the exact scan/loop hand-off offset. A file ending
// precisely on a newline exposes every complete record (completeLen == len),
// dropping none; a half-written trailing record is excluded (off points at its
// first byte); a file with no newline is all-incomplete (off == 0).
func TestCompleteLen(t *testing.T) {
	full := []byte("[2026-12-07T12:00:00] a\n[2026-12-07T12:00:01] b\n")
	if got := completeLen(full); got != int64(len(full)) {
		t.Errorf("completeLen(full) = %d, want %d: a file ending on a newline must keep every record", got, len(full))
	}

	firstRec := "[2026-12-07T12:00:00] a\n"
	partial := []byte(firstRec + "[2026-12-07T12:00:01] b") // 'b' record unterminated
	if got := completeLen(partial); got != int64(len(firstRec)) {
		t.Errorf("completeLen(partial) = %d, want %d (just past the last newline)", got, len(firstRec))
	}

	if got := completeLen([]byte("[2026-12-07T12:00:00] a")); got != 0 {
		t.Errorf("completeLen(no newline) = %d, want 0", got)
	}
	if got := completeLen(nil); got != 0 {
		t.Errorf("completeLen(nil) = %d, want 0", got)
	}
}

// TestRecentScanExcludesPartialFinalRecord is the real proof of what completeLen
// fixes (an "exactly once" assertion alone is a tautology: recentMatch already
// returns immediately per invocation). A hub append caught mid-write leaves a
// matching final record with no trailing newline. The recent scan, handed only
// data[:completeLen], must NOT match that partial record; once it completes, it
// lives entirely in the block loop's region [off:] and is seen there exactly
// once -- never matched twice, never dropped at the boundary.
func TestRecentScanExcludesPartialFinalRecord(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 5, 0, time.Local)
	first := stampLine(now.Add(-3*time.Second), "qa noted x: y")                  // complete, non-matching
	second := stampLine(now.Add(-1*time.Second), "state → lead: landed just now") // the match, partial

	partial := []byte(first + "\n" + second) // 'second' has NO trailing newline
	off := completeLen(partial)
	if off != int64(len(first)+1) {
		t.Fatalf("hand-off offset = %d, want %d (just past the first record's newline)", off, len(first)+1)
	}

	// Scan sees only the first complete record; the partial match is excluded.
	if line, ok := recentMatch(partial[:off], []string{"lead"}, "coms", now, 5); ok {
		t.Errorf("recent scan returned a half-written final record: %q", line)
	}

	// Complete the record; it now lives entirely in the loop region [off:].
	complete := append(append([]byte{}, partial...), '\n')
	matches, matched := 0, ""
	for _, line := range strings.Split(strings.TrimRight(string(complete[off:]), "\n"), "\n") {
		if line != "" && waitMatch([]string{"lead"}, line, "coms") {
			matches++
			matched = line
		}
	}
	if matches != 1 || !strings.Contains(matched, "landed just now") {
		t.Errorf("completed record exposed %d times to the block loop, want exactly 1: %q", matches, matched)
	}
}

// TestMixedFileNoPanic is reviewer's backward-compat gate: a channel.log part
// written by an old binary (time-only lines) then appended to by the new one
// (dated lines). The readers must tolerate the short legacy token without a
// panic, must treat the legacy line as NOT recent (safe, no false >24h hit), and
// the renderer must pass the legacy line through whole with no parsed-time gutter.
func TestMixedFileNoPanic(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 5, 0, time.Local)
	dated := stampLine(now.Add(-1*time.Second), "state → lead: new dated line")
	legacy := "[12:00:04] state → lead: old time-only line" // an older binary's shape
	data := []byte(legacy + "\n" + dated + "\n")

	// recentMatch must not panic on the short legacy token, and must return the
	// dated line, never the legacy one.
	line, ok := recentMatch(data, []string{"lead"}, "coms", now, 5)
	if !ok || !strings.Contains(line, "new dated line") {
		t.Errorf("mixed-file recentMatch = (%q, %v), want the dated line", line, ok)
	}
	if strings.Contains(line, "old time-only line") {
		t.Errorf("legacy time-only line was treated as recent: %q", line)
	}
	// On its own the legacy line is never recent (safe degradation, not a false hit).
	if l, ok := recentMatch([]byte(legacy+"\n"), []string{"lead"}, "coms", now, 5); ok {
		t.Errorf("legacy line surfaced as recent: %q", l)
	}

	// The renderer must not panic on either line. The legacy line parses as
	// un-stamped, so its gutter is omitted and the body passes through whole; the
	// dated line renders its time-of-day gutter.
	legacyRendered := formatChannelLine(legacy, 6, false)
	if strings.HasPrefix(legacyRendered, "12:00:04") {
		t.Errorf("legacy line must not render a parsed-time gutter: %q", legacyRendered)
	}
	if !strings.Contains(legacyRendered, legacy) {
		t.Errorf("legacy line body must pass through whole: %q", legacyRendered)
	}
	if got := formatChannelLine(dated, 6, false); !strings.HasPrefix(got, "12:00:04") {
		t.Errorf("dated line must render its time-of-day gutter, got %q", got)
	}
}

// TestChannelStampRoundTripFreshAge pins holistic's timezone landmine: the
// writer formats time.Now() in LOCAL time with a zone-less layout, so the parser
// MUST use ParseInLocation(..., time.Local). time.Parse would assume UTC and skew
// the age by the machine's UTC offset (hours), silently breaking recency. A line
// written "now" must therefore read back as a few seconds old, and be recent in
// a small window -- a guard that fails under a Parse/ParseInLocation mismatch in
// any non-UTC zone.
func TestChannelStampRoundTripFreshAge(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := Run{Run: "stamp-rt"}
	if err := os.MkdirAll(runDir(r.Run), 0o755); err != nil {
		t.Fatal(err)
	}
	channelAppend(r, "state → lead: fresh line")

	data, err := os.ReadFile(channelPath(r))
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimRight(string(data), "\n")
	stamp, _, ok := splitStamp(line)
	if !ok {
		t.Fatalf("a freshly written channel line did not parse: %q", line)
	}
	if age := time.Since(stamp); age < 0 || age > 2*time.Minute {
		t.Fatalf("stamp age = %v (want a few seconds); writer-local vs reader-Local parse mismatch skews it", age)
	}
	if !withinWindow(stamp, time.Now(), 60) {
		t.Error("a line written now is not within a 60s recent window; a timezone/parse mismatch is likely")
	}
}
