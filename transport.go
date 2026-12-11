package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ---- transport: push a framed line into the hub intake pane ----------------

// maxFrameBytes keeps one pushed line under the PTY canonical-mode line limit
// (~1024 bytes on macOS, 4096 on Linux). A longer line would be truncated by the
// tty before the drain ever reads it, silently corrupting the base64 — so push
// splits any framed line over this limit into `chunk` frames (chunkFrames) that
// the drain reassembles by msgid.
const maxFrameBytes = 900

// A framed line over maxFrameBytes is split into chunk frames of the form
// `chunk <msgid> <seq> <total> <b64>`. chunkFrameOverhead reserves room within
// maxFrameBytes for that header ("chunk " + a genID()-sized msgid + two small
// ints + spaces, comfortably under 80B); rawChunkBytes is the resulting raw
// payload carried per frame, divided down by base64's 4/3 expansion so the
// encoded body plus header still fit under the tty limit.
const (
	chunkFrameOverhead = 80
	rawChunkBytes      = (maxFrameBytes - chunkFrameOverhead) / 4 * 3
)

// withPushLock serializes every pusher on this host into the run's hub pane, so
// two frens posting at the same moment can't interleave `send`/`send-key` on the
// single-writer stream (which would merge two frames into one unparseable line),
// and so one message's chunk frames stay contiguous. The lock file is host-local:
// with remote placement (--host) it does not serialize a cross-host pusher
// against local ones. That is tolerable for chunking — chunk frames are
// self-describing (msgid/seq/total) and the drain reassembles by msgid, so
// whole-frame interleaving across hosts is handled; only byte-level tearing of a
// single frame by concurrent same-block writers stays unguarded across hosts.
// Best-effort: a lock we can't take never blocks coms.
func withPushLock(r Run, fn func()) {
	f, err := os.OpenFile(filepath.Join(runDir(r.Run), "push.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		fn()
		return
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX) != nil {
		fn()
		return
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	fn()
}

func push(r Run, line string) {
	if r.HubBlock == "" {
		die("no hub block for run %s (corrupt run.json?)", r.Run)
	}
	// A line that already fits rides the common path unchanged (no chunk
	// wrapper). A longer line is split into chunk frames that share one msgid;
	// all frames of one message go out under a single lock hold below, so they
	// stay contiguous in the stream and never interleave with another pusher's.
	frames := []string{line}
	if len(line) > maxFrameBytes {
		frames = chunkFrames(line)
	}
	withPushLock(r, func() {
		// No ingest delay here (unlike deliver): the hub pane runs `frens
		// hub-drain`, a line reader over stdin, not a TUI — it has no paste/enter
		// race and must stay fast, since every frame funnels through it.
		for _, fr := range frames {
			sendFrame(r, fr)
		}
	})
}

// sendFrame writes one already-sized frame into the hub intake pane. The caller
// holds the push lock, so a multi-frame (chunked) message is delivered as one
// contiguous run rather than interleaved with another pusher's frames.
func sendFrame(r Run, frame string) {
	rexOut("send", "-b", r.HubBlock, frame)
	rexOut("send-key", "-b", r.HubBlock, "enter")
}

// chunkFrames splits an over-long framed line into `chunk <msgid> <seq> <total>
// <b64>` frames. The payload chunked is the entire original line's bytes, so
// chunking is verb-agnostic (say/note/done/anything): the drain concatenates the
// parts in seq order and re-processes the reconstructed line exactly as if it had
// arrived whole. Each frame stays under maxFrameBytes because rawChunkBytes is
// sized for the base64 body plus header. seq is 0-based; total is the part count.
func chunkFrames(line string) []string {
	data := []byte(line)
	id := genID()
	total := (len(data) + rawChunkBytes - 1) / rawChunkBytes
	frames := make([]string, 0, total)
	for seq := 0; seq < total; seq++ {
		start := seq * rawChunkBytes
		end := start + rawChunkBytes
		if end > len(data) {
			end = len(data)
		}
		frames = append(frames, fmt.Sprintf("chunk %s %d %d %s", id, seq, total, b64(string(data[start:end]))))
	}
	return frames
}

// deliverDelayDur is the pause between sending a message's text to a fren's pane
// and the enter keystroke that submits it. A TUI harness (claude/codex) ingests a
// pasted line asynchronously; firing enter too soon can leave the text sitting
// unsubmitted in the input until a human hits enter. Tunable via
// FRENS_DELIVER_DELAY_MS (milliseconds, default 150); a non-numeric or negative
// value falls back to the default. Read once at startup — the hub-drain delivers
// in a loop and its env is fixed for the life of the process.
var deliverDelayDur = loadDeliverDelay()

func loadDeliverDelay() time.Duration {
	d := 150 * time.Millisecond
	if v := env("FRENS_DELIVER_DELAY_MS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			d = time.Duration(n) * time.Millisecond
		}
	}
	return d
}

// maxSubmitDelay caps the length-scaled codex submit delay (see submitDelay) so a
// pathologically long delivered line can't stall the single-writer drain for long.
const maxSubmitDelay = 4 * time.Second

// submitDelay is how long deliver waits between sending a message's text to a
// fren's pane and the enter keystroke that submits it. Claude Code (and opencode/
// sh) ingest a pasted line fast enough that the base delay suffices. Codex ingests
// a long paste asynchronously and roughly in proportion to its length: firing
// enter before the paste settles leaves the text sitting unsubmitted in the
// composer (bench-confirmed on a live codex pane — a ~600B line fails at 150ms, a
// ~900B line submits at ~700ms, a ~1800B line at ~1950ms). So for codex the delay
// scales with the delivered text length (1ms/byte over the base, ~65% margin over
// the measured curve), capped at maxSubmitDelay. base is the per-process floor
// (FRENS_DELIVER_DELAY_MS, default 150ms). Pure and length-only, so it is
// unit-testable without a pane.
func submitDelay(harness string, textLen int, base time.Duration) time.Duration {
	if harness != "codex" {
		return base
	}
	d := base + time.Duration(textLen)*time.Millisecond
	if d > maxSubmitDelay {
		d = maxSubmitDelay
	}
	return d
}

// maxSubmitAttempts bounds how many times deliver presses Enter while confirming
// a handoff landed. The first press after submitDelay almost always submits; the
// extra presses are the safety net for a pane that ate the Enter (codex racing a
// long paste). Kept small so a genuinely stuck pane can't stall the drain for
// long — after the last attempt deliver gives up and says so on the channel.
const maxSubmitAttempts = 3

// confirmDelayDur is how long deliver waits after an Enter before capturing the
// target pane to check whether the composer cleared. It must outlast the TUI's
// submit-and-redraw so the capture reflects the post-Enter state. Tunable via
// FRENS_CONFIRM_DELAY_MS (milliseconds, default 250); a non-numeric or negative
// value falls back to the default. A package var (not const) so tests can zero it.
var confirmDelayDur = loadConfirmDelay()

func loadConfirmDelay() time.Duration {
	d := 250 * time.Millisecond
	if v := env("FRENS_CONFIRM_DELAY_MS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			d = time.Duration(n) * time.Millisecond
		}
	}
	return d
}

// submitConfirmable reports whether a harness renders an input composer that
// clears when a message is submitted, so deliver can confirm the handoff by
// capturing the pane (see composerUnsubmitted). The shell harness and unknown
// panes have no such composer, so confirmation is skipped for them and deliver
// falls back to a single best-effort Enter.
func submitConfirmable(harness string) bool {
	switch harness {
	case "claude", "cc", "codex", "agy", "opencode":
		return true
	default:
		return false
	}
}

// captureTailLines is how many trailing non-empty lines of a pane capture make up
// the "composer region" deliver compares before and after Enter. A TUI composer is
// a small box at the bottom (border + input, a few rows even after --unwrap), so a
// handful of lines covers it without reaching far up into the transcript.
const captureTailLines = 6

// captureTail returns the last captureTailLines non-empty lines of a `rex capture
// --trim --unwrap` dump, joined by newlines — the bottom-of-screen region that
// holds the composer. Pure, so deliver's confirmation logic is unit-testable
// without a live pane.
func captureTail(capture string) string {
	var nonEmpty []string
	for _, ln := range strings.Split(capture, "\n") {
		if strings.TrimSpace(ln) != "" {
			nonEmpty = append(nonEmpty, ln)
		}
	}
	if len(nonEmpty) > captureTailLines {
		nonEmpty = nonEmpty[len(nonEmpty)-captureTailLines:]
	}
	return strings.Join(nonEmpty, "\n")
}

// submitState is deliver's reading of whether a pressed Enter submitted the
// paste, from comparing the composer region before and after (see composerState).
type submitState int

const (
	submitObserved     submitState = iota // the composer changed — the message went
	submitPending                         // unchanged and still visibly holding the paste
	submitUnobservable                    // unchanged, but the paste can't be located to be sure
)

// isBoxTop / isBoxBottom recognise the top and bottom borders of a TUI composer
// box by their corner runes (rounded as claude/codex draw them, or square). Used
// to isolate the input box from whatever is drawn below it.
func isBoxTop(line string) bool {
	return strings.ContainsRune(line, '╭') || strings.ContainsRune(line, '┌')
}
func isBoxBottom(line string) bool {
	return strings.ContainsRune(line, '╰') || strings.ContainsRune(line, '└')
}

// composerBox returns the bottom-most bordered input box in a capture — the
// composer — as the lines from its top border to its bottom border, joined.
// Anything drawn BELOW the box (a status footer, a hint line, a clock or spinner)
// is excluded, so a footer that changes on Enter without the box changing is not
// mistaken for a submit. Returns "" when no box is found (a harness that doesn't
// draw one), so composerState can fall back to the whole-tail compare.
func composerBox(capture string) string {
	lines := strings.Split(capture, "\n")
	bottom := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if isBoxBottom(lines[i]) {
			bottom = i
			break
		}
	}
	if bottom < 0 {
		return ""
	}
	top := -1
	for i := bottom - 1; i >= 0; i-- {
		if isBoxTop(lines[i]) {
			top = i
			break
		}
		if isBoxBottom(lines[i]) {
			break // a second bottom border before a top — malformed, give up
		}
	}
	if top < 0 {
		return ""
	}
	return strings.Join(lines[top:bottom+1], "\n")
}

// composerRegion is the slice of a capture deliver compares across Enter: the
// composer input box when the harness draws one (footer excluded), otherwise the
// bottom-of-screen tail.
func composerRegion(capture string) string {
	if box := composerBox(capture); box != "" {
		return box
	}
	return captureTail(capture)
}

// composerState classifies a pressed Enter by comparing the composer region
// before it (pre, where the paste was placed) with the region after (post):
//
//   - the region changed → submitObserved: a submit always clears the paste and
//     shifts the screen, so a change in the composer region means it went. (This
//     is also why the submitted copy scrolling up into the transcript is not a
//     false "pending".) Comparing the composer BOX region, not the whole tail,
//     keeps a volatile footer below the box (clock, spinner, "? for shortcuts")
//     from reading as a submit — the footer-churn leak qa reproduced.
//   - unchanged and pre still shows the delivered text verbatim → submitPending:
//     definitively still sitting in the composer, so retry.
//   - unchanged but the text can't be found → submitUnobservable: e.g. a long or
//     multi-line paste the TUI wrapped across composer rows, so `text` is no longer
//     a contiguous substring. We can't prove it submitted, so deliver surfaces the
//     handoff rather than silently assuming success — a long paste that failed to
//     submit is exactly the case submitDelay exists for.
//
// For a harness that draws no box, composerRegion falls back to the whole tail, so
// that narrow footer-churn case can still mislead there; the common bordered
// composers (claude/codex) are covered. Pure and capture-only, so unit-testable.
func composerState(pre, post, text string) submitState {
	preRegion := composerRegion(pre)
	if composerRegion(post) != preRegion {
		return submitObserved
	}
	if text != "" && strings.Contains(preRegion, text) {
		return submitPending
	}
	return submitUnobservable
}

// deliver types a message into a fren's own pane (its next turn). The delay
// between the text send and the enter lets the TUI ingest the paste first before
// the enter submits it; the wait is harness- and length-aware (see submitDelay),
// because codex eats an enter that races a long paste. (push() deliberately has no
// such delay — its target is a line reader, not a TUI.)
//
// For a TUI harness (submitConfirmable) deliver does not trust that one Enter
// submitted: it snapshots the composer, presses Enter, and re-captures to confirm
// the paste cleared. If it did not, the Enter raced the paste — deliver retries up
// to maxSubmitAttempts, and if the composer still shows the message it says so on
// the channel, so a dropped handoff is detected and surfaced, never silently lost.
//
// It uses rexTry, never rexOut: a pane that has closed — or that lives on a host
// the local rex server can't reach (remote placement) — must not take down the
// single-writer hub. On a failed send it notes the failure and returns WITHOUT
// firing Enter (never submit into a pane the text never reached); a failed Enter
// is noted too. deliver never dies and never propagates an error, so one dead
// endpoint can't brick the team — an all/done broadcast loop keeps going past a
// bad target.
//
// deliver reports every channel note through the note sink rather than writing
// channel.log itself: it runs on the off-thread delivery worker (see drainLoop),
// and routing notes back to the single writer keeps channel.log single-writer.
func deliver(block, harness, from, msg string, note func(string)) {
	text := fmt.Sprintf("[frens %s → you] %s", from, oneline(msg))
	if _, err := rexTry("send", "-b", block, text); err != nil {
		note(fmt.Sprintf("(delivery to %s failed: %v)", block, err))
		return
	}
	time.Sleep(submitDelay(harness, len(text), deliverDelayDur))

	// No confirmable composer (shell / unknown pane): single best-effort Enter.
	if !submitConfirmable(harness) {
		if _, err := rexTry("send-key", "-b", block, "enter"); err != nil {
			note(fmt.Sprintf("(delivery to %s failed: %v)", block, err))
		}
		return
	}

	// Snapshot the composer with the paste in it, to compare against after Enter.
	pre, err := rexTry("capture", "-b", block, "--trim", "--unwrap")
	if err != nil {
		// Can't capture the pane to confirm — fall back to a single Enter and note
		// that the handoff is unconfirmed rather than pretending it succeeded.
		if _, errEnter := rexTry("send-key", "-b", block, "enter"); errEnter != nil {
			note(fmt.Sprintf("(delivery to %s failed: %v)", block, errEnter))
			return
		}
		note(fmt.Sprintf("(delivery to %s unconfirmed: %v)", block, err))
		return
	}

	last := submitUnobservable
	for attempt := 1; attempt <= maxSubmitAttempts; attempt++ {
		if _, err := rexTry("send-key", "-b", block, "enter"); err != nil {
			note(fmt.Sprintf("(delivery to %s failed: %v)", block, err))
			return
		}
		time.Sleep(confirmDelayDur)
		post, err := rexTry("capture", "-b", block, "--trim", "--unwrap")
		if err != nil {
			note(fmt.Sprintf("(delivery to %s unconfirmed: %v)", block, err))
			return
		}
		last = composerState(pre, post, text)
		if last == submitObserved {
			return // the composer changed — the message submitted
		}
		// submitPending / submitUnobservable: the screen did not change, so the
		// Enter did not take — try again.
	}
	// Exhausted the attempts without the composer clearing. Say so via the note
	// sink so the handoff is never silently lost, distinguishing a paste still
	// visibly stuck from one we could not observe (e.g. a long line wrapped rows).
	if last == submitPending {
		note(fmt.Sprintf("(delivery to %s may not have submitted: composer still shows the message after %d attempts)", block, maxSubmitAttempts))
	} else {
		note(fmt.Sprintf("(delivery to %s unconfirmed: no submit observed after %d attempts)", block, maxSubmitAttempts))
	}
}

func oneline(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " ⏎ "))
}

// validToken reports whether v is a safe single token: non-empty and only
// [A-Za-z0-9_-]. This keeps roles out of filesystem paths (no `/` or `..`) and
// off the wire protocol (no spaces).
func validToken(v string) bool {
	if v == "" {
		return false
	}
	for _, c := range v {
		if c == '-' || c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			continue
		}
		return false
	}
	return true
}

func mustToken(name, v string) {
	if !validToken(v) {
		die("%s must match [A-Za-z0-9_-] (got %q)", name, v)
	}
}
