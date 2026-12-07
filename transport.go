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

// deliver types a message into a fren's own pane (its next turn). The delay
// between the text send and the enter lets the TUI ingest the paste first before
// the enter submits it; the wait is harness- and length-aware (see submitDelay),
// because codex eats an enter that races a long paste. (push() deliberately has no
// such delay — its target is a line reader, not a TUI.)
//
// It uses rexTry, never rexOut: a pane that has closed — or that lives on a host
// the local rex server can't reach (remote placement) — must not take down the
// single-writer hub. On a failed send it notes the failure on the channel and
// returns WITHOUT firing Enter (never submit into a pane the text never reached);
// a failed Enter is noted too. deliver never dies and never propagates an error,
// so one dead endpoint can't brick the team — an all/done broadcast loop keeps
// going past a bad target.
func deliver(r Run, block, harness, from, msg string) {
	text := fmt.Sprintf("[frens %s → you] %s", from, oneline(msg))
	if _, err := rexTry("send", "-b", block, text); err != nil {
		channelAppend(r, fmt.Sprintf("(delivery to %s failed: %v)", block, err))
		return
	}
	time.Sleep(submitDelay(harness, len(text), deliverDelayDur))
	if _, err := rexTry("send-key", "-b", block, "enter"); err != nil {
		channelAppend(r, fmt.Sprintf("(delivery to %s failed: %v)", block, err))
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
