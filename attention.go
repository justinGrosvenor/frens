package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ---- attention loop: raise-hand, lead inbox, and await --------------------
//
// The hub never types into the PM's own pane (resolveTargets drops the lead), so
// without these the PM can only poll `frens log` and a fren has no way to signal
// it's stuck. These three commands close that loop:
//   - `frens blocked`/`frens working` let a fren set its roster status (surfaced
//     to the PM's inbox) — a durable raise-hand instead of a say that scrolls past.
//   - `frens inbox` pulls the caller's unread escalations/dones/blockers (the lead
//     by default), advancing a per-reader cursor.
//   - `frens wait` blocks until a matching event lands on the channel, turning the
//     PM's poll loop into an awaitable event.
// The raise-hand status is folded in by the single-writer hub (a `status` frame),
// like say/done; see drainLine.

// cmdBlocked pushes a `status <role> blocked <b64why>` frame: the hub sets the
// role's roster status to "blocked" and records the reason to the lead's inbox.
func cmdBlocked(args []string) {
	pos, fl := parse(args)
	mustFlags(fl, "run")
	why := strings.TrimSpace(strings.Join(pos, " "))
	r := loadRun(fl["run"])
	me := resolveFrom(env("FRENS_ME"), env("REX_BLOCK"), loadRoster(r))
	push(r, fmt.Sprintf("status %s blocked %s", me, b64(why)))
	fmt.Printf("%s marked blocked\n", me)
}

// cmdWorking clears a blocked status back to "working".
func cmdWorking(args []string) {
	_, fl := parse(args)
	mustFlags(fl, "run")
	r := loadRun(fl["run"])
	me := resolveFrom(env("FRENS_ME"), env("REX_BLOCK"), loadRoster(r))
	push(r, fmt.Sprintf("status %s working %s", me, b64("")))
	fmt.Printf("%s marked working\n", me)
}

// cmdInbox prints the caller's unread inbox lines and advances a per-reader cursor
// so the next call shows only what's new. The lead's inbox collects the events a
// PM must act on — `say lead`, `done`, and `blocked` — written by the hub. --who
// reads another role's inbox; --peek shows without advancing the cursor.
func cmdInbox(args []string) {
	_, fl := parse(args, "peek")
	mustFlags(fl, "run", "who", "peek")
	r := loadRun(fl["run"])
	who := fl["who"]
	if who == "" {
		who = resolveFrom(env("FRENS_ME"), env("REX_BLOCK"), loadRoster(r))
	}
	mustToken("who", who)
	inboxPath := filepath.Join(runDir(r.Run), "inbox", who+".log")
	cursorPath := filepath.Join(runDir(r.Run), "inbox", who+".cursor")
	data, err := os.ReadFile(inboxPath)
	if err != nil {
		fmt.Printf("(no inbox for %s yet)\n", who)
		return
	}
	var lines []string
	if trimmed := strings.TrimRight(string(data), "\n"); trimmed != "" {
		lines = strings.Split(trimmed, "\n")
	}
	consumed := 0
	if b, err := os.ReadFile(cursorPath); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n >= 0 {
			consumed = n
		}
	}
	if consumed > len(lines) { // inbox was reset/shrank; don't skip everything
		consumed = len(lines)
	}
	unread := lines[consumed:]
	if len(unread) == 0 {
		fmt.Printf("(no new inbox for %s — %d already read)\n", who, consumed)
		return
	}
	for _, l := range unread {
		fmt.Println(l)
	}
	if fl["peek"] != "true" {
		_ = os.WriteFile(cursorPath, []byte(strconv.Itoa(len(lines))), 0o644)
	}
}

// cmdWait blocks until a NEW channel line matches one of --for's kinds, prints it,
// and returns — the PM's poll-the-log loop as an awaitable event. --for is a
// comma list of done|lead|blocked|gated|any (default done,lead,blocked); --timeout is
// seconds (default 300). On timeout it prints a note and exits 3 so a caller can
// tell a timeout from a hit.
//
// --recent [SEC] opts into "recent-then-wait": before blocking, scan the tail for
// a match stamped within the last SEC seconds (default recentDefaultWindowSec).
// Plain `wait` keys off the file size at call time, so an event that fired in the
// gap between it happening and wait starting is missed and the caller blocks to
// timeout; --recent closes that race for callers that opt in (the default stays
// new-events-only, so existing poll loops don't start re-reading past events).
func cmdWait(args []string) {
	_, fl := parse(args)
	mustFlags(fl, "run", "for", "timeout", "recent")
	r := loadRun(fl["run"])
	kinds := []string{"done", "lead", "blocked"}
	if fl["for"] != "" {
		kinds = strings.Split(fl["for"], ",")
	}
	timeout := 300 * time.Second
	if fl["timeout"] != "" {
		if n, err := strconv.Atoi(fl["timeout"]); err == nil && n > 0 {
			timeout = time.Duration(n) * time.Second
		}
	}
	// The caller's own role, so its own channel echo never wakes it (see
	// waitMatch/authoredBy) — most visibly `wait --for lead` right after a
	// `say lead`, whose line can land in channel.log a beat after wait starts.
	me := resolveFrom(env("FRENS_ME"), env("REX_BLOCK"), loadRoster(r))
	path := channelPath(r)
	off := fileSize(path) // only events after now count
	// recent-then-wait: read the log once, scan its recent tail, and set off to the
	// last complete-record boundary (completeLen) so the tail scan and the block
	// loop meet with no gap and no overlap — every complete record is read by the
	// scan OR the loop, never both; an event that lands between the read and the
	// first loop read is past off and the loop still catches it (no new lost-wakeup
	// window), and a half-written trailing record is left for the loop to read once
	// whole. me-authored lines stay excluded. Recency is date-aware (withinWindow
	// compares absolute time), so an old same-time-of-day line is never "recent".
	if w, ok := fl["recent"]; ok {
		windowSec := recentDefaultWindowSec
		if n, err := strconv.Atoi(w); err == nil && n > 0 {
			windowSec = n
		}
		if data, err := os.ReadFile(path); err == nil {
			off = completeLen(data)
			if line, ok := recentMatch(data[:off], kinds, me, time.Now(), windowSec); ok {
				fmt.Println(line)
				return
			}
		}
	}
	deadline := time.Now().Add(timeout)
	for {
		time.Sleep(300 * time.Millisecond)
		if data, err := os.ReadFile(path); err == nil && int64(len(data)) > off {
			fresh := string(data[off:])
			off = int64(len(data))
			for _, line := range strings.Split(strings.TrimRight(fresh, "\n"), "\n") {
				if line != "" && waitMatch(kinds, line, me) {
					fmt.Println(line)
					return
				}
			}
		}
		if time.Now().After(deadline) {
			fmt.Printf("(waited %s, no %s event)\n", timeout, strings.Join(kinds, "/"))
			os.Exit(3)
		}
	}
}

// gatedRosterLine matches the roster status line the drain writes when a fren
// hits a gate: "<role> is gated:<name>" — role and name both tokens
// ([A-Za-z0-9_-], enforced by mustToken). waitMatch applies it to the STRIPPED
// record body (stripStamp first), so the stamp is already gone and this regex no
// longer encodes the stamp shape — one fewer place the format lives, so the dated
// stamp can't silently break it. It is anchored at BOTH ends: the role must be the
// body's first field and the name its last, so it matches only the standalone
// status record the status case emits (fmt.Sprintf("%s is %s"), state
// "gated:<name>"). A record that carried a second "] " — a done summary like
// "[done:x] foo is gated:y" — still fails: its stripped body starts with "[".
var gatedRosterLine = regexp.MustCompile(`^[A-Za-z0-9_-]+ is gated:[A-Za-z0-9_-]+$`)

// stripStamp drops channel.log's leading "[<stamp>] " record stamp (stampLayout),
// so a matcher can look at the record body from its first field. It routes through
// the one parser splitStamp, so a stamp-less "[done:role] …" record (as tests feed
// in) or a legacy time-only line in a mixed file is left intact: splitStamp returns
// ok=false and hands back the whole line as the body.
func stripStamp(line string) string {
	_, body, _ := splitStamp(line)
	return body
}

// authoredBy reports whether a channel record was written by `me`. A waiter must
// never be woken by its own echo: a fren's own `say lead` lands in channel.log a
// beat after it (the hub writes asynchronously), so without this a non-lead fren
// calling `wait --for lead` matched its OWN "me → lead:" line and returned at
// once — and the recent-tail scan (#4) would surface that same self-line every
// time. The author is the first field of every hub record ("<me> → …", "<me> is
// …", "<me> noted …", "<me> joined …"), except a done, which is "[done:<me>] …".
// Pure (string shape only), and me=="" (unresolved caller) disables it.
func authoredBy(line, me string) bool {
	if me == "" {
		return false
	}
	body := stripStamp(line)
	if strings.HasPrefix(body, "[done:"+me+"]") {
		return true
	}
	first, _, _ := strings.Cut(body, " ")
	return first == me
}

// waitMatch reports whether a channel line is one of the kinds cmdWait is watching
// for, on behalf of caller `me`. Pure (substring match on the hub's stable line
// shapes), so it's testable without a file: a done is "[done:…]", a message to the
// PM is "… → lead: …", a raise-hand is "… is blocked…"; "any" matches every line.
// A record `me` authored itself is never a match (see authoredBy) — a waiter
// waits for the team's events, not its own echo.
func waitMatch(kinds []string, line, me string) bool {
	if authoredBy(line, me) {
		return false
	}
	for _, k := range kinds {
		switch k {
		case "any":
			return true
		case "done":
			if strings.Contains(line, "[done:") {
				return true
			}
		case "lead":
			if strings.Contains(line, "→ lead:") {
				return true
			}
		case "blocked":
			if strings.Contains(line, "is blocked") {
				return true
			}
		case "gated":
			// A gate surfaces two ways, and both are matched on the hub's exact
			// emitted shapes rather than loose substrings — a bare "gated:" also
			// hides in "investigated:", and "at gate " in ordinary prose like
			// "look at gate 5", which used to false-wake a gated-waiter (#10):
			//   - the roster status line "<role> is gated:<name>", which the drain's
			//     status case writes as the whole record (see gatedRosterLine); and
			//   - the gate ping say "...is blocked at gate "<name>"...", whose %q
			//     quote around the name (gatePingLine) prose never carries.
			// The ping also matches "blocked", so --for gated stays a superset synonym.
			// The roster line is anchored, so it is matched against the stamp-stripped
			// body; the ping is a substring so it is matched on the raw line.
			if gatedRosterLine.MatchString(stripStamp(line)) || strings.Contains(line, `is blocked at gate "`) {
				return true
			}
		}
	}
	return false
}

func fileSize(p string) int64 {
	if fi, err := os.Stat(p); err == nil {
		return fi.Size()
	}
	return 0
}

// recentDefaultWindowSec is how far back `wait --recent` (no SEC given) looks for
// an already-landed match. Kept small: the lost-wakeup gap it closes is the brief
// moment between an event landing and wait starting, so a few seconds catches it
// without reaching back into stale history a caller has already acted on.
const recentDefaultWindowSec = 5

// completeLen returns the byte length of data up to and including its last
// newline — the offset of the first byte of any unterminated trailing record.
// recent-then-wait uses it as the EXACT hand-off offset between the recent-tail
// scan and the block loop: the scan reads only the complete records in
// data[:completeLen] and the loop resumes at completeLen, so every complete
// record is read by exactly one of them (never both, never neither), and a
// half-written final record (a hub append caught mid-write, before its trailing
// newline) is left intact for the loop to read once whole rather than being
// matched or split at the boundary. Data with no newline is all-incomplete, so
// completeLen is 0 and the loop owns it.
func completeLen(data []byte) int64 {
	for i := len(data) - 1; i >= 0; i-- {
		if data[i] == '\n' {
			return int64(i + 1)
		}
	}
	return 0
}

// withinWindow reports whether a record stamped at `stamp` is recent: at most
// windowSec seconds before `now`, and not in the future. Because the stamp is a
// full date-time (stampLayout, parsed by splitStamp), the age is an absolute
// wall-clock span, so a record from a prior day is ~24h old and NEVER recent —
// the >24h, same-time-of-day false-recent that the old time-of-day stamp allowed
// on a multiday run is impossible BY CONSTRUCTION, with no midnight-wrap
// arithmetic to get wrong. A zero `stamp` (an unparseable or stamp-less line,
// where splitStamp returned ok=false) is never recent; a future stamp (clock
// skew/jitter, age < 0) is not recent either, preserving the old guard.
func withinWindow(stamp, now time.Time, windowSec int) bool {
	if stamp.IsZero() {
		return false
	}
	age := now.Sub(stamp)
	return age >= 0 && age <= time.Duration(windowSec)*time.Second
}

// recentMatch scans channel.log `data` for the FIRST record (in file, i.e.
// chronological, order) that is both recent (within windowSec of `now`, by its
// parsed stamp) and a waitMatch for kinds on behalf of me. It is the "recent"
// half of recent-then-wait: pure and file-free so the recency logic is
// unit-testable, and it reuses the one parser (splitStamp, via withinWindow) and
// waitMatch so me-authored lines and the tightened kind shapes carry over
// unchanged. A line with no parseable stamp is skipped (never recent). Returns
// ("", false) when nothing recent matches.
//
// cmdWait hands it only COMPLETE records (data sliced at completeLen), so a
// half-written trailing record is never matched here; it is left for the block
// loop to read once it is whole.
func recentMatch(data []byte, kinds []string, me string, now time.Time, windowSec int) (string, bool) {
	for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
		if line == "" {
			continue
		}
		stamp, _, _ := splitStamp(line)
		if !withinWindow(stamp, now, windowSec) {
			continue
		}
		if waitMatch(kinds, line, me) {
			return line, true
		}
	}
	return "", false
}
